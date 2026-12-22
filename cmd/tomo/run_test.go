package main

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tomo/internal/cbz"
	"tomo/internal/download"
	"tomo/internal/httpx"
	"tomo/internal/naming"
)

// stubSites answers every request run() makes from routes, matched by
// "host/path" (or "host/path?query") prefix, longest first. Anything else is a 404.
func stubSites(t *testing.T, routes map[string]string) {
	t.Helper()
	transport, interval := httpx.Client.Transport, httpx.MinInterval
	t.Cleanup(func() { httpx.Client.Transport, httpx.MinInterval = transport, interval })
	httpx.MinInterval = 0
	httpx.Client.Transport = roundTripper(func(r *http.Request) *http.Response {
		body, best, status := "", "", http.StatusNotFound
		for prefix, b := range routes {
			if strings.HasPrefix(r.URL.Host+r.URL.RequestURI(), prefix) && len(prefix) > len(best) {
				body, best, status = b, prefix, http.StatusOK
			}
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
	})
}

type roundTripper func(*http.Request) *http.Response

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

func pagePNG(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// weebRoutes serves one Weeb Central series with the given chapter labels.
func weebRoutes(t *testing.T, title string, labels ...string) map[string]string {
	routes := map[string]string{
		"weebcentral.com/search/data": fmt.Sprintf(`<a href="/series/S1/x"><img alt="%s cover"></a>`, title),
		"weebcentral.com/series/S1/x": "<h1>" + title + "</h1>",
		"img.example.com/":            pagePNG(t),
	}
	list := ""
	for i, l := range labels {
		list += fmt.Sprintf(`<a href="/chapters/C%d"><span>%s</span></a>`, i, l)
		routes[fmt.Sprintf("weebcentral.com/chapters/C%d/images", i)] = `<img src="https://img.example.com/1.png">`
	}
	routes["weebcentral.com/series/S1/full-chapter-list"] = list
	return routes
}

const (
	weebURL = "https://weebcentral.com/series/S1/x"
	mdID    = "00000000-0000-0000-0000-000000000001"
	mdURL   = "https://mangadex.org/title/" + mdID
)

func addMangaDex(routes map[string]string, title string, numbers ...string) {
	var data []string
	for _, n := range numbers {
		data = append(data, fmt.Sprintf(`{"id":"md-%s","attributes":{"chapter":"%s","pages":1}}`, n, n))
	}
	routes["api.mangadex.org/manga/"+mdID] = fmt.Sprintf(`{"data":{"attributes":{"title":{"en":"%s"}}}}`, title)
	routes["api.mangadex.org/manga/"+mdID+"/feed"] = fmt.Sprintf(`{"data":[%s],"total":%d}`, strings.Join(data, ","), len(data))
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantFiles(t *testing.T, dir string, want ...string) {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(dir, "*", "*.cbz"))
	var got []string
	for _, p := range paths {
		rel, _ := filepath.Rel(dir, p)
		got = append(got, filepath.ToSlash(rel))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("downloaded:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestRunRefusesSeriesWithoutTitle(t *testing.T) {
	routes := weebRoutes(t, "Blue Lock", "Chapter 1")
	delete(routes, "weebcentral.com/series/S1/x") // the series page fails, the chapter list works
	stubSites(t, routes)

	out := t.TempDir()
	if err := run(config{out: out}, weebURL); err == nil {
		t.Error("want an error when the title can't be read")
	}
	wantFiles(t, out)

	// With -name the title isn't needed.
	if err := run(config{out: out, name: "Blue Lock"}, weebURL); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, out, "Blue Lock/Blue Lock - Chapter 0001.cbz")
}

func TestRunFallbackKeepsSeriesFolder(t *testing.T) {
	const orig, other = "SPY x FAMILY", "Spy x Family"
	cases := []struct {
		name     string
		mangadex []string // chapters MangaDex lists; none of them download
		have     string   // folder already in the library, holding chapter 1
		want     string
	}{
		{"new chapter fails, library named after MangaDex", []string{"1", "2"}, orig, orig},
		{"nothing listed, library named after MangaDex", nil, orig, orig},
		{"nothing listed, library named after the fallback", nil, other, other},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			routes := weebRoutes(t, other, "Mission 1", "Mission 2")
			addMangaDex(routes, orig, c.mangadex...)
			stubSites(t, routes)

			out, library := t.TempDir(), t.TempDir()
			touch(t, filepath.Join(library, c.have, c.have+" - Chapter 0001.cbz"))
			if err := run(config{out: out, library: library, lang: "en"}, mdURL); err != nil {
				t.Fatal(err)
			}
			wantFiles(t, out, c.want+"/"+c.want+" - Chapter 0002 - Mission 2.cbz")
		})
	}
}

// MangaDex lists nothing, MangaK's chapters all fail, Weeb Central works.
func TestRunSecondFallbackKeepsSeriesFolder(t *testing.T) {
	const orig, first, second = "SPY x FAMILY", "Spy X Family", "Spy x Family"
	cases := []struct{ name, mangak, have, want string }{
		{"library named after MangaDex", first, orig, orig},
		{"library named after the first fallback", first, first, first},
		{"library named after the second fallback", first, second, second},
		{"no library yet", first, "", orig},
		{"old Untitled folder, first fallback without a title", "", "Untitled", orig},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			routes := weebRoutes(t, second, "Mission 1", "Mission 2")
			addMangaDex(routes, orig)
			routes["mangak.io/search"] = `"url":"/spy","name":"` + first + `"`
			routes["mangak.io/spy"] = `<a href="/spy/chapter-3">`
			if c.mangak != "" {
				routes["mangak.io/spy"] += `<meta property="og:title" content="` + c.mangak + `">`
			}
			stubSites(t, routes)

			out, library := t.TempDir(), t.TempDir()
			want := []string{c.want + "/" + c.want + " - Chapter 0002 - Mission 2.cbz"}
			if c.have == c.want {
				touch(t, filepath.Join(library, c.have, c.have+" - Chapter 0001.cbz"))
			} else {
				want = append([]string{c.want + "/" + c.want + " - Chapter 0001 - Mission 1.cbz"}, want...)
				if c.have != "" {
					touch(t, filepath.Join(library, c.have, "Other - Chapter 0001.cbz"))
				}
			}
			if err := run(config{out: out, library: library, lang: "en"}, mdURL); err != nil {
				t.Fatal(err)
			}
			wantFiles(t, out, want...)
		})
	}
}

func TestRunDoesNotFallBackForOtherLanguages(t *testing.T) {
	routes := weebRoutes(t, "Spy x Family", "Mission 1")
	addMangaDex(routes, "Spy x Family") // no chapters in Spanish
	stubSites(t, routes)

	out := t.TempDir()
	if err := run(config{out: out, lang: "es"}, mdURL); err == nil {
		t.Error("want an error when there is nothing in the requested language")
	}
	wantFiles(t, out)
}

func TestRunFetchesMissingChapterThatSharesANumber(t *testing.T) {
	stubSites(t, weebRoutes(t, "Series", "Chapter 5", "S2 Chapter 5"))
	first, second := "Series - Chapter 0005 - S2 Chapter 5.cbz", "Series - Chapter 0005.cbz"

	for have, missing := range map[string]string{first: second, second: first} {
		out, library := t.TempDir(), t.TempDir()
		touch(t, filepath.Join(library, "Series", have))
		cfg := config{out: out, library: library}
		if err := run(cfg, weebURL); err != nil {
			t.Fatal(err)
		}
		wantFiles(t, out, "Series/"+missing)
	}
}

// Letter-suffixed numbers don't parse as a chapter number, so these can only be
// recognised by their file name.
func TestRunSkipsUnparsedChapterInLibrary(t *testing.T) {
	routes := weebRoutes(t, "Blue Lock", "Side Story 3")
	addMangaDex(routes, "Blue Lock", "10a")
	routes["api.mangadex.org/at-home/server/md-10a"] = `{"baseUrl":"https://img.example.com","chapter":{"hash":"h","data":["1.png"]}}`
	stubSites(t, routes)

	for url, file := range map[string]string{
		weebURL: "Blue Lock/Blue Lock - Chapter 0000 - Side Story 3.cbz",
		mdURL:   "Blue Lock/Blue Lock - Chapter 10a.cbz",
	} {
		out, library := t.TempDir(), t.TempDir()
		if err := run(config{out: out, library: library, lang: "en"}, url); err != nil {
			t.Fatal(err)
		}
		wantFiles(t, out, file)

		out = t.TempDir()
		touch(t, filepath.Join(library, file))
		if err := run(config{out: out, library: library, lang: "en"}, url); err != nil {
			t.Fatal(err)
		}
		wantFiles(t, out)
	}
}

func TestRunOverwriteKeepsChapterThatCannotBeConverted(t *testing.T) {
	routes := weebRoutes(t, "Series", "Chapter 1")
	routes["img.example.com/"] = "\xff\xd8\xff\xe0 not a decodable JPEG"
	stubSites(t, routes)

	out := t.TempDir()
	path := filepath.Join(out, "Series", "Series - Chapter 0001.cbz")
	touch(t, path)
	if err := os.WriteFile(path, []byte("good copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(config{out: out, overwrite: true, trueBlack: true, noFallback: true}, weebURL); err == nil {
		t.Error("want an error when a page can't be converted")
	}
	if got, _ := os.ReadFile(path); string(got) != "good copy" {
		t.Errorf("the existing chapter was replaced: %q", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("temporary files left behind: %v", entries)
	}
}

func TestRunLongTitles(t *testing.T) {
	for name, title := range map[string]string{
		"latin": strings.TrimSpace(strings.Repeat("Long Title ", 13)), // 142 characters
		"cjk":   strings.Repeat("あ", 90),                              // 270 bytes
	} {
		t.Run(name, func(t *testing.T) {
			stubSites(t, weebRoutes(t, title, "Chapter 1", "Chapter 2"))
			out := t.TempDir()
			for _, c := range []struct {
				chapters string
				want     int
			}{{"1", 1}, {"2", 2}, {"1-2", 2}} {
				if err := run(config{out: out, chapters: c.chapters}, weebURL); err != nil {
					t.Fatal(err)
				}
				paths, _ := filepath.Glob(filepath.Join(out, "*", "*.cbz"))
				if len(paths) != c.want {
					t.Fatalf("after -chapters %s: got %d files, want %d: %v", c.chapters, len(paths), c.want, paths)
				}
			}
		})
	}
}

// Older versions cut the chapter number off the end of a long name. Those files
// are still recognised, by the number in their ComicInfo.xml.
func TestRunRecognisesNamesCutByOlderVersions(t *testing.T) {
	title := strings.Repeat("x", 139) // leaves room for " - Chapter" and no number
	for _, c := range []struct{ title, cut string }{
		{title, title + " - Chapter"},
		{title[:136], title[:136] + " - Chapter 00"}, // looks like chapter 0
	} {
		stubSites(t, weebRoutes(t, c.title, "Chapter 1", "Chapter 2", "Side Story 3"))
		out := t.TempDir()
		for i, info := range []cbz.ComicInfo{{Number: "2"}, {Title: "Side Story 3"}} {
			name := c.cut
			if i > 0 {
				name += " (2)"
			}
			page := filepath.Join(t.TempDir(), "1.png")
			touch(t, page)
			info.Series = c.title
			path := filepath.Join(out, c.title, name+".cbz")
			if err := cbz.Write(path, []download.Page{{Index: 1, Path: page, Ext: ".png"}}, false, &info); err != nil {
				t.Fatal(err)
			}
		}
		if err := run(config{out: out}, weebURL); err != nil {
			t.Fatal(err)
		}
		paths, _ := filepath.Glob(filepath.Join(out, "*", "*.cbz"))
		if len(paths) != 3 {
			t.Errorf("got %d files, want the 2 old ones and chapter 1:\n%s", len(paths), strings.Join(paths, "\n"))
		}
		if _, err := os.Stat(filepath.Join(out, c.title, naming.ChapterFile(c.title, "1", ""))); err != nil {
			t.Error(err)
		}
	}
}

// An overlapping refresh-library.sh deletes empty folders from the holding
// folder, so a series' folder can vanish before its first chapter is written.
func TestRunRecreatesSeriesFolderRemovedMidRun(t *testing.T) {
	stubSites(t, weebRoutes(t, "Series", "Chapter 1", "Chapter 2"))
	out := t.TempDir()
	var mu sync.Mutex
	images := 0
	stub := httpx.Client.Transport.(roundTripper)
	httpx.Client.Transport = roundTripper(func(r *http.Request) *http.Response {
		if r.URL.Host == "img.example.com" {
			mu.Lock()
			defer mu.Unlock()
			if images++; images == 1 {
				if err := os.Remove(filepath.Join(out, "Series")); err != nil {
					t.Error(err)
				}
			}
		}
		return stub(r)
	})

	if err := run(config{out: out, noFallback: true}, weebURL); err != nil {
		t.Error(err)
	}
	wantFiles(t, out, "Series/Series - Chapter 0001.cbz", "Series/Series - Chapter 0002.cbz")
	if images != 2 {
		t.Errorf("fetched %d pages, want 2", images)
	}
}

// The refresh script files new chapters under the holding folder's name, so
// that has to be the name the library already uses, even if it is over the limit.
func TestRunUsesLibrarysLongFolderName(t *testing.T) {
	title := strings.Repeat("あ", 83) // 249 bytes: Linux takes it, naming.Folder cuts it
	stubSites(t, weebRoutes(t, title, "Chapter 1", "Chapter 2"))
	one, two := naming.ChapterFile(title, "1", ""), naming.ChapterFile(title, "2", "")

	for _, holder := range []string{"library", "holding folder"} {
		out, library := t.TempDir(), t.TempDir()
		want := []string{title + "/" + two}
		if holder == "library" {
			touch(t, filepath.Join(library, title, one))
		} else {
			touch(t, filepath.Join(out, title, one))
			want = []string{title + "/" + one, title + "/" + two}
		}
		if err := run(config{out: out, library: library}, weebURL); err != nil {
			t.Fatal(err)
		}
		wantFiles(t, out, want...)
	}
}

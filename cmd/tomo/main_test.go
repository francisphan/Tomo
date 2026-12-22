package main

import (
	"os"
	"path/filepath"
	"testing"

	"tomo/internal/model"
)

func TestResolveJobsDisambiguatesCollisions(t *testing.T) {
	// Two genuinely distinct chapters that sanitize to the same file name must
	// not map to the same path (which would silently overwrite one).
	chapters := []model.Chapter{
		{Number: "10", ID: "a"},
		{Number: "10", ID: "b"},
		{Number: "11", ID: "c"},
	}
	jobs := resolveJobs("/out/Series", "Series", chapters)
	if len(jobs) != 3 {
		t.Fatalf("got %d jobs, want 3", len(jobs))
	}
	seen := map[string]bool{}
	for _, j := range jobs {
		if seen[j.path] {
			t.Errorf("duplicate path assigned: %s", j.path)
		}
		seen[j.path] = true
	}
	if filepath.Base(jobs[0].path) == filepath.Base(jobs[1].path) {
		t.Errorf("colliding chapters got identical names: %s", jobs[0].path)
	}
}

func TestTitleMatches(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"One Piece", "One Piece", true},
		{"One Piece", "  one   piece ", true}, // case + whitespace insensitive
		{"One Piece", "One Piece Party", false},
		{"One Piece", "One Piece (Color)", false},
		{"Solo Leveling", "solo leveling", true},
	}
	for _, c := range cases {
		if got := titleMatches(c.a, c.b); got != c.want {
			t.Errorf("titleMatches(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestExistingChapters(t *testing.T) {
	// A library fed from more than one source holds the same chapter under
	// different names: MangaDex adds a chapter-title suffix, Weeb Central
	// doesn't, and the series prefix can differ too. All must count as the
	// same chapter, while decimal sub-chapters stay distinct.
	dir := t.TempDir()
	for _, f := range []string{
		"Blue Lock - Chapter 0001 - Dream.cbz",
		"Blue Lock - Chapter 0002.cbz",
		"Blue Lock - Chapter 0002.1.cbz",
		"Sousou no Frieren - Chapter 0003.cbz", // other series prefix, same folder
		"Blue Lock - Chapter 0085 - 8.cbz",     // numeric-looking chapter title
		"not-a-chapter.txt",
	} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	found := existingChapters(dir)
	for _, want := range []string{"0001", "0002", "0002.1", "0003", "0085"} {
		if len(found[want]) != 1 {
			t.Errorf("chapter %s not detected once in %v", want, found)
		}
	}
	if len(found["0008"]) > 0 {
		t.Errorf("numeric chapter title '8' misread as chapter 0008: %v", found)
	}
	if len(found) != 5 {
		t.Errorf("got %d chapters, want 5: %v", len(found), found)
	}
}

func TestMarkExisting(t *testing.T) {
	cases := []struct {
		name     string
		files    []string // on disk, under an older series title
		chapters []model.Chapter
		want     []bool
	}{
		{
			"by number, whatever the chapter title",
			[]string{"0001 - Dream", "0002.1"},
			[]model.Chapter{{Number: "1"}, {Number: "2.1", Title: "Extra"}, {Number: "2"}, {Number: "10.5"}},
			[]bool{true, true, false, false},
		},
		{
			"one file covers one of two chapters sharing a number",
			[]string{"0005 - Dream"},
			[]model.Chapter{{Number: "5"}, {Number: "5", Title: "S2"}},
			[]bool{true, false},
		},
		{
			"the exact name wins over the order",
			[]string{"0005 - S2"},
			[]model.Chapter{{Number: "5"}, {Number: "5", Title: "S2"}},
			[]bool{false, true},
		},
		{
			"two files cover both, including a numbered name",
			[]string{"0005", "0005 (2)"},
			[]model.Chapter{{Number: "5"}, {Number: "5"}},
			[]bool{true, true},
		},
		{
			"an unnumbered chapter isn't chapter 0",
			[]string{"0000 - Side Story 3"},
			[]model.Chapter{{Number: "0"}, {Title: "Side Story 3"}, {Title: "Side Story 4"}},
			[]bool{false, true, false},
		},
	}
	for _, c := range cases {
		dir := t.TempDir()
		for _, f := range c.files {
			touch(t, filepath.Join(dir, "Old Title - Chapter "+f+".cbz"))
		}
		jobs := resolveJobs("/out/Series", "Series", c.chapters)
		markExisting(jobs, existingChapters(dir))
		for i, j := range jobs {
			if j.exists != c.want[i] {
				t.Errorf("%s: job %d (%s): exists = %v, want %v", c.name, i, filepath.Base(j.path), j.exists, c.want[i])
			}
		}
	}
}

func TestResolveJobsDeterministic(t *testing.T) {
	chapters := []model.Chapter{{Number: "1"}, {Number: "2"}}
	a := resolveJobs("/out/S", "S", chapters)
	b := resolveJobs("/out/S", "S", chapters)
	for i := range a {
		if a[i].path != b[i].path {
			t.Errorf("non-deterministic path at %d: %q vs %q", i, a[i].path, b[i].path)
		}
	}
}

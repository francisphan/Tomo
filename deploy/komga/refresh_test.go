// Package komga only holds the test for refresh-library.sh.
package komga

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fullDisk stands in for cp and mv when the library is on another disk that
// fills up: copying across leaves a truncated file and fails, while renaming
// inside one folder works.
const fullDisk = `#!/bin/bash
[[ "$1" == -* ]] && shift
[[ "$1" == -- ]] && shift
if [[ "$(dirname "$1")" == "$(dirname "$2")" ]]; then exec /bin/mv "$1" "$2"; fi
head -c 3 "$1" > "$2"
exit 1
`

// overlap stands in for sync in two overlapping runs: the first call starts a
// second run on its own holding folder, and the second run is killed right after
// copying its chapter, so the first one resumes with that copy still there.
const overlap = `#!/bin/bash
flag="$(dirname "$0")/started"
if [[ -e "$flag" ]]; then kill -9 $PPID; exit; fi
touch "$flag"
STAGING_DIR="$HOME/staging2" bash "$HOME/refresh-library.sh"
exit 0
`

type fixture struct {
	t       *testing.T
	dir     string
	library string
}

func setup(t *testing.T) fixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs bash")
	}
	f := fixture{t: t, dir: t.TempDir()}
	f.library = filepath.Join(f.dir, "library")
	// A copy of the script, so a real .env beside it is never read.
	src, err := os.ReadFile("refresh-library.sh")
	if err != nil {
		t.Fatal(err)
	}
	f.write("refresh-library.sh", string(src))
	f.write("series.txt", "")
	f.write("tomo", "#!/bin/bash\n[[ $1 == arcs ]] && echo arcs-ran\nexit 0\n")
	return f
}

func (f fixture) write(name, body string) string {
	f.t.Helper()
	p := filepath.Join(f.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// refresh runs the script, with the commands in the stubs folder (if any)
// replacing the real ones.
func (f fixture) refresh(stubs string) (string, error) {
	path := os.Getenv("PATH")
	if stubs != "" {
		path = filepath.Join(f.dir, stubs) + ":" + path
	}
	cmd := exec.Command("bash", filepath.Join(f.dir, "refresh-library.sh"))
	cmd.Env = []string{"HOME=" + f.dir, "PATH=" + path, "TOMO_BIN=" + filepath.Join(f.dir, "tomo"),
		"MANGA_LIBRARY=" + f.library, "STAGING_DIR=" + filepath.Join(f.dir, "staging")}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f fixture) inLibrary() string {
	entries, _ := os.ReadDir(filepath.Join(f.library, "S"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, ",")
}

func TestRefreshLeavesNoTruncatedChapter(t *testing.T) {
	f := setup(t)
	f.write("full/cp", fullDisk)
	f.write("full/mv", fullDisk)
	staged := f.write("staging/S/S - Chapter 0001.cbz", "whole chapter")

	out, err := f.refresh("full")
	if err == nil {
		t.Errorf("a failed move exited 0:\n%s", out)
	}
	if !strings.Contains(out, "arcs-ran") || !strings.Contains(out, "finished:") {
		t.Errorf("a failed move stopped the run:\n%s", out)
	}
	if got := f.inLibrary(); got != "" {
		t.Errorf("left in the library after a failed move: %s", got)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("the good copy is gone: %v", err)
	}

	// With room again, the next run adds the chapter.
	if out, err := f.refresh(""); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if got := f.inLibrary(); got != "S - Chapter 0001.cbz" {
		t.Errorf("library holds %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(f.library, "S", "S - Chapter 0001.cbz")); string(b) != "whole chapter" {
		t.Errorf("chapter in the library = %q", b)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Errorf("chapter still in the holding folder (%v)", err)
	}
}

func TestRefreshOverlappingRunsKeepChaptersApart(t *testing.T) {
	f := setup(t)
	f.write("overlap/sync", overlap)
	f.write("staging/S/S - Chapter 0001.cbz", "chapter one")
	f.write("staging2/S/S - Chapter 0002.cbz", "chapter two")

	if out, err := f.refresh("overlap"); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(f.library, "S", "S - Chapter 0001.cbz")); string(b) != "chapter one" {
		t.Errorf("chapter 1 in the library = %q", b)
	}

	// The killed run's copy may belong to a run still going, so it's only
	// removed once it's old.
	left, _ := filepath.Glob(filepath.Join(f.library, "S", ".tomo-incoming*"))
	if len(left) != 1 {
		t.Fatalf("temporary files after a killed run: %v, want 1", left)
	}
	for _, age := range []time.Duration{0, 48 * time.Hour} {
		then := time.Now().Add(-age)
		if err := os.Chtimes(left[0], then, then); err != nil {
			t.Fatal(err)
		}
		if out, err := f.refresh(""); err != nil {
			t.Fatalf("%v:\n%s", err, out)
		}
		if _, err := os.Stat(left[0]); (err == nil) != (age == 0) {
			t.Errorf("temporary file aged %v: stat = %v", age, err)
		}
	}
}

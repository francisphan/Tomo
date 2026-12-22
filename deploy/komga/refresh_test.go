// Package komga only holds the test for refresh-library.sh.
package komga

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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

func TestRefreshLeavesNoTruncatedChapter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs bash")
	}
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// A copy of the script, so a real .env beside it is never read.
	src, err := os.ReadFile("refresh-library.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := write("refresh-library.sh", string(src))
	write("series.txt", "")
	write("full/cp", fullDisk)
	write("full/mv", fullDisk)
	tomo := write("tomo", "#!/bin/bash\n[[ $1 == arcs ]] && echo arcs-ran\nexit 0\n")
	staged := write("staging/S/S - Chapter 0001.cbz", "whole chapter")
	library := filepath.Join(dir, "library")

	refresh := func(path string) (string, error) {
		cmd := exec.Command("bash", script)
		cmd.Env = []string{"HOME=" + dir, "PATH=" + path, "TOMO_BIN=" + tomo,
			"MANGA_LIBRARY=" + library, "STAGING_DIR=" + filepath.Join(dir, "staging")}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	inLibrary := func() string {
		entries, _ := os.ReadDir(filepath.Join(library, "S"))
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return strings.Join(names, ",")
	}

	out, err := refresh(filepath.Join(dir, "full") + ":" + os.Getenv("PATH"))
	if err == nil {
		t.Errorf("a failed move exited 0:\n%s", out)
	}
	if !strings.Contains(out, "arcs-ran") || !strings.Contains(out, "finished:") {
		t.Errorf("a failed move stopped the run:\n%s", out)
	}
	if got := inLibrary(); got != "" {
		t.Errorf("left in the library after a failed move: %s", got)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("the good copy is gone: %v", err)
	}

	// With room again, the next run adds the chapter.
	if out, err := refresh(os.Getenv("PATH")); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if got := inLibrary(); got != "S - Chapter 0001.cbz" {
		t.Errorf("library holds %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(library, "S", "S - Chapter 0001.cbz")); string(b) != "whole chapter" {
		t.Errorf("chapter in the library = %q", b)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Errorf("chapter still in the holding folder (%v)", err)
	}
}

package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// readLog must never read outside the archive of a run, even when the
// archived definition names a part that points elsewhere.
func TestReadLogStaysInsideTheArchive(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	run := filepath.Join(base, "archive", "run")
	secretDir := filepath.Join(base, "secret")
	for _, d := range []string{filepath.Join(run, "parts", "01-x"), secretDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(secretDir, "leak.log"), []byte("OUTSIDE-THE-ARCHIVE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := "x/../../../../secret"
	a := &action.Action{ID: "demo", Parts: []action.Part{{ID: id}}}
	text, _, _ := readLog(&store.Run{ArchivePath: run}, a, id, 100, false)
	if strings.Contains(text, "OUTSIDE-THE-ARCHIVE") {
		t.Fatalf("readLog read a file outside the archive: %q", text)
	}
}

func TestReadLogReadsRunAndPartLogs(t *testing.T) {
	t.Parallel()
	run := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(filepath.Join(run, "parts", "01-first"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(run, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("run.log", "run line 1\nrun line 2\n")
	write("dryrun.log", "dry line\n")
	write("parts/01-first/code.log", "code line\n")
	write("parts/01-first/test.log", "test line\n")
	write("parts/01-first/code.sh", "not a log\n")
	r := &store.Run{ArchivePath: run}
	a := &action.Action{ID: "demo", Parts: []action.Part{{ID: "first"}}}

	if text, trunc, err := readLog(r, a, "", 100, false); err != nil || trunc || text != "run line 1\nrun line 2\n" {
		t.Errorf("run log: %q %v %v", text, trunc, err)
	}
	if text, trunc, err := readLog(r, a, "", 1, false); err != nil || !trunc || text != "run line 2\n" {
		t.Errorf("run log tail: %q %v %v", text, trunc, err)
	}
	if text, _, err := readLog(r, a, "", 100, true); err != nil || text != "dry line\n" {
		t.Errorf("dry run log: %q %v", text, err)
	}
	want := "== code ==\ncode line\n== test ==\ntest line\n"
	if text, _, err := readLog(r, a, "first", 100, false); err != nil || text != want {
		t.Errorf("part log: %q %v, want %q", text, err, want)
	}
	if _, _, err := readLog(r, a, "other", 100, false); err == nil {
		t.Error("unknown part accepted")
	}
	if text, _, err := readLog(&store.Run{ArchivePath: filepath.Join(run, "gone")}, a, "", 100, false); err != nil || text != "" {
		t.Errorf("missing archive: %q %v", text, err)
	}
}

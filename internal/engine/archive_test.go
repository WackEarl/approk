package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/WackEarl/approk/internal/action"
)

// escapeTarget returns a part ID or file name that, joined below the archive
// of a run, points at a sibling of the archive directory.
const escapingPartID = "x/../../../../escaped"

// The archive writer must never create anything outside the run's archive
// directory, whatever the definition says: the validator is the first guard,
// the archive writer is the second.
func TestWriteArchiveRefusesPartIDsThatEscapeTheArchive(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "archive", "2026", "run")
	a := &action.Action{ID: "demo", Parts: []action.Part{{ID: escapingPartID, Language: "bash", Code: "true\n"}}}
	if err := writeArchive(dir, a); err == nil {
		t.Error("writeArchive accepted a part ID that leaves the archive")
	}
	if _, err := os.Stat(filepath.Join(base, "escaped")); !os.IsNotExist(err) {
		t.Errorf("something was created outside the archive: %v", err)
	}
}

func TestWriteArchiveRefusesFileNamesThatEscapeTheArchive(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "archive", "2026", "run")
	a := &action.Action{ID: "demo", Files: []action.File{{Name: "../../../../escaped.txt", Content: "x"}}}
	if err := writeArchive(dir, a); err == nil {
		t.Error("writeArchive accepted a file name that leaves the archive")
	}
	if _, err := os.Stat(filepath.Join(base, "escaped.txt")); !os.IsNotExist(err) {
		t.Errorf("something was created outside the archive: %v", err)
	}
}

func TestWriteArchiveRefusesLanguagesThatCannotBeAFileExtension(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "archive", "2026", "run")
	a := &action.Action{ID: "demo", Parts: []action.Part{{ID: "p1", Language: "../../../../escaped", Code: "true\n"}}}
	if err := writeArchive(dir, a); err == nil {
		t.Error("writeArchive accepted a language that is not a plain name")
	}
	matches, _ := filepath.Glob(filepath.Join(base, "escaped*"))
	if len(matches) > 0 {
		t.Errorf("something was created outside the archive: %v", matches)
	}
}

// Normal definitions still produce the layout the engine and the log views
// rely on.
func TestWriteArchiveKeepsTheLayout(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "archive", "2026", "run")
	a := &action.Action{ID: "demo",
		Parts: []action.Part{{ID: "first", Language: "bash", Code: "echo hi\n", Precheck: "true\n"}},
		Files: []action.File{{Name: "tpl.txt", Content: "hello"}}}
	if err := writeArchive(dir, a); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"action.json", "parts/01-first/code.sh", "parts/01-first/precheck.sh", "files/tpl.txt"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if got := partDir(dir, 0, a.Parts[0]); got != filepath.Join(dir, "parts", "01-first") {
		t.Errorf("partDir = %s", got)
	}
}

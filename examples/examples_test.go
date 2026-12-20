package examples

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The embedded actions are the files of examples/actions, and a file is
// named after its action, so the ids are unique.
func TestActionsAreTheFilesOfTheDirectory(t *testing.T) {
	onDisk, err := filepath.Glob("actions/*.yaml")
	if err != nil || len(onDisk) == 0 {
		t.Fatalf("no example actions on disk: %v", err)
	}
	for i := range onDisk {
		onDisk[i] = filepath.Base(onDisk[i])
	}
	slices.Sort(onDisk)
	embedded, err := fs.Glob(Actions(), "*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(embedded)
	if !slices.Equal(embedded, onDisk) {
		t.Fatalf("embedded %v, on disk %v", embedded, onDisk)
	}
	idRE := regexp.MustCompile(`(?m)^id: (\S+)$`)
	for _, name := range embedded {
		data, err := fs.ReadFile(Actions(), name)
		if err != nil {
			t.Fatal(err)
		}
		m := idRE.FindSubmatch(data)
		if m == nil || string(m[1])+".yaml" != name {
			t.Errorf("%s: the file must be named after the id of its action (%q)", name, m)
		}
		if !strings.HasPrefix(string(data), "id: ") {
			t.Errorf("%s: the id is the first line", name)
		}
	}
}

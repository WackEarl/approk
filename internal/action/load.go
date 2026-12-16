package action

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/WackEarl/approk/internal/yamlerr"
)

// ParseYAML parses one fixed action. Relative file paths are resolved
// against baseDir, which must contain them (no escaping via "..").
func ParseYAML(data []byte, baseDir string) (*Action, error) {
	var a Action
	if err := yamlerr.Decode(data, &a); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	a.Kind = KindFixed
	if err := requireApprovalUntilTime(data, &a); err != nil {
		return nil, err
	}
	if err := resolveFiles(&a, baseDir); err != nil {
		return nil, err
	}
	return &a, nil
}

// ParseDefinition parses a submitted fixed action definition (JSON or
// YAML, same format as action files). Files must be inline.
func ParseDefinition(data []byte) (*Action, error) {
	var a Action // YAML is a superset of JSON
	if err := yamlerr.Decode(data, &a); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	a.Kind = KindFixed
	if err := requireApprovalUntilTime(data, &a); err != nil {
		return nil, err
	}
	if len(a.Status) > 0 {
		return nil, errors.New("status is not allowed in submissions: live status probes are set in YAML actions")
	}
	for _, f := range a.Files {
		if f.Path != "" {
			return nil, fmt.Errorf("file %q: path is not allowed in submissions, send content", f.Name)
		}
	}
	return &a, nil
}

// requireApprovalUntilTime refuses an approval_until that is there but empty:
// null, or the zero time 0001-01-01T00:00:00Z. The zero time is how Go says
// "no end", so such a key would silently mean a standing approval that never
// ends. A standing approval without an end leaves the key out.
func requireApprovalUntilTime(data []byte, a *Action) error {
	if !a.ApprovalUntil.IsZero() {
		return nil
	}
	var top map[string]yaml.Node
	err := yaml.Unmarshal(data, &top)
	if _, ok := top["approval_until"]; ok && err == nil {
		return errors.New("approval_until is empty or the zero time: give a time such as 2030-01-31T18:00:00Z, or leave the key out for a standing approval without an end")
	}
	return nil
}

func resolveFiles(a *Action, baseDir string) error {
	for i := range a.Files {
		f := &a.Files[i]
		if f.Path == "" {
			continue
		}
		if f.Content != "" || f.ContentBase64 != "" {
			return fmt.Errorf("file %q: set path or content, not both", f.Name)
		}
		p := filepath.Clean(filepath.Join(baseDir, f.Path))
		if rel, err := filepath.Rel(baseDir, p); err != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("file %q: path must stay inside the action directory", f.Name)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("file %q: %w", f.Name, err)
		}
		if utf8.Valid(b) {
			f.Content = string(b)
		} else {
			f.ContentBase64 = base64.StdEncoding.EncodeToString(b)
		}
		f.Path = ""
	}
	return nil
}

// Loaded is the result of loading one action file.
type Loaded struct {
	Path   string
	Action *Action
	Result *Result
	Err    error
}

// LoadDir loads and validates every *.yaml/*.yml file below dir. A broken
// file never blocks the others; it is returned with Err set.
func LoadDir(dir string, o Options) ([]Loaded, error) {
	var out []Loaded
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (!strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml")) {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		l := Loaded{Path: rel}
		data, err := os.ReadFile(path) //nolint:gosec // G122: the action directory is operator-owned, not writable by clients
		if err == nil {
			l.Action, err = ParseYAML(data, filepath.Dir(path))
		}
		if err == nil {
			l.Result, err = Validate(l.Action, o)
		}
		l.Err = err
		out = append(out, l)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Duplicate IDs: the first file (by path) wins, later ones are errors.
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	seen := map[string]string{}
	for i := range out {
		l := &out[i]
		if l.Err != nil || l.Action == nil {
			continue
		}
		if first, dup := seen[l.Action.ID]; dup {
			l.Err = fmt.Errorf("duplicate action id %q (already defined in %s)", l.Action.ID, first)
			continue
		}
		seen[l.Action.ID] = l.Path
	}
	return out, nil
}

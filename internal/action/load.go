package action

import (
	"bytes"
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
)

// ParseYAML parses one fixed action. Relative file paths are resolved
// against baseDir, which must contain them (no escaping via "..").
func ParseYAML(data []byte, baseDir string) (*Action, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var a Action
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	a.Kind = KindFixed
	if err := resolveFiles(&a, baseDir); err != nil {
		return nil, err
	}
	return &a, nil
}

// ParseDefinition parses a submitted fixed action definition (JSON or
// YAML, same format as action files). Files must be inline.
func ParseDefinition(data []byte) (*Action, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data)) // YAML is a superset of JSON
	dec.KnownFields(true)
	var a Action
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	a.Kind = KindFixed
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

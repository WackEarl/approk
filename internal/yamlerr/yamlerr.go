// Package yamlerr decodes strict YAML and turns the decoder's unknown-key
// errors into messages for operators: the key, where it sits and, when a
// known key is close, a "did you mean" hint. The yaml package itself names
// the Go struct type, which means nothing to someone editing a config file.
package yamlerr

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// maxListedKeys is the most valid keys named when no known key is close.
const maxListedKeys = 20

// Error lists the problems found while decoding one document. It prints one
// problem per line; the first line directly follows the caller's prefix.
type Error struct {
	Problems []string
}

func (e *Error) Error() string { return strings.Join(e.Problems, "\n  ") }

// Decode decodes the first YAML document of data into out and refuses keys
// that out does not have. An empty document returns io.EOF. Problems with
// keys or values come back as *Error.
func Decode(data []byte, out any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	err := dec.Decode(out)
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err
	}
	var root yaml.Node
	if yaml.Unmarshal(data, &root) != nil {
		return err // cannot happen after a successful decode; keep the original
	}
	problems := make([]string, 0, len(te.Errors))
	for _, msg := range te.Errors {
		problems = append(problems, explain(msg, &root, reflect.TypeOf(out)))
	}
	return &Error{Problems: problems}
}

// unknownField matches the decoder's message for a key the target lacks.
var unknownField = regexp.MustCompile(`^line (\d+): field (.+) not found in type .+$`)

// explain rewrites one decoder message. Messages of any other kind are kept.
func explain(msg string, root *yaml.Node, target reflect.Type) string {
	m := unknownField.FindStringSubmatch(msg)
	if m == nil {
		return msg
	}
	line, _ := strconv.Atoi(m[1])
	key := m[2]
	path, ok := keyPath(root, line, key)
	if !ok {
		return fmt.Sprintf("line %d: unknown key %q", line, key)
	}
	where := "at the top level"
	if len(path) > 0 {
		where = "in " + strings.Join(path, ".")
	}
	known := knownKeys(target, path)
	text := fmt.Sprintf("line %d: unknown key %q %s", line, key, where)
	switch s := suggest(key, known); {
	case s != "":
		text += fmt.Sprintf(" (did you mean %q?)", s)
	case len(known) > 0 && len(known) <= maxListedKeys:
		text += " (valid keys: " + strings.Join(known, ", ") + ")"
	}
	return text
}

// keyPath finds the mapping key called key on the given line and returns the
// keys and list positions that lead to the mapping it belongs to.
func keyPath(n *yaml.Node, line int, key string) ([]string, bool) {
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			if p, ok := keyPath(c, line, key); ok {
				return p, true
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Line == line && k.Value == key {
				return nil, true
			}
			if p, ok := keyPath(v, line, key); ok {
				return append([]string{k.Value}, p...), true
			}
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			if p, ok := keyPath(c, line, key); ok {
				return append([]string{"[" + strconv.Itoa(i) + "]"}, p...), true
			}
		}
	}
	return nil, false
}

// knownKeys returns the YAML keys the struct at path accepts, sorted.
func knownKeys(t reflect.Type, path []string) []string {
	for _, step := range path {
		t = deref(t)
		switch t.Kind() {
		case reflect.Struct:
			f, ok := fieldByKey(t, step)
			if !ok {
				return nil
			}
			t = f.Type
		case reflect.Map, reflect.Slice, reflect.Array:
			t = t.Elem()
		default:
			return nil
		}
	}
	t = deref(t)
	if t.Kind() != reflect.Struct {
		return nil
	}
	keys := structKeys(t)
	slices.Sort(keys)
	return keys
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// yamlName is the key a struct field has in YAML, "" for fields that have none.
func yamlName(f reflect.StructField) (name string, inline bool) {
	tag := f.Tag.Get("yaml")
	name, opts, _ := strings.Cut(tag, ",")
	if slices.Contains(strings.Split(opts, ","), "inline") {
		return "", true
	}
	if name == "-" || !f.IsExported() {
		return "", false
	}
	if name == "" {
		name = strings.ToLower(f.Name)
	}
	return name, false
}

func structKeys(t reflect.Type) []string {
	var keys []string
	for f := range t.Fields() {
		name, inline := yamlName(f)
		switch {
		case inline:
			if ft := deref(f.Type); ft.Kind() == reflect.Struct {
				keys = append(keys, structKeys(ft)...)
			}
		case name != "":
			keys = append(keys, name)
		}
	}
	return keys
}

func fieldByKey(t reflect.Type, key string) (reflect.StructField, bool) {
	for f := range t.Fields() {
		name, inline := yamlName(f)
		switch {
		case inline:
			if ft := deref(f.Type); ft.Kind() == reflect.Struct {
				if g, ok := fieldByKey(ft, key); ok {
					return g, true
				}
			}
		case name == key:
			return f, true
		}
	}
	return reflect.StructField{}, false
}

// suggest returns the known key closest to key, or "" when none is close.
// Case and the difference between "-" and "_" do not count.
func suggest(key string, known []string) string {
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "-", "_")) }
	want := norm(key)
	best, bestDist := "", 0
	for _, k := range known {
		d := distance(want, norm(k))
		if d <= max(1, len(want)/4) && (best == "" || d < bestDist) {
			best, bestDist = k, d
		}
	}
	return best
}

// distance is the optimal string alignment distance of a and b: insertions,
// deletions, substitutions and swaps of two neighbours cost one each.
func distance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	d := make([][]int, len(ra)+1)
	for i := range d {
		d[i] = make([]int, len(rb)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(ra); i++ {
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(ra)][len(rb)]
}

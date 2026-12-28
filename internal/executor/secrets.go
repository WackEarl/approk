package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/WackEarl/approk/internal/config"
)

// secretSet holds the secret header values of an http or mcp executor.
//
// A value that comes from a file is read again when the file changes (its
// modification time or size), so rotating a token needs no restart. A value
// from an environment variable is fixed: the environment of a process does
// not change. Errors name the source, never a value, and every value that
// was ever loaded is masked in logs and errors, so a request that still
// echoes an older token does not leak it either.
type secretSet struct {
	mu      sync.Mutex
	entries map[string]*secretEntry
	values  []string // every value to mask, newest last
	mask    atomic.Pointer[strings.Replacer]
}

type secretEntry struct {
	hd    config.HTTPHeader
	value string
	mtime time.Time
	size  int64
}

func newSecretSet() *secretSet {
	s := &secretSet{entries: map[string]*secretEntry{}}
	s.rebuild()
	return s
}

// add reads the secret of a header at startup. A source that cannot be
// read fails the start.
func (s *secretSet) add(key string, hd config.HTTPHeader) error {
	if !hd.Secret() {
		return nil
	}
	e := &secretEntry{hd: hd}
	if err := s.load(e); err != nil {
		return err
	}
	s.mu.Lock()
	s.entries[key] = e
	s.remember(e)
	s.mu.Unlock()
	return nil
}

// get returns the current value for key, reading the file again when it
// changed since the last read. It fails when the source can no longer be
// read: a revoked or removed secret is not used from memory.
func (s *secretSet) get(key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[key]
	if e == nil {
		return "", fmt.Errorf("no secret for header %s", key)
	}
	if e.hd.File != "" {
		fi, err := os.Stat(e.hd.File)
		if err != nil {
			return "", fmt.Errorf("header %s: cannot read file %s", key, e.hd.File)
		}
		if !fi.ModTime().Equal(e.mtime) || fi.Size() != e.size {
			fresh := &secretEntry{hd: e.hd}
			if err := s.load(fresh); err != nil {
				return "", fmt.Errorf("header %s: %w", key, err)
			}
			*e = *fresh
			s.remember(e)
		}
	}
	return e.value, nil
}

// racyWindow is how long after its modification time a file is not trusted
// to show a further change: a write in the same clock tick (or on a file system
// with a coarse clock) leaves time and size as they were. A file this young is
// read again at every use until it is older.
const racyWindow = 2 * time.Second

// load reads the value of one source. The file's time and size are taken
// from the open file before its content is read, so a change that happens
// during or after the read is seen at the next use. A file that was modified
// only just now is not recorded, so the next use reads it again.
func (s *secretSet) load(e *secretEntry) error {
	v, fi, err := readSecret(e.hd)
	if err != nil {
		return err
	}
	e.value = v
	e.mtime, e.size = time.Time{}, 0
	if fi != nil && time.Since(fi.ModTime()) >= racyWindow {
		e.mtime, e.size = fi.ModTime(), fi.Size()
	}
	return nil
}

// remember adds a value to the mask: the header value and the bare secret
// without its prefix (a server may echo either).
func (s *secretSet) remember(e *secretEntry) {
	s.remember1(e.value)
	s.remember1(strings.TrimPrefix(e.value, e.hd.Prefix))
}

// remember1 masks one value and the forms that JSON gives it (values shorter
// than 4 bytes would mask ordinary text).
func (s *secretSet) remember1(v string) {
	if len(v) < 4 {
		return
	}
	for _, f := range append([]string{v}, JSONForms(v)...) {
		if !slices.Contains(s.values, f) {
			s.values = append(s.values, f)
		}
	}
	s.rebuild()
}

// JSONForms returns how v is written inside a JSON string where that differs
// from v: as json.Marshal does it, and without its escapes for HTML, as other
// encoders and quoted error texts do. A mask has to know these forms too.
func JSONForms(v string) []string {
	var forms []string
	for _, html := range []bool{true, false} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(html)
		_ = enc.Encode(v) // a string always encodes
		f := strings.TrimSuffix(b.String(), "\n")
		f = f[1 : len(f)-1] // without the quotes
		if f != v && !slices.Contains(forms, f) {
			forms = append(forms, f)
		}
	}
	return forms
}

// rebuild replaces the mask. A Replacer takes the first matching value in
// argument order, so longer values go first: when an old token is the prefix
// of a new one, the whole new token is masked, not just the old part.
func (s *secretSet) rebuild() {
	values := slices.Clone(s.values)
	slices.SortStableFunc(values, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(values))
	for _, v := range values {
		pairs = append(pairs, v, "[secret]")
	}
	s.mask.Store(strings.NewReplacer(pairs...))
}

// Replace masks every secret value that was loaded.
func (s *secretSet) Replace(str string) string { return s.mask.Load().Replace(str) }

// with returns a function that masks the secrets of s and then those that run
// hides (ExecRequest.Mask, may be nil).
func (s *secretSet) with(run func(string) string) func(string) string {
	if run == nil {
		return s.Replace
	}
	return func(str string) string { return run(s.Replace(str)) }
}

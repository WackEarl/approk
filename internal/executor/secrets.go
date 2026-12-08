package executor

import (
	"fmt"
	"os"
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

// load reads the value of one source. A file is stat'ed first and read
// second; if it changes in between, the next use reads it again, because
// the recorded time is older than the file's.
func (s *secretSet) load(e *secretEntry) error {
	v, err := readSecret(e.hd)
	if err != nil {
		return err
	}
	e.value = v
	if e.hd.File != "" {
		if fi, err := os.Stat(e.hd.File); err == nil {
			e.mtime, e.size = fi.ModTime(), fi.Size()
		}
	}
	return nil
}

// remember adds a value to the mask: the header value and the bare secret
// without its prefix (a server may echo either).
func (s *secretSet) remember(e *secretEntry) {
	s.remember1(e.value)
	s.remember1(strings.TrimPrefix(e.value, e.hd.Prefix))
}

// remember1 masks one value (values shorter than 4 bytes would mask
// ordinary text).
func (s *secretSet) remember1(v string) {
	if len(v) < 4 {
		return
	}
	for _, o := range s.values {
		if o == v {
			return
		}
	}
	s.values = append(s.values, v)
	s.rebuild()
}

func (s *secretSet) rebuild() {
	pairs := make([]string, 0, 2*len(s.values))
	for _, v := range s.values {
		pairs = append(pairs, v, "[secret]")
	}
	s.mask.Store(strings.NewReplacer(pairs...))
}

// Replace masks every secret value that was loaded.
func (s *secretSet) Replace(str string) string { return s.mask.Load().Replace(str) }

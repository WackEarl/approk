// Package storetest opens stores for tests without running the migrations in
// each of them.
package storetest

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// template is an empty, migrated database, made once per test binary.
var template = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "approk-storetest-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "template.db")
	st, err := store.Open(context.Background(), path)
	if err != nil {
		return nil, err
	}
	// Closing the last connection moves the WAL into the database file.
	if err := st.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// Open writes a new, empty database to path and opens it with store.Open. It
// replaces what is there: to open a database again, use store.Open.
func Open(tb testing.TB, path string) *store.Store {
	tb.Helper()
	b, err := template()
	if err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		tb.Fatal(err)
	}
	st, err := store.Open(context.Background(), path)
	if err != nil {
		tb.Fatal(err)
	}
	return st
}

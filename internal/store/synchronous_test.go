package store

import (
	"path/filepath"
	"testing"
)

// A recorded approval or run start must survive a power failure: with WAL
// and the weaker synchronous level the last commits are not fsynced and can be lost.
// The file database must run with synchronous=FULL (2) and WAL.
func TestOpenFileDatabaseUsesSynchronousFull(t *testing.T) {
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// The pool has one connection, so these reads see the pragmas of the
	// connection that every write uses.
	var sync int
	if err := s.db.QueryRowContext(t.Context(), `PRAGMA synchronous`).Scan(&sync); err != nil {
		t.Fatal(err)
	}
	if sync != 2 {
		t.Errorf("PRAGMA synchronous: got %d, want 2 (FULL)", sync)
	}
	var mode string
	if err := s.db.QueryRowContext(t.Context(), `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Errorf("PRAGMA journal_mode: got %q, want wal", mode)
	}
}

package store

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

// Migration 22 marks none of the locks that exist: the end of their run
// releases them as before.
func TestMigration0022ExistingLocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 21)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO locks (target, run_id, acquired_at) VALUES ('a', 'r1', 'x'), ('b', 'r1', 'x'), ('c', 'r2', 'x')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n := countRows(t, s, `SELECT COUNT(*) FROM locks WHERE kept = 0`); n != 3 {
		t.Errorf("%d unmarked locks after the migration, want 3", n)
	}
	if err := s.Unlock(t.Context(), "r1"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM locks`); n != 1 {
		t.Errorf("%d locks after the release, want the one of the other run", n)
	}
}

// Only UnlockTargets releases a lock that is marked as kept.
func TestKeptLocks(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	take := func() {
		t.Helper()
		if holder, err := s.TryLock(ctx, "r1", []string{"a", "b", "c"}); holder != "" || err != nil {
			t.Fatal(holder, err)
		}
	}
	want := func(what string, targets ...string) {
		t.Helper()
		if got, err := s.LocksOf(ctx, "r1"); err != nil || !slices.Equal(got, targets) {
			t.Errorf("%s: locks %v, %v; want %v", what, got, err, targets)
		}
	}
	take()
	if kept, err := s.HasKeptLocks(ctx, "r1"); kept || err != nil {
		t.Errorf("HasKeptLocks() = %v, %v without a mark", kept, err)
	}
	if err := s.KeepLocks(ctx, "r1", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if kept, err := s.HasKeptLocks(ctx, "r1"); !kept || err != nil {
		t.Errorf("HasKeptLocks() = %v, %v with a mark", kept, err)
	}
	// Another run neither gets the lock nor changes its mark.
	if err := s.KeepLocks(ctx, "r2", []string{"b"}); err != nil {
		t.Fatal(err)
	}
	if holder, _ := s.TryLock(ctx, "r2", []string{"a"}); holder == "" {
		t.Error("another run got a kept lock")
	}
	take() // the same run again: the mark stays
	if err := s.Unlock(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	want("Unlock", "a")
	take()
	if err := s.Unlock(ctx, "r1", "c"); err != nil {
		t.Fatal(err)
	}
	want("Unlock with a target to keep", "a", "c")
	if released, err := s.UnlockTargets(ctx, "r1"); err != nil || !slices.Equal(released, []string{"a", "c"}) {
		t.Errorf("UnlockTargets() = %v, %v", released, err)
	}
	want("UnlockTargets")
}

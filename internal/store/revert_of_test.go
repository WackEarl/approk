package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func revertRun(id, of, state string) *Run {
	r := newRun(id, "c1", state)
	r.Kind, r.RevertOf = "revert", of
	return r
}

// Only one revert of a run can be open. A finished one (denied, expired,
// halted, ...) does not block a new request.
func TestOnlyOneOpenRevertPerRun(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.CreateRun(ctx, newRun("orig", "c1", StateSucceeded), nil); err != nil {
		t.Fatal(err)
	}
	ap := func(id string) *Approval {
		return &Approval{ID: id, State: "pending", ExpiresAt: time.Now().Add(time.Hour)}
	}
	if err := s.CreateRun(ctx, revertRun("rev1", "orig", StatePendingApproval), ap("ap1")); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, revertRun("rev2", "orig", StatePendingApproval), ap("ap2")); !errors.Is(err, ErrRevertOpen) {
		t.Fatalf("second open revert: error %v, want ErrRevertOpen", err)
	}
	got, err := s.OpenRevertOf(ctx, "orig")
	if err != nil || got.ID != "rev1" || got.RevertOf != "orig" {
		t.Fatalf("OpenRevertOf(orig) = %+v, %v; want rev1", got, err)
	}
	// Another run can have its own open revert at the same time.
	if err := s.CreateRun(ctx, newRun("orig2", "c1", StateSucceeded), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, revertRun("rev3", "orig2", StatePendingApproval), ap("ap3")); err != nil {
		t.Fatalf("revert of another run: %v", err)
	}
	// Once the first one is denied, a new request is possible again.
	if ok, err := s.SetRunState(ctx, "rev1", []string{StatePendingApproval}, StateDenied, "no"); err != nil || !ok {
		t.Fatalf("deny: %v %v", ok, err)
	}
	if _, err := s.OpenRevertOf(ctx, "orig"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("OpenRevertOf after deny: %v, want ErrNotFound", err)
	}
	if err := s.CreateRun(ctx, revertRun("rev4", "orig", StatePendingApproval), ap("ap4")); err != nil {
		t.Fatalf("new revert after a denied one: %v", err)
	}
	all, err := s.RevertsOf(ctx, "orig")
	if err != nil || len(all) != 2 {
		t.Fatalf("RevertsOf(orig) = %d runs, %v; want 2", len(all), err)
	}
}

// Revert runs do not count against the rate limit or the cooldown of the
// action they undo.
func TestRevertRunsAreNotCounted(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.CreateRun(ctx, newRun("orig", "c1", StateSucceeded), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, revertRun("rev1", "orig", StatePendingApproval), &Approval{ID: "ap1", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	n, err := s.CountRunsSince(ctx, "act", "", time.Now().Add(-time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("CountRunsSince = %d, %v; want 1 (the original run only)", n, err)
	}
}

// A database at schema version 7 with runs migrates to 8: the runs stay with
// an empty revert_of, and the unique index rejects a second open revert even
// when the check in CreateRun is bypassed.
func TestMigration0008AddsRevertOf(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 7)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO runs (id, action_id, kind, action_version, title, category, client_id, params, params_hash, state, code_hash, archive_path, created_at)
		VALUES ('r1', 'a', 'fixed', '1', 'T', 'safe', 'c1', '{}', 'h', 'succeeded', 'h', '/a/r1', '2026-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.GetRun(t.Context(), "r1")
	if err != nil || r.RevertOf != "" {
		t.Fatalf("migrated run: %+v, %v", r, err)
	}
	insert := func(id string) error {
		_, err := s.db.ExecContext(t.Context(), `INSERT INTO runs (id, action_id, kind, action_version, title, category, params, params_hash, state, code_hash, archive_path, created_at, revert_of)
			VALUES (?, 'a', 'revert', '1', 'T', 'irreversible', '{}', 'h', 'pending_approval', 'h', '/a/x', '2026-01-02T00:00:00.000000000Z', 'r1')`, id)
		return err
	}
	if err := insert("x1"); err != nil {
		t.Fatal(err)
	}
	if err := insert("x2"); err == nil {
		t.Fatal("the unique index accepted a second open revert of the same run")
	}
}

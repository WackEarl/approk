package store

import (
	"context"
	"errors"
	"testing"
)

// Every kind of store call honours its context: plain queries, single-row
// queries, writes and transactions return context.Canceled instead of
// touching the database once the caller's context is gone.
func TestCancelledContextStopsStoreCalls(t *testing.T) {
	s := open(t)
	if err := s.CreateUser(t.Context(), &User{ID: "u1", Username: "alice", PasswordHash: "h", Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	calls := map[string]func() error{
		"query": func() error { _, err := s.Users(ctx); return err },
		"query row": func() error {
			_, err := s.UserByName(ctx, "alice")
			return err
		},
		"exec": func() error {
			return s.CreateUser(ctx, &User{ID: "u2", Username: "bob", PasswordHash: "h", Role: "viewer"})
		},
		"transaction": func() error { return s.CreateRun(ctx, newRun("r1", "c1", StateQueued), nil) },
		"lock":        func() error { _, err := s.TryLock(ctx, "r1", []string{"host-a"}); return err },
		"audit":       func() error { return s.Audit(ctx, "system", "event", "", "", "") },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: err %v, want context.Canceled", name, err)
		}
	}

	// Nothing was written with the cancelled context.
	if n, err := s.CountUsers(t.Context()); err != nil || n != 1 {
		t.Fatalf("users %d, %v", n, err)
	}
	if _, err := s.GetRun(t.Context(), "r1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("run written despite the cancelled context: %v", err)
	}
	if es, err := s.SearchAudit(t.Context(), AuditFilter{Limit: 10}); err != nil || len(es) != 0 {
		t.Fatalf("audit %v, %v", es, err)
	}
}

// Open stops before migrating when its context is already cancelled.
func TestOpenHonoursContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if s, err := Open(ctx, ":memory:"); !errors.Is(err, context.Canceled) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("err %v, want context.Canceled", err)
	}
}

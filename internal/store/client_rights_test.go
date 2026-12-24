package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func rawPerms(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var p string
	if err := db.QueryRow(`SELECT permissions FROM clients WHERE id = ?`, id).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

// Migration 19 turns ask_decision on for every client that is not revoked and
// changes nothing else; a revoked client stays as it was; a second run changes
// nothing.
func TestMigration0019AskDecisionOnForActiveClients(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 18)); err != nil {
		t.Fatal(err)
	}
	const at = "2026-01-01T00:00:00.000000000Z"
	type row struct{ id, perms, revoked string }
	rows := []row{
		{"none", `{"actions":null,"submit_adhoc":false,"submit_action":false,"share_document":false,"read_all_runs":false,"read_audit":false,"cancel":false,"request_revert":false,"review":false,"ask_decision":false}`, ""},
		{"all", `{"actions":["a","group:x"],"submit_adhoc":true,"submit_action":true,"share_document":true,"read_all_runs":true,"read_audit":true,"cancel":true,"request_revert":true,"review":true,"ask_decision":true}`, ""},
		{"some", `{"actions":["b"],"submit_adhoc":true,"submit_action":false,"share_document":true,"read_all_runs":false,"read_audit":true,"cancel":false,"request_revert":true,"review":false,"ask_decision":false}`, ""},
		// written before the right existed: the key is missing
		{"old", `{"actions":["c"],"submit_adhoc":true,"cancel":true}`, ""},
		{"revoked", `{"actions":["d"],"submit_adhoc":true,"ask_decision":false}`, at},
		{"revoked-on", `{"actions":[],"ask_decision":true}`, at},
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO clients (id, name, token_prefix, token_hash, permissions, created_at, revoked_at) VALUES (?, ?, ?, 'h', ?, ?, ?)`,
			r.id, "n-"+r.id, "p"+r.id, r.perms, at, r.revoked); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	fields := func(raw string) map[string]any {
		m := map[string]any{}
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		return m
	}
	check := func() map[string]string {
		s, err := Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		got := map[string]string{}
		for _, r := range rows {
			raw := rawPerms(t, s.db, r.id)
			got[r.id] = raw
			if r.revoked != "" {
				if raw != r.perms {
					t.Errorf("revoked client %s changed: %s, was %s", r.id, raw, r.perms)
				}
				continue
			}
			now, was := fields(raw), fields(r.perms)
			if now["ask_decision"] != true {
				t.Errorf("client %s: ask_decision = %v, want true", r.id, now["ask_decision"])
			}
			delete(now, "ask_decision")
			delete(was, "ask_decision")
			if !reflect.DeepEqual(now, was) {
				t.Errorf("client %s: other fields changed: %v, was %v", r.id, now, was)
			}
			c, err := s.ClientByID(t.Context(), r.id)
			if err != nil || !c.Permissions.AskDecision {
				t.Errorf("client %s read back: %+v, %v", r.id, c, err)
			}
		}
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 19 AND name = '0019_ask_decision_default.sql'`).Scan(&n); err != nil || n != 1 {
			t.Errorf("schema_migrations has %d rows for version 19, %v", n, err)
		}
		return got
	}
	first := check()
	if second := check(); !reflect.DeepEqual(first, second) {
		t.Errorf("a second start changed the rights:\n%v\n%v", first, second)
	}
}

func seedRevoked(t *testing.T, s *Store, id, name string) {
	t.Helper()
	seedClient(t, s, id, name)
	if err := s.RevokeClient(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestChangeClientPermissions(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedClient(t, s, "c1", "alpha")
	before, err := s.ClientByID(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}

	old, now, err := s.ChangeClientPermissions(ctx, "c1", func(p *Permissions) error {
		p.Cancel = true
		p.Actions = append(p.Actions, "x")
		return nil
	})
	if err != nil || old.Cancel || !now.Cancel || !reflect.DeepEqual(old.Actions, []string{"a"}) || !reflect.DeepEqual(now.Actions, []string{"a", "x"}) {
		t.Fatalf("old %+v, new %+v, %v", old, now, err)
	}
	c, _ := s.ClientByID(ctx, "c1")
	if !reflect.DeepEqual(c.Permissions, now) {
		t.Errorf("stored %+v, want %+v", c.Permissions, now)
	}
	// Token, callback, name and dates are not touched.
	if c.TokenPrefix != before.TokenPrefix || c.TokenHash != before.TokenHash || c.Name != before.Name || !c.CreatedAt.Equal(before.CreatedAt) ||
		!c.RevokedAt.IsZero() || c.CallbackURL != before.CallbackURL {
		t.Errorf("the client changed beyond its rights: %+v, was %+v", c, before)
	}

	// The mutator gets a copy: it cannot change what is stored through the
	// list it was given, and an error writes nothing.
	boom := errors.New("boom")
	if _, _, err := s.ChangeClientPermissions(ctx, "c1", func(p *Permissions) error {
		p.Actions[0] = "hijacked"
		p.Review = true
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the error of the mutator", err)
	}
	if c, _ = s.ClientByID(ctx, "c1"); !reflect.DeepEqual(c.Permissions, now) {
		t.Errorf("after a failed change: %+v, want %+v", c.Permissions, now)
	}

	if _, _, err := s.ChangeClientPermissions(ctx, "nobody", func(*Permissions) error { return nil }); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown client: %v, want ErrNotFound", err)
	}

	seedRevoked(t, s, "c2", "beta")
	called := false
	if _, _, err := s.ChangeClientPermissions(ctx, "c2", func(p *Permissions) error { called = true; p.Cancel = true; return nil }); !errors.Is(err, ErrClientRevoked) || called {
		t.Errorf("revoked client: %v (mutator called: %v), want ErrClientRevoked and no call", err, called)
	}
	if r, _ := s.ClientByID(ctx, "c2"); r.Permissions.Cancel {
		t.Error("the rights of a revoked client changed")
	}
}

// Two changes of different rights at the same time both stay.
func TestChangeClientPermissionsConcurrent(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedClient(t, s, "c1", "alpha")
	const n = 50
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for _, who := range []string{"a", "b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range n {
				_, _, err := s.ChangeClientPermissions(ctx, "c1", func(p *Permissions) error {
					p.Actions = append(p.Actions, fmt.Sprintf("%s%d", who, i))
					if who == "a" {
						p.Cancel = true
					} else {
						p.Review = true
					}
					return nil
				})
				if err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	c, _ := s.ClientByID(ctx, "c1")
	if len(c.Permissions.Actions) != 1+2*n || !c.Permissions.Cancel || !c.Permissions.Review {
		t.Errorf("%d actions (want %d), cancel %v, review %v: a change was lost", len(c.Permissions.Actions), 1+2*n, c.Permissions.Cancel, c.Permissions.Review)
	}
}

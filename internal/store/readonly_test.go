package store

import (
	"path/filepath"
	"testing"
)

// OpenReadOnly reads what the database holds and cannot change it: no write,
// no migration. A copy made with Backup opens with Open like any database.
func TestOpenReadOnlyReadsAndCannotWrite(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "approk.db")
	rw, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	if err := rw.Audit(ctx, "system", "first", "", "a", "d"); err != nil {
		t.Fatal(err)
	}

	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if es, err := ro.SearchAudit(ctx, AuditFilter{Limit: 10}); err != nil || len(es) != 1 || es[0].Event != "first" {
		t.Fatalf("read through the read-only store: %v %v", es, err)
	}
	if err := ro.Audit(ctx, "system", "second", "", "a", "d"); err == nil {
		t.Fatal("the read-only store accepted a write")
	}
	if es, err := rw.SearchAudit(ctx, AuditFilter{Limit: 10}); err != nil || len(es) != 1 {
		t.Fatalf("entries after the refused write: %v %v", es, err)
	}

	copyPath := filepath.Join(t.TempDir(), "copy.db")
	if err := ro.Backup(ctx, copyPath); err != nil {
		t.Fatalf("copy of a read-only store: %v", err)
	}
	cp, err := Open(ctx, copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer cp.Close()
	if es, err := cp.SearchAudit(ctx, AuditFilter{Limit: 10}); err != nil || len(es) != 1 {
		t.Fatalf("entries of the copy: %v %v", es, err)
	}

	if _, err := OpenReadOnly(ctx, filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Fatal("OpenReadOnly created or opened a database that is not there")
	}
}

// LatestAuditOf gives the newest entry of the action among the events, and
// nothing for another action, another event or no event.
func TestLatestAuditOf(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	for _, e := range []struct{ event, action, details string }{
		{"refused", "a", "one"}, {"enabled", "a", "two"}, {"refused", "b", "other action"}, {"refused", "a", "three"}, {"noise", "a", "four"},
	} {
		if err := s.Audit(ctx, "system", e.event, "", e.action, e.details); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.LatestAuditOf(ctx, "a", "refused", "enabled")
	if err != nil || got == nil || got.Details != "three" || got.ActionID != "a" {
		t.Fatalf("latest of refused and enabled: %+v %v, want three", got, err)
	}
	if got, err := s.LatestAuditOf(ctx, "a", "enabled"); err != nil || got == nil || got.Details != "two" {
		t.Fatalf("latest enabled: %+v %v, want two", got, err)
	}
	if got, err := s.LatestAuditOf(ctx, "a", "deleted"); err != nil || got != nil {
		t.Fatalf("event that never happened: %+v %v", got, err)
	}
	if got, err := s.LatestAuditOf(ctx, "c", "refused"); err != nil || got != nil {
		t.Fatalf("action without entries: %+v %v", got, err)
	}
	if got, err := s.LatestAuditOf(ctx, "a"); err != nil || got != nil {
		t.Fatalf("no events: %+v %v", got, err)
	}
}

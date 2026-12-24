package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// Before 0019 a withdrawn run left the approval denied. Only that pair
// (approval denied, run cancelled) is rewritten: a denied run and an approved
// run that was cancelled later keep their approval state.
func TestMigration0019(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 18)); err != nil {
		t.Fatal(err)
	}
	const at = "2026-01-01T00:00:00.000000000Z"
	for _, q := range []string{
		`INSERT INTO runs (id, action_id, kind, action_version, title, category, params, params_hash, state, code_hash, archive_path, created_at)
			VALUES ('ra', 'a', 'action', '1', 'T', 'safe', '{}', 'h', 'cancelled', 'h', '/a/ra', '` + at + `'),
			       ('rb', 'a', 'action', '1', 'T', 'safe', '{}', 'h', 'denied', 'h', '/a/rb', '` + at + `'),
			       ('rc', 'a', 'action', '1', 'T', 'safe', '{}', 'h', 'cancelled', 'h', '/a/rc', '` + at + `')`,
		`INSERT INTO approvals (id, run_id, state, expires_at, created_at) VALUES
			('ap-a', 'ra', 'denied', '2999-01-01T00:00:00Z', '` + at + `'),
			('ap-b', 'rb', 'denied', '2999-01-01T00:00:00Z', '` + at + `'),
			('ap-c', 'rc', 'approved', '2999-01-01T00:00:00Z', '` + at + `')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	want := map[string]string{
		"ap-a": "cancelled", // (a) approval denied, run cancelled: withdrawn
		"ap-b": "denied",    // (b) approval denied, run denied: a decision
		"ap-c": "approved",  // (c) approval approved, run cancelled later
	}
	for run := 1; run <= 2; run++ { // the second open changes nothing
		s, err := Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		for id, state := range want {
			ap, err := s.GetApproval(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if ap.State != state {
				t.Errorf("open %d: approval %s is %q, want %q", run, id, ap.State, state)
			}
		}
		if n := countRows(t, s, `SELECT COUNT(*) FROM schema_migrations WHERE version = 19`); n != 1 {
			t.Errorf("open %d: migration 19 recorded %d times, want 1", run, n)
		}
		s.Close()
	}
}

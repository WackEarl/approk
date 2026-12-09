package store

import (
	"database/sql"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	_ "modernc.org/sqlite"
)

// upTo returns the embedded migrations with a version up to limit.
func upTo(t *testing.T, limit int) fs.FS {
	t.Helper()
	all, err := loadMigrations(migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, m := range all {
		if m.version <= limit {
			out["migrations/"+m.name] = &fstest.MapFile{Data: []byte(m.sql)}
		}
	}
	return out
}

// A database at schema version 5 with data migrates to 6: the data stays,
// the new indexes exist, and the queries use them.
func TestMigration0006KeepsDataAndAddsIndexes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 5)); err != nil {
		t.Fatal(err)
	}
	var v int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil || v != 5 {
		t.Fatalf("schema version %d, %v", v, err)
	}
	if _, err := db.Exec(`INSERT INTO runs (id, action_id, kind, action_version, title, category, client_id, params, params_hash, state, code_hash, archive_path, created_at)
		VALUES ('r1', 'a', 'action', '1', 'T', 'safe', 'c1', '{}', 'h', 'succeeded', 'h', '/a/r1', '2026-01-01T00:00:00.000000000Z'),
		       ('r2', 'a', 'action', '1', 'T', 'safe', 'c2', '{}', 'h', 'failed', 'h', '/a/r2', '2026-01-02T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO audit (at, actor, event, run_id) VALUES ('2026-01-01T00:00:00.000000000Z', 'system', 'run_started', 'r1')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(t.Context(), path) // applies 0006
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil || v < 6 {
		t.Fatalf("schema version after open %d, %v", v, err)
	}
	runs, err := s.ListRuns(t.Context(), RunFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].ID != "r2" || runs[1].ID != "r1" || runs[0].State != "failed" {
		t.Fatalf("runs after migration: %+v", runs)
	}
	audit, err := s.SearchAudit(t.Context(), AuditFilter{RunID: "r1"})
	if err != nil || len(audit) != 1 || audit[0].Event != "run_started" {
		t.Fatalf("audit after migration: %+v, %v", audit, err)
	}
	for _, idx := range []string{"runs_created", "runs_client_created", "audit_run"} {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %s missing (%d, %v)", idx, n, err)
		}
	}
	q, args := runListQuery(RunFilter{})
	if plan := queryPlan(t, s, q, args); !strings.Contains(plan, "INDEX runs_created") {
		t.Errorf("run list plan:\n%s", plan)
	}
}

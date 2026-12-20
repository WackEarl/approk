package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"testing/fstest"
	"time"
)

// A start that is stopped while the database is being migrated (SIGTERM, or a
// test that ends) must leave nothing half applied: every migration runs in its
// own transaction, and the canceled context rolls it back. The next start
// finds the schema at the last migration that was committed and applies the
// rest.
func TestMigrateCanceledMidMigrationLeavesNothingHalfApplied(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// The second migration creates a table and then runs for much longer than
	// the test waits, so the cancel arrives while the statement runs.
	slow := fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte("CREATE TABLE a (x);")},
		"migrations/0002_b.sql": {Data: []byte("CREATE TABLE b (x); INSERT INTO b WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < 2000000000) SELECT n FROM c;")},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	err = migrate(ctx, db, slow)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("migrate = %v, want an error of the canceled context", err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("migrate took %v to notice the canceled context", took)
	}

	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("version after the canceled migration = %d, %v; want 1", version, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'b'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("table b exists after the canceled migration (%d, %v): it was half applied", n, err)
	}

	// The next start runs the migration again, from the beginning.
	fast := fstest.MapFS{
		"migrations/0001_a.sql": slow["migrations/0001_a.sql"],
		"migrations/0002_b.sql": {Data: []byte("CREATE TABLE b (x);")},
	}
	if err := migrate(t.Context(), db, fast); err != nil {
		t.Fatalf("migrate after the canceled start: %v", err)
	}
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("version after the second start = %d, %v; want 2", version, err)
	}
}

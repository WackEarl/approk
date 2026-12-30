package main

import (
	"database/sql"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
)

// createDatabase makes the database of the configuration, as a service that
// ran and was stopped leaves it.
func createDatabase(t *testing.T, cfgPath string) {
	t.Helper()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

// oldDatabase makes the database in dir/data with every migration but the
// newest one applied, the way the version before this one leaves it, and one
// user. It returns the open connection and the schema version.
func oldDatabase(t *testing.T, dir string) (*sql.DB, int) {
	t.Helper()
	files, err := filepath.Glob("../../internal/store/migrations/*.sql") // sorted by name
	if err != nil || len(files) < 2 {
		t.Fatalf("migrations: %v %v", files, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "data", "approk.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL)`)
	old := files[:len(files)-1]
	for i, f := range old {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		exec(string(b))
		exec(`INSERT INTO schema_migrations VALUES (?, ?, '2026-01-01T00:00:00.000000000Z')`, i+1, filepath.Base(f))
	}
	addOldUser(t, db, "first")
	return db, len(old)
}

func addOldUser(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `INSERT INTO users (id, username, password_hash, role, disabled, created_at) VALUES (?, ?, 'h', 'admin', 0, '2026-01-01T00:00:00.000000000Z')`, name, name); err != nil {
		t.Fatal(err)
	}
}

// schemaAndUsers reads the schema version and the user names (sorted, joined
// with a comma) of a database.
func schemaAndUsers(t *testing.T, db *sql.DB) (version int, users string) {
	t.Helper()
	if err := db.QueryRowContext(t.Context(), `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), `SELECT group_concat(username) FROM (SELECT username FROM users ORDER BY username)`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	return version, users
}

func openPlain(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// A backup made with a newer version (the new image, before the upgrade)
// leaves the database at its old schema, so that the old version still
// starts, and the copy has that schema too (Vikunja 600).
func TestBackupDoesNotMigrate(t *testing.T) {
	t.Run("service stopped", func(t *testing.T) {
		cfg, dir := writeConfig(t, "127.0.0.1:0")
		db, version := oldDatabase(t, dir)
		db.Close()
		data := filepath.Join(dir, "data")
		before := dataFiles(t, data)
		if len(before) != 1 {
			t.Fatalf("files of a stopped service: %d, want only the database", len(before))
		}
		copyPath := filepath.Join(dir, "copy.db")
		if code, _, e := cli(t, "", "-config", cfg, "backup", copyPath); code != 0 {
			t.Fatal(code, e)
		}
		if !maps.Equal(before, dataFiles(t, data)) {
			t.Error("backup changed the data directory")
		}
		for _, p := range []string{filepath.Join(data, "approk.db"), copyPath} {
			if v, users := schemaAndUsers(t, openPlain(t, p)); v != version || users != "first" {
				t.Errorf("%s: schema %d, users %q; want %d and first", filepath.Base(p), v, users, version)
			}
		}
	})
	t.Run("database open elsewhere", func(t *testing.T) {
		cfg, dir := writeConfig(t, "127.0.0.1:0")
		db, version := oldDatabase(t, dir)
		// Move everything into the database file, so that the next row is only
		// in the -wal file.
		if _, err := db.ExecContext(t.Context(), `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			t.Fatal(err)
		}
		addOldUser(t, db, "second")
		if _, users := schemaAndUsers(t, openPlain(t, filepath.Join(dir, "data", "approk.db"))); users != "first" {
			t.Fatalf("users in the database file without the -wal: %q, want first", users)
		}
		copyPath := filepath.Join(dir, "copy.db")
		if code, _, e := cli(t, "", "-config", cfg, "backup", copyPath); code != 0 {
			t.Fatal(code, e)
		}
		if v, users := schemaAndUsers(t, openPlain(t, copyPath)); v != version || users != "first,second" {
			t.Errorf("copy: schema %d, users %q; want %d and both", v, users, version)
		}
		addOldUser(t, db, "third")
		if v, users := schemaAndUsers(t, db); v != version || users != "first,second,third" {
			t.Errorf("source: schema %d, users %q; want %d and three", v, users, version)
		}
	})
	// SQLite keeps the -wal and -shm files next to the real file, not next to
	// the link.
	t.Run("database is a symbolic link", func(t *testing.T) {
		cfg, dir := writeConfig(t, "127.0.0.1:0")
		closed, version := oldDatabase(t, dir)
		closed.Close()
		link, target := filepath.Join(dir, "data", "approk.db"), filepath.Join(dir, "real", "approk.db")
		if err := os.Mkdir(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(link, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "real", "approk.db"), link); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", "file:"+link)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		addOldUser(t, db, "second")
		if _, users := schemaAndUsers(t, openPlain(t, target)); users != "first" {
			t.Fatalf("users in the database file without the -wal: %q, want first", users)
		}
		copyPath := filepath.Join(dir, "copy.db")
		if code, _, e := cli(t, "", "-config", cfg, "backup", copyPath); code != 0 {
			t.Fatal(code, e)
		}
		if v, users := schemaAndUsers(t, openPlain(t, copyPath)); v != version || users != "first,second" {
			t.Errorf("copy: schema %d, users %q; want %d and both", v, users, version)
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(target + suffix); err != nil {
				t.Errorf("%s next to the real file: %v", suffix, err)
			}
		}
	})
	t.Run("schema of a later version", func(t *testing.T) {
		cfg, dir := writeConfig(t, "127.0.0.1:0")
		db, _ := oldDatabase(t, dir)
		if _, err := db.ExecContext(t.Context(), `INSERT INTO schema_migrations VALUES (9999, 'later', '')`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		copyPath := filepath.Join(dir, "copy.db")
		if code, _, e := cli(t, "", "-config", cfg, "backup", copyPath); code != 0 {
			t.Fatal(code, e)
		}
		if v, _ := schemaAndUsers(t, openPlain(t, copyPath)); v != 9999 {
			t.Errorf("copy: schema %d, want 9999", v)
		}
	})
}

// Without a database there is nothing to back up: an error that names the
// path, and nothing is created, neither the data directory nor the target.
func TestBackupWithoutDatabase(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	data, target := filepath.Join(dir, "data"), filepath.Join(dir, "new", "copy.db")
	check := func() {
		t.Helper()
		code, _, e := cli(t, "", "-config", cfg, "backup", target)
		if code != 1 || !strings.Contains(e, "no database at "+filepath.Join(data, "approk.db")) {
			t.Errorf("exit %d, stderr %q; want 1 and the path", code, e)
		}
		if _, err := os.Stat(filepath.Dir(target)); !os.IsNotExist(err) {
			t.Errorf("directory of the target: %v, want none", err)
		}
	}
	check()
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Errorf("data directory: %v, want none", err)
	}
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	check()
	if got := dataFiles(t, data); len(got) != 0 {
		t.Errorf("files in the empty data directory: %v", got)
	}
}

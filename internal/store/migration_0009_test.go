package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// testModeDB creates a database at schema version 8, the way an instance that
// ran with the removed test mode left it: the disabled account test-mode with
// a session, recovery code, push subscription and push settings, next to a
// real user with the same kinds of data. withRun adds a run the test mode
// account requested.
func testModeDB(t *testing.T, withRun bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(t.Context(), db, upTo(t, 8)); err != nil {
		t.Fatal(err)
	}
	const at = "2026-01-01T00:00:00.000000000Z"
	stmts := []string{
		`INSERT INTO users (id, username, password_hash, role, disabled, created_at) VALUES
			('u-tm', 'test-mode', '!', 'admin', 1, '` + at + `'),
			('u-alice', 'alice', 'real-hash', 'admin', 0, '` + at + `')`,
		`INSERT INTO sessions (token_hash, user_id, csrf, created_at, expires_at) VALUES
			('s-tm', 'u-tm', 'c', '` + at + `', '2999-01-01T00:00:00Z'),
			('s-alice', 'u-alice', 'c', '` + at + `', '2999-01-01T00:00:00Z')`,
		`INSERT INTO recovery_codes (user_id, code_hash) VALUES ('u-tm', 'h1'), ('u-alice', 'h2')`,
		`INSERT INTO push_subscriptions (id, user_id, endpoint, p256dh, auth, created_at) VALUES
			('p-tm', 'u-tm', 'https://push.example/tm', 'k', 'a', '` + at + `'),
			('p-alice', 'u-alice', 'https://push.example/alice', 'k', 'a', '` + at + `')`,
		`INSERT INTO push_prefs (user_id) VALUES ('u-tm'), ('u-alice')`,
	}
	if withRun {
		stmts = append(stmts, `INSERT INTO runs (id, action_id, kind, action_version, title, category, user_id, params, params_hash, state, code_hash, archive_path, created_at)
			VALUES ('r1', 'a', 'action', '1', 'T', 'safe', 'u-tm', '{}', 'h', 'succeeded', 'h', '/a/r1', '`+at+`')`)
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path
}

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// The removed test mode left a disabled account named test-mode behind.
// Migration 9 removes it with its sessions, recovery codes and push data, and
// leaves every other user alone.
func TestMigration0009RemovesTheTestModeUser(t *testing.T) {
	path := testModeDB(t, false)
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.UserByName(t.Context(), "test-mode"); !errors.Is(err, ErrNotFound) {
		t.Errorf("UserByName(test-mode) = %v, want ErrNotFound", err)
	}
	for _, table := range []string{"sessions", "recovery_codes", "push_subscriptions", "push_prefs"} {
		if n := countRows(t, s, `SELECT COUNT(*) FROM `+table+` WHERE user_id = 'u-tm'`); n != 0 {
			t.Errorf("%s still has %d rows of the test-mode user", table, n)
		}
		if n := countRows(t, s, `SELECT COUNT(*) FROM `+table+` WHERE user_id = 'u-alice'`); n != 1 {
			t.Errorf("%s has %d rows of alice, want 1", table, n)
		}
	}
	if u, err := s.UserByName(t.Context(), "alice"); err != nil || u.Disabled || u.Deleted || u.PasswordHash != "real-hash" {
		t.Errorf("alice after the migration: %+v, %v; want untouched", u, err)
	}
}

// When the test mode account requested a run, its row stays as a deleted user
// (like DeleteUser does), so the run still shows who asked; it can no longer
// sign in and all its other data is gone.
func TestMigration0009KeepsTheRowOfAUserThatRequestedARun(t *testing.T) {
	path := testModeDB(t, true)
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, err := s.UserByID(t.Context(), "u-tm")
	if err != nil || !u.Deleted || !u.Disabled || u.PasswordHash != "!" {
		t.Fatalf("test-mode user after the migration: %+v, %v; want a disabled, deleted row", u, err)
	}
	if users, err := s.Users(t.Context()); err != nil || len(users) != 1 || users[0].Username != "alice" {
		t.Errorf("Users = %+v, %v; want only alice", users, err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM runs WHERE user_id = 'u-tm'`); n != 1 {
		t.Errorf("%d runs of the test-mode user, want the one run kept", n)
	}
	for _, table := range []string{"sessions", "recovery_codes", "push_subscriptions", "push_prefs"} {
		if n := countRows(t, s, `SELECT COUNT(*) FROM `+table+` WHERE user_id = 'u-tm'`); n != 0 {
			t.Errorf("%s still has %d rows of the test-mode user", table, n)
		}
	}
}

// Only the account the test mode created is touched: a user that happens to
// be named test-mode but has a password and can sign in is a real user.
func TestMigration0009LeavesARealUserNamedTestMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 8)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (id, username, password_hash, role, disabled, created_at) VALUES ('u-real', 'test-mode', 'real-hash', 'admin', 0, '2026-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if u, err := s.UserByName(t.Context(), "test-mode"); err != nil || u.ID != "u-real" || u.Disabled || u.Deleted {
		t.Errorf("real user named test-mode after the migration: %+v, %v; want untouched", u, err)
	}
}

// A database that has no test mode account migrates without a change, and
// opening a migrated database again changes nothing.
func TestMigration0009IsIdempotent(t *testing.T) {
	path := testModeDB(t, true)
	for range 2 {
		s, err := Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, s, `SELECT COUNT(*) FROM users`); n != 2 {
			t.Errorf("%d users after open, want 2 (alice and the kept row)", n)
		}
		if n := countRows(t, s, `SELECT COUNT(*) FROM schema_migrations WHERE version = 9`); n != 1 {
			t.Errorf("migration 9 recorded %d times, want 1", n)
		}
		s.Close()
	}
	empty := open(t)
	if n := countRows(t, empty, `SELECT COUNT(*) FROM users`); n != 0 {
		t.Errorf("a new database has %d users, want 0", n)
	}
}

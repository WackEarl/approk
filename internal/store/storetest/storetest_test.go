package storetest

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite" // driver

	"github.com/WackEarl/approk/internal/store"
)

func version(t *testing.T, path string) (n int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	one, two, fresh := filepath.Join(dir, "one.db"), filepath.Join(dir, "two.db"), filepath.Join(dir, "fresh.db")
	a, b := Open(t, one), Open(t, two)
	defer a.Close()
	defer b.Close()
	if err := a.CreateUser(t.Context(), &store.User{ID: "u1", Username: "alice", PasswordHash: "h", Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UserByName(t.Context(), "alice"); err == nil {
		t.Error("a user of one store is in the other")
	}
	st, err := store.Open(t.Context(), fresh)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got, want := version(t, one), version(t, fresh); got != want {
		t.Errorf("schema version %d, a fresh database has %d", got, want)
	}
}

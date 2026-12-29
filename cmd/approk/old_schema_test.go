package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The user and client commands of a newer version do not migrate the database
// of the service: they stop before any change and say what to do. Without a
// database, or with one that was never migrated, they set it up (Vikunja 600).
func TestUserClientOldSchema(t *testing.T) {
	commands := [][]string{
		{"user", "add", "second", "admin"},
		{"user", "disable", "first"},
		{"user", "delete", "first"},
		{"client", "add", "bot"},
		{"client", "list"},
	}
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("old schema open elsewhere %v", open), func(t *testing.T) {
			cfg, dir := writeConfig(t, "127.0.0.1:0")
			db, version := oldDatabase(t, dir)
			if !open {
				db.Close()
			}
			data := filepath.Join(dir, "data")
			before := dataFiles(t, data)
			want := fmt.Sprintf("database schema version %d is older than this binary (%d): start the service with this version first", version, version+1)
			for _, args := range commands {
				code, out, e := cli(t, "a long enough password\n", append([]string{"-config", cfg}, args...)...)
				if code != 1 || out != "" || !strings.Contains(e, want) {
					t.Errorf("%v: exit %d, stdout %q, stderr %q; want 1 and %q", args, code, out, e, want)
				}
			}
			if open {
				if v, users := schemaAndUsers(t, db); v != version || users != "first" {
					t.Errorf("schema %d, users %q; want %d and first", v, users, version)
				}
				return
			}
			if !maps.Equal(before, dataFiles(t, data)) {
				t.Error("the commands changed the data directory")
			}
			if v, users := schemaAndUsers(t, openPlain(t, filepath.Join(data, "approk.db"))); v != version || users != "first" {
				t.Errorf("schema %d, users %q; want %d and first", v, users, version)
			}
		})
	}
	t.Run("later schema", func(t *testing.T) {
		cfg, dir := writeConfig(t, "127.0.0.1:0")
		db, _ := oldDatabase(t, dir)
		if _, err := db.ExecContext(t.Context(), `INSERT INTO schema_migrations VALUES (9999, 'later', '')`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if code, _, e := cli(t, "", "-config", cfg, "client", "list"); code != 1 || !strings.Contains(e, "database schema version 9999 is newer than this binary") {
			t.Errorf("exit %d, stderr %q", code, e)
		}
	})
	t.Run("database never migrated", func(t *testing.T) {
		cfg, dir := writeConfig(t, "127.0.0.1:0")
		if err := os.Mkdir(filepath.Join(dir, "data"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "approk.db"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if code, out, e := cli(t, "", "-config", cfg, "client", "add", "bot"); code != 0 || !strings.HasPrefix(out, "apk_") {
			t.Errorf("exit %d, stdout %q, stderr %q", code, out, e)
		}
	})
	t.Run("no database", func(t *testing.T) {
		cfg, _ := writeConfig(t, "127.0.0.1:0")
		if code, out, e := cli(t, "a long enough password\n", "-config", cfg, "user", "add", "root", "admin"); code != 0 || !strings.Contains(out, "user created") {
			t.Errorf("user add: exit %d, stdout %q, stderr %q", code, out, e)
		}
		if code, out, e := cli(t, "", "-config", cfg, "client", "add", "bot"); code != 0 || !strings.HasPrefix(out, "apk_") {
			t.Errorf("client add: exit %d, stdout %q, stderr %q", code, out, e)
		}
	})
}

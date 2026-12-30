package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// duringRead runs f each time the database of a stopped service was read and
// is not checked for changes yet, with the number of the attempt.
func duringRead(t *testing.T, f func(attempt int)) *int {
	t.Helper()
	attempts := 0
	afterRead = func() { attempts++; f(attempts) }
	t.Cleanup(func() { afterRead = func() {} })
	return &attempts
}

func auditEvents(t *testing.T, path string) string {
	t.Helper()
	st, err := store.OpenImmutable(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	es, err := st.SearchAudit(t.Context(), store.AuditFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Event)
	}
	return strings.Join(out, ",")
}

// A service that starts while validate or backup reads the database keeps its
// -wal and -shm files and can go on writing, and the copy has what it wrote.
// When no service starts, nothing is left behind (Vikunja 600).
func TestValidateKeepsServiceFiles(t *testing.T) {
	setup := func(t *testing.T) (cfgPath, dir, db string, cfg *config.Config) {
		t.Helper()
		cfgPath, dir = writeConfig(t, "127.0.0.1:0")
		createDatabase(t, cfgPath)
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		return cfgPath, dir, databasePath(cfg), cfg
	}
	write := func(t *testing.T, st *store.Store, event string) {
		t.Helper()
		if err := st.Audit(context.Background(), "system", event, "", "", ""); err != nil {
			t.Fatalf("the service cannot write %s: %v", event, err)
		}
	}
	start := func(t *testing.T, cfg *config.Config) *store.Store {
		t.Helper()
		st, err := openStore(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return st
	}

	t.Run("service starts and stays", func(t *testing.T) {
		for name, command := range map[string]func(cfgPath, dir string) []string{
			"validate": func(cfgPath, _ string) []string { return []string{"-config", cfgPath, "validate"} },
			"backup": func(cfgPath, dir string) []string {
				return []string{"-config", cfgPath, "backup", filepath.Join(dir, "copy.db")}
			},
		} {
			t.Run(name, func(t *testing.T) {
				cfgPath, dir, db, cfg := setup(t)
				var live *store.Store
				files := map[string]os.FileInfo{}
				attempts := duringRead(t, func(int) {
					live = start(t, cfg)
					write(t, live, "during")
					for _, suffix := range []string{"-wal", "-shm"} {
						fi, err := os.Stat(db + suffix)
						if err != nil {
							t.Fatal(err)
						}
						files[suffix] = fi
					}
				})
				if code, out, e := cli(t, "", command(cfgPath, dir)...); code != 0 {
					t.Fatal(code, out, e)
				}
				if *attempts != 1 {
					t.Fatalf("reads without locks: %d, want 1 and then one with locks", *attempts)
				}
				for suffix, was := range files {
					if fi, err := os.Stat(db + suffix); err != nil || !os.SameFile(was, fi) {
						t.Errorf("%s of the service is gone or another file: %v", suffix, err)
					}
				}
				write(t, live, "after")
				// Another connection sees both, so all use the same files.
				other := start(t, cfg)
				if es, err := other.SearchAudit(t.Context(), store.AuditFilter{Limit: 10}); err != nil || len(es) != 2 {
					t.Errorf("entries seen by another connection: %v %v, want 2", es, err)
				}
				if name == "backup" {
					if got := auditEvents(t, filepath.Join(dir, "copy.db")); got != "during" {
						t.Errorf("entries of the copy: %q, want during", got)
					}
				}
			})
		}
	})

	// The files are gone again when the read is checked; only the database
	// tells that it was written.
	t.Run("service starts and stops", func(t *testing.T) {
		_, dir, db, cfg := setup(t)
		attempts := duringRead(t, func(attempt int) {
			if attempt == 1 {
				st := start(t, cfg)
				write(t, st, "during")
				st.Close()
			}
		})
		dst := filepath.Join(dir, "copy.db")
		if err := snapshot(t.Context(), db, dst); err != nil {
			t.Fatal(err)
		}
		if got := auditEvents(t, dst); *attempts != 2 || got != "during" {
			t.Errorf("attempts %d, entries of the copy %q; want 2 and during", *attempts, got)
		}
	})

	t.Run("database changes every time", func(t *testing.T) {
		_, dir, db, cfg := setup(t)
		attempts := duringRead(t, func(int) {
			st := start(t, cfg)
			write(t, st, "again")
			st.Close()
		})
		dst := filepath.Join(dir, "copy.db")
		if err := snapshot(t.Context(), db, dst); err == nil || !strings.Contains(err.Error(), "changed during each of 3 attempts") {
			t.Errorf("error %v", err)
		}
		if _, err := os.Stat(dst); *attempts != 3 || !os.IsNotExist(err) {
			t.Errorf("attempts %d, copy: %v; want 3 and no copy", *attempts, err)
		}
	})

	// An existing target is not ours: a retry does not remove it.
	t.Run("existing target", func(t *testing.T) {
		_, dir, db, cfg := setup(t)
		duringRead(t, func(int) { write(t, start(t, cfg), "during") })
		dst := filepath.Join(dir, "copy.db")
		if err := os.WriteFile(dst, []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := snapshot(t.Context(), db, dst); err == nil {
			t.Error("no error for an existing target")
		}
		if b, err := os.ReadFile(dst); err != nil || string(b) != "mine" {
			t.Errorf("existing target: %q %v", b, err)
		}
	})

	t.Run("service stopped", func(t *testing.T) {
		cfgPath, dir, _, _ := setup(t)
		before := dataFiles(t, filepath.Join(dir, "data"))
		if code, out, e := cli(t, "", "-config", cfgPath, "validate"); code != 0 {
			t.Fatal(code, out, e)
		}
		if !maps.Equal(before, dataFiles(t, filepath.Join(dir, "data"))) {
			t.Error("validate changed the data directory")
		}
	})
}

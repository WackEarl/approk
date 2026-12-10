package main

import (
	"bytes"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/sandbox"
)

func mode(t *testing.T, p string) fs.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// openDataDir builds a data directory the way an upgrade or a host mount
// leaves it: everything readable by others.
func openDataDir(t *testing.T, data string) {
	t.Helper()
	for _, d := range []string{data, filepath.Join(data, "backup"), filepath.Join(data, "keys")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"approk.db", "approk.db-wal", "vapid.pem", "backup/approk-2026-12-09.db", "keys/other.key"} {
		p := filepath.Join(data, f)
		if _, err := os.Stat(p); err == nil {
			continue // a real one made by the test
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil { //nolint:gosec // G306: the point of the test is a file that is too open
			t.Fatal(err)
		}
	}
}

// Regression test for the rc4 finding "/data and its contents are readable by
// the script user": a data directory that is too open is restricted when the
// service starts, whatever user the scripts run as.
func TestServeRestrictsOpenDataDirectory(t *testing.T) {
	addr := freePort(t)
	cfg, dir := writeConfig(t, addr)
	data := filepath.Join(dir, "data")
	// A real database, created the way an older version or a copy leaves it.
	if code, _, e := cli(t, "", "-config", cfg, "backup", filepath.Join(dir, "first.db")); code != 0 {
		t.Fatal(code, e)
	}
	openDataDir(t, data)
	if err := os.Chmod(filepath.Join(data, "approk.db"), 0o644); err != nil { //nolint:gosec // G302: too open on purpose
		t.Fatal(err)
	}
	t.Setenv("APPROK_BOOTSTRAP_USER", "boot")
	t.Setenv("APPROK_BOOTSTRAP_PASSWORD", "bootstrap password 1")
	done := make(chan int, 1)
	var errb bytes.Buffer
	go func() {
		done <- run(t.Context(), []string{"-config", cfg, "serve"}, strings.NewReader(""), io.Discard, &errb)
	}()
	waitReady(t, "http://"+addr, &errb)
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("no shutdown")
	}
	for p, want := range map[string]fs.FileMode{
		data:                             0o700,
		filepath.Join(data, "backup"):    0o700,
		filepath.Join(data, "keys"):      0o700,
		filepath.Join(data, "approk.db"): 0o600,
		filepath.Join(data, "vapid.pem"): 0o600,
		filepath.Join(data, "backup", "approk-2026-12-09.db"): 0o600,
		filepath.Join(data, "keys", "other.key"):              0o600,
		filepath.Join(dir, "archive"):                         0o700,
	} {
		if got := mode(t, p); got != want {
			t.Errorf("mode of %s = %v, want %v", strings.TrimPrefix(p, dir), got, want)
		}
	}
	if !strings.Contains(errb.String(), "restricted a path that was too open") {
		t.Errorf("no warning about the restricted paths in the log:\n%s", errb.String())
	}
}

func testConfig(t *testing.T, dir, workDir string) *config.Config {
	t.Helper()
	body := "paths:\n  data: " + dir + "/data\n  actions: " + dir + "/actions\n  archive: " + dir + "/archive\n" +
		"executors:\n  local: { type: script" + workDir + " }\n"
	cfg, err := config.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// With a separate script user, a work root inside the data directory keeps
// the data directory searchable (the script user needs the path), but every
// file and every other directory is still restricted and the work tree is
// left alone. A work root outside it lets the data directory be 0700.
func TestProtectDataWithSeparateScriptUser(t *testing.T) {
	so := executor.SandboxOptions{RunAs: sandbox.RunAs{UID: 10001, GID: 10001, Set: true}}
	t.Run("work root inside the data directory", func(t *testing.T) {
		dir := t.TempDir()
		cfg := testConfig(t, dir, "")
		data := filepath.Join(dir, "data")
		openDataDir(t, data)
		work := filepath.Join(data, "work", "local", "run1", "in")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		protectData(cfg, so, slog.New(slog.NewTextHandler(&buf, nil)))
		if got := mode(t, data); got != 0o711 {
			t.Errorf("data directory mode = %v, want 0711 (search only)", got)
		}
		if got := mode(t, filepath.Join(data, "approk.db")); got != 0o600 {
			t.Errorf("database mode = %v, want 0600", got)
		}
		if got := mode(t, filepath.Join(data, "backup")); got != 0o700 {
			t.Errorf("backup directory mode = %v, want 0700", got)
		}
		if got := mode(t, work); got != 0o755 {
			t.Errorf("work tree was changed to %v, it belongs to the executor", got)
		}
		if !strings.Contains(buf.String(), "work_dir") {
			t.Errorf("no hint to move work_dir out of the data directory:\n%s", buf.String())
		}
	})
	t.Run("work root outside the data directory", func(t *testing.T) {
		dir := t.TempDir()
		cfg := testConfig(t, dir, ", work_dir: "+dir+"/work")
		data := filepath.Join(dir, "data")
		openDataDir(t, data)
		protectData(cfg, so, slog.New(slog.DiscardHandler))
		if got := mode(t, data); got != 0o700 {
			t.Errorf("data directory mode = %v, want 0700", got)
		}
	})
}

// A symbolic link in the data directory is never followed: its target keeps
// its mode.
func TestProtectDataDoesNotFollowLinks(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig(t, dir, "")
	data := filepath.Join(dir, "data")
	openDataDir(t, data)
	outside := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil { //nolint:gosec // G306: a file that must stay as it is
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(data, "link")); err != nil {
		t.Fatal(err)
	}
	protectData(cfg, executor.SandboxOptions{}, slog.New(slog.DiscardHandler))
	if got := mode(t, outside); got != 0o644 {
		t.Errorf("target of a link in the data directory changed to %v", got)
	}
}

// approk backup creates a missing directory private and the copy 0600.
func TestBackupCreatesPrivateDirectory(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	target := filepath.Join(dir, "data", "backup", "copy.db")
	if code, _, e := cli(t, "", "-config", cfg, "backup", target); code != 0 {
		t.Fatal(code, e)
	}
	if got := mode(t, filepath.Dir(target)); got != 0o700 {
		t.Errorf("backup directory mode = %v, want 0700", got)
	}
	if got := mode(t, target); got != 0o600 {
		t.Errorf("backup file mode = %v, want 0600", got)
	}
}

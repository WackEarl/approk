package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/sandbox"
)

func ownerConfig(t *testing.T) *config.Config {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"data", "archive"} {
		if err := os.Mkdir(dir+"/"+d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Parse([]byte("paths:\n  data: " + dir + "/data\n  archive: " + dir + "/archive\n"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestDataOwnerOfApproksOwnUserIsAccepted(t *testing.T) {
	if err := checkDataOwner(ownerConfig(t), executor.SandboxOptions{}); err != nil {
		t.Errorf("own directory refused: %v", err)
	}
}

// A-DATAOWN: a data directory that belongs to another user than approk is
// refused with a hint. The test pretends that approk runs as another uid,
// which is the same comparison as a directory of another owner.
func TestDataOwnerOfAnotherUserIsRefused(t *testing.T) {
	cfg := ownerConfig(t)
	err := checkDataOwnerAs(cfg, executor.SandboxOptions{}, os.Geteuid()+1)
	if err == nil || !strings.Contains(err.Error(), "chown -R") || !strings.Contains(err.Error(), "belongs to uid") {
		t.Errorf("data directory of another user: %v, want a refusal with a chown hint", err)
	}
	if err := checkDataOwnerAs(cfg, executor.SandboxOptions{}, os.Geteuid()); err != nil {
		t.Errorf("same user refused: %v", err)
	}
}

// A data directory that belongs to the script user is refused, also when
// approk runs as root and owns everything else.
func TestDataOwnerOfTheScriptUserIsRefused(t *testing.T) {
	cfg := ownerConfig(t)
	me := os.Geteuid()
	err := checkDataOwnerAs(cfg, executor.SandboxOptions{RunAs: sandbox.RunAs{UID: uint32(me), GID: uint32(me), Set: true}}, me)
	if err == nil || !strings.Contains(err.Error(), "belongs to the script user") {
		t.Errorf("data directory of the script user: %v, want a refusal", err)
	}
}

// F-1: the owner check runs before the database is opened. A data directory
// of another user, here /tmp, which belongs to root and is writable for
// everybody, must stop the start without approk writing a database into it.
func TestServeChecksTheDataOwnerBeforeItCreatesTheDatabase(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root owns /tmp")
	}
	fi, err := os.Stat("/tmp")
	if err != nil {
		t.Skip(err)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) == os.Geteuid() {
		t.Skip("/tmp belongs to the current user")
	}
	const leftover = "/tmp/approk.db"
	if _, err := os.Stat(leftover); err == nil {
		t.Skip("/tmp/approk.db exists already")
	}
	t.Cleanup(func() {
		for _, f := range []string{leftover, leftover + "-wal", leftover + "-shm"} {
			os.Remove(f)
		}
	})
	addr := freePort(t)
	cfg, dir := writeConfig(t, addr)
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), "data: "+dir+"/data", "data: /tmp", 1))
	if err := os.WriteFile(cfg, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	code := run(ctx, []string{"-config", cfg, "serve"}, strings.NewReader(""), &bytes.Buffer{}, &errb)
	if code == 0 || !strings.Contains(errb.String(), "belongs to uid") || !strings.Contains(errb.String(), "chown -R") {
		t.Errorf("serve with a foreign data directory: exit %d, stderr %q; want a refusal with the chown hint", code, errb.String())
	}
	if _, err := os.Stat(leftover); err == nil {
		t.Error("approk created /tmp/approk.db in a directory of another user before it checked the owner")
	}
}

// F-1: a data directory that approk cannot even look into (the upgrade of a
// container that ran as root: the directory belongs to root, mode 0700)
// answers "unable to open database file". The error then carries the hint.
func TestServeHintsAtTheOwnerWhenTheDatabaseCannotBeOpened(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open any directory")
	}
	addr := freePort(t)
	cfg, dir := writeConfig(t, addr)
	data := dir + "/data"
	if err := os.Mkdir(data, 0o500); err != nil { // present, but approk cannot create a database in it
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(data, 0o700) })
	var errb bytes.Buffer
	code := run(t.Context(), []string{"-config", cfg, "serve"}, strings.NewReader(""), &bytes.Buffer{}, &errb)
	if code == 0 || !strings.Contains(errb.String(), "unable to open database file") || !strings.Contains(errb.String(), "chown -R") || !strings.Contains(errb.String(), "--user 0:0") {
		t.Errorf("serve with an unusable data directory: exit %d, stderr %q; want the chown hint after the SQLite error", code, errb.String())
	}
}

// N-1b: the message names which directory it is.
func TestDataOwnerMessageNamesTheArchiveDirectory(t *testing.T) {
	cfg := ownerConfig(t)
	// Only the archive directory has another owner: point data at a directory
	// of the current user and archive at one that looks foreign through euid.
	err := checkDataOwnerAs(cfg, executor.SandboxOptions{}, os.Geteuid()+1)
	if err == nil || !strings.Contains(err.Error(), "data directory") {
		t.Fatalf("data directory of another user: %v", err)
	}
	cfg.Paths.Data = "/nonexistent-approk-data" // skipped: not there
	err = checkDataOwnerAs(cfg, executor.SandboxOptions{}, os.Geteuid()+1)
	if err == nil || !strings.Contains(err.Error(), "archive directory "+cfg.Paths.Archive) {
		t.Errorf("archive directory of another user: %v, want a message that names the archive directory", err)
	}
}

// N-4: "approk listening" is logged only when the address is bound.
func TestServeDoesNotClaimToListenWhenTheAddressIsTaken(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg, _ := writeConfig(t, ln.Addr().String())
	var errb bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	code := run(ctx, []string{"-config", cfg, "serve"}, strings.NewReader(""), &bytes.Buffer{}, &errb)
	if code == 0 || !strings.Contains(errb.String(), "address already in use") {
		t.Fatalf("serve on a taken address: exit %d, stderr %q; want an error", code, errb.String())
	}
	if strings.Contains(errb.String(), "approk listening") {
		t.Errorf("approk logged that it listens although the address is taken:\n%s", errb.String())
	}
}

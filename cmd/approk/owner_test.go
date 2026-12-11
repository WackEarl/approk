package main

import (
	"os"
	"strings"
	"testing"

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

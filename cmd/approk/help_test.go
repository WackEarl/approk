package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A help request prints to stdout, exits 0 and never starts the command: no
// configuration is read, nothing is created.
func TestHelpFlagExitsZeroOnStdout(t *testing.T) {
	t.Setenv("APPROK_CONFIG", t.TempDir()+"/missing.yaml")
	for _, args := range [][]string{
		{"--help"}, {"-h"}, {"-help"}, {"help"},
		{"serve", "--help"}, {"serve", "-h"}, {"validate", "--help"}, {"doctor", "--help"},
		{"user", "--help"}, {"user", "add", "--help"}, {"client", "--help"}, {"client", "add", "--help"},
		{"backup", "--help"}, {"version", "--help"}, {"-config", "x.yaml", "serve", "--help"},
	} {
		code, out, errOut := cli(t, "", args...)
		if code != 0 || errOut != "" || !strings.Contains(out, "approk") {
			t.Errorf("run(%q) = exit %d, stdout %q, stderr %q; want exit 0, usage on stdout, nothing on stderr", args, code, out, errOut)
		}
	}
}

func TestHelpIsPerCommand(t *testing.T) {
	_, out, _ := cli(t, "", "serve", "--help")
	if !strings.Contains(out, "approk serve") || strings.Contains(out, "approk backup") {
		t.Errorf("serve --help = %q, want only the serve lines", out)
	}
	_, out, _ = cli(t, "", "client", "add", "--help")
	if !strings.Contains(out, "--cancel") || !strings.Contains(out, "approk client callback") {
		t.Errorf("client add --help = %q, want the client lines with their flags", out)
	}
	_, viaHelp, _ := cli(t, "", "help", "client")
	if _, direct, _ := cli(t, "", "client", "--help"); viaHelp != direct {
		t.Errorf("help client = %q, client --help = %q, want the same text", viaHelp, direct)
	}
	if _, out, _ = cli(t, "", "help", "nonsense"); !strings.Contains(out, "approk serve") || !strings.Contains(out, "approk backup") {
		t.Errorf("help nonsense = %q, want the whole usage", out)
	}
}

// A real mistake still goes to stderr with exit 2.
func TestUsageErrorsStayOnStderr(t *testing.T) {
	for _, args := range [][]string{{}, {"bogus"}, {"-nonsense"}, {"backup"}, {"client"}} {
		code, out, errOut := cli(t, "", args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "Usage:") {
			t.Errorf("run(%q) = exit %d, stdout %q, stderr %q; want exit 2, usage on stderr only", args, code, out, errOut)
		}
	}
}

// What follows -- belongs to the script, so a help flag there is not ours.
//
// sandbox-exec reports its status on file descriptor 3 and closes it. That is
// right for the helper process, but in the test binary descriptor 3 is
// whatever the test happens to hold (and the report's *os.File closes it
// again when it is collected), so a later test saw "disk I/O error" on its
// database at random. The command therefore runs in a child process.
func TestSandboxExecKeepsItsArguments(t *testing.T) {
	if os.Getenv(sandboxExecChildEnv) == "1" {
		code, out, _ := cli(t, "", "sandbox-exec", "--help")
		if strings.Contains(out, "Usage:") {
			t.Errorf("sandbox-exec --help printed the usage (exit %d): %q", code, out)
		}
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSandboxExecKeepsItsArguments$")
	cmd.Env = append(os.Environ(), sandboxExecChildEnv+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child process: %v\n%s", err, out)
	}
}

const sandboxExecChildEnv = "APPROK_TEST_SANDBOX_EXEC_CHILD"

package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// helperRun is the outcome of one run of the sandbox helper.
type helperRun struct {
	code   int
	stdout string
	stderr string
	status Status
	exit   ExitReport
}

// runHelper starts this test binary as "approk sandbox-exec" (see init in
// sandbox.go), the way the script executor starts approk, with the status
// pipe on file descriptor 3. Profile none and allow-unconfined keep the
// helper independent of the kernel's Landlock support.
func runHelper(t *testing.T, args ...string) helperRun {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"sandbox-exec"}, args...)...)
	cmd.Env = append(os.Environ(), HelperEnv+"=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.ExtraFiles = []*os.File{w}
	err = cmd.Start()
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	out := helperRun{stdout: stdout.String(), stderr: stderr.String()}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		out.code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(r)
	if dec.Decode(&out.status) == nil {
		_ = dec.Decode(&out.exit) // only present when the script itself ran
	}
	return out
}

func unconfinedArgs(extra ...string) []string {
	return append([]string{"-profile", "none", "-allow-unconfined"}, extra...)
}

func TestHelperPropagatesTheScriptExitCode(t *testing.T) {
	for _, tc := range []struct {
		script string
		want   int
	}{
		{"exit 0", 0},
		{"exit 7", 7},
		{"kill -9 $$", 128 + int(syscall.SIGKILL)},
	} {
		got := runHelper(t, append(unconfinedArgs(), "--", "/bin/sh", "-c", tc.script)...)
		if got.code != tc.want {
			t.Errorf("helper running %q exited %d, want %d (stderr %q)", tc.script, got.code, tc.want, got.stderr)
		}
		if !got.exit.Exited || got.exit.Code != tc.want {
			t.Errorf("helper running %q reported %+v on the status pipe, want exit code %d", tc.script, got.exit, tc.want)
		}
	}
}

func TestHelperReportsWhatItEnforced(t *testing.T) {
	got := runHelper(t, append(unconfinedArgs(), "--", "/bin/sh", "-c", "exit 0")...)
	if got.status.Profile != None || got.status.Landlock != "off" || got.status.Error != "" {
		t.Errorf("status = %+v, want profile none, landlock off, no error", got.status)
	}
	if got.status.UID != os.Getuid() || got.status.GID != os.Getgid() {
		t.Errorf("status user %d:%d, want %d:%d", got.status.UID, got.status.GID, os.Getuid(), os.Getgid())
	}
}

func TestHelperRefusesWhatCannotRun(t *testing.T) {
	t.Run("unknown command", func(t *testing.T) {
		got := runHelper(t, append(unconfinedArgs(), "--", "no-such-interpreter-approk")...)
		if got.code != ExitRefused || !strings.Contains(got.stderr, "not found in PATH") || !strings.Contains(got.status.Error, "not found in PATH") {
			t.Errorf("exit %d, stderr %q, status %+v; want exit %d and a not found message", got.code, got.stderr, got.status, ExitRefused)
		}
	})
	t.Run("none without a separate user", func(t *testing.T) {
		got := runHelper(t, "-profile", "none", "--", "/bin/sh", "-c", "exit 0")
		if got.code != ExitRefused || !strings.Contains(got.status.Error, "unconfined") {
			t.Errorf("exit %d, status %+v; want exit %d and a refusal that says unconfined", got.code, got.status, ExitRefused)
		}
	})
	t.Run("bad arguments", func(t *testing.T) {
		got := runHelper(t, "-profile", "bogus", "--", "/bin/sh")
		if got.code != 2 || !strings.Contains(got.stderr, "unknown profile") {
			t.Errorf("exit %d, stderr %q; want exit 2 and the reason", got.code, got.stderr)
		}
	})
}

func TestHelperAppliesResourceLimits(t *testing.T) {
	got := runHelper(t, append(unconfinedArgs("-nofile", "37"), "--", "/bin/sh", "-c", "ulimit -n; ulimit -Hn")...)
	if got.code != 0 || got.stdout != "37\n37\n" {
		t.Errorf("exit %d, stdout %q, stderr %q; want soft and hard open files limit 37", got.code, got.stdout, got.stderr)
	}
	got = runHelper(t, append(unconfinedArgs("-fsize-mb", "1"), "--", "/bin/sh", "-c", "head -c 3000000 /dev/zero > \"$0\"; echo $?", t.TempDir()+"/big")...)
	if strings.TrimSpace(got.stdout) == "0" {
		t.Errorf("a 3 MB file was written under a 1 MB limit (stdout %q, stderr %q)", got.stdout, got.stderr)
	}
}

// The supervisor stops what the script leaves behind, also what left the
// process group.
func TestHelperStopsLeftoverProcesses(t *testing.T) {
	got := runHelper(t, append(unconfinedArgs("-grace", "200ms"), "--", "/bin/sh", "-c", "sleep 60 & echo $!")...)
	if got.code != 0 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(got.stdout))
	if err != nil {
		t.Fatalf("stdout %q has no process ID: %v", got.stdout, err)
	}
	waitFor(t, "the leftover sleep to be gone", func() bool {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		return err != nil || strings.Contains(string(b), ") Z ")
	})
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A script under a Landlock profile cannot write outside its work directory.
func TestHelperConfinesWritesWithLandlock(t *testing.T) {
	if ABI() == 0 {
		if os.Getenv("APPROK_REQUIRE_LANDLOCK") == "1" {
			t.Fatal("APPROK_REQUIRE_LANDLOCK=1 but the kernel has no Landlock")
		}
		t.Skip("no Landlock in this kernel")
	}
	work := t.TempDir()
	for _, d := range WritableSubdirs {
		if err := os.Mkdir(work+"/"+d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir() // another directory, not granted
	script := "echo ok > \"$2\"/out/inside && echo inside=ok; echo x > \"$1\"/outside 2>/dev/null && echo outside=written || echo outside=denied"
	got := runHelper(t, "-profile", "readonly", "-workdir", work, "--", "/bin/sh", "-c", script, "sh", outside, work)
	if !strings.Contains(got.stdout, "inside=ok") || !strings.Contains(got.stdout, "outside=denied") {
		t.Errorf("stdout %q, stderr %q; want the write to out/ allowed and the write outside the work directory denied", got.stdout, got.stderr)
	}
	if got.status.Landlock != "enforced" || !got.status.FS {
		t.Errorf("status = %+v, want landlock enforced with file rules", got.status)
	}
}

func TestDescendantsAndTerminate(t *testing.T) {
	var cmds []*exec.Cmd
	for range 3 {
		c := exec.CommandContext(t.Context(), "sleep", "60")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	t.Cleanup(func() {
		for _, c := range cmds {
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	})
	got := Descendants(os.Getpid())
	for _, c := range cmds {
		if !slices.Contains(got, c.Process.Pid) {
			t.Errorf("Descendants(%d) = %v, want it to contain %d", os.Getpid(), got, c.Process.Pid)
		}
	}
	if d := Descendants(1 << 30); len(d) != 0 {
		t.Errorf("Descendants of a process that does not exist = %v, want none", d)
	}
	terminate(100*time.Millisecond, nil)
	// The children are zombies until waited for; Descendants skips zombies.
	waitFor(t, "the children to be stopped", func() bool { return len(Descendants(os.Getpid())) == 0 })
}

func TestLookPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/tool", []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/plain", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/nonexistent:"+dir)
	if got, err := lookPath("tool"); err != nil || got != dir+"/tool" {
		t.Errorf("lookPath(tool) = %q, %v; want %q", got, err, dir+"/tool")
	}
	if _, err := lookPath("plain"); err == nil {
		t.Error("lookPath(plain) found a file that is not executable")
	}
	if _, err := lookPath("missing"); err == nil || !strings.Contains(err.Error(), "not found in PATH") {
		t.Errorf("lookPath(missing) error = %v, want not found in PATH", err)
	}
	if got, err := lookPath("./rel/tool"); err != nil || got != "./rel/tool" {
		t.Errorf("lookPath(./rel/tool) = %q, %v; a name with a slash is used as written", got, err)
	}
}

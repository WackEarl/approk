package executor

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runWrapper feeds a raw request to the wrapper script directly.
func runWrapper(t *testing.T, base string, req []byte) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", "../../contrib/approk-wrapper.sh")
	cmd.Env = append(os.Environ(), "APPROK_WRAPPER_BASE="+base, "APPROK_WRAPPER_MAX_BYTES=100")
	cmd.Stdin = bytes.NewReader(req)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		code = ee.ExitCode()
	}
	return string(out), code
}

func TestWrapperRejectsBadRequests(t *testing.T) {
	base := t.TempDir()
	if out, code := runWrapper(t, base, header{mode: "prepare", run: "r1"}.encode()); code != 0 {
		t.Fatalf("prepare: %d %s", code, out)
	}
	os.Symlink("/etc", filepath.Join(base, "r1", "in", "link"))
	cases := map[string][]byte{
		"protocol":   []byte("HELLO\n\n"),
		"run id":     header{mode: "prepare", run: "../x"}.encode(),
		"dot run":    header{mode: "prepare", run: ".."}.encode(),
		"mode":       header{mode: "shell", run: "r1"}.encode(),
		"too large":  header{mode: "put", run: "r1", name: "in/x", body: bytes.Repeat([]byte("x"), 101)}.encode(),
		"put dir":    header{mode: "put", run: "r1", name: "code/x", body: []byte("x")}.encode(),
		"put symlnk": header{mode: "put", run: "r1", name: "in/link", body: []byte("x")}.encode(),
		"short body": []byte("APPROK 1\nmode put\nrun r1\nname in/x\nlength 10\n\nabc"),
		"env name":   header{mode: "run", run: "r1", part: "p.run", lang: "bash", env: map[string]string{"LD_PRELOAD": "x"}, body: []byte("true")}.encode(),
		"language":   header{mode: "run", run: "r1", part: "p.run", lang: "ruby", body: []byte("true")}.encode(),
		"field":      []byte("APPROK 1\nmode prepare\nrun r1\nevil x\nlength 0\n\n"),
	}
	for name, req := range cases {
		out, code := runWrapper(t, base, req)
		if code != 254 || !strings.Contains(out, "approk-wrapper:") {
			t.Errorf("%s: code %d out %q", name, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "x")); err == nil {
		t.Error("path escaped the base directory")
	}
}

// stepRun is a wrapper process that runs in the background.
type stepRun struct {
	cmd  *exec.Cmd
	out  bytes.Buffer
	done chan struct{}
}

// startWrapper starts the wrapper with a request. path is put in front of
// PATH when it is not empty.
func startWrapper(t *testing.T, base, path string, h header) *stepRun {
	t.Helper()
	r := &stepRun{cmd: exec.Command("bash", "../../contrib/approk-wrapper.sh"), done: make(chan struct{})}
	r.cmd.Env = append(os.Environ(), "APPROK_WRAPPER_BASE="+base, "APPROK_WRAPPER_KILL_GRACE=2")
	if path != "" {
		r.cmd.Env = append(r.cmd.Env, "PATH="+path+":"+os.Getenv("PATH"))
	}
	r.cmd.Stdin = bytes.NewReader(h.encode())
	r.cmd.Stdout, r.cmd.Stderr = &r.out, &r.out
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = r.cmd.Wait()
		close(r.done)
	}()
	return r
}

// wait returns the exit code and the output.
func (r *stepRun) wait(t *testing.T) (int, string) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(20 * time.Second):
		_ = r.cmd.Process.Kill()
		t.Fatal("the wrapper did not end")
	}
	return r.cmd.ProcessState.ExitCode(), r.out.String()
}

// waitFor waits until the file is there and has content, and returns it.
func waitFor(t *testing.T, file string) string {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if b, err := os.ReadFile(file); err == nil && len(b) > 0 {
			return strings.TrimSpace(string(b))
		}
	}
	t.Fatalf("%s did not appear", filepath.Base(file))
	return ""
}

// wrapperRun prepares a run and returns the base and the work directory.
func wrapperRun(t *testing.T) (base, wd string) {
	t.Helper()
	base = t.TempDir()
	if out, code := runWrapper(t, base, header{mode: "prepare", run: "r1"}.encode()); code != 0 {
		t.Fatalf("prepare: %d %s", code, out)
	}
	return base, filepath.Join(base, "r1")
}

// noPids fails when a pid file or a mark of a kill is left.
func noPids(t *testing.T, wd string) {
	t.Helper()
	left, err := os.ReadDir(filepath.Join(wd, "pids"))
	if err != nil || len(left) > 0 {
		t.Fatalf("left in pids: %v %v", left, err)
	}
}

// The scripts of the tests write their pid to the file "started" first.
var (
	sleeper  = header{mode: "test", run: "r1", part: "p.test", lang: "bash", body: []byte("echo $$ >\"$APPROK_WORKDIR/started\"\nexec sleep 30\n")}
	quick    = header{mode: "test", run: "r1", part: "p.test", lang: "bash", body: []byte("echo ran\n")}
	killStep = header{mode: "kill", run: "r1", name: "p.test"}
)

// checkKilled checks a step and its kill after both have ended.
func checkKilled(t *testing.T, wd string, step, kill *stepRun) {
	t.Helper()
	if code, out := kill.wait(t); code != 0 {
		t.Fatalf("kill: %d %s", code, out)
	}
	if code, out := step.wait(t); code == 0 {
		t.Fatalf("the killed step ended with 0: %s", out)
	}
	if b, err := os.ReadFile(filepath.Join(wd, "started")); err == nil {
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err == nil && syscall.Kill(pid, 0) == nil {
			t.Fatalf("the script still runs as %d", pid)
		}
	}
	noPids(t, wd)
}

// checkStarts checks that a step starts and ends normally.
func checkStarts(t *testing.T, base string, h header) {
	t.Helper()
	if code, out := startWrapper(t, base, "", h).wait(t); code != 0 || !strings.Contains(out, "ran") {
		t.Fatalf("%s did not start: %d %s", h.part, code, out)
	}
}

// A kill that comes before the pid file is there still stops the step.
func TestWrapperKillBeforePid(t *testing.T) {
	revert := quick
	revert.mode, revert.part = "revert", "p.revert"

	t.Run("before the start", func(t *testing.T) {
		base, wd := wrapperRun(t)
		for range 100 {
			kill := startWrapper(t, base, "", killStep)
			waitFor(t, filepath.Join(wd, "pids", "p.test.kill"))
			if out, _ := runWrapper(t, base, header{mode: "status", run: "r1"}.encode()); strings.TrimSpace(out) != "no process running" {
				t.Fatalf("status counts the mark of a kill: %q", out)
			}
			checkKilled(t, wd, startWrapper(t, base, "", sleeper), kill)
			if _, err := os.Stat(filepath.Join(wd, "started")); err == nil {
				t.Fatal("the script started after the kill")
			}
		}
		checkStarts(t, base, revert)
	})
	t.Run("during the start", func(t *testing.T) {
		base, wd := wrapperRun(t)
		for i := range 100 {
			_ = os.Remove(filepath.Join(wd, "started"))
			step := startWrapper(t, base, "", sleeper)
			time.Sleep(time.Duration(i) * 300 * time.Microsecond)
			checkKilled(t, wd, step, startWrapper(t, base, "", killStep))
		}
		checkStarts(t, base, revert)
	})
	// The wrapper stands still from the moment it has started the session:
	// the pid file must be there when the script runs.
	t.Run("pid file before the script", func(t *testing.T) {
		base, wd := wrapperRun(t)
		setsid, err := exec.LookPath("setsid")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		shim := "#!/bin/bash\nkill -STOP \"$PPID\"\nexec " + setsid + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "setsid"), []byte(shim), 0o700); err != nil {
			t.Fatal(err)
		}
		step := startWrapper(t, base, bin, sleeper)
		defer func() { _ = step.cmd.Process.Signal(syscall.SIGCONT) }()
		pid, err := strconv.Atoi(waitFor(t, filepath.Join(wd, "started")))
		if err != nil {
			t.Fatal(err)
		}
		group, err := syscall.Getpgid(pid)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = syscall.Kill(-group, syscall.SIGKILL) }()
		b, err := os.ReadFile(filepath.Join(wd, "pids", "p.test.pid"))
		if err != nil || strings.TrimSpace(string(b)) != strconv.Itoa(group) {
			t.Fatalf("pid file %q (%v) while the script runs in group %d", b, err, group)
		}
		if err := step.cmd.Process.Signal(syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		checkKilled(t, wd, step, startWrapper(t, base, "", killStep))
	})
	t.Run("symlinks", func(t *testing.T) {
		base, wd := wrapperRun(t)
		target := filepath.Join(base, "target")
		for file, h := range map[string]header{"p.test.kill": killStep, "p.test.kill.tmp": killStep, "p.test.pid.tmp": quick} {
			link := filepath.Join(wd, "pids", file)
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if code, out := startWrapper(t, base, "", h).wait(t); code != 254 || !strings.Contains(out, "symlink refused") {
				t.Errorf("%s: %d %s", file, code, out)
			}
			_ = os.Remove(link)
		}
		if _, err := os.Stat(target); err == nil {
			t.Error("written through a symlink")
		}
	})
}

// Every attempt of a test has the same name: a kill stops one attempt, not
// the next.
func TestWrapperRetryAfterKill(t *testing.T) {
	t.Run("during the run", func(t *testing.T) {
		base, wd := wrapperRun(t)
		step := startWrapper(t, base, "", sleeper)
		waitFor(t, filepath.Join(wd, "started"))
		checkKilled(t, wd, step, startWrapper(t, base, "", killStep))
		checkStarts(t, base, quick)
	})
	t.Run("before the start", func(t *testing.T) {
		base, wd := wrapperRun(t)
		kill := startWrapper(t, base, "", killStep)
		waitFor(t, filepath.Join(wd, "pids", "p.test.kill"))
		checkKilled(t, wd, startWrapper(t, base, "", sleeper), kill)
		checkStarts(t, base, quick)
	})
	// The kill cannot know whether the step is over or still to come, so it
	// waits for a while and then says that it did not stop anything.
	t.Run("after the end", func(t *testing.T) {
		base, wd := wrapperRun(t)
		checkStarts(t, base, quick)
		if code, out := startWrapper(t, base, "", killStep).wait(t); code != 254 || !strings.Contains(out, "nothing to kill") {
			t.Fatalf("kill: %d %s", code, out)
		}
		noPids(t, wd)
		checkStarts(t, base, quick)
	})
	// The kill itself was killed, or the target restarted.
	t.Run("mark of a dead kill", func(t *testing.T) {
		base, wd := wrapperRun(t)
		kill := startWrapper(t, base, "", killStep)
		waitFor(t, filepath.Join(wd, "pids", "p.test.kill"))
		_ = kill.cmd.Process.Kill()
		<-kill.done
		if _, err := os.Stat(filepath.Join(wd, "pids", "p.test.kill")); err != nil {
			t.Fatal(err)
		}
		checkStarts(t, base, quick)
		noPids(t, wd)
	})
}

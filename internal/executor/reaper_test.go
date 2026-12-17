package executor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/sandbox"
)

// alive reports whether pid exists and is not a zombie.
func running(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	b, err := readProcStat(pid)
	return err == nil && !strings.Contains(b, ") Z ")
}

func readProcStat(pid int) (string, error) {
	b, err := readFileString("/proc/" + strconv.Itoa(pid) + "/stat")
	return b, err
}

// Regression (S3): a process that leaves the process group with setsid
// must not survive the end of its part, neither after a normal exit nor
// after a timeout.
func TestDetachedProcessesDieWithThePart(t *testing.T) {
	daemon := `setsid sh -c 'echo $$ > "$APPROK_OUT/daemon"; trap "" TERM; exec sleep 300' </dev/null >/dev/null 2>&1 &
for i in $(seq 50); do [ -s "$APPROK_OUT/daemon" ] && break; sleep 0.05; done
`
	cases := map[string]struct {
		code    string
		timeout time.Duration
		so      SandboxOptions
	}{
		"normal exit": {daemon + "echo done", 20 * time.Second, SandboxOptions{}},
		"timeout":     {daemon + "sleep 300", time.Second, SandboxOptions{}},
	}
	if os.Geteuid() == 0 { // CI runs this with sudo: the supervisor then runs as the script user
		so := SandboxOptions{RunAs: sandbox.RunAs{UID: sandbox.DefaultUID, GID: sandbox.DefaultGID, Set: true}, Helper: copyHelper(t)}
		cases["separate user, normal exit"] = struct {
			code    string
			timeout time.Duration
			so      SandboxOptions
		}{daemon + "echo done", 20 * time.Second, so}
		cases["separate user, timeout"] = struct {
			code    string
			timeout time.Duration
			so      SandboxOptions
		}{daemon + "sleep 300", time.Second, so}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			needLandlockUnlessRunAs(t, c.so)
			b := newSbox(t, config.Executor{Sandbox: "workdir"}, c.so)
			var out syncBuf
			start := time.Now()
			_, err := b.s.Exec(context.Background(), ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: c.code, Timeout: c.timeout}, &out)
			if err != nil {
				t.Fatalf("%v %q", err, out.String())
			}
			v, err := b.s.Get(context.Background(), "out/daemon", 32)
			if err != nil {
				t.Fatalf("daemon pid: %v (%q)", err, out.String())
			}
			pid, _ := strconv.Atoi(strings.TrimSpace(string(v)))
			if pid <= 1 {
				t.Fatalf("pid %q", v)
			}
			if running(pid) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("detached process %d survived the part (%s)", pid, time.Since(start))
			}
		})
	}
}

func TestScriptsGetResourceLimits(t *testing.T) {
	sandbox.RequireLandlock(t)
	b := newSbox(t, config.Executor{Sandbox: "workdir"}, SandboxOptions{Limits: sandboxLimits(0, 64, 1)})
	_, out, err := b.run(`ulimit -n; ulimit -Hn; ulimit -f; head -c 2097152 /dev/zero > "$APPROK_OUT/big" 2>/dev/null || echo TOO-BIG; echo finished`, nil)
	if err != nil || !strings.Contains(out, "finished") {
		t.Fatalf("%v %q", err, out)
	}
	lines := strings.Fields(out)
	if len(lines) < 3 || lines[0] != "64" || lines[1] != "64" || lines[2] != "1024" || !strings.Contains(out, "TOO-BIG") {
		t.Fatalf("limits not applied: %q", out)
	}
}

func readFileString(p string) (string, error) {
	b, err := osReadFile(p)
	return string(b), err
}

var osReadFile = os.ReadFile

func sandboxLimits(nproc, nofile, fsizeMB int) sandbox.Limits {
	return sandbox.Limits{Processes: nproc, OpenFiles: nofile, FileSizeMB: fsizeMB}
}

// N2: a leftover descendant that ignores SIGTERM must not delay the end
// of a script that already finished, and must not turn it into a timeout
// when the part deadline lies within the kill grace.
func TestCleanupAfterScriptExitIsPrompt(t *testing.T) {
	sandbox.RequireLandlock(t)
	daemon := `setsid sh -c 'echo $$ > "$APPROK_OUT/daemon"; trap "" TERM; exec sleep 300' </dev/null >/dev/null 2>&1 &
for i in $(seq 50); do [ -s "$APPROK_OUT/daemon" ] && break; sleep 0.05; done
`
	for name, timeout := range map[string]time.Duration{"no deadline": 20 * time.Second, "deadline within kill grace": 3500 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			// kill_grace 5 s: the helper processes exit about 1 s late under
			// the race detector, so the bound below leaves room for that.
			b := newSboxGrace(t, config.Executor{Sandbox: "workdir"}, SandboxOptions{}, 5*time.Second)
			var out syncBuf
			start := time.Now()
			res, err := b.s.Exec(context.Background(), ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: daemon + "echo finished", Timeout: timeout}, &out)
			took := time.Since(start)
			if err != nil {
				t.Fatalf("%v %q", err, out.String())
			}
			if res.TimedOut || res.ExitCode != 0 {
				t.Errorf("timed out=%v exit=%d, want the script's own exit 0 (%s)", res.TimedOut, res.ExitCode, took)
			}
			if took > 3*time.Second {
				t.Errorf("cleanup after the script exit took %s", took)
			}
			if v, err := b.s.Get(context.Background(), "out/daemon", 32); err == nil {
				if pid, _ := strconv.Atoi(strings.TrimSpace(string(v))); pid > 1 && running(pid) {
					syscall.Kill(pid, syscall.SIGKILL)
					t.Errorf("detached process %d survived", pid)
				}
			}
		})
	}
}

// A script that runs past its deadline is still a timeout, even if it
// ignores SIGTERM.
func TestDeadlineStillTimesOutRunningScript(t *testing.T) {
	sandbox.RequireLandlock(t)
	b := newSbox(t, config.Executor{Sandbox: "workdir"}, SandboxOptions{})
	var out syncBuf
	res, err := b.s.Exec(context.Background(), ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: `trap "" TERM; sleep 300`, Timeout: 500 * time.Millisecond}, &out)
	if err != nil || !res.TimedOut {
		t.Fatalf("timed out=%v err=%v", res.TimedOut, err)
	}
}

func newSboxGrace(t *testing.T, cfg config.Executor, so SandboxOptions, g time.Duration) *sbox {
	t.Helper()
	root := publicDir(t)
	cfg.Type = "script"
	ex, err := New("local", cfg, Options{DataDir: filepath.Join(root, "data"), KillGrace: g, Sandbox: so})
	if err != nil {
		t.Fatal(err)
	}
	s, err := ex.Prepare(context.Background(), "01SANDBOX"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background(), true) })
	return &sbox{t: t, root: root, s: s}
}

// killSupervisorScript starts a detached process (own session, ignores
// TERM) and then tries to kill its parent, the sandbox supervisor.
const killSupervisorScript = `setsid sh -c 'echo $$ > "$APPROK_OUT/daemon"; trap "" TERM; exec sleep 300' </dev/null >/dev/null 2>&1 &
for i in $(seq 50); do [ -s "$APPROK_OUT/daemon" ] && break; sleep 0.05; done
kill -KILL $PPID 2>/dev/null && echo KILLED-SUPERVISOR
echo after-kill
`

func detachedPID(t *testing.T, s Session) int {
	t.Helper()
	v, err := s.Get(context.Background(), "out/daemon", 32)
	if err != nil {
		t.Fatalf("daemon pid: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(v)))
	if pid <= 1 {
		t.Fatalf("daemon pid %q", v)
	}
	return pid
}

// R1: with a separate script user the supervisor runs as another user, so
// a script cannot signal it at any Landlock ABI. It stays alive and stops
// the detached process when the run ends.
func TestScriptCannotKillSupervisor(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to run the script as a separate user; CI runs this test with sudo")
	}
	for _, abi := range []string{"0", "3"} {
		t.Run("abi "+abi, func(t *testing.T) {
			t.Setenv(sandbox.TestABIEnv, abi)
			so := SandboxOptions{RunAs: sandbox.RunAs{UID: sandbox.DefaultUID, GID: sandbox.DefaultGID, Set: true}, Helper: copyHelper(t)}
			b := newSbox(t, config.Executor{Sandbox: "workdir"}, so)
			res, out, err := b.run(killSupervisorScript, nil)
			if err != nil || res.ExitCode != 0 || strings.Contains(out, "KILLED-SUPERVISOR") || !strings.Contains(out, "after-kill") {
				t.Fatalf("exit %d err %v: %q", res.ExitCode, err, out)
			}
			pid := detachedPID(t, b.s)
			for i := 0; i < 50 && running(pid); i++ {
				time.Sleep(20 * time.Millisecond)
			}
			if running(pid) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("detached process %d survived the run", pid)
			}
		})
	}
}

// R1, defense in depth: without a separate user a script below ABI 6 can
// still kill the supervisor. The run must then fail (never report success)
// and approk stops what is left in the process group.
func TestSupervisorLostFailsTheRun(t *testing.T) {
	t.Setenv(sandbox.TestABIEnv, "3")
	sandbox.RequireLandlockABI(t, 3) // the kernel must really offer what the variable pretends
	b := newSbox(t, config.Executor{Sandbox: "workdir"}, SandboxOptions{Helper: copyHelper(t)})
	res, _, err := b.run(`sleep 300 & echo $! > "$APPROK_OUT/plain"
kill -KILL $PPID
sleep 0.2
exit 0
`, nil)
	if err == nil || res.OK() {
		t.Fatalf("the run reports success after the supervisor was killed: exit %d err %v", res.ExitCode, err)
	}
	v, rerr := b.s.Get(context.Background(), "out/plain", 32)
	if rerr != nil {
		t.Fatal(rerr)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(v)))
	for i := 0; i < 50 && pid > 1 && running(pid); i++ {
		time.Sleep(20 * time.Millisecond) // SIGKILL is delivered asynchronously
	}
	if pid > 1 && running(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("process %d of the process group survived", pid)
	}
}

// R1: sandbox.required refuses scripts that share the supervisor's user
// when Landlock cannot scope signals, before the script starts.
func TestRequiredRefusesUnscopedSignals(t *testing.T) {
	t.Setenv(sandbox.TestABIEnv, "3")
	sandbox.RequireLandlockABI(t, 3) // the kernel must really offer what the variable pretends
	b := newSbox(t, config.Executor{Sandbox: "workdir"}, SandboxOptions{Required: true, Helper: copyHelper(t)})
	marker := filepath.Join(b.root, "marker")
	_, _, err := b.run(`touch "$MARKER"`, map[string]string{"MARKER": marker})
	if err == nil || !strings.Contains(err.Error(), "sandbox refused") || !strings.Contains(err.Error(), "cannot scope signals") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the script ran although the sandbox refused")
	}
}

// Regression: approk's shutdown budget for stopping runs is 3 s, shorter than
// kill_grace (10 s by default). A script that ignores SIGTERM, and a process it
// moved out of its process group, must be gone within that budget: nothing
// may outlive approk.
func TestShutdownCancelKillsDetachedProcessesQuickly(t *testing.T) {
	daemon := `setsid sh -c 'echo $$ > "$APPROK_OUT/daemon"; trap "" TERM; exec sleep 300' </dev/null >/dev/null 2>&1 &
trap "" TERM
sleep 300
`
	cases := map[string]SandboxOptions{"approk's own user": {}}
	if os.Geteuid() == 0 { // CI runs this with sudo: the supervisor then runs as the script user
		cases["separate user"] = SandboxOptions{RunAs: sandbox.RunAs{UID: sandbox.DefaultUID, GID: sandbox.DefaultGID, Set: true}, Helper: copyHelper(t)}
	}
	for name, so := range cases {
		t.Run(name, func(t *testing.T) {
			needLandlockUnlessRunAs(t, so)
			b := newSboxGrace(t, config.Executor{Sandbox: "workdir"}, so, 10*time.Second)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			go func() {
				for range 200 { // the stop comes once the detached process runs
					if _, err := b.s.Get(context.Background(), "out/daemon", 32); err == nil {
						break
					}
					time.Sleep(25 * time.Millisecond)
				}
				cancel(ErrShutdown)
			}()
			var out syncBuf
			start := time.Now()
			res, err := b.s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: daemon, Timeout: time.Minute}, &out)
			took := time.Since(start)
			if err != nil || !res.Canceled {
				t.Fatalf("Exec after shutdown: canceled=%v err=%v (%q)", res.Canceled, err, out.String())
			}
			pid := detachedPID(t, b.s)
			if running(pid) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("detached process %d survived the shutdown", pid)
			}
			if took > 2500*time.Millisecond {
				t.Errorf("Exec took %s after shutdown, want well under the 3 s engine budget", took)
			}
		})
	}
}

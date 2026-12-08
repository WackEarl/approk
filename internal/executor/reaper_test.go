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

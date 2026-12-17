package executor

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/sandbox"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

const grace = time.Second

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// executors returns every executor under test, keyed by name.
func executors(t *testing.T) map[string]Executor {
	t.Helper()
	out := map[string]Executor{}
	sc, err := New("local", config.Executor{Type: "script"}, Options{DataDir: t.TempDir(), KillGrace: grace})
	if err != nil {
		t.Fatal(err)
	}
	out["script"] = sc
	if ex := startSSH(t); ex != nil {
		out["ssh"] = ex
	}
	return out
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return
		}
		// Reap if it is our zombie child (script executor).
		var ws syscall.WaitStatus
		syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
		time.Sleep(50 * time.Millisecond)
	}
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if strings.Contains(string(b), ") Z ") {
		return // zombie: already dead
	}
	t.Fatalf("process %d still alive", pid)
}

func TestExecutors(t *testing.T) {
	for name, ex := range executors(t) {
		t.Run(name, func(t *testing.T) {
			if name == "script" {
				sandbox.RequireLandlock(t) // approk refuses scripts that nothing confines
			}
			suite(t, ex)
		})
	}
}

func suite(t *testing.T, ex Executor) {
	t.Helper()
	ctx := context.Background()
	run := "01TESTRUN" + strconv.FormatInt(time.Now().UnixNano(), 36)
	s, err := ex.Prepare(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(s.Workdir()) {
		t.Fatalf("workdir %q", s.Workdir())
	}

	t.Run("env, code bytes, outputs and inputs", func(t *testing.T) {
		if err := s.Put(ctx, "in/value", []byte("from-input\n")); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(ctx, "files/tpl.txt", []byte("file-content")); err != nil {
			t.Fatal(err)
		}
		code := "# --- echo ---\nprintf '%s|' \"$APPROK_PARAM_X\" \"$(cat \"$APPROK_IN_VALUE\")\" \"$(cat \"$APPROK_WORKDIR/files/tpl.txt\")\"\necho 'quote \" $ `x`'\necho out-value > \"$APPROK_OUT/result\"\nexit 3\n"
		var log syncBuf
		res, err := s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p1", Language: "bash", Code: code, Timeout: 10 * time.Second,
			Env: map[string]string{"APPROK_PARAM_X": "a b\nc\n", "APPROK_IN_VALUE": s.Workdir() + "/in/value"}}, &log)
		if err != nil {
			t.Fatal(err)
		}
		if res.ExitCode != 3 || res.TimedOut || res.OK() {
			t.Fatalf("result %+v", res)
		}
		want := "a b\nc\n|from-input|file-content|quote \" $ `x`\n"
		if log.String() != want {
			t.Fatalf("log %q, want %q", log.String(), want)
		}
		out, err := s.Get(ctx, "out/result", 1024)
		if err != nil || string(out) != "out-value\n" {
			t.Fatalf("get %q %v", out, err)
		}
		if _, err := s.Get(ctx, "out/result", 3); err == nil {
			t.Fatal("size limit not enforced")
		}
	})

	t.Run("python and sh", func(t *testing.T) {
		for lang, code := range map[string]string{"python": "import os\nprint(os.environ['APPROK_PART_X'])\n", "sh": "echo $APPROK_PART_X\n"} {
			if lang == "python" {
				if _, err := exec.LookPath("python3"); err != nil {
					continue
				}
			}
			var log syncBuf
			res, err := s.Exec(ctx, ExecRequest{Mode: ModeTest, Part: "p2", Language: lang, Code: code, Env: map[string]string{"APPROK_PART_X": lang}, Timeout: 10 * time.Second}, &log)
			if err != nil || !res.OK() || strings.TrimSpace(log.String()) != lang {
				t.Fatalf("%s: %+v %v %q", lang, res, err, log.String())
			}
		}
	})

	t.Run("invalid names are refused", func(t *testing.T) {
		for _, n := range []string{"../x", "in/../x", "code/x", "in/.hidden", "out/x"} {
			if err := s.Put(ctx, n, []byte("x")); err == nil {
				t.Errorf("put %q accepted", n)
			}
		}
		if _, err := s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "../x", Language: "bash", Code: "true"}, &syncBuf{}); err == nil {
			t.Error("bad part accepted")
		}
		if _, err := s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: "true", Env: map[string]string{"bad-name": "x"}}, &syncBuf{}); err == nil {
			t.Error("bad env accepted")
		}
	})

	t.Run("timeout kills the whole process group", func(t *testing.T) {
		code := "sleep 300 &\necho $! > \"$APPROK_OUT/child\"\necho started\nwait\n"
		var log syncBuf
		start := time.Now()
		res, err := s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "slow", Language: "bash", Code: code, Timeout: 700 * time.Millisecond}, &log)
		if err != nil {
			t.Fatal(err)
		}
		if !res.TimedOut || res.OK() {
			t.Fatalf("result %+v", res)
		}
		if time.Since(start) > 8*time.Second {
			t.Fatalf("took %s", time.Since(start))
		}
		b, err := s.Get(ctx, "out/child", 64)
		if err != nil {
			t.Fatal(err)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		waitGone(t, pid)
	})

	t.Run("cancel escalates to SIGKILL and leaves no process", func(t *testing.T) {
		code := "trap '' TERM\nsleep 300 &\necho $! > \"$APPROK_OUT/stubborn\"\nwhile :; do sleep 0.1; done\n"
		cctx, cancel := context.WithCancel(ctx)
		var log syncBuf
		type r struct {
			res ExecResult
			err error
		}
		done := make(chan r, 1)
		go func() {
			res, err := s.Exec(cctx, ExecRequest{Mode: ModeRun, Part: "stubborn", Language: "bash", Code: code, Timeout: time.Minute}, &log)
			done <- r{res, err}
		}()
		// Wait until status reports the process and the script itself is
		// ready. The pid file behind status only shows that the executor
		// started the process, not that the script ran its first lines. The
		// script writes out/stubborn after it ignores SIGTERM and has started
		// its child, so that file is the ready marker. Canceling earlier can kill
		// the script before it ignores SIGTERM or before it writes the file.
		deadline := time.Now().Add(5 * time.Second)
		var b []byte
		for {
			running, detail, err := ex.Status(ctx, run)
			if err != nil {
				t.Fatal(err)
			}
			b, err = s.Get(ctx, "out/stubborn", 64)
			child, perr := strconv.Atoi(strings.TrimSpace(string(b)))
			if running && strings.Contains(detail, "stubborn") && err == nil && perr == nil && child > 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("script never became ready: status %q, out/stubborn %q (%v)", detail, b, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, err := os.Stat(filepath.Join(s.Workdir(), "pids", "stubborn.run.pid")); err != nil {
			t.Fatalf("pid file: %v", err)
		}
		cancel()
		got := <-done
		if got.err != nil || !got.res.Canceled || got.res.OK() {
			t.Fatalf("%+v %v", got.res, got.err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		waitGone(t, pid)
		running, detail, err := ex.Status(ctx, run)
		if err != nil || running {
			t.Fatalf("still running: %q %v", detail, err)
		}
	})

	t.Run("close removes the work directory", func(t *testing.T) {
		wd := s.Workdir()
		if err := s.Close(ctx, true); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(wd); !os.IsNotExist(err) {
			t.Fatalf("work dir still there: %v", err)
		}
	})
}

// startSSH starts a throwaway sshd on 127.0.0.1 whose only allowed command
// is the reference wrapper. It returns nil (test skipped) without sshd.
func startSSH(t *testing.T) Executor {
	t.Helper()
	wrapper, _ := filepath.Abs("../../contrib/approk-wrapper.sh")
	h := startSSHD(t, func(base string) string {
		return fmt.Sprintf("APPROK_WRAPPER_BASE=%s APPROK_WRAPPER_KILL_GRACE=1 %s", base, wrapper)
	})
	if h == nil {
		return nil
	}
	ex := h.executor(t, h.port, grace)
	if _, _, err := ex.Status(context.Background(), "probe"); err != nil {
		t.Fatalf("wrapper status: %v", err)
	}

	// Host key checking is mandatory: a wrong known_hosts entry must fail.
	other, _ := os.ReadFile(filepath.Join(h.dir, "client.pub"))
	ok, _, _, _, _ := ssh.ParseAuthorizedKey(other)
	os.WriteFile(filepath.Join(h.dir, "known_hosts_bad"), []byte(knownhosts.Line([]string{knownhosts.Normalize(h.addr(h.port))}, ok)+"\n"), 0o600)
	bad := h.ecfg
	bad.KnownHosts = filepath.Join(h.dir, "known_hosts_bad")
	badEx, err := New("bad", bad, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := badEx.Prepare(context.Background(), "x"); err == nil {
		t.Fatal("connection with mismatching host key succeeded")
	}
	return ex
}

// sshdHarness is a throwaway sshd on 127.0.0.1 with one forced command.
type sshdHarness struct {
	dir     string
	port    int
	hostKey ssh.PublicKey
	ecfg    config.Executor
}

func (h *sshdHarness) addr(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }

// executor returns an ssh executor that connects to port (the sshd itself
// or a proxy in front of it) and waits until a status call works.
func (h *sshdHarness) executor(t *testing.T, port int, killGrace time.Duration) Executor {
	t.Helper()
	kh := filepath.Join(h.dir, fmt.Sprintf("known_hosts_%d", port))
	os.WriteFile(kh, []byte(knownhosts.Line([]string{knownhosts.Normalize(h.addr(port))}, h.hostKey)+"\n"), 0o600)
	ecfg := h.ecfg
	ecfg.Port, ecfg.KnownHosts = port, kh
	ex, err := New("test-ssh", ecfg, Options{KillGrace: killGrace})
	if err != nil {
		t.Fatal(err)
	}
	return ex
}

// startSSHD starts sshd with the forced command returned by forced (given
// a private base directory). It returns nil (test skipped) without sshd.
func startSSHD(t *testing.T, forced func(base string) string) *sshdHarness {
	t.Helper()
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		if _, err2 := os.Stat("/usr/sbin/sshd"); err2 == nil {
			sshd = "/usr/sbin/sshd"
		} else if os.Getenv("APPROK_REQUIRE_SSHD") != "" {
			t.Fatal("sshd required but not found")
		} else {
			t.Log("sshd not found, skipping ssh executor tests")
			return nil
		}
	}
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	os.Mkdir(base, 0o700)
	for _, k := range []string{"host", "client"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, k)).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen: %v %s", err, out)
		}
	}
	pub, _ := os.ReadFile(filepath.Join(dir, "client.pub"))
	line := fmt.Sprintf(`command="%s",no-pty,no-port-forwarding %s`, forced(base), pub)
	os.WriteFile(filepath.Join(dir, "authorized_keys"), []byte(line), 0o600)

	port, err := netListen()
	if err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("Port %d\nListenAddress 127.0.0.1\nHostKey %s/host\nAuthorizedKeysFile %s/authorized_keys\nPidFile %s/sshd.pid\nStrictModes no\nUsePAM no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nLogLevel ERROR\n", port, dir, dir, dir)
	os.WriteFile(filepath.Join(dir, "sshd_config"), []byte(cfg), 0o600)
	cmd := exec.Command(sshd, "-D", "-e", "-f", filepath.Join(dir, "sshd_config"))
	var stderr syncBuf
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	hostPub, _ := os.ReadFile(filepath.Join(dir, "host.pub"))
	hk, _, _, _, err := ssh.ParseAuthorizedKey(hostPub)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := user.Current()
	h := &sshdHarness{dir: dir, port: port, hostKey: hk, ecfg: config.Executor{Type: "ssh", Host: "127.0.0.1", User: u.Username,
		KeyFile: filepath.Join(dir, "client"), Wrapper: "approk-wrapper"}}
	// Wait for sshd to accept connections (any answer of the forced
	// command, even a failing one, means the login works).
	cc := &ssh.ClientConfig{User: u.Username, HostKeyCallback: ssh.FixedHostKey(hk), Timeout: time.Second}
	key, _ := os.ReadFile(filepath.Join(dir, "client"))
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cc.Auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := ssh.Dial("tcp", h.addr(port), cc)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sshd did not come up: %v\n%s", err, stderr.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	return h
}

// A relative data directory must not break the script executor: the code file
// path must not be resolved a second time relative to the working directory.
func TestScriptExecutorWithRelativeDataDir(t *testing.T) {
	sandbox.RequireLandlock(t)
	t.Chdir(t.TempDir())
	ex, err := New("local", config.Executor{Type: "script"}, Options{DataDir: "data", KillGrace: grace})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := ex.Prepare(ctx, "01RELATIVE")
	if err != nil {
		t.Fatal(err)
	}
	var log syncBuf
	res, err := s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p1", Language: "bash", Code: "echo hello\n", Timeout: 10 * time.Second}, &log)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() || strings.TrimSpace(log.String()) != "hello" {
		t.Fatalf("result %+v log %q", res, log.String())
	}
	if !filepath.IsAbs(s.Workdir()) {
		t.Fatalf("workdir %q is not absolute", s.Workdir())
	}
}

// A target that accepts the TCP connection but never speaks SSH must not hang
// the run: the handshake is bound by the connect timeout.
func TestSSHHandshakeTimeout(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Close() // never answers
		}
	}()
	dir := t.TempDir()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "key")
	os.WriteFile(keyFile, pem.EncodeToMemory(blk), 0o600)
	khFile := filepath.Join(dir, "known_hosts")
	os.WriteFile(khFile, nil, 0o600)
	port := l.Addr().(*net.TCPAddr).Port
	ex, err := New("silent", config.Executor{Type: "ssh", Host: "127.0.0.1", Port: port, User: "u", KeyFile: keyFile,
		KnownHosts: khFile, Wrapper: "w", ConnectTimeout: config.Duration(300 * time.Millisecond)}, Options{KillGrace: grace})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := ex.Prepare(context.Background(), "01SILENT"); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("handshake with a silent target succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handshake did not time out")
	}
}

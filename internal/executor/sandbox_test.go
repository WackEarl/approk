package executor

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/sandbox"
)

// publicDir returns a fresh directory below the system temp dir that other
// users can traverse (t.TempDir sits in a private parent).
func publicDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "approk-sandbox-test-") //nolint:usetesting // not t.TempDir: its parent is private, and other users must be able to traverse this one
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func needLandlock(t *testing.T, minABI int) int {
	t.Helper()
	return sandbox.RequireLandlockABI(t, minABI)
}

// needLandlockUnlessRunAs is for a test that runs a script as so: only a
// separate script user (needs root) lets approk run it without Landlock.
func needLandlockUnlessRunAs(t *testing.T, so SandboxOptions) {
	t.Helper()
	if !so.RunAs.Set {
		sandbox.RequireLandlock(t)
	}
}

type sbox struct {
	t    *testing.T
	root string
	s    Session
}

func newSbox(t *testing.T, cfg config.Executor, so SandboxOptions) *sbox {
	t.Helper()
	root := publicDir(t)
	cfg.Type = "script"
	ex, err := New("local", cfg, Options{DataDir: filepath.Join(root, "data"), KillGrace: grace, Sandbox: so})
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

func (b *sbox) run(code string, env map[string]string) (ExecResult, string, error) {
	b.t.Helper()
	var out syncBuf
	res, err := b.s.Exec(context.Background(), ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: code, Env: env, Timeout: 20 * time.Second}, &out)
	return res, out.String(), err
}

// secretScript tries to read a protected file and the environment of the
// approk process (the parent of the script).
const secretScript = `
cat "$SECRET_FILE" 2>/dev/null && echo LEAK-FILE
tr '\0' '\n' 2>/dev/null </proc/$PPID/environ | grep -q '^APPROK_TEST_PARENT_SECRET=' && echo LEAK-ENV
echo finished
`

// secretFixture writes a private file like the secret key or an SSH key
// and puts a marker into the environment of the test process (approk).
func secretFixture(t *testing.T, root string) map[string]string {
	t.Helper()
	keys := filepath.Join(root, "config")
	os.Mkdir(keys, 0o755)
	f := filepath.Join(keys, "secret.key")
	if err := os.WriteFile(f, []byte("top-secret-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPROK_TEST_PARENT_SECRET", "parent-secret")
	return map[string]string{"SECRET_FILE": f}
}

// Regression: a script must not read approk's secret key or the process
// environment of approk. The control case without a sandbox proves that
// the check sees the leak.
func TestLandlockHidesSecrets(t *testing.T) {
	needLandlock(t, 1)
	cases := []struct {
		profile string
		leak    bool
	}{{"none", true}, {"workdir", false}, {"readonly", false}}
	for _, c := range cases {
		t.Run(c.profile, func(t *testing.T) {
			// profile none runs only with allow_unconfined when there is no separate user
			b := newSbox(t, config.Executor{Sandbox: c.profile}, SandboxOptions{AllowUnconfined: c.profile == "none"})
			env := secretFixture(t, b.root)
			res, out, err := b.run(secretScript, env)
			if err != nil || !strings.Contains(out, "finished") {
				t.Fatalf("script did not run: %v %q", err, out)
			}
			leaked := strings.Contains(out, "LEAK-FILE") || strings.Contains(out, "LEAK-ENV") || strings.Contains(out, "top-secret-key")
			if leaked != c.leak {
				t.Fatalf("leak %v, want %v: %q (sandbox: %s)", leaked, c.leak, out, res.Sandbox)
			}
			if c.profile != "none" && !strings.Contains(res.Sandbox, "files enforced") {
				t.Fatalf("summary: %q", res.Sandbox)
			}
		})
	}
}

func TestLandlockProfilesLimitWrites(t *testing.T) {
	needLandlock(t, 1)
	code := `
echo x > "$OUTSIDE/escape" 2>/dev/null && echo WROTE-OUTSIDE
echo x > "$EXTRA/granted" 2>/dev/null && echo WROTE-WRITE-PATH
echo x > "$APPROK_WORKDIR/root-file" 2>/dev/null && echo WROTE-WORKDIR
echo x > "$APPROK_WORKDIR/in/x" 2>/dev/null && echo WROTE-IN
mv "$APPROK_WORKDIR/out" "$APPROK_WORKDIR/moved" 2>/dev/null && echo MOVED-OUT
echo x > "$APPROK_OUT/result" && echo WROTE-OUT
t=$(mktemp) && echo WROTE-TMP:$t
echo finished
`
	// Both profiles keep the work directory itself, in/ and code/
	// read-only; only workdir grants sandbox.write_paths.
	for profile, wantWritePath := range map[string]bool{"workdir": true, "readonly": false} {
		t.Run(profile, func(t *testing.T) {
			root := publicDir(t)
			extra := filepath.Join(root, "extra")
			os.Mkdir(extra, 0o777)
			b := newSbox(t, config.Executor{Sandbox: profile}, SandboxOptions{WritePaths: []string{extra}})
			outside := filepath.Join(b.root, "outside")
			os.Mkdir(outside, 0o777)
			_, out, err := b.run(code, map[string]string{"OUTSIDE": outside, "EXTRA": extra})
			if err != nil || !strings.Contains(out, "finished") {
				t.Fatalf("%v %q", err, out)
			}
			for _, bad := range []string{"WROTE-OUTSIDE", "WROTE-WORKDIR", "WROTE-IN", "MOVED-OUT"} {
				if strings.Contains(out, bad) {
					t.Fatalf("%s: %q", bad, out)
				}
			}
			if strings.Contains(out, "WROTE-WRITE-PATH") != wantWritePath {
				t.Fatalf("write_paths: %q", out)
			}
			if !strings.Contains(out, "WROTE-OUT") || !strings.Contains(out, "WROTE-TMP:"+b.s.Workdir()+"/tmp/") {
				t.Fatalf("out/ and tmp/ must stay writable: %q", out)
			}
			if v, err := b.s.Get(context.Background(), "out/result", 64); err != nil || string(v) != "x\n" {
				t.Fatalf("output: %q %v", v, err)
			}
		})
	}
}

func TestLandlockNetwork(t *testing.T) {
	abi := needLandlock(t, 1)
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
			c.Close()
		}
	}()
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	code := `(exec 3<>/dev/tcp/127.0.0.1/` + port + `) 2>/dev/null && echo CONNECTED || echo BLOCKED`
	for _, network := range []string{"allow", "deny"} {
		t.Run(network, func(t *testing.T) {
			b := newSbox(t, config.Executor{Sandbox: "workdir", Network: network}, SandboxOptions{})
			res, out, err := b.run(code, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := "CONNECTED"
			if network == "deny" && abi >= 4 {
				want = "BLOCKED"
			}
			if !strings.Contains(out, want) {
				t.Fatalf("got %q, want %s (sandbox: %s)", out, want, res.Sandbox)
			}
			if network == "deny" && abi < 4 && !strings.Contains(res.Sandbox, "NOT enforced") {
				t.Fatalf("missing NOT enforced note: %s", res.Sandbox)
			}
		})
	}
}

func TestSandboxWithoutLandlock(t *testing.T) {
	t.Setenv(sandbox.TestABIEnv, "0") // pretend the kernel has no Landlock
	t.Run("nothing confines the script: refused unless allowed", func(t *testing.T) {
		b := newSbox(t, config.Executor{}, SandboxOptions{})
		marker := filepath.Join(b.root, "marker")
		res, _, err := b.run(`touch "$MARKER"`, map[string]string{"MARKER": marker})
		if err == nil || !strings.Contains(err.Error(), "sandbox refused") || !strings.Contains(err.Error(), "sandbox.allow_unconfined") {
			t.Fatalf("err %v", err)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the script ran although nothing confines it")
		}
		if !strings.Contains(res.Sandbox, "refused") {
			t.Fatalf("summary: %q", res.Sandbox)
		}
	})
	t.Run("allow_unconfined runs and says so", func(t *testing.T) {
		b := newSbox(t, config.Executor{}, SandboxOptions{AllowUnconfined: true})
		res, out, err := b.run("echo ran", nil)
		if err != nil || !res.OK() || !strings.Contains(out, "ran") {
			t.Fatalf("%v %+v %q", err, res, out)
		}
		if !strings.Contains(res.Sandbox, "NOT enforced") {
			t.Fatalf("summary: %q", res.Sandbox)
		}
	})
	// Without Landlock nothing else stops a script from gaining privileges through a setuid
	// program, so the second stage forbids it (Landlock sets this flag itself).
	t.Run("a script cannot gain privileges", func(t *testing.T) {
		b := newSbox(t, config.Executor{}, SandboxOptions{AllowUnconfined: true})
		_, out, err := b.run(`grep '^NoNewPrivs:' /proc/self/status`, nil)
		if err != nil || !strings.Contains(out, "NoNewPrivs:\t1") {
			t.Fatalf("%v %q", err, out)
		}
	})
	t.Run("required refuses", func(t *testing.T) {
		b := newSbox(t, config.Executor{}, SandboxOptions{Required: true})
		marker := filepath.Join(b.root, "marker")
		res, _, err := b.run(`touch "$MARKER"`, map[string]string{"MARKER": marker})
		if err == nil || !strings.Contains(err.Error(), "sandbox refused") || !strings.Contains(err.Error(), "not available") {
			t.Fatalf("err %v", err)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the script ran although the sandbox refused")
		}
		if !strings.Contains(res.Sandbox, "refused") {
			t.Fatalf("summary: %q", res.Sandbox)
		}
	})
	t.Run("profile none needs no Landlock", func(t *testing.T) {
		b := newSbox(t, config.Executor{Sandbox: "none"}, SandboxOptions{Required: true, AllowUnconfined: true})
		if res, _, err := b.run("true", nil); err != nil || !res.OK() {
			t.Fatal(err, res)
		}
	})
}

// Regression for the separate user, without Landlock: the script user
// cannot read a root-owned 0600 key or root's process environment. Needs
// root (CI runs it with sudo).
func TestRunAsSeparateUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to switch users; CI runs this test with sudo")
	}
	t.Setenv(sandbox.TestABIEnv, "0") // the user alone must protect the files
	helper := copyHelper(t)
	for _, c := range []struct {
		name  string
		runAs sandbox.RunAs
		leak  bool
	}{
		{"same user (control)", sandbox.RunAs{}, true},
		{"separate user", sandbox.RunAs{UID: sandbox.DefaultUID, GID: sandbox.DefaultGID, Set: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newSbox(t, config.Executor{}, SandboxOptions{RunAs: c.runAs, AllowUnconfined: !c.runAs.Set, Helper: helper})
			env := secretFixture(t, b.root)
			if err := b.s.Put(context.Background(), "in/value", []byte("41")); err != nil {
				t.Fatal(err)
			}
			code := secretScript + `
id -u
cat "$APPROK_WORKDIR/in/value" >/dev/null && echo READ-IN
echo 42 > "$APPROK_OUT/answer" && echo WROTE-OUT
echo x > "$APPROK_WORKDIR/pids/fake.pid" 2>/dev/null && echo WROTE-PIDS
grep -E '^(Groups|CapPrm|CapEff|CapAmb|NoNewPrivs):' /proc/self/status
`
			res, out, err := b.run(code, env)
			if err != nil || !strings.Contains(out, "finished") {
				t.Fatalf("%v %q", err, out)
			}
			leaked := strings.Contains(out, "LEAK-FILE") || strings.Contains(out, "LEAK-ENV")
			if leaked != c.leak {
				t.Fatalf("leak %v, want %v: %q (sandbox: %s)", leaked, c.leak, out, res.Sandbox)
			}
			if !strings.Contains(out, "READ-IN") || !strings.Contains(out, "WROTE-OUT") {
				t.Fatalf("inputs and outputs must work: %q", out)
			}
			if c.runAs.Set {
				// No supplementary groups of root, no capabilities, no way to gain them again.
				for line := range strings.SplitSeq(out, "\n") {
					if strings.HasPrefix(line, "Groups:") && strings.TrimSpace(strings.TrimPrefix(line, "Groups:")) != "" {
						t.Fatalf("the script user kept supplementary groups: %q", line)
					}
				}
				if !strings.Contains(out, "Groups:") {
					t.Fatalf("no Groups line in %q", out)
				}
				for _, want := range []string{"CapPrm:\t0000000000000000", "CapEff:\t0000000000000000", "CapAmb:\t0000000000000000", "NoNewPrivs:\t1"} {
					if !strings.Contains(out, want) {
						t.Fatalf("the script user lacks %q: %q", want, out)
					}
				}
				if !strings.Contains(out, strconv.Itoa(sandbox.DefaultUID)) || strings.Contains(out, "WROTE-PIDS") {
					t.Fatalf("user or pids/: %q", out)
				}
				if !strings.Contains(res.Sandbox, "uid 10001:10001") {
					t.Fatalf("summary: %q", res.Sandbox)
				}
			}
			if v, err := b.s.Get(context.Background(), "out/answer", 64); err != nil || string(v) != "42\n" {
				t.Fatalf("output: %q %v", v, err)
			}
		})
	}
}

// copyHelper copies the test binary (which acts as the sandbox helper) to
// a place the script user can execute.
func copyHelper(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst := filepath.Join(publicDir(t), "helper")
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(f, src); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return dst
}

func TestGetRefusesSymlinkedOutput(t *testing.T) {
	b := newSbox(t, config.Executor{Sandbox: "none"}, SandboxOptions{})
	secret := filepath.Join(b.root, "secret")
	os.WriteFile(secret, []byte("s"), 0o600)
	if err := os.Symlink(secret, filepath.Join(b.s.Workdir(), "out", "x")); err != nil {
		t.Fatal(err)
	}
	if v, err := b.s.Get(context.Background(), "out/x", 64); err == nil {
		t.Fatalf("followed a symlink: %q", v)
	}
}

// Regression (S6): sandbox.read_paths and write_paths may name single
// files; only the named file becomes reachable, not its directory.
func TestLandlockPathsMayBeFiles(t *testing.T) {
	needLandlock(t, 1)
	root := publicDir(t)
	conf := filepath.Join(root, "conf")
	os.Mkdir(conf, 0o755)
	readable := filepath.Join(conf, "tool.conf")
	sibling := filepath.Join(conf, "other.key")
	writable := filepath.Join(conf, "state.txt")
	os.WriteFile(readable, []byte("conf-ok\n"), 0o644)
	os.WriteFile(sibling, []byte("sibling-secret\n"), 0o644)
	os.WriteFile(writable, []byte("old\n"), 0o644)
	b := newSbox(t, config.Executor{Sandbox: "workdir"},
		SandboxOptions{ReadPaths: []string{readable}, WritePaths: []string{writable}})
	res, out, err := b.run(`cat "$R"; cat "$S" 2>/dev/null; echo new > "$W" && echo WROTE; echo finished`,
		map[string]string{"R": readable, "S": sibling, "W": writable})
	if err != nil || !strings.Contains(out, "finished") {
		t.Fatalf("%v %q (sandbox: %s)", err, out, res.Sandbox)
	}
	if !strings.Contains(out, "conf-ok") || !strings.Contains(out, "WROTE") || strings.Contains(out, "sibling-secret") {
		t.Fatalf("file rules: %q", out)
	}
}

// Regression (S4): every setting that widens or narrows the sandbox is part
// of the isolation string, and so of binding_hash.
func TestIsolationCoversEverySetting(t *testing.T) {
	iso := func(cfg config.Executor, so SandboxOptions) string {
		cfg.Type = "script"
		ex, err := New("local", cfg, Options{DataDir: t.TempDir(), Sandbox: so})
		if err != nil {
			t.Fatal(err)
		}
		return Isolation(ex)
	}
	base := iso(config.Executor{}, SandboxOptions{})
	for name, so := range map[string]SandboxOptions{
		"read_paths":  {ReadPaths: []string{"/srv"}},
		"write_paths": {WritePaths: []string{"/"}},
		"required":    {Required: true},
		"limits":      {Limits: sandbox.Limits{Processes: 7}},
	} {
		if got := iso(config.Executor{}, so); got == base {
			t.Errorf("%s does not change the isolation %q", name, got)
		}
	}
	a := iso(config.Executor{}, SandboxOptions{WritePaths: []string{"/b", "/a"}})
	b := iso(config.Executor{}, SandboxOptions{WritePaths: []string{"/a", "/b"}})
	if a != b {
		t.Errorf("order of paths must not matter: %q vs %q", a, b)
	}
}

// N3: profile readonly ignores write_paths, so the configured isolation
// must not list them as if they applied.
func TestIsolationMarksIgnoredWritePaths(t *testing.T) {
	iso := func(profile string) string {
		ex, err := New("local", config.Executor{Type: "script", Sandbox: profile}, Options{DataDir: t.TempDir(), Sandbox: SandboxOptions{WritePaths: []string{"/srv/wp"}}})
		if err != nil {
			t.Fatal(err)
		}
		return Isolation(ex)
	}
	if got := iso("readonly"); !strings.Contains(got, "write paths ignored") || strings.Contains(got, "/srv/wp") {
		t.Errorf("readonly: %q", got)
	}
	if got := iso("none"); !strings.Contains(got, "write paths ignored") || strings.Contains(got, "/srv/wp") {
		t.Errorf("none: %q", got)
	}
	if got := iso("workdir"); !strings.Contains(got, "write paths /srv/wp") {
		t.Errorf("workdir: %q", got)
	}
}

// N-c: the variables approk sets must win over those of the request.
func TestFixedEnvironmentWinsOverRequest(t *testing.T) {
	sandbox.RequireLandlock(t)
	b := newSbox(t, config.Executor{Sandbox: "workdir"}, SandboxOptions{Helper: copyHelper(t)})
	evil := map[string]string{"HOME": "/evil", "PATH": "/evil", "APPROK_OUT": "/evil", "APPROK_WORKDIR": "/evil",
		"TMPDIR": "/evil", "LANG": "evil", "APPROK_PARAM_X": "kept"}
	res, out, err := b.run(`echo "home=$HOME path=$PATH out=$APPROK_OUT wd=$APPROK_WORKDIR tmp=$TMPDIR lang=$LANG x=$APPROK_PARAM_X"`, evil)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("exit %d err %v: %q", res.ExitCode, err, out)
	}
	if strings.Contains(out, "evil") || !strings.Contains(out, "x=kept") || !strings.Contains(out, "lang=C.UTF-8") {
		t.Fatalf("request overrode a fixed variable: %q", out)
	}
}

// allow_unconfined changes what a script can reach, so it is part of the
// isolation that open approvals are bound to.
func TestAllowUnconfinedIsPartOfTheIsolation(t *testing.T) {
	iso := func(so SandboxOptions) string {
		ex, err := New("local", config.Executor{Type: "script"}, Options{DataDir: t.TempDir(), Sandbox: so})
		if err != nil {
			t.Fatal(err)
		}
		return ex.(Isolator).Isolation()
	}
	if a, b := iso(SandboxOptions{}), iso(SandboxOptions{AllowUnconfined: true}); a == b || !strings.Contains(b, "allow unconfined true") {
		t.Fatalf("isolation does not change with allow_unconfined:\n%s\n%s", a, b)
	}
}

// What the preview says before a run is the reason the run gives, and the
// script does not start.
func TestPreviewNamesTheRefusalOfTheRun(t *testing.T) {
	for _, c := range []struct {
		name, abi, network string
		want               error
	}{
		{"no Landlock", "0", "allow", sandbox.ErrUnavailable},
		{"signals", "3", "allow", sandbox.ErrSignalsUnscoped},
		{"signals and network", "3", "deny", sandbox.ErrSignalsUnscoped},
	} {
		t.Run(c.name, func(t *testing.T) {
			abi, err := strconv.Atoi(c.abi)
			if err != nil {
				t.Fatal(err)
			}
			// The variable can only lower the ABI of the host.
			if abi > 0 {
				needLandlock(t, abi)
			}
			t.Setenv(sandbox.TestABIEnv, c.abi)
			cfg := config.Executor{Type: "script", Sandbox: "workdir", Network: c.network}
			so := SandboxOptions{Required: true, Helper: copyHelper(t)}
			ex, err := New("local", cfg, Options{DataDir: t.TempDir(), Sandbox: so})
			if err != nil {
				t.Fatal(err)
			}
			_, reason, ok := strings.Cut(EnforcedIsolation(ex), ", refused: ")
			if !ok {
				t.Fatalf("the preview names no refusal: %q", EnforcedIsolation(ex))
			}
			refusal := sandbox.Refusal(sandbox.Spec{Profile: sandbox.Workdir, Network: sandbox.Network(c.network), Required: true}, abi)
			if !errors.Is(refusal, c.want) || reason != refusal.Error() {
				t.Fatalf("preview reason %q, want %v", reason, c.want)
			}
			b := newSbox(t, cfg, so)
			marker := filepath.Join(b.root, "marker")
			res, _, err := b.run(`touch "$MARKER"`, map[string]string{"MARKER": marker})
			if err == nil || err.Error() != "sandbox refused to run the script: "+reason {
				t.Fatalf("run: %v, preview: %q", err, reason)
			}
			if res.Sandbox != EnforcedIsolation(ex) {
				t.Fatalf("sandbox line of the run %q, of the preview %q", res.Sandbox, EnforcedIsolation(ex))
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the script ran although the sandbox refused: %v", err)
			}
		})
	}
}

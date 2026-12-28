package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/sandbox"
)

func skipRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("as root scripts switch to another user that cannot run the test binary; the executor tests cover that path")
	}
}

// needLandlock is for tests that run an action's script as approk's own
// user: without Landlock approk refuses to run it. Skips there, fails in CI.
func needLandlock(t *testing.T) {
	t.Helper()
	sandbox.RequireLandlock(t)
}

func TestDoctor(t *testing.T) {
	skipRoot(t)
	needLandlock(t) // doctor exits with 1 when script parts would be refused
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	code, out, e := cli(t, "", "-config", cfg, "doctor")
	if code != 0 || !strings.Contains(out, "Landlock:") || !strings.Contains(out, "Executor local (script): profile workdir, network allow") ||
		!strings.Contains(out, "  enforced: profile workdir") {
		t.Fatal(code, out, e)
	}
	t.Logf("doctor on this host:\n%s", out)
}

func TestDoctorWithoutLandlock(t *testing.T) {
	skipRoot(t)
	t.Setenv(sandbox.TestABIEnv, "0")
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	// No Landlock and scripts on approk's own user: nothing confines them, so doctor fails.
	code, out, _ := cli(t, "", "-config", cfg, "doctor")
	if code != 1 || !strings.Contains(out, "Landlock: not available") || !strings.Contains(out, "probe failed") ||
		!strings.Contains(out, "nothing would confine scripts, so script parts are refused") {
		t.Fatal(code, out)
	}
	b, _ := os.ReadFile(cfg)
	os.WriteFile(cfg, append(b, "sandbox: { allow_unconfined: true }\n"...), 0o600)
	code, out, _ = cli(t, "", "-config", cfg, "doctor")
	if code != 0 || !strings.Contains(out, "sandbox.allow_unconfined: true") || !strings.Contains(out, "NOT enforced") || strings.Contains(out, "probe failed") {
		t.Fatal(code, out)
	}
	b, _ = os.ReadFile(cfg)
	b = []byte(strings.Replace(string(b), "sandbox: { allow_unconfined: true }\n", "", 1))
	os.WriteFile(cfg, b, 0o600)
	os.WriteFile(cfg, append(b, "sandbox: { required: true }\n"...), 0o600)
	code, out, e := cli(t, "", "-config", cfg, "doctor")
	if code != 1 || !strings.Contains(out, "probe failed") || !strings.Contains(out, "script parts are refused") {
		t.Fatal(code, out, e)
	}
}

func TestSandboxWarningsSayWhenNothingConfinesScripts(t *testing.T) {
	c, err := config.Parse([]byte("executors:\n  local: { type: script }\nsandbox: { allow_unconfined: false }\n"))
	if err != nil {
		t.Fatal(err)
	}
	has := func(so executor.SandboxOptions, abi int) bool {
		return strings.Contains(strings.Join(sandboxWarnings(c, so, abi), "\n"), "nothing would confine scripts, so script parts are refused")
	}
	if !has(executor.SandboxOptions{}, 0) {
		t.Error("no warning without Landlock and without a separate user")
	}
	if has(executor.SandboxOptions{AllowUnconfined: true}, 0) {
		t.Error("warns although allow_unconfined is set")
	}
	if has(executor.SandboxOptions{RunAs: sandbox.RunAs{UID: 1, GID: 1, Set: true}}, 0) {
		t.Error("warns although a separate user confines scripts")
	}
	if has(executor.SandboxOptions{}, 6) {
		t.Error("warns although Landlock confines scripts")
	}
}

func TestSandboxWarnings(t *testing.T) {
	c, err := config.Parse([]byte("executors:\n  local: { type: script, network: deny }\n"))
	if err != nil {
		t.Fatal(err)
	}
	c.Paths.Data = "/usr/share/approk" // inside a read-only system path
	w := strings.Join(sandboxWarnings(c, executor.SandboxOptions{}, 3), "\n")
	for _, want := range []string{"run as the approk user itself", "network deny is NOT enforced (Landlock ABI 3 < 4)", "lies inside the sandbox read path /usr"} {
		if !strings.Contains(w, want) {
			t.Errorf("missing %q in:\n%s", want, w)
		}
	}
	w = strings.Join(sandboxWarnings(c, executor.SandboxOptions{RunAs: sandbox.RunAs{UID: 1, GID: 1, Set: true}}, 0), "\n")
	if !strings.Contains(w, "not available in this kernel") || strings.Contains(w, "approk user itself") {
		t.Fatal(w)
	}
	c, _ = config.Parse([]byte("executors:\n  r: { type: ssh, host: h, user: u, key_file: k, known_hosts: kh, wrapper: /w }\n"))
	if w := sandboxWarnings(c, executor.SandboxOptions{}, 0); len(w) != 0 {
		t.Fatal("ssh only setups need no sandbox warnings", w)
	}
}

// S6: paths that do not exist are skipped by Landlock; doctor says so.
func TestSandboxWarnsAboutMissingPaths(t *testing.T) {
	c, err := config.Parse([]byte("executors:\n  local: { type: script }\n"))
	if err != nil {
		t.Fatal(err)
	}
	so := executor.SandboxOptions{ReadPaths: []string{"/nonexistent-read"}, WritePaths: []string{t.TempDir(), "/nonexistent-write"}}
	w := strings.Join(sandboxWarnings(c, so, 3), "\n")
	if !strings.Contains(w, "/nonexistent-read does not exist") || !strings.Contains(w, "/nonexistent-write does not exist") || strings.Count(w, "does not exist") != 2 {
		t.Fatal(w)
	}
}

// S3: sandbox.limits resolve to defaults; NPROC only with a separate user.
func TestSandboxOptionsResolveLimits(t *testing.T) {
	c, err := config.Parse([]byte("sandbox: { run_as: none, limits: { file_size_mb: 10 } }\n"))
	if err != nil {
		t.Fatal(err)
	}
	so, err := sandboxOptions(c)
	if err != nil {
		t.Fatal(err)
	}
	if so.Limits != (sandbox.Limits{OpenFiles: sandbox.DefaultOpenFiles, FileSizeMB: 10}) {
		t.Fatalf("%+v", so.Limits)
	}
	if l := sandbox.ResolveLimits(0, -1, 0, true); l != (sandbox.Limits{Processes: sandbox.DefaultProcesses}) {
		t.Fatalf("%+v", l)
	}
}

// N3: doctor says when write_paths do not apply.
func TestSandboxWarnsAboutIgnoredWritePaths(t *testing.T) {
	so := executor.SandboxOptions{WritePaths: []string{"/srv/wp"}}
	c, _ := config.Parse([]byte("executors:\n  ro: { type: script, sandbox: readonly }\n  wd: { type: script, sandbox: workdir }\n"))
	w := strings.Join(sandboxWarnings(c, so, 3), "\n")
	if !strings.Contains(w, "executor ro: sandbox.write_paths are ignored") || strings.Contains(w, "executor wd: sandbox.write_paths are ignored") {
		t.Fatal(w)
	}
}

// R1: without a separate user, only Landlock ABI 6 keeps a script from
// killing the supervisor. Doctor warns, and says when parts are refused.
func TestSandboxWarnsAboutUnscopedSignals(t *testing.T) {
	c, err := config.Parse([]byte("executors:\n  local: { type: script, network: deny }\n"))
	if err != nil {
		t.Fatal(err)
	}
	sep := sandbox.RunAs{UID: 1, GID: 1, Set: true}
	for name, tc := range map[string]struct {
		so   executor.SandboxOptions
		abi  int
		want string
	}{
		"warn below 6":          {executor.SandboxOptions{}, 3, "nothing scopes signals"},
		"refused below 6":       {executor.SandboxOptions{Required: true}, 3, "cannot scope signals (needs 6) and sandbox.required is on: script parts are refused"},
		"warn without landlock": {executor.SandboxOptions{}, 0, "nothing scopes signals"},
		"network refused":       {executor.SandboxOptions{Required: true, RunAs: sep}, 3, "network deny cannot be enforced (Landlock ABI 3 < 4) and sandbox.required is on: script parts are refused"},
	} {
		if w := strings.Join(sandboxWarnings(c, tc.so, tc.abi), "\n"); !strings.Contains(w, tc.want) {
			t.Errorf("%s: missing %q in:\n%s", name, tc.want, w)
		}
	}
	for name, tc := range map[string]struct {
		so  executor.SandboxOptions
		abi int
	}{
		"separate user":  {executor.SandboxOptions{RunAs: sep}, 3},
		"abi 6 enforced": {executor.SandboxOptions{}, 6},
	} {
		if w := strings.Join(sandboxWarnings(c, tc.so, tc.abi), "\n"); strings.Contains(w, "scopes signals") || strings.Contains(w, "scope signals") {
			t.Errorf("%s: unexpected signal warning:\n%s", name, w)
		}
	}
}

func TestDoctorWarnsAboutRawDockerSocket(t *testing.T) {
	cfg, err := config.Parse([]byte(`
executors:
  raw: { type: docker, endpoint: "unix:///var/run/docker.sock", containers: { web: [status] } }
  proxied: { type: docker, endpoint: "unix:///run/docker-proxy/proxy.sock", containers: { web: [status] } }
  tcp: { type: docker, endpoint: "tcp://docker-proxy:2375", containers: { web: [status] } }
`))
	if err != nil {
		t.Fatal(err)
	}
	var raw []string
	for _, w := range dockerWarnings(cfg) {
		if strings.Contains(w, "raw Docker socket") {
			raw = append(raw, w)
		}
	}
	if len(raw) != 1 || !strings.Contains(raw[0], "executor raw") {
		t.Fatalf("raw socket warnings %q", raw)
	}
}

// rc2 D3 rest: besides the raw socket, dockerWarnings flags endpoints that
// carry the Docker API unencrypted (tcp:// without tls, http://). Encrypted
// endpoints (https://, tcp:// with tls) and unix proxy sockets get no warning.
func TestDoctorWarnsAboutPlaintextDockerEndpoint(t *testing.T) {
	cfg, err := config.Parse([]byte(`
executors:
  plain: { type: docker, endpoint: "tcp://docker-proxy:2375", containers: { web: [status] } }
  plainhttp: { type: docker, endpoint: "http://docker-proxy:2375", containers: { web: [status] } }
  secure: { type: docker, endpoint: "https://docker-proxy:2376", containers: { web: [status] } }
  tcptls: { type: docker, endpoint: "tcp://docker-proxy:2376", tls: { ca_file: "/certs/ca.pem" }, containers: { web: [status] } }
  proxied: { type: docker, endpoint: "unix:///run/docker-proxy/proxy.sock", containers: { web: [status] } }
`))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, w := range dockerWarnings(cfg) {
		if !strings.Contains(w, "unencrypted") {
			t.Errorf("unexpected warning %q", w)
		}
		for _, alias := range []string{"plain", "plainhttp", "secure", "tcptls", "proxied"} {
			if strings.Contains(w, "executor "+alias+":") {
				got[alias] = true
			}
		}
	}
	for alias, want := range map[string]bool{"plain": true, "plainhttp": true, "secure": false, "tcptls": false, "proxied": false} {
		if got[alias] != want {
			t.Errorf("executor %s: plaintext warning = %v, want %v", alias, got[alias], want)
		}
	}
}

// http executors with an http:// base_url get a plaintext warning that
// mentions secret headers when there are any; https:// gets none.
func TestDoctorWarnsAboutPlaintextHTTPTarget(t *testing.T) {
	cfg, err := config.Parse([]byte(`
executors:
  plain: { type: http, base_url: "http://app.internal:8080", requests: { a: { method: GET, path: / } } }
  plainsecret:
    type: http
    base_url: "http://app.internal:8080"
    requests: { a: { method: GET, path: /, headers: { Authorization: { env: TOKEN } } } }
  secure: { type: http, base_url: "https://app.internal", headers: { X-Key: { env: TOKEN } }, requests: { a: { method: GET, path: / } } }
  zmcp: { type: mcp, url: "http://tools.internal/mcp", headers: { Authorization: { env: TOKEN } }, calls: { a: { tool: t } } }
  zmcpsecure: { type: mcp, url: "https://tools.internal/mcp", calls: { a: { tool: t } } }
`))
	if err != nil {
		t.Fatal(err)
	}
	w := plaintextWarnings(cfg)
	if len(w) != 3 {
		t.Fatalf("warnings %q", w)
	}
	if !strings.Contains(w[0], "executor plain:") || strings.Contains(w[0], "secret") || !strings.Contains(w[0], "unencrypted") {
		t.Errorf("plain: %q", w[0])
	}
	if !strings.Contains(w[1], "executor plainsecret:") || !strings.Contains(w[1], "and the secret headers") {
		t.Errorf("plainsecret: %q", w[1])
	}
	if !strings.Contains(w[2], "executor zmcp: url http://tools.internal/mcp is unencrypted") || !strings.Contains(w[2], "and the secret headers") || !strings.Contains(w[2], "docs/mcp-executor.md") {
		t.Errorf("zmcp: %q", w[2])
	}
}

// A-UDP: before Landlock ABI 10, network deny blocks TCP only. Doctor says so.
func TestSandboxWarnsThatNetworkDenyIsTCPOnlyBelowABI10(t *testing.T) {
	c, err := config.Parse([]byte("executors:\n  local: { type: script, network: deny }\n"))
	if err != nil {
		t.Fatal(err)
	}
	sep := executor.SandboxOptions{RunAs: sandbox.RunAs{UID: 1, GID: 1, Set: true}}
	for _, abi := range []int{4, 6, 9} {
		if w := strings.Join(sandboxWarnings(c, sep, abi), "\n"); !strings.Contains(w, "network deny blocks TCP only") {
			t.Errorf("ABI %d: no TCP-only warning in:\n%s", abi, w)
		}
	}
	for _, abi := range []int{3, 10} {
		if w := strings.Join(sandboxWarnings(c, sep, abi), "\n"); strings.Contains(w, "blocks TCP only") {
			t.Errorf("ABI %d: unexpected TCP-only warning:\n%s", abi, w)
		}
	}
}

// The warnings are compared as a whole: texts and order must not change when
// the refusal conditions move.
func TestSandboxWarningsTextsAreStable(t *testing.T) {
	user := sandbox.RunAs{UID: 10001, GID: 10001, Set: true}
	sameUser := func(risk string) string {
		return fmt.Sprintf("scripts run as the approk user itself (uid %d): %s; run approk as root with sandbox.run_as auto or UID:GID (see docs/deployment.md)", os.Geteuid(), risk)
	}
	const (
		open     = "they can read approk's data directory, keys and process environment"
		landlock = "only Landlock keeps them away from approk's data directory, keys and process environment"

		noLandlock = "executor local: Landlock is not available in this kernel and sandbox.required is on: script parts are refused"
		network    = "executor local: network deny cannot be enforced (Landlock ABI 3 < 4) and sandbox.required is on: script parts are refused"
		signals    = "executor local: scripts run as the supervisor's user and Landlock ABI 3 cannot scope signals (needs 6) and sandbox.required is on: script parts are refused; run approk as root with sandbox.run_as"
		noneSigs   = "executor local: scripts run as the supervisor's user and nothing scopes signals (profile none, Landlock ABI 6, needs 6): a script can kill the supervisor and leave processes behind; run approk as root with sandbox.run_as"
		nothing    = "executor local: no Landlock in this kernel and no separate script user: nothing would confine scripts, so script parts are refused; run approk as root with sandbox.run_as, or set sandbox.allow_unconfined: true if the container or host around approk is the isolation"
		unscoped0  = "executor local: scripts run as the supervisor's user and nothing scopes signals (profile workdir, Landlock ABI 0, needs 6): a script can kill the supervisor and leave processes behind; run approk as root with sandbox.run_as"
	)
	for _, tc := range []struct {
		name     string
		executor string
		so       executor.SandboxOptions
		abi      int
		want     []string
	}{
		{"no Landlock", "", executor.SandboxOptions{Required: true}, 0, []string{sameUser(open), noLandlock}},
		{"network", ", network: deny", executor.SandboxOptions{Required: true, RunAs: user}, 3, []string{network}},
		{"signals", "", executor.SandboxOptions{Required: true}, 3, []string{sameUser(landlock), signals}},
		{"signals and network", ", network: deny", executor.SandboxOptions{Required: true}, 3, []string{sameUser(landlock), signals, network}},
		{"none without a user", ", sandbox: none", executor.SandboxOptions{}, 6, []string{sameUser(landlock), noneSigs, noneUnconfinedWarning("local")}},
		{"no Landlock, not required", "", executor.SandboxOptions{}, 0, []string{sameUser(open), unscoped0, nothing}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := config.Parse([]byte("executors:\n  local: { type: script" + tc.executor + " }\n"))
			if err != nil {
				t.Fatal(err)
			}
			if got := sandboxWarnings(c, tc.so, tc.abi); !slices.Equal(got, tc.want) {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

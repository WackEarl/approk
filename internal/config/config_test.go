package config

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
)

func TestDefaults(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if c.Limits.Parts.MaxCount != 5 {
		t.Fatal("max_count default")
	}
	if c.Limits.Parts.SoftLimitChars != 6000 || c.Limits.Parts.HardLimitChars != 10000 {
		t.Fatal("char limits")
	}
	if c.Approvals.TTL.D() != 24*time.Hour || c.Retention.Archive.D() != 180*24*time.Hour || c.Retention.Workdir.D() != 7*24*time.Hour {
		t.Fatal("ttl/retention defaults")
	}
	if len(c.SafeRegexps) == 0 || c.SecureCookies() {
		t.Fatal("safe patterns or cookies")
	}
}

func TestQueuedAgeLimitIsValidated(t *testing.T) {
	if _, err := Parse([]byte("limits:\n  queued_max_age: -5m\n")); err == nil || !strings.Contains(err.Error(), "negative duration") {
		t.Errorf("limits.queued_max_age: -5m = %v, want a refusal (negative duration)", err)
	}
	for _, bad := range []string{"30s", "59s", "721h"} {
		if _, err := Parse([]byte("limits:\n  queued_max_age: " + bad + "\n")); err == nil || !strings.Contains(err.Error(), "limits.queued_max_age must be between 1m and 720h") {
			t.Errorf("limits.queued_max_age: %s = %v, want a refusal that names the setting", bad, err)
		}
	}
	for _, good := range []struct {
		in   string
		want time.Duration
	}{{"1m", time.Minute}, {"720h", 720 * time.Hour}} {
		c, err := Parse([]byte("limits:\n  queued_max_age: " + good.in + "\n"))
		if err != nil || c.Limits.QueuedMaxAge.D() != good.want {
			t.Errorf("limits.queued_max_age: %s = %v, %v", good.in, c.Limits.QueuedMaxAge.D(), err)
		}
	}
}

func TestQueuedMaxAgeDefaultIsThreeHours(t *testing.T) {
	for _, in := range []string{"", "limits:\n  queued_max_age: 0\n"} { // 0 is not "off": it is the default
		c, err := Parse([]byte(in))
		if err != nil || c.Limits.QueuedMaxAge.D() != 3*time.Hour {
			t.Errorf("%q: limits.queued_max_age = %v, %v; want 3h", in, c.Limits.QueuedMaxAge.D(), err)
		}
	}
}

func TestRestartWait(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if c.Limits.RestartWait.D() != 5*time.Minute {
		t.Errorf("limits.restart_wait default = %v, want 5m", c.Limits.RestartWait.D())
	}
	c, err = Parse([]byte("limits:\n  restart_wait: 12m\n"))
	if err != nil || c.Limits.RestartWait.D() != 12*time.Minute {
		t.Errorf("limits.restart_wait: 12m = %v, %v", c.Limits.RestartWait.D(), err)
	}
	for _, bad := range []string{"500ms", "48h"} {
		if _, err := Parse([]byte("limits:\n  restart_wait: " + bad + "\n")); err == nil || !strings.Contains(err.Error(), "limits.restart_wait") {
			t.Errorf("limits.restart_wait: %s = %v, want a refusal that names the setting", bad, err)
		}
	}
}

func TestParseAndErrors(t *testing.T) {
	c, err := Parse([]byte(`
server: { listen: "127.0.0.1:9000", base_url: "https://approk.example.com/" }
executors:
  host-ssh: { type: ssh, allow_adhoc: true, host: h, user: u, key_file: k, known_hosts: kh, wrapper: /w }
ui: { warn_paths: ["/secret"] }
limits: { parts: { max_count: 8 } }
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.BaseURL != "https://approk.example.com" || !c.SecureCookies() {
		t.Fatal("base url")
	}
	if c.ValidateOptions(nil).MaxParts != 8 {
		t.Fatal("max_count not passed to validation")
	}
	if !c.ValidateOptions(nil).Executors["host-ssh"].AllowAdhoc {
		t.Fatal("executor info")
	}
	for _, bad := range []string{
		"bogus: 1\n",
		"executors: { x: { allow_adhoc: true } }\n",
		"ui: { safe_patterns: ['('] }\n",
		"server: { base_url: ftp://x }\n",
		"limits: { parts: { soft_limit_chars: 20000 } }\n",
		"limits: { parts: { max_count: -1 } }\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "config") {
			t.Errorf("accepted %q: %v", bad, err)
		}
	}
}

func TestExampleConfigParses(t *testing.T) {
	c, err := Load("../../examples/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.Executors["host-ssh"].Type != "ssh" || c.Executors["web-docker"].Type != "docker" || c.Limits.Parts.MaxCount < 1 {
		t.Fatalf("%+v", c)
	}
}

func TestRelativePathsBecomeAbsolute(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	c, err := Parse([]byte(`
paths: { data: ./data, actions: actions, archive: ../archive }
executors:
  local: { type: script, work_dir: ./work }
  host-ssh: { type: ssh, host: h, user: u, key_file: keys/id, known_hosts: ./keys/kh, wrapper: relative/wrapper }
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, got, want string }{
		{"paths.data", c.Paths.Data, filepath.Join(dir, "data")},
		{"paths.actions", c.Paths.Actions, filepath.Join(dir, "actions")},
		{"paths.archive", c.Paths.Archive, filepath.Join(filepath.Dir(dir), "archive")},
		{"work_dir", c.Executors["local"].WorkDir, filepath.Join(dir, "work")},
		{"key_file", c.Executors["host-ssh"].KeyFile, filepath.Join(dir, "keys", "id")},
		{"known_hosts", c.Executors["host-ssh"].KnownHosts, filepath.Join(dir, "keys", "kh")},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}
	// The wrapper path is a path on the remote host and stays as written.
	if w := c.Executors["host-ssh"].Wrapper; w != "relative/wrapper" {
		t.Errorf("wrapper %q must not be rewritten", w)
	}
	// Defaults are already absolute.
	d, err := Parse([]byte(""))
	if err != nil || d.Paths.Data != "/data" {
		t.Fatalf("defaults %v %v", d.Paths, err)
	}
}

// The container example is copied verbatim by the README, so it must start
// without extra files: no ssh executor that needs a key file.
func TestContainerExampleNeedsNoKeys(t *testing.T) {
	c, err := Load("../../examples/config.container.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, e := range c.Executors {
		if e.Type != "script" || e.KeyFile != "" {
			t.Errorf("executor %s (%s) needs files that the container example does not provide", name, e.Type)
		}
	}
	if c.Paths.Data != "/data" || c.Paths.Actions != "/actions" || c.Paths.Archive != "/archive" {
		t.Fatalf("paths %+v must be the container volumes", c.Paths)
	}
	// The script user may only reach the work root, which therefore lives
	// outside the private data directory.
	if got := c.Executors["local"].WorkDir; got != "/work" {
		t.Errorf("work_dir of the container example = %q, want /work (outside the data directory)", got)
	}
}

func TestSandboxConfig(t *testing.T) {
	c, err := Parse([]byte("executors:\n  local: { type: script }\n  remote: { type: ssh, host: h, user: u, key_file: k, known_hosts: kh, wrapper: /w }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Sandbox.AllowUnconfined {
		t.Error("allow_unconfined must be off by default")
	}
	if c.Sandbox.Required || c.Sandbox.RunAs != "auto" {
		t.Fatalf("defaults: %+v", c.Sandbox)
	}
	if e := c.Executors["local"]; e.Sandbox != "workdir" || e.Network != "allow" {
		t.Fatalf("script defaults: %+v", e)
	}
	if e := c.Executors["remote"]; e.Sandbox != "" || e.Network != "" {
		t.Fatalf("ssh got sandbox defaults: %+v", e)
	}
	c, err = Parse([]byte("sandbox: { required: true, run_as: \"2000:2000\", read_paths: [/opt/tools] }\nexecutors:\n  local: { type: script, sandbox: readonly, network: deny }\n"))
	if err != nil || !c.Sandbox.Required || c.Executors["local"].Sandbox != "readonly" {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = Parse([]byte("sandbox: { limits: { processes: 64, open_files: -1, file_size_mb: 100 } }\n"))
	if l := c.Sandbox.Limits; err != nil || l.Processes != 64 || l.OpenFiles != -1 || l.FileSizeMB != 100 {
		t.Fatalf("limits: %+v %v", c.Sandbox.Limits, err)
	}
	for _, bad := range []string{
		"executors: { local: { type: script, sandbox: open } }\n",
		"executors: { local: { type: script, network: maybe } }\n",
		// S2: network deny is enforced by Landlock, which profile none turns off.
		"executors: { local: { type: script, sandbox: none, network: deny } }\n",
		"executors: { r: { type: ssh, host: h, user: u, key_file: k, known_hosts: kh, wrapper: /w, sandbox: workdir } }\n",
		"sandbox: { run_as: root }\n",
		"sandbox: { run_as: \"0:0\" }\n",
		"sandbox: { read_paths: [relative] }\n",
		"sandbox: { write_paths: [tmp] }\n",
		"sandbox: { limits: { open_files: -5 } }\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "config") {
			t.Errorf("accepted %q: %v", bad, err)
		}
	}
}

// Sign-in cannot be switched off from the configuration file: any key for it
// is an unknown field and the file is refused.
func TestConfigFileCannotTurnOffSignIn(t *testing.T) {
	for _, body := range []string{
		"test_mode: true\n",
		"server:\n  test_mode: true\n",
		"auth:\n  disabled: true\n",
	} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("config %q was accepted", body)
		}
	}
}

func TestDockerConfig(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	c, err := Parse([]byte(`
executors:
  dock:
    type: docker
    endpoint: tcp://docker-proxy:2375
    tls: { ca_file: certs/ca.pem, cert_file: certs/cert.pem, key_file: certs/key.pem }
    stop_timeout: 30s
    containers: { web: [status, restart] }
    commands:
      reload: { container: web, command: [nginx, -s, reload], work_dir: /srv }
`))
	if err != nil {
		t.Fatal(err)
	}
	e := c.Executors["dock"]
	if e.TLS.CAFile != filepath.Join(dir, "certs", "ca.pem") || e.TLS.KeyFile != filepath.Join(dir, "certs", "key.pem") {
		t.Errorf("tls paths not absolute: %+v", e.TLS)
	}
	if e.Commands["reload"].WorkDir != "/srv" || e.StopTimeout.D() != 30*time.Second || len(e.Containers["web"]) != 2 {
		t.Errorf("docker fields: %+v", e)
	}
	if !e.TLS.Enabled() {
		t.Error("tls not enabled")
	}
	_, err = Parse([]byte("executors:\n  local: { type: script, containers: { web: [restart] } }\n"))
	if err == nil || !strings.Contains(err.Error(), "only apply to the docker executor") {
		t.Fatalf("docker fields on a script executor: %v", err)
	}
	if c.Executors["dock"].Sandbox != "" {
		t.Error("script defaults applied to a docker executor")
	}
}

func TestHTTPConfig(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	c, err := Parse([]byte(`
executors:
  api:
    type: http
    base_url: https://api.internal:8443/v1
    tls: { ca_file: certs/ca.pem }
    follow_redirects: true
    redirect_hosts: ["cdn.internal:443"]
    max_response_bytes: 4096
    headers:
      X-Client: approk
      Authorization: { env: API_TOKEN, prefix: "Bearer " }
    requests:
      unlock:
        method: POST
        path: /servers/${server}/unlock
        headers: { X-Key: { file: secrets/key } }
        json: { server: "${server}", ttl: 15, tags: [a, b] }
        expect: { status: [200], json: [{ path: ok, equals: true }, { path: id, exists: true }] }
`))
	if err != nil {
		t.Fatal(err)
	}
	e := c.Executors["api"]
	if e.Headers["X-Client"].Value != "approk" || e.Headers["X-Client"].Secret() {
		t.Errorf("plain header: %+v", e.Headers["X-Client"])
	}
	if h := e.Headers["Authorization"]; h.Env != "API_TOKEN" || h.Prefix != "Bearer " || !h.Secret() {
		t.Errorf("secret header: %+v", h)
	}
	r := e.Requests["unlock"]
	if r.Headers["X-Key"].File != filepath.Join(dir, "secrets", "key") {
		t.Errorf("header file not absolute: %q", r.Headers["X-Key"].File)
	}
	if e.TLS.CAFile != filepath.Join(dir, "certs", "ca.pem") {
		t.Errorf("tls path not absolute: %q", e.TLS.CAFile)
	}
	body, ok := r.JSON.(map[string]any)
	if !ok || body["server"] != "${server}" || body["ttl"] != 15 {
		t.Errorf("json body %#v", r.JSON)
	}
	if len(r.Expect.JSON) != 2 || r.Expect.JSON[0].Equals != true || !r.Expect.JSON[1].Exists {
		t.Errorf("expect %+v", r.Expect)
	}
	for in, want := range map[string]string{
		"executors:\n  local: { type: script, base_url: \"https://x\" }\n":                "only apply to the http executor",
		"executors:\n  local: { type: script, requests: { a: { method: GET } } }\n":       "only apply to the http executor",
		"executors:\n  local: { type: ssh, tls: { ca_file: /ca.pem } }\n":                 "tls only applies to the docker, http and mcp executors",
		"executors:\n  api: { type: http, endpoint: \"tcp://x:1\" }\n":                    "only apply to the docker executor",
		"executors:\n  api: { type: http, requests: { a: { method: GET, bogus: 1 } } }\n": `unknown key "bogus"`,
	} {
		if _, err := Parse([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}

func TestMCPConfig(t *testing.T) {
	c, err := Parse([]byte(`
executors:
  ops:
    type: mcp
    url: https://ops.internal/mcp
    connect_timeout: 5s
    max_response_bytes: 131072
    tls: { ca_file: certs/ca.pem }
    headers:
      Authorization: { env: OPS_TOKEN, prefix: "Bearer " }
    calls:
      pause:
        tool: pause_backups
        arguments: { reason: "${reason}", hours: 2 }
        expect: { json: [{ path: paused, equals: true }], text_contains: paused }
      status:
        tool: backup_status
        read_only: true
    probes:
      backups: { code: call status }
`))
	if err != nil {
		t.Fatal(err)
	}
	e := c.Executors["ops"]
	if e.URL != "https://ops.internal/mcp" || e.MaxResponseBytes != 131072 || e.Headers["Authorization"].Env != "OPS_TOKEN" {
		t.Errorf("executor %+v", e)
	}
	call := e.Calls["pause"]
	args, ok := call.Arguments.(map[string]any)
	if call.Tool != "pause_backups" || !ok || args["reason"] != "${reason}" || args["hours"] != 2 {
		t.Errorf("call %+v", call)
	}
	if len(call.Expect.JSON) != 1 || call.Expect.JSON[0].Equals != true || call.Expect.TextContains != "paused" {
		t.Errorf("expect %+v", call.Expect)
	}
	if !e.Calls["status"].ReadOnly || !c.ValidateOptions(nil).Executors["ops"].Probes["backups"] {
		t.Errorf("read_only or probe missing: %+v", e)
	}
	for in, want := range map[string]string{
		"executors:\n  local: { type: script, url: \"https://x/mcp\" }\n":                 "url and calls only apply to the mcp executor",
		"executors:\n  local: { type: http, calls: { a: { tool: t } } }\n":                "url and calls only apply to the mcp executor",
		"executors:\n  ops: { type: mcp, base_url: \"https://x\" }\n":                     "only apply to the http executor",
		"executors:\n  ops: { type: mcp, requests: { a: { method: GET } } }\n":            "only apply to the http executor",
		"executors:\n  ops: { type: mcp, follow_redirects: true }\n":                      "only apply to the http executor",
		"executors:\n  local: { type: script, headers: { X-A: b } }\n":                    "headers and max_response_bytes only apply to the http and mcp executors",
		"executors:\n  local: { type: ssh, max_response_bytes: 10 }\n":                    "headers and max_response_bytes only apply to the http and mcp executors",
		"executors:\n  ops: { type: mcp, calls: { a: { tool: t, bogus: 1 } } }\n":         `unknown key "bogus"`,
		"executors:\n  ops: { type: mcp, calls: { a: { expect: { status: [200] } } } }\n": `unknown key "status"`,
	} {
		if _, err := Parse([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}

func TestProbeConfig(t *testing.T) {
	c, err := Parse([]byte(`
executors:
  dock:
    type: docker
    endpoint: tcp://docker-proxy:2375
    containers: { web: [status] }
    probes:
      web-up: { title: Web container, code: "running web", timeout: 3s, cache: 20s }
      plain: { code: "status web" }
`))
	if err != nil {
		t.Fatal(err)
	}
	p := c.Executors["dock"].Probes["web-up"]
	if p.Title != "Web container" || p.Code != "running web" || p.Timeout.D() != 3*time.Second || p.Cache.D() != 20*time.Second {
		t.Errorf("probe %+v", p)
	}
	info := c.ValidateOptions(nil).Executors["dock"]
	if !info.Probes["web-up"] || !info.Probes["plain"] || len(info.Probes) != 2 {
		t.Errorf("probes in the validation options: %v", info.Probes)
	}
	base := "executors:\n  dock: { type: docker, endpoint: \"tcp://x:1\", containers: { web: [status] }, probes: { %s } }\n"
	for in, want := range map[string]string{
		`Bad: { code: "status web" }`:               "name must match",
		`ok: { code: "" }`:                          "code is required",
		`ok: { code: "status web", timeout: 1m }`:   "timeout must be between",
		`ok: { code: "status web", cache: 1s }`:     "cache must be 0",
		`ok: { code: "status web", cache: 2h }`:     "cache must be 0",
		`ok: { code: "status web", title: "a\nb" }`: "title must be one line",
		`ok: { code: "status web", bogus: 1 }`:      `unknown key "bogus"`,
	} {
		if _, err := Parse([]byte(strings.Replace(base, "%s", in, 1))); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
	if _, err := Parse([]byte("executors:\n  l: { type: script, probes: { a: { code: x } } }\n")); err == nil || !strings.Contains(err.Error(), "probes only apply to the docker, http and mcp executors") {
		t.Errorf("probes on a script executor: %v", err)
	}
}

func TestPushConfig(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if c.Push.Disabled || c.Push.Attempts != 4 || c.Push.Timeout.D() != 10*time.Second || c.Push.Backoff.D() != 2*time.Second {
		t.Fatalf("push defaults: %+v", c.Push)
	}
	if got := c.PushSubject(); got != "" {
		t.Fatalf("an http base_url must not become the subject: %q", got)
	}
	c, err = Parse([]byte(`server: { base_url: "https://approk.example.com/" }`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.PushSubject(); got != "https://approk.example.com" {
		t.Fatalf("https base_url is the default subject: %q", got)
	}
	c, err = Parse([]byte(`
server: { base_url: "https://approk.example.com" }
push: { subject: "mailto:ops@example.org", vapid_key_file: keys/vapid.pem }
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.PushSubject() != "mailto:ops@example.org" || !filepath.IsAbs(c.Push.VAPIDKeyFile) {
		t.Fatalf("explicit subject and absolute key file: %q %q", c.PushSubject(), c.Push.VAPIDKeyFile)
	}
	for _, bad := range []string{
		"push: { subject: ops@example.org }\n",
		"push: { subject: 'http://x' }\n",
		"push: { attempts: -1 }\n",
		"push: { attempts: 11 }\n",
		"push: { bogus: 1 }\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "config") {
			t.Errorf("accepted %q: %v", bad, err)
		}
	}
}

func TestTrustedProxies(t *testing.T) {
	c, err := Parse([]byte(`server: { trusted_proxies: ["10.0.0.0/8", "192.168.1.7", "fd00::1", "172.16.5.9/12"] }`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range c.TrustedProxyNets {
		got = append(got, p.String())
	}
	if want := []string{"10.0.0.0/8", "192.168.1.7/32", "fd00::1/128", "172.16.0.0/12"}; !slices.Equal(got, want) {
		t.Fatalf("parsed %v, want %v", got, want)
	}
	if c, err := Parse(nil); err != nil || len(c.TrustedProxyNets) != 0 {
		t.Fatalf("default must trust no proxy: %v %v", c.TrustedProxyNets, err)
	}
	for _, bad := range []string{"server: { trusted_proxies: [proxy.example] }", "server: { trusted_proxies: [10.0.0.0/33] }"} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "trusted_proxies") {
			t.Errorf("accepted %q: %v", bad, err)
		}
	}
}

func TestCallbackClientBearer(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	c, err := Parse([]byte(`
callbacks:
  clients:
    from-env: { bearer_token_env: HOOK_TOKEN }
    from-file: { bearer_token_file: secrets/hook-token }
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Callbacks.Clients["from-env"].BearerTokenEnv; got != "HOOK_TOKEN" {
		t.Errorf("from-env bearer_token_env = %q, want HOOK_TOKEN", got)
	}
	if got, want := c.Callbacks.Clients["from-file"].BearerTokenFile, filepath.Join(dir, "secrets", "hook-token"); got != want {
		t.Errorf("from-file bearer_token_file = %q, want %q (absolute)", got, want)
	}
}

func TestCallbackClientBearerErrors(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"neither":         {"callbacks: { clients: { bot: {} } }", "set at least one of bearer_token_env, bearer_token_file, log_lines and events"},
		"both":            {"callbacks: { clients: { bot: { bearer_token_env: A, bearer_token_file: /f } } }", "only one of"},
		"token as env":    {"callbacks: { clients: { bot: { bearer_token_env: 'abc def-123' } } }", "name of an environment variable, not the token"},
		"bad client name": {"callbacks: { clients: { 'a b': { bearer_token_env: A } } }", "is not a client name"},
		"token in config": {"callbacks: { clients: { bot: { bearer_token: plain } } }", `unknown key "bearer_token"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Parse(%q) error = %v, want it to contain %q", tc.yaml, err, tc.want)
			}
		})
	}
}

// A misspelled key is reported with its name and place, not with the Go
// struct type the YAML decoder prints.
func TestParseUnknownKeyMessage(t *testing.T) {
	_, err := Parse([]byte("server:\n  listne: \":8080\"\npaths:\n  dta: x\nexecutors:\n  local:\n    type: script\n    sandbx: none\n"))
	if err == nil {
		t.Fatal("Parse accepted misspelled keys")
	}
	msg := err.Error()
	for _, want := range []string{
		`line 2: unknown key "listne" in server (did you mean "listen"?)`,
		`line 4: unknown key "dta" in paths (did you mean "data"?)`,
		`line 8: unknown key "sandbx" in executors.local (did you mean "sandbox"?)`,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("Parse error = %q, want it to contain %q", msg, want)
		}
	}
	for _, leak := range []string{"not found in type", "struct {", "config.Executor"} {
		if strings.Contains(msg, leak) {
			t.Errorf("Parse error leaks %q: %s", leak, msg)
		}
	}
}

func TestProvisionConfig(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	c, err := Parse([]byte(`
provision:
  users:
    tester: { role: approver, password_file: secrets/tester }
    root: { role: admin, password_file: /run/secrets/root }
  clients:
    callback:
      token_file: ./secrets/callback
      actions: [deploy, "group:ops"]
      submit_action: true
      read_all_runs: true
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Provision.Users["tester"]; got.Role != "approver" || got.SecretFile != filepath.Join(dir, "secrets", "tester") {
		t.Errorf("tester %+v", got)
	}
	if got := c.Provision.Users["root"].SecretFile; got != "/run/secrets/root" {
		t.Errorf("root file %q", got)
	}
	cb := c.Provision.Clients["callback"]
	if cb.TokenFile != filepath.Join(dir, "secrets", "callback") || !cb.SubmitAction || !cb.ReadAllRuns || cb.SubmitAdhoc || strings.Join(cb.Actions, ",") != "deploy,group:ops" {
		t.Errorf("callback %+v", cb)
	}
	if empty, err := Parse([]byte("")); err != nil || len(empty.Provision.Users)+len(empty.Provision.Clients) != 0 {
		t.Errorf("default %+v %v", empty.Provision, err)
	}
}

func TestProvisionConfigErrors(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"no role":          {"provision: { users: { a: { password_file: /p } } }", "provision.users.a.role"},
		"bad role":         {"provision: { users: { a: { role: root, password_file: /p } } }", "provision.users.a.role"},
		"no password file": {"provision: { users: { a: { role: admin } } }", "provision.users.a.password_file"},
		"blank file":       {"provision: { users: { a: { role: admin, password_file: ' ' } } }", "provision.users.a.password_file"},
		"bad user name":    {"provision: { users: { 'a b': { role: admin, password_file: /p } } }", "not a username"},
		"no token file":    {"provision: { clients: { a: { submit_adhoc: true } } }", "provision.clients.a.token_file"},
		"bad client name":  {"provision: { clients: { 'a/b': { token_file: /t } } }", "not a client name"},
		"empty action":     {"provision: { clients: { a: { token_file: /t, actions: [''] } } }", "provision.clients.a.actions"},
		"double action":    {"provision: { clients: { a: { token_file: /t, actions: [x, x] } } }", "listed twice"},
		"plain password":   {"provision: { users: { a: { role: admin, password: hunter2hunter2 } } }", "password"},
		"plain token":      {"provision: { clients: { a: { token: apk_x } } }", "token"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one with %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "hunter2hunter2") {
				t.Error("the error has the plain password")
			}
		})
	}
}

func TestReviewConfig(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Review.RequiredFor)+len(c.Review.Reviewers) != 0 {
		t.Fatalf("reviews must be off by default: %+v", c.Review)
	}
	c, err = Parse([]byte("review: { required_for: [adhoc, 'group:ops', 'deploy-*'], reviewers: [second, third] }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.Review.RequiredFor, ",") != "adhoc,group:ops,deploy-*" || strings.Join(c.Review.Reviewers, ",") != "second,third" {
		t.Fatalf("review: %+v", c.Review)
	}
	c, err = Parse([]byte("provision: { clients: { rev: { token_file: /t, review: true } } }\n"))
	if err != nil || !c.Provision.Clients["rev"].Review {
		t.Fatalf("provisioned review right: %+v %v", c.Provision.Clients, err)
	}
}

func TestReviewConfigErrors(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"no reviewers":     {"review: { required_for: [adhoc] }", "needs review.reviewers"},
		"no required_for":  {"review: { reviewers: [second] }", "set review.required_for"},
		"bad client name":  {"review: { required_for: [adhoc], reviewers: ['a b'] }", "not a client name"},
		"double reviewer":  {"review: { required_for: [adhoc], reviewers: [a, a] }", "listed twice"},
		"empty entry":      {"review: { required_for: [''], reviewers: [a] }", "is empty"},
		"empty group":      {"review: { required_for: ['group:'], reviewers: [a] }", "is empty"},
		"bad pattern":      {"review: { required_for: ['['], reviewers: [a] }", "not a valid pattern"},
		"unknown key":      {"review: { bogus: 1 }", "config"},
		"unknown callback": {"callbacks: { clients: { a: { events: [review_done] } } }", "review_done"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one with %q", err, tc.want)
			}
		})
	}
}

func TestReviewRequestedIsACallbackEvent(t *testing.T) {
	c, err := Parse([]byte("callbacks: { clients: { second: { events: [review_requested] } } }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Callbacks.Clients["second"].Events; len(got) != 1 || got[0] != "review_requested" {
		t.Fatalf("events %v", got)
	}
}

func TestInstallExamplesSetting(t *testing.T) {
	for _, tc := range []struct {
		yaml string
		want bool
	}{
		{"", true},
		{"actions: {}\n", true},
		{"actions:\n  install_examples: true\n", true},
		{"actions:\n  install_examples: false\n", false},
	} {
		c, err := Parse([]byte(tc.yaml))
		if err != nil {
			t.Fatalf("%q: %v", tc.yaml, err)
		}
		if got := c.InstallExamplesEnabled(); got != tc.want {
			t.Errorf("%q: InstallExamplesEnabled() = %v, want %v", tc.yaml, got, tc.want)
		}
	}
	if _, err := Parse([]byte("actions:\n  install_examples: maybe\n")); err == nil {
		t.Error("a value that is no boolean was accepted")
	}
	if _, err := Parse([]byte("actions:\n  install_example: false\n")); err == nil {
		t.Error("a misspelled key was accepted")
	}
	c, err := Load("../../examples/config.yaml")
	if err != nil || !c.InstallExamplesEnabled() {
		t.Fatalf("examples/config.yaml: %v %v", c, err)
	}
}

func TestTemplatesSettings(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if !c.TemplateHintsEnabled() || c.Templates.MinSimilar != 3 || c.Templates.MaxDistance != 8 {
		t.Fatalf("defaults: %+v", c.Templates)
	}
	c, err = Parse([]byte("templates:\n  hints: false\n  min_similar: 5\n  max_distance: 4\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.TemplateHintsEnabled() || c.Templates.MinSimilar != 5 || c.Templates.MaxDistance != 4 {
		t.Fatalf("set: %+v", c.Templates)
	}
	for _, bad := range []string{
		"templates:\n  min_similar: -1\n", "templates:\n  min_similar: 1001\n",
		"templates:\n  max_distance: 33\n", "templates:\n  max_distance: -2\n",
		"templates:\n  hints: maybe\n", "templates:\n  max_distanc: 4\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// The default ui.safe_patterns are the table of the action package, every one
// with a plain name for the risk line, and they all compile (a bad default
// would stop approk from starting).
func TestDefaultSafePatternsAreNamedAndCompile(t *testing.T) {
	c, err := Parse([]byte(`server: { base_url: "https://approk.example" }`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.UI.SafePatterns) == 0 || len(c.SafeRegexps) != len(c.UI.SafePatterns) {
		t.Fatalf("patterns %d, compiled %d", len(c.UI.SafePatterns), len(c.SafeRegexps))
	}
	for i, expr := range DefaultSafePatterns {
		if c.UI.SafePatterns[i] != expr {
			t.Errorf("pattern %d: %q, want %q", i, c.UI.SafePatterns[i], expr)
		}
		named := false
		for _, p := range action.DefaultSafePatterns {
			named = named || (p.Expr == expr && p.Name != "" && p.What != "")
		}
		if !named {
			t.Errorf("%q has no plain name in action.DefaultSafePatterns", expr)
		}
	}
	// A configuration that sets its own list keeps it, with names by expression.
	own, err := Parse([]byte("server: { base_url: \"https://approk.example\" }\nui: { safe_patterns: ['foo'] }\n"))
	if err != nil || len(own.UI.SafePatterns) != 1 || own.UI.SafePatterns[0] != "foo" {
		t.Fatalf("own list: %v %+v", err, own.UI.SafePatterns)
	}
}

func TestMinApprovalsSetting(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil || c.Approvals.MinApprovals != 1 {
		t.Fatalf("default: %v %v", c.Approvals.MinApprovals, err)
	}
	c, err = Parse([]byte("approvals:\n  min_approvals: 2\n"))
	if err != nil || c.Approvals.MinApprovals != 2 || c.Approvals.TTL.D() == 0 {
		t.Fatalf("set: %+v %v", c.Approvals, err)
	}
	for _, bad := range []string{
		"approvals:\n  min_approvals: -1\n", "approvals:\n  min_approvals: 11\n",
		"approvals:\n  min_approvals: two\n", "approvals:\n  min_approval: 2\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestDiffLimitsDefaultsAndValidation(t *testing.T) {
	for _, in := range []string{"", "limits:\n  diff_max_lines: 0\n  diff_max_bytes: 0\n"} { // 0 is the default
		c, err := Parse([]byte(in))
		if err != nil || c.Limits.DiffMaxLines != 200 || c.Limits.DiffMaxBytes != 16384 {
			t.Errorf("%q: diff limits = %d / %d, %v; want 200 / 16384", in, c.Limits.DiffMaxLines, c.Limits.DiffMaxBytes, err)
		}
	}
	const lines, bytes = "limits.diff_max_lines must be between 10 and 5000", "limits.diff_max_bytes must be between 1024 and 1048576"
	for _, tc := range []struct{ key, val, want string }{
		{"diff_max_lines", "9", lines}, {"diff_max_lines", "5001", lines}, {"diff_max_lines", "-1", lines},
		{"diff_max_bytes", "1023", bytes}, {"diff_max_bytes", "1048577", bytes}, {"diff_max_bytes", "-1", bytes},
	} {
		if _, err := Parse([]byte("limits:\n  " + tc.key + ": " + tc.val + "\n")); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %s = %v, want %q", tc.key, tc.val, err, tc.want)
		}
	}
	for _, tc := range []struct {
		in         string
		lines, byt int
	}{{"limits:\n  diff_max_lines: 10\n  diff_max_bytes: 1024\n", 10, 1024}, {"limits:\n  diff_max_lines: 5000\n  diff_max_bytes: 1048576\n", 5000, 1048576}} {
		c, err := Parse([]byte(tc.in))
		if err != nil || c.Limits.DiffMaxLines != tc.lines || c.Limits.DiffMaxBytes != tc.byt {
			t.Errorf("%q: %d / %d, %v", tc.in, c.Limits.DiffMaxLines, c.Limits.DiffMaxBytes, err)
		}
	}
}

// Spaces around an action do not make it another one.
func TestProvisionTrimActions(t *testing.T) {
	_, err := Parse([]byte("provision: { clients: { a: { token_file: /t, actions: [a, 'a '] } } }"))
	if err == nil || !strings.Contains(err.Error(), "provision.clients.a.actions") || !strings.Contains(err.Error(), "listed twice") {
		t.Errorf("a and 'a ': err = %v", err)
	}
	if _, err := Parse([]byte("provision: { clients: { a: { token_file: /t, actions: ['a '] } } }")); err != nil {
		t.Errorf("'a ' alone: %v", err)
	}
}

func TestNegativeLimits(t *testing.T) {
	yaml := func(name, value string) []byte {
		if part, ok := strings.CutPrefix(name, "parts."); ok {
			return []byte("limits: { parts: { " + part + ": " + value + " } }")
		}
		return []byte("limits: { " + name + ": " + value + " }")
	}
	def, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"parts.soft_limit_chars", "parts.hard_limit_chars", "max_file_bytes", "max_value_bytes", "max_log_bytes", "max_parallel_runs", "max_pending_per_client"} {
		_, err := Parse(yaml(name, "-1"))
		if want := "limits." + name + " must be positive"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: -1: err = %v, want %q", name, err, want)
		}
		c, err := Parse(yaml(name, "0"))
		if err != nil {
			t.Errorf("%s: 0: %v", name, err)
		} else if !reflect.DeepEqual(c.Limits, def.Limits) {
			t.Errorf("%s: 0 is not the default: %+v", name, c.Limits)
		}
	}
	for _, name := range []string{"part_timeout_default", "part_timeout_max", "run_timeout_max", "kill_grace", "restart_wait", "queued_max_age"} {
		if _, err := Parse(yaml(name, "-1s")); err == nil || !strings.Contains(err.Error(), "negative duration") {
			t.Errorf("%s: -1s: err = %v", name, err)
		}
	}
}

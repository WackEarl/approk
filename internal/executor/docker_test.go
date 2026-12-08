package executor

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/dockerfake"
)

// dockerConfig is an alias configuration for the fake API at endpoint.
func dockerConfig(endpoint string) config.Executor {
	return config.Executor{
		Type:     "docker",
		Endpoint: endpoint,
		Containers: map[string][]string{
			"web":    {"status", "restart"},
			"worker": {"start", "stop", "status"},
		},
		Commands: map[string]config.DockerCommand{
			"reload": {Container: "web", Command: []string{"nginx", "-s", "reload"}, User: "www", WorkDir: "/srv"},
			"fail":   {Container: "web", Command: []string{"sh", "-c", "exit 3"}},
		},
	}
}

func tcpEndpoint(f *dockerfake.Server) string {
	return "tcp://" + strings.TrimPrefix(f.URL, "http://")
}

func newDockerFake(t *testing.T) (*dockerfake.Server, *Docker) {
	t.Helper()
	f := dockerfake.New(t)
	f.Add("web", dockerfake.Container{Image: "nginx:1", Running: true, Health: "healthy"})
	f.Add("worker", dockerfake.Container{Image: "worker:2", Running: false})
	f.Add("db", dockerfake.Container{Image: "postgres:18", Running: true})
	ex, err := New("dock", dockerConfig(tcpEndpoint(f)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	return f, ex.(*Docker)
}

func dockerExec(t *testing.T, d *Docker, mode Mode, code string, env map[string]string, timeout time.Duration) (ExecResult, string, error) {
	t.Helper()
	s, err := d.Prepare(context.Background(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	res, err := s.Exec(context.Background(), ExecRequest{Mode: mode, Part: "p", Language: DockerLanguage, Code: code, Env: env, Timeout: timeout}, &log)
	return res, log.String(), err
}

// posts lists the state-changing requests the fake received.
func posts(f *dockerfake.Server) []string {
	var out []string
	for _, r := range f.Requests() {
		if strings.HasPrefix(r, "POST ") {
			out = append(out, r)
		}
	}
	return out
}

func TestDockerConfigValidation(t *testing.T) {
	good := dockerConfig("tcp://docker-proxy:2375")
	if _, err := New("dock", good, Options{}); err != nil {
		t.Fatalf("valid config refused: %v", err)
	}
	tests := []struct {
		name string
		edit func(c *config.Executor)
		want string
	}{
		{"no endpoint", func(c *config.Executor) { c.Endpoint = "" }, "endpoint must be"},
		{"scheme", func(c *config.Executor) { c.Endpoint = "ssh://host:22" }, "scheme must be"},
		{"no port", func(c *config.Executor) { c.Endpoint = "tcp://docker-proxy" }, "host:port"},
		{"userinfo", func(c *config.Executor) { c.Endpoint = "https://user:pw@docker-proxy:2376" }, "must not contain credentials"},
		{"path", func(c *config.Executor) { c.Endpoint = "http://docker-proxy:2375/x" }, "host:port"},
		{"relative unix", func(c *config.Executor) { c.Endpoint = "unix://run/proxy.sock" }, "unix:///absolute/path"},
		{"tls on unix", func(c *config.Executor) { c.Endpoint = "unix:///run/proxy.sock"; c.TLS.CAFile = "/ca.pem" }, "tls does not apply"},
		{"tls on http", func(c *config.Executor) { c.Endpoint = "http://docker-proxy:2375"; c.TLS.CAFile = "/ca.pem" }, "tls needs"},
		{"cert without key", func(c *config.Executor) { c.TLS.CertFile = "/cert.pem" }, "set together"},
		{"missing ca", func(c *config.Executor) { c.TLS.CAFile = "/does/not/exist.pem" }, "ca_file"},
		{"nothing allowed", func(c *config.Executor) { c.Containers, c.Commands = nil, nil }, "at least one entry"},
		{"unknown op", func(c *config.Executor) { c.Containers["web"] = []string{"remove"} }, `unknown operation "remove"`},
		{"no ops", func(c *config.Executor) { c.Containers["web"] = nil }, "list the allowed operations"},
		{"bad container", func(c *config.Executor) { c.Containers["../web"] = []string{"status"} }, "invalid container name"},
		{"bad command name", func(c *config.Executor) { c.Commands["Re load"] = c.Commands["reload"] }, "invalid command name"},
		{"empty argv", func(c *config.Executor) { c.Commands["x"] = config.DockerCommand{Container: "web"} }, "non-empty list"},
		{"bad user", func(c *config.Executor) {
			c.Commands["x"] = config.DockerCommand{Container: "web", Command: []string{"id"}, User: "root;id"}
		}, "user must be"},
		{"relative work_dir", func(c *config.Executor) {
			c.Commands["x"] = config.DockerCommand{Container: "web", Command: []string{"id"}, WorkDir: "srv"}
		}, "work_dir must be absolute"},
		{"old api", func(c *config.Executor) { c.APIVersion = "1.24" }, "api_version"},
		{"bad api", func(c *config.Executor) { c.APIVersion = "v2" }, "api_version"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := dockerConfig("tcp://docker-proxy:2375")
			tc.edit(&c)
			_, err := New("dock", c, Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestDockerPlanChecksTheAllowlist(t *testing.T) {
	d, err := New("dock", dockerConfig("tcp://docker-proxy:2375"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]string{
		"restart db":            `container "db" is not allowlisted`,
		"stop web":              `container "web" does not allow stop`,
		"healthy db":            `container "db" is not allowlisted`,
		"exec shell":            `command "shell" is not configured`,
		"remove web":            `unknown operation "remove"`,
		"restart web now":       "expected",
		"restart ${container}":  "not allowlisted",
		"restart $APPROK_PARAM": "not allowlisted",
		"# only a comment\n":    "no operation",
		"":                      "no operation",
	}
	for code, want := range refused {
		if _, err := d.(Declarative).Plan(code); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Plan(%q) = %v, want an error containing %q", code, err, want)
		}
	}
	lines, err := d.(Declarative).Plan("# reload config\nrestart web\n\nexec reload\nhealthy web\nstart worker\nstop worker\nstatus worker\nrunning worker\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"restart container web (killed after 10s if it does not stop)",
		"run command reload in container web as user www in /srv: nginx -s reload",
		"check that container web is healthy",
		"start container worker",
		"stop container worker (killed after 10s)",
		"show the state of container worker",
		"check that container worker is running",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("plan\n%q\nwant\n%q", lines, want)
	}
	if got := quoteArgv([]string{"sh", "-c", "echo $HOME; ls"}); got != `sh -c "echo $HOME; ls"` {
		t.Errorf("quoteArgv = %s", got)
	}
}

func TestDockerRestart(t *testing.T) {
	f, d := newDockerFake(t)
	res, log, err := dockerExec(t, d, ModeRun, "restart web", nil, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v, err %v, log %s", res, err, log)
	}
	id := f.Get("web").ID
	want := []string{"GET /_ping", "GET /containers/web/json", "POST /containers/" + id + "/restart?t=10", "GET /containers/" + id + "/json"}
	if got := f.Requests(); !slices.Equal(got, want) {
		t.Fatalf("requests %q, want %q", got, want)
	}
	for _, v := range f.Versions() {
		if v != "1.57" {
			t.Fatalf("API version %s, want the negotiated 1.57", v)
		}
	}
	if !strings.Contains(log, "restart container web") || !strings.Contains(log, "done: container web is running") {
		t.Fatalf("log %q", log)
	}
	if res.Sandbox != d.Isolation() {
		t.Errorf("result names %q, want the configured %q", res.Sandbox, d.Isolation())
	}
}

func TestDockerStartStop(t *testing.T) {
	f, d := newDockerFake(t)
	res, log, err := dockerExec(t, d, ModeRun, "start worker\nstart worker", nil, 5*time.Second)
	if err != nil || !res.OK() || !f.Get("worker").Running {
		t.Fatalf("res %+v, err %v, log %s", res, err, log)
	}
	if !strings.Contains(log, "nothing to do: container worker was already running") {
		t.Fatalf("second start not reported as no-op: %q", log)
	}
	res, _, err = dockerExec(t, d, ModeRun, "stop worker", nil, 5*time.Second)
	if err != nil || !res.OK() || f.Get("worker").Running {
		t.Fatalf("stop: res %+v, err %v", res, err)
	}
	if !slices.Contains(f.Requests(), "POST /containers/"+f.Get("worker").ID+"/stop?t=10") {
		t.Fatalf("stop timeout not sent: %q", f.Requests())
	}
}

func TestDockerChecks(t *testing.T) {
	f, d := newDockerFake(t)
	for code, exit := range map[string]int{"running web": 0, "healthy web": 0, "running worker": 1, "status worker": 0} {
		res, log, err := dockerExec(t, d, ModeTest, code, nil, 5*time.Second)
		if err != nil || res.ExitCode != exit {
			t.Errorf("%s: exit %d (err %v), want %d; log %s", code, res.ExitCode, err, exit, log)
		}
	}
	f.Add("web", dockerfake.Container{Image: "nginx:1", Running: true, Health: "starting"})
	if res, _, _ := dockerExec(t, d, ModeTest, "healthy web", nil, 5*time.Second); res.ExitCode != 1 {
		t.Errorf("starting container counted as healthy: %+v", res)
	}
	// A failing check stops the remaining operations.
	before := len(posts(f))
	if res, _, _ := dockerExec(t, d, ModeRun, "running worker\nrestart web", nil, 5*time.Second); res.ExitCode != 1 || len(posts(f)) != before {
		t.Errorf("operation after a failed check ran: %+v, %q", res, posts(f))
	}
}

func TestDockerExecCapturesOutputAndExitCode(t *testing.T) {
	f, d := newDockerFake(t)
	f.Exec = func(cmd []string) dockerfake.Result {
		if cmd[0] == "sh" {
			return dockerfake.Result{Stderr: "boom\n", Exit: 3}
		}
		return dockerfake.Result{Stdout: "reloaded\n", Stderr: "warn: x\n"}
	}
	res, log, err := dockerExec(t, d, ModeRun, "exec reload", nil, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v, err %v, log %s", res, err, log)
	}
	if !strings.Contains(log, "reloaded\n") || !strings.Contains(log, "warn: x\n") {
		t.Fatalf("output missing: %q", log)
	}
	res, log, err = dockerExec(t, d, ModeRun, "exec fail\nrestart web", nil, 5*time.Second)
	if err != nil || res.ExitCode != 3 || !strings.Contains(log, "boom") {
		t.Fatalf("res %+v, err %v, log %s", res, err, log)
	}
	if slices.Contains(f.Requests(), "POST /containers/"+f.Get("web").ID+"/restart?t=10") {
		t.Fatal("restart ran after the failed exec")
	}
}

// Nothing from a run request can choose the container or the command: the
// environment (parameters) is ignored and the code only names allowlisted
// entries whose details come from the configuration.
func TestDockerRequestCannotChangeContainerOrCommand(t *testing.T) {
	f, d := newDockerFake(t)
	env := map[string]string{
		"APPROK_PARAM_CONTAINER": "db", "APPROK_PARAM_CMD": "rm -rf /", "DOCKER_HOST": "tcp://evil:2375",
		"APPROK_RUN_ID": "run1", "APPROK_PART": "p", "APPROK_DRY_RUN": "0",
	}
	res, _, err := dockerExec(t, d, ModeRun, "exec reload\nrestart web", env, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v, err %v", res, err)
	}
	webID := f.Get("web").ID
	for _, r := range f.Requests() {
		_, path, _ := strings.Cut(r, " ")
		if c, ok := strings.CutPrefix(path, "/containers/"); ok && !strings.HasPrefix(c, "web/") && !strings.HasPrefix(c, webID+"/") {
			t.Fatalf("request reached a container that is not in the code: %s", r)
		}
	}
	bodies := f.ExecBodies()
	if len(bodies) != 1 {
		t.Fatalf("exec bodies %v", bodies)
	}
	b := bodies[0]
	if got := b["Cmd"].([]any); len(got) != 3 || got[0] != "nginx" || got[1] != "-s" || got[2] != "reload" {
		t.Errorf("Cmd %v, want the configured argv", got)
	}
	if b["User"] != "www" || b["WorkingDir"] != "/srv" || b["Env"] != nil || b["Privileged"] != nil || b["AttachStdin"] != false {
		t.Errorf("exec body %v, want only the configured fields", b)
	}
	// Code that tries to name something else is refused before any request.
	n := len(f.Requests())
	for _, code := range []string{"restart db", "restart $APPROK_PARAM_CONTAINER", "exec rm", "stop web"} {
		if _, _, err := dockerExec(t, d, ModeRun, code, env, time.Second); err == nil {
			t.Errorf("%q ran", code)
		}
	}
	if len(f.Requests()) != n {
		t.Fatalf("refused code still sent requests: %q", f.Requests()[n:])
	}
	// The language field cannot switch the executor to scripts.
	s, _ := d.Prepare(context.Background(), "run1")
	if _, err := s.Exec(context.Background(), ExecRequest{Mode: ModeRun, Part: "p", Language: "sh", Code: "restart web"}, &bytes.Buffer{}); err == nil {
		t.Error("language sh accepted")
	}
}

// Docker resolves ID prefixes too; an allowlisted name must never reach a
// different container whose ID happens to start with it.
func TestDockerNameMustMatchExactly(t *testing.T) {
	f := dockerfake.New(t)
	f.Add("other", dockerfake.Container{ID: "abc" + strings.Repeat("0", 61), Running: true})
	c := dockerConfig(tcpEndpoint(f))
	c.Containers = map[string][]string{"abc": {"restart"}}
	ex, err := New("dock", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = dockerExec(t, ex.(*Docker), ModeRun, "restart abc", nil, time.Second)
	if err == nil || !strings.Contains(err.Error(), "no container with exactly this name") {
		t.Fatalf("err %v", err)
	}
	if p := posts(f); len(p) != 0 {
		t.Fatalf("restart sent to another container: %q", p)
	}
}

func TestDockerDryRunChangesNothing(t *testing.T) {
	f, d := newDockerFake(t)
	res, log, err := dockerExec(t, d, ModeDryRun, "restart web\nexec reload\nstart worker\nhealthy web", nil, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v, err %v, log %s", res, err, log)
	}
	if p := posts(f); len(p) != 0 {
		t.Fatalf("dry run changed something: %q", p)
	}
	for _, want := range []string{"would restart container web", "would run command reload in container web", "would start container worker; container worker is exited", "ok: container web is running"} {
		if !strings.Contains(log, want) {
			t.Errorf("dry run log misses %q:\n%s", want, log)
		}
	}
	// An exec that could not run fails the dry run already.
	f.Containers["web"].Running = false
	if res, log, err := dockerExec(t, d, ModeDryRun, "exec reload", nil, 5*time.Second); err != nil || res.ExitCode != 1 || !strings.Contains(log, "cannot run command reload") {
		t.Fatalf("dry run of exec on a stopped container: %+v %v %s", res, err, log)
	}
}

func TestDockerTimeoutAndCancel(t *testing.T) {
	f, d := newDockerFake(t)
	f.Exec = func([]string) dockerfake.Result { return dockerfake.Result{Stdout: "started\n", Hang: true} }
	start := time.Now()
	res, log, err := dockerExec(t, d, ModeRun, "exec reload", nil, 300*time.Millisecond)
	if err != nil || !res.TimedOut || res.ExitCode != -1 || res.OK() {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("timeout took %s", time.Since(start))
	}
	if !strings.Contains(log, "started") || !strings.Contains(log, "may still run in the container") {
		t.Fatalf("log %q", log)
	}

	s, _ := d.Prepare(context.Background(), "run1")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	res, err = s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p", Language: DockerLanguage, Code: "exec reload", Timeout: time.Minute}, &bytes.Buffer{})
	if err != nil || !res.Canceled || res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("cancel: res %+v, err %v", res, err)
	}
}

func TestDockerErrorMapping(t *testing.T) {
	tests := []struct {
		name   string
		code   string
		status map[string]int
		body   string
		setup  func(f *dockerfake.Server)
		want   string
		not    string
	}{
		{name: "missing container", code: "restart web", setup: func(f *dockerfake.Server) { delete(f.Containers, "web") },
			want: "inspect container web: not found (404): No such container: web"},
		{name: "proxy refuses", code: "restart web", status: map[string]int{"POST /containers/{web}/restart": 403},
			body: "<html><body>403 Forbidden secret-ish proxy page</body></html>",
			want: "restart container web: refused by the endpoint (403)", not: "html"},
		{name: "daemon error", code: "restart web", status: map[string]int{"POST /containers/{web}/restart": 500},
			body: `{"message":"cannot restart:\n\u001b[31mdisk full"}`, want: "Docker API answered 500: cannot restart:  [31mdisk full"},
		{name: "exec on stopped container", code: "exec reload", setup: func(f *dockerfake.Server) { f.Containers["web"].Running = false },
			want: ""},
		{name: "ping refused", code: "status web", status: map[string]int{"GET /_ping": 403}, want: "ping the Docker API: refused"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, d := newDockerFake(t)
			status := map[string]int{}
			for k, v := range tc.status {
				status[strings.ReplaceAll(k, "{web}", f.Get("web").ID)] = v
			}
			f.Status, f.Body = status, tc.body
			if tc.setup != nil {
				tc.setup(f)
			}
			res, log, err := dockerExec(t, d, ModeRun, tc.code, nil, 5*time.Second)
			if tc.want == "" { // a semantic failure: exit 1, no error
				if err != nil || res.ExitCode != 1 || !strings.Contains(log, "cannot run command reload") {
					t.Fatalf("res %+v, err %v, log %s", res, err, log)
				}
				return
			}
			var ae *apiError
			if err == nil || !strings.Contains(err.Error(), tc.want) || !errors.As(err, &ae) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if tc.not != "" && strings.Contains(err.Error(), tc.not) {
				t.Fatalf("error repeats the response body: %v", err)
			}
		})
	}
	// Unreachable endpoint: a plain error, no hang.
	c := dockerConfig("tcp://127.0.0.1:1")
	c.ConnectTimeout = config.Duration(time.Second)
	ex, _ := New("dock", c, Options{})
	if _, _, err := dockerExec(t, ex.(*Docker), ModeRun, "status web", nil, 5*time.Second); err == nil {
		t.Fatal("unreachable endpoint did not fail")
	}
}

func TestDockerAPIVersion(t *testing.T) {
	for daemon, want := range map[string]string{"1.44": "1.44", "1.99": "1.57", "": "1.57"} {
		f, d := newDockerFake(t)
		f.APIVersion = daemon
		if _, _, err := dockerExec(t, d, ModeTest, "status web", nil, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		if v := f.Versions(); len(v) == 0 || v[0] != want {
			t.Errorf("daemon %q: used %v, want %s", daemon, v, want)
		}
	}
	f, d := newDockerFake(t)
	f.APIVersion = "1.30"
	if _, _, err := dockerExec(t, d, ModeTest, "status web", nil, 5*time.Second); err == nil || !strings.Contains(err.Error(), "older than") {
		t.Errorf("old daemon: %v", err)
	}
	// A pinned version skips the negotiation.
	c := dockerConfig(tcpEndpoint(f))
	c.APIVersion = "1.47"
	ex, _ := New("dock", c, Options{})
	n := len(f.Requests())
	if _, _, err := dockerExec(t, ex.(*Docker), ModeTest, "status web", nil, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := f.Requests()[n:]; got[0] != "GET /containers/web/json" {
		t.Errorf("pinned version still pinged: %q", got)
	}
}

func TestDockerUnixAndTLSEndpoints(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "proxy.sock")
	f := dockerfake.NewUnix(t, sock)
	f.Add("web", dockerfake.Container{Running: true})
	ex, err := New("dock", dockerConfig("unix://"+sock), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res, _, err := dockerExec(t, ex.(*Docker), ModeTest, "running web", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("unix: res %+v, err %v", res, err)
	}

	ts := dockerfake.NewTLS(t)
	ts.Add("web", dockerfake.Container{Running: true})
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(ts.URL, "https://")
	c := dockerConfig("tcp://" + host)
	c.TLS.CAFile = ca
	ex, err = New("dock", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res, _, err := dockerExec(t, ex.(*Docker), ModeTest, "running web", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("tls: res %+v, err %v", res, err)
	}
	// Without the CA the server certificate is not trusted.
	ex, _ = New("dock", dockerConfig("https://"+host), Options{})
	if _, _, err := dockerExec(t, ex.(*Docker), ModeTest, "running web", nil, 5*time.Second); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
}

// The configuration is the executor's isolation: every change that alters
// what an operation does changes it (and closes open approvals as stale);
// reordering and credentials do not.
func TestDockerIsolationCoversTheConfig(t *testing.T) {
	iso := func(edit func(c *config.Executor)) string {
		c := dockerConfig("tcp://docker-proxy:2375")
		if edit != nil {
			edit(&c)
		}
		ex, err := New("dock", c, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return Isolation(ex)
	}
	base := iso(nil)
	if !strings.HasPrefix(base, "docker API at tcp://docker-proxy:2375, allowlist ") {
		t.Fatalf("isolation %q", base)
	}
	changes := map[string]func(c *config.Executor){
		"endpoint":     func(c *config.Executor) { c.Endpoint = "tcp://other-proxy:2375" },
		"api version":  func(c *config.Executor) { c.APIVersion = "1.47" },
		"stop timeout": func(c *config.Executor) { c.StopTimeout = config.Duration(time.Minute) },
		"new op":       func(c *config.Executor) { c.Containers["web"] = []string{"status", "restart", "stop"} },
		"new container": func(c *config.Executor) {
			c.Containers["db"] = []string{"status"}
		},
		"argv": func(c *config.Executor) {
			c.Commands["reload"] = config.DockerCommand{Container: "web", Command: []string{"nginx", "-s", "stop"}, User: "www", WorkDir: "/srv"}
		},
		"user": func(c *config.Executor) {
			c.Commands["reload"] = config.DockerCommand{Container: "web", Command: []string{"nginx", "-s", "reload"}, User: "root", WorkDir: "/srv"}
		},
		"exec container": func(c *config.Executor) {
			c.Commands["reload"] = config.DockerCommand{Container: "worker", Command: []string{"nginx", "-s", "reload"}, User: "www", WorkDir: "/srv"}
		},
	}
	for name, edit := range changes {
		if iso(edit) == base {
			t.Errorf("%s change does not change the isolation", name)
		}
	}
	same := map[string]func(c *config.Executor){
		"reordered ops":   func(c *config.Executor) { c.Containers["web"] = []string{"restart", "status"} },
		"connect timeout": func(c *config.Executor) { c.ConnectTimeout = config.Duration(time.Minute) },
	}
	for name, edit := range same {
		if iso(edit) != base {
			t.Errorf("%s changes the isolation", name)
		}
	}
}

func TestDemux(t *testing.T) {
	frame := func(stream byte, s string) []byte {
		h := make([]byte, 8)
		h[0] = stream
		binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
		return append(h, s...)
	}
	var in bytes.Buffer
	in.Write(frame(1, "out\n"))
	in.Write(frame(2, "err\n"))
	var out bytes.Buffer
	if err := demux(&out, &in); err != nil || out.String() != "out\nerr\n" {
		t.Fatalf("demux = %q, %v", out.String(), err)
	}
	out.Reset()
	if err := demux(&out, strings.NewReader("plain tty output\n")); err != nil || out.String() != "plain tty output\n" {
		t.Fatalf("raw stream = %q, %v", out.String(), err)
	}
	out.Reset()
	if err := demux(&out, strings.NewReader("hi")); err != nil || out.String() != "hi" {
		t.Fatalf("short raw stream = %q, %v", out.String(), err)
	}
	// D5: a frame that announces more bytes than arrive is an error, not a
	// silent end of the output.
	truncated := frame(1, "abcdef")[:10]
	out.Reset()
	if err := demux(&out, bytes.NewReader(truncated)); !errors.Is(err, errTruncatedStream) || out.String() != "ab" {
		t.Fatalf("truncated = %q, %v", out.String(), err)
	}
	// A partial frame header after a complete frame is cut off too.
	partial := append(frame(1, "ok"), 1, 0, 0)
	out.Reset()
	if err := demux(&out, bytes.NewReader(partial)); !errors.Is(err, errTruncatedStream) || out.String() != "ok" {
		t.Fatalf("partial header = %q, %v", out.String(), err)
	}
	// A complete frame followed by a clean end is fine.
	out.Reset()
	if err := demux(&out, bytes.NewReader(frame(2, "done"))); err != nil || out.String() != "done" {
		t.Fatalf("complete = %q, %v", out.String(), err)
	}
}

func TestDockerSessionHasNoValues(t *testing.T) {
	_, d := newDockerFake(t)
	s, _ := d.Prepare(context.Background(), "run1")
	if err := s.Put(context.Background(), "files/helper.sh", []byte("x")); err != nil {
		t.Errorf("action files must be accepted (they belong to other executors): %v", err)
	}
	if err := s.Put(context.Background(), "in/value", []byte("x")); err == nil {
		t.Error("input accepted")
	}
	if _, err := s.Get(context.Background(), "out/value", 10); err == nil {
		t.Error("output returned")
	}
	if running, _, err := d.Status(context.Background(), "run1"); running || err != nil {
		t.Errorf("status %v %v", running, err)
	}
}

// D1: the container "abc" is removed right after the lookup and a container
// "victim" whose ID starts with "abc" is created. Docker resolves a full ID,
// then a name, then an ID prefix, so an action sent by name would hit victim.
// Every action after the lookup must use the full ID from the inspect
// instead.
func TestDockerActionUsesInspectedIDAfterRecreate(t *testing.T) {
	for _, code := range []string{"restart abc", "exec touch"} {
		t.Run(code, func(t *testing.T) {
			f := dockerfake.New(t)
			abcID := "abc" + strings.Repeat("1", 61)
			f.Add("abc", dockerfake.Container{ID: abcID, Running: true})
			swapped := false
			f.AfterInspect = func() {
				if swapped {
					return
				}
				swapped = true
				delete(f.Containers, "abc")
				f.Containers["victim"] = &dockerfake.Container{ID: "abc" + strings.Repeat("0", 61), Running: true}
			}
			c := dockerConfig(tcpEndpoint(f))
			c.Containers = map[string][]string{"abc": {"restart"}}
			c.Commands = map[string]config.DockerCommand{"touch": {Container: "abc", Command: []string{"true"}}}
			ex, err := New("dock", c, Options{})
			if err != nil {
				t.Fatal(err)
			}
			res, log, err := dockerExec(t, ex.(*Docker), ModeRun, code, nil, 5*time.Second)
			if !swapped {
				t.Fatal("the inspect hook did not run")
			}
			if err == nil || !strings.Contains(err.Error(), "not found (404)") {
				t.Errorf("run on a removed container: err %v, res %+v, log %s; want 404", err, res, log)
			}
			containerPosts := 0
			for _, r := range posts(f) {
				if !strings.HasPrefix(r, "POST /containers/") {
					continue // exec start and inspect of an exec instance use the exec ID
				}
				containerPosts++
				if !strings.HasPrefix(r, "POST /containers/"+abcID+"/") {
					t.Errorf("action not addressed to the inspected container ID: %s", r)
				}
			}
			if containerPosts == 0 {
				t.Errorf("no action sent at all: %q", f.Requests())
			}
		})
	}
}

// D2: a proxy that accepts connections but never answers /_ping must not make
// a parallel run wait past its own timeout, and the ping itself is bounded by
// connect_timeout.
func TestDockerHangingPingDoesNotBlockOtherRuns(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(hang.Close)
	c := dockerConfig("tcp://" + strings.TrimPrefix(hang.URL, "http://"))
	c.ConnectTimeout = config.Duration(10 * time.Second)
	ex, err := New("dock", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	d := ex.(*Docker)

	firstDone := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		_, _, _ = dockerExec(t, d, ModeRun, "status web", nil, 3*time.Second)
		firstDone <- time.Since(start)
	}()
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	res, _, err := dockerExec(t, d, ModeRun, "status web", nil, 300*time.Millisecond)
	second := time.Since(start)
	if err == nil && !res.TimedOut {
		t.Errorf("second run on a hanging proxy did not fail: %+v", res)
	}
	if second > 1500*time.Millisecond {
		t.Errorf("second run took %s, want about its 300ms timeout", second)
	}
	if first := <-firstDone; first > 5*time.Second {
		t.Errorf("first run took %s", first)
	}
}

func TestDockerPingHasItsOwnTimeout(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(hang.Close)
	c := dockerConfig("tcp://" + strings.TrimPrefix(hang.URL, "http://"))
	c.ConnectTimeout = config.Duration(300 * time.Millisecond)
	ex, err := New("dock", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, _, err = dockerExec(t, ex.(*Docker), ModeRun, "status web", nil, 10*time.Second)
	if took := time.Since(start); err == nil || took > 2*time.Second {
		t.Errorf("ping on a hanging proxy: err %v after %s, want a failure after about connect_timeout (300ms)", err, took)
	}
}

// D6: work_dir is shown quoted in the approval view like argv, so spaces,
// quotes or control characters in the path cannot blur the line.
func TestDockerPlanQuotesWorkDir(t *testing.T) {
	for dir, want := range map[string]string{
		"/srv":             "in /srv:",
		"/srv: echo ok":    `in "/srv: echo ok":`,
		"/srv/\"quoted\"":  `in "/srv/\"quoted\"":`,
		"/srv/line\nbreak": `in "/srv/line\nbreak":`,
		"/srv/tab\there":   `in "/srv/tab\there":`,
		"/srv/back\\slash": `in "/srv/back\\slash":`,
	} {
		c := dockerConfig("tcp://docker-proxy:2375")
		c.Commands["reload"] = config.DockerCommand{Container: "web", Command: []string{"nginx", "-s", "reload"}, WorkDir: dir}
		ex, err := New("dock", c, Options{})
		if err != nil {
			t.Fatal(err)
		}
		lines, err := ex.(Declarative).Plan("exec reload")
		if err != nil {
			t.Fatal(err)
		}
		if len(lines) != 1 || !strings.Contains(lines[0], want) {
			t.Errorf("work_dir %q: plan %q, want it to contain %q", dir, lines, want)
		}
	}
}

// A failed lookup after a successful start, stop or restart is reported as a
// warning in the part output instead of being swallowed; the part still
// succeeds.
func TestDockerWarnsWhenInspectAfterActionFails(t *testing.T) {
	f, d := newDockerFake(t)
	f.InspectStatus = func(n int) int {
		if n == 2 { // the lookup after the restart
			return http.StatusBadGateway
		}
		return 0
	}
	res, log, err := dockerExec(t, d, ModeRun, "restart web", nil, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v, err %v, log %s", res, err, log)
	}
	if !strings.Contains(log, "warning: restart was sent, but the state of container web afterwards could not be read") || !strings.Contains(log, "502") {
		t.Fatalf("missing warning in log: %q", log)
	}
	if strings.Contains(log, "done: container web") {
		t.Fatalf("state reported although the lookup failed: %q", log)
	}
}

func TestDockerProbeChecks(t *testing.T) {
	f := dockerfake.New(t)
	c := dockerConfig(tcpEndpoint(f))
	for _, code := range []string{"status web", "running web\nhealthy web"} {
		c.Probes = map[string]config.Probe{"p": {Code: code}}
		if _, err := New("dock", c, Options{}); err != nil {
			t.Errorf("%q refused: %v", code, err)
		}
	}
	for code, want := range map[string]string{
		"restart web":              `"restart" changes things`,
		"exec reload":              `"exec" changes things`,
		"status web\nstart worker": `"start" changes things`,
		"status db":                "is not allowlisted",
		"":                         "no operation",
		"healthy web extra":        `expected "<operation> <name>"`,
	} {
		c.Probes = map[string]config.Probe{"p": {Code: code}}
		if _, err := New("dock", c, Options{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", code, err, want)
		}
	}
	if len(f.Requests()) != 0 {
		t.Fatalf("checking probes talked to Docker: %q", f.Requests())
	}
}

// D5: a proxy that ends the exec stream inside a frame must fail the part,
// with the "output cut off" message in the error, instead of ending quietly.
func TestDockerExecWithTruncatedStreamFails(t *testing.T) {
	f, d := newDockerFake(t)
	f.Exec = func([]string) dockerfake.Result {
		return dockerfake.Result{Stdout: "only-part", Truncate: 100}
	}
	res, log, err := dockerExec(t, d, ModeRun, "exec reload", nil, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "output cut off") {
		t.Fatalf("truncated stream: err %v, res %+v, log %q", err, res, log)
	}
	if !strings.Contains(log, "only-part") {
		t.Errorf("the output that did arrive is missing from the log: %q", log)
	}

	// The same when the stream ends inside a frame header.
	f.Exec = func([]string) dockerfake.Result {
		return dockerfake.Result{Stdout: "whole", CutAfterFrames: 3}
	}
	_, _, err = dockerExec(t, d, ModeRun, "exec reload", nil, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "output cut off") {
		t.Fatalf("partial header: err %v", err)
	}
}

// D1 (names): an allowlisted name only reaches a container with exactly this
// name. A container whose name differs only in case, or whose ID starts with
// the name, is not the allowlisted container.
func TestDockerNameIsNotMatchedByCaseOrIDPrefix(t *testing.T) {
	for name, other := range map[string]dockerfake.Container{
		"different case": {ID: strings.Repeat("b", 64), Running: true},
		"ID prefix":      {ID: "web" + strings.Repeat("c", 61), Running: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := dockerfake.New(t)
			otherName := "WEB"
			if name == "ID prefix" {
				otherName = "other"
			}
			f.Add(otherName, other)
			c := dockerConfig(tcpEndpoint(f))
			c.Containers = map[string][]string{"web": {"restart"}}
			ex, err := New("dock", c, Options{})
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = dockerExec(t, ex.(*Docker), ModeRun, "restart web", nil, time.Second)
			if err == nil {
				t.Fatal("restart on a container that is not exactly web succeeded")
			}
			if p := posts(f); len(p) != 0 {
				t.Fatalf("restart sent: %q", p)
			}
		})
	}
}

// dockerMan recreates a container on every update: same name, new ID. The
// allowlist is about names, so approk must look the name up again on every
// run (and every step) and never keep an ID from an earlier one.
func TestDockerResolvesNamesAgainOnEveryRun(t *testing.T) {
	f, d := newDockerFake(t)
	first := f.Get("web").ID
	if res, log, err := dockerExec(t, d, ModeRun, "restart web", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("first run: %+v %v %s", res, err, log)
	}
	if got := posts(f); len(got) != 1 || !strings.Contains(got[0], "/containers/"+first+"/restart") {
		t.Fatalf("first run posts %v, want the first ID %s", got, first)
	}

	// The container is replaced: same name, new ID, as after an update.
	f.Add("web", dockerfake.Container{Image: "nginx:2", Running: true, Health: "healthy"})
	second := f.Get("web").ID
	if second == first {
		t.Fatal("the fake did not create a new ID")
	}
	res, log, err := dockerExec(t, d, ModeRun, "restart web\nhealthy web", nil, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("second run: %+v %v %s", res, err, log)
	}
	got := posts(f)
	if len(got) != 2 || !strings.Contains(got[1], "/containers/"+second+"/restart") || strings.Contains(got[1], first) {
		t.Fatalf("second run posts %v, want the new ID %s and never the old one", got, second)
	}
	if !strings.Contains(log, "image nginx:2") {
		t.Fatalf("the second run did not see the new container: %s", log)
	}
}

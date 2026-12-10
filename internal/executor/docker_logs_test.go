package executor

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/dockerfake"
)

// logsConfig is dockerConfig with logs and inspect allowed on web.
func logsConfig(endpoint string) config.Executor {
	c := dockerConfig(endpoint)
	c.Containers["web"] = []string{"status", "restart", "logs", "inspect"}
	return c
}

func newLogsFake(t *testing.T) (*dockerfake.Server, *Docker) {
	t.Helper()
	f := dockerfake.New(t)
	f.Add("web", dockerfake.Container{Image: "nginx:1", Running: true, Health: "healthy"})
	f.Add("worker", dockerfake.Container{Image: "worker:2", Running: false})
	ex, err := New("dock", logsConfig(tcpEndpoint(f)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	return f, ex.(*Docker)
}

func TestDockerLogsAndInspectArePlannedAndChecked(t *testing.T) {
	d, err := New("dock", logsConfig("tcp://docker-proxy:2375"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	plan := d.(Declarative).Plan
	lines, err := plan("logs web\nlogs web 20\ninspect web\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"show the last 100 log lines of container web (at most 256 KiB)",
		"show the last 20 log lines of container web (at most 256 KiB)",
		"show the details of container web (state, health, restarts, ports, mounts; never its environment, command or labels)",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("plan\n%q\nwant\n%q", lines, want)
	}
	refused := map[string]string{
		"logs worker":    `container "worker" does not allow logs`, // not in its list
		"inspect worker": `container "worker" does not allow inspect`,
		"logs db":        `container "db" is not allowlisted`,
		"logs web 0":     "lines must be a number from 1 to 1000",
		"logs web 1001":  "lines must be a number from 1 to 1000",
		"logs web many":  "lines must be a number from 1 to 1000",
		"logs web 5 6":   `expected "logs <container> [lines]"`,
		"logs":           `expected "logs <container> [lines]"`,
		"inspect web 5":  `expected "<operation> <name>"`,
	}
	for code, wantErr := range refused {
		if _, err := plan(code); err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("Plan(%q) = %v, want an error containing %q", code, err, wantErr)
		}
	}
}

func TestDockerLogsPrintsTheLastLines(t *testing.T) {
	f, d := newLogsFake(t)
	var all []string
	for i := 1; i <= 50; i++ {
		all = append(all, fmt.Sprintf("2026-01-01T10:00:%02dZ line %d", i, i))
	}
	f.Containers["web"].Logs = all
	f.Containers["web"].StderrLogs = []string{"2026-01-01T10:01:00Z warn from stderr"}

	res, log, err := dockerExec(t, d, ModeRun, "logs web 3", nil, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v, err %v, log %s", res, err, log)
	}
	for _, want := range []string{"container web: last 3 log lines", "line 48", "line 49", "line 50", "warn from stderr"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "line 47") {
		t.Errorf("log has more than the last 3 lines:\n%s", log)
	}
	id := f.Get("web").ID
	want := []string{"GET /_ping", "GET /containers/web/json", "GET /containers/" + id + "/logs?stderr=1&stdout=1&tail=3&timestamps=1"}
	if got := f.Requests(); !slices.Equal(got, want) {
		t.Errorf("requests %q, want %q", got, want)
	}
	if p := posts(f); len(p) != 0 {
		t.Errorf("logs sent a state-changing request: %q", p)
	}

	// The default is 100 lines.
	f.Containers["web"].Logs = append(slices.Repeat([]string{"old"}, 150), "newest")
	_, log, _ = dockerExec(t, d, ModeRun, "logs web", nil, 5*time.Second)
	if n := strings.Count(log, "old\n"); n != 99 || !strings.Contains(log, "newest") {
		t.Errorf("default tail: %d old lines (want 99) and the newest one: %v", n, strings.Contains(log, "newest"))
	}
}

func TestDockerLogsOutputIsCapped(t *testing.T) {
	f, d := newLogsFake(t)
	f.Containers["web"].Logs = slices.Repeat([]string{strings.Repeat("x", 1000)}, 400) // about 400 KB
	res, log, err := dockerExec(t, d, ModeRun, "logs web 400", nil, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if len(log) > maxDockerLogBytes+1024 || !strings.Contains(log, "log output cut after 256 KiB") {
		t.Errorf("log is %d bytes, cut message present: %v", len(log), strings.Contains(log, "log output cut"))
	}
}

func TestDockerLogsErrorNamesTheOperation(t *testing.T) {
	f, d := newLogsFake(t)
	f.Status = map[string]int{}
	id := f.Get("web").ID
	f.Status["GET /containers/"+id+"/logs"] = 403
	f.Body = `{"message":"logs are not allowed here"}`
	_, _, err := dockerExec(t, d, ModeRun, "logs web", nil, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "read the logs of container web") || !strings.Contains(err.Error(), "403") {
		t.Errorf("err = %v, want the operation and the status", err)
	}
}

// inspect shows the state, never the environment, command or labels.
func TestDockerInspectLeavesOutSecrets(t *testing.T) {
	f, d := newLogsFake(t)
	f.Containers["web"].Env = []string{"DB_PASSWORD=env-secret-value"}
	f.Containers["web"].RestartCount = 3
	res, log, err := dockerExec(t, d, ModeRun, "inspect web", nil, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v, err %v, log %s", res, err, log)
	}
	for _, want := range []string{`"name": "web"`, `"image": "nginx:1"`, `"state": "running"`, `"running": true`, `"restart_count": 3`,
		`"restart_policy": "unless-stopped"`, `"health": "healthy"`, `"80/tcp": "0.0.0.0:8080"`, `"bridge"`, "bind /usr/share/nginx/html ro"} {
		if !strings.Contains(log, want) {
			t.Errorf("inspect output lacks %q:\n%s", want, log)
		}
	}
	for _, secret := range []string{"env-secret-value", "DB_PASSWORD", "cmd-secret", "label-secret", f.Get("web").ID} {
		if strings.Contains(log, secret) {
			t.Errorf("inspect output contains %q:\n%s", secret, log)
		}
	}
	if p := posts(f); len(p) != 0 {
		t.Errorf("inspect sent a state-changing request: %q", p)
	}
}

// Both only read, so a dry run runs them for real.
func TestDockerLogsAndInspectRunInADryRun(t *testing.T) {
	f, d := newLogsFake(t)
	f.Containers["web"].Logs = []string{"hello from the container"}
	res, log, err := dockerExec(t, d, ModeDryRun, "logs web\ninspect web", nil, 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v, err %v, log %s", res, err, log)
	}
	if !strings.Contains(log, "hello from the container") || !strings.Contains(log, `"name": "web"`) || strings.Contains(log, "would ") {
		t.Errorf("a dry run did not run the read-only operations:\n%s", log)
	}
}

// A probe is shown to everyone who sees the action, so it does not get logs.
func TestDockerProbeRefusesLogsAndInspect(t *testing.T) {
	f := dockerfake.New(t)
	for _, code := range []string{"logs web", "inspect web"} {
		c := logsConfig(tcpEndpoint(f))
		c.Probes = map[string]config.Probe{"p": {Code: code}}
		if _, err := New("dock", c, Options{}); err == nil || !strings.Contains(err.Error(), "not allowed in a probe") {
			t.Errorf("probe %q: %v, want a refusal", code, err)
		}
	}
}

func TestDockerLogsLocksTheContainer(t *testing.T) {
	_, d := newLogsFake(t)
	got := d.TouchedContainers("logs web 5\ninspect web\nlogs web")
	if !slices.Equal(got, []string{"web"}) {
		t.Errorf("TouchedContainers = %q, want [web]", got)
	}
}

func TestCapWriter(t *testing.T) {
	var buf bytes.Buffer
	cw := &capWriter{w: &buf, left: 5}
	for _, s := range []string{"abc", "defg", "hij"} {
		if n, err := cw.Write([]byte(s)); n != len(s) || err != nil {
			t.Errorf("Write(%q) = %d, %v; want a full write", s, n, err)
		}
	}
	if buf.String() != "abcde" || !cw.cut {
		t.Errorf("buffer %q, cut %v; want %q, true", buf.String(), cw.cut, "abcde")
	}
}

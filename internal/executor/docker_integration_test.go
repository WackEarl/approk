package executor

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
)

// Integration test against a real Docker Engine behind a socket proxy. CI
// starts the proxies and a target container (see .github/workflows/ci.yml):
//
//	APPROK_DOCKER_ENDPOINT          proxy with CONTAINERS, POST and EXEC
//	APPROK_DOCKER_READONLY_ENDPOINT proxy with CONTAINERS only (no POST)
//	APPROK_DOCKER_CONTAINER         a running container with a healthcheck
func TestDockerIntegration(t *testing.T) {
	endpoint, target := os.Getenv("APPROK_DOCKER_ENDPOINT"), os.Getenv("APPROK_DOCKER_CONTAINER")
	if endpoint == "" || target == "" {
		t.Skip("set APPROK_DOCKER_ENDPOINT and APPROK_DOCKER_CONTAINER to run against a real Docker Engine")
	}
	cfg := func(ep string) *Docker {
		ex, err := New("dock", config.Executor{
			Type: "docker", Endpoint: ep, StopTimeout: config.Duration(2 * time.Second),
			Containers: map[string][]string{target: {"start", "stop", "restart", "status"}, "approk-it-missing": {"status"}},
			Commands: map[string]config.DockerCommand{
				"output": {Container: target, Command: []string{"sh", "-c", "echo to-stdout; echo to-stderr >&2; exit 4"}, WorkDir: "/tmp"},
				"slow":   {Container: target, Command: []string{"sleep", "30"}},
			},
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return ex.(*Docker)
	}
	d := cfg(endpoint)
	run := func(mode Mode, code string, timeout time.Duration) (ExecResult, string) {
		t.Helper()
		res, log, err := dockerExec(t, d, mode, code, nil, timeout)
		if err != nil {
			t.Fatalf("%s: %v\n%s", code, err, log)
		}
		return res, log
	}
	waitHealthy := func() {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for {
			res, log := run(ModeTest, "healthy "+target, 10*time.Second)
			if res.OK() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("container never became healthy: %s", log)
			}
			time.Sleep(time.Second)
		}
	}

	waitHealthy()
	res, log := run(ModeRun, "exec output", 30*time.Second)
	if res.ExitCode != 4 || !strings.Contains(log, "to-stdout\n") || !strings.Contains(log, "to-stderr\n") {
		t.Fatalf("exec: exit %d, log %q", res.ExitCode, log)
	}
	if res, log := run(ModeDryRun, "stop "+target, 10*time.Second); !res.OK() || !strings.Contains(log, "would stop container") {
		t.Fatalf("dry run: %+v %s", res, log)
	}
	if res, _ := run(ModeTest, "running "+target, 10*time.Second); !res.OK() {
		t.Fatal("dry run stopped the container")
	}
	if res, log := run(ModeRun, "stop "+target+"\nstop "+target, 30*time.Second); !res.OK() || !strings.Contains(log, "already stopped") {
		t.Fatalf("stop: %+v %s", res, log)
	}
	if res, _ := run(ModeTest, "running "+target, 10*time.Second); res.ExitCode != 1 {
		t.Fatalf("running after stop: %+v", res)
	}
	if res, log := run(ModeRun, "start "+target, 30*time.Second); !res.OK() {
		t.Fatalf("start: %+v %s", res, log)
	}
	if res, log := run(ModeRun, "restart "+target, 30*time.Second); !res.OK() {
		t.Fatalf("restart: %+v %s", res, log)
	}
	waitHealthy()

	start := time.Now()
	if res, log := run(ModeRun, "exec slow", 2*time.Second); !res.TimedOut || time.Since(start) > 10*time.Second {
		t.Fatalf("timeout: %+v after %s, %s", res, time.Since(start), log)
	}
	if _, _, err := dockerExec(t, d, ModeTest, "status approk-it-missing", nil, 10*time.Second); err == nil || !strings.Contains(err.Error(), "not found (404)") {
		t.Fatalf("missing container: %v", err)
	}
	if ro := os.Getenv("APPROK_DOCKER_READONLY_ENDPOINT"); ro != "" {
		_, _, err := dockerExec(t, cfg(ro), ModeRun, "restart "+target, nil, 10*time.Second)
		if err == nil || !strings.Contains(err.Error(), "refused by the endpoint (403)") {
			t.Fatalf("read-only proxy: %v", err)
		}
	}
}

// TestDockerIntegrationNames checks against a real Docker Engine that an
// allowlisted name only reaches a container with exactly this name (review
// finding D1): not a container whose name differs in case. The ID prefix
// case is covered by the fake API tests, because a real engine assigns the
// IDs.
func TestDockerIntegrationNames(t *testing.T) {
	endpoint, target := os.Getenv("APPROK_DOCKER_ENDPOINT"), os.Getenv("APPROK_DOCKER_CONTAINER")
	if endpoint == "" || target == "" {
		t.Skip("set APPROK_DOCKER_ENDPOINT and APPROK_DOCKER_CONTAINER to run against a real Docker Engine")
	}
	d := func(containers map[string][]string) *Docker {
		ex, err := New("dock", config.Executor{
			Type: "docker", Endpoint: endpoint, StopTimeout: config.Duration(2 * time.Second),
			Containers: containers,
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return ex.(*Docker)
	}
	upper := strings.ToUpper(target)
	if upper == target {
		t.Skip("the target name has no lower case letters")
	}
	// The engine knows the target; the same name in upper case is another name.
	if _, _, err := dockerExec(t, d(map[string][]string{upper: {"status"}}), ModeTest, "status "+upper, nil, 10*time.Second); err == nil || (!strings.Contains(err.Error(), "not found") && !strings.Contains(err.Error(), "no container with exactly this name")) {
		t.Errorf("upper case name %q: %v, want refused", upper, err)
	}
	if _, _, err := dockerExec(t, d(map[string][]string{target: {"status"}}), ModeTest, "status "+target, nil, 10*time.Second); err != nil {
		t.Errorf("exact name %q: %v", target, err)
	}
}

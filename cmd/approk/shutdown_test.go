package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// shutdownBudget is how long the service may take to stop after SIGTERM.
// Docker sends SIGKILL after 10 s (exit code 137), so the service has to be
// well below that.
const shutdownBudget = 8 * time.Second

func slowActionWith(script string) string {
	return strings.Replace(slowActionTemplate, "      sleep 100\n", script, 1)
}

const slowActionTemplate = `id: slow
title: Slow action
description: Sleeps so that a run is active during a shutdown.
approval: none
parts:
  - id: wait
    title: Wait
    purpose: Keep a run active
    category: safe
    executor: local
    language: bash
    timeout: 120s
    targets: ["file:/tmp/approk-shutdown-test"]
    code: |
      # --- Sleep ---
      sleep 100
    test:
      run: |
        # --- Nothing to check ---
        true
`

// TestServeShutdownWithActiveRunAndLiveLog is the regression test for the
// rc4 finding "shutdown takes more than 10 s": with a run in flight and an
// open live-log stream the service must exit with 0 inside the budget, and
// the run must be left as interrupted with its locks kept so that a person
// can release them.
func TestServeShutdownWithActiveRunAndLiveLog(t *testing.T) {
	serveShutdownWithActiveRun(t, slowActionWith("      sleep 100\n"))
}

// A script that ignores SIGTERM (kill_grace is 10 s by default) must not hold
// the shutdown back or outlive approk: the run is interrupted inside the
// budget and the script process is gone.
func TestServeShutdownKillsScriptThatIgnoresTerm(t *testing.T) {
	pid := serveShutdownWithActiveRun(t, slowActionWith("      echo $$ > \"$APPROK_OUT/pid\"\n      trap '' TERM\n      sleep 100\n"))
	if pid > 1 {
		if err := syscall.Kill(pid, 0); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("script process %d is still alive after the shutdown", pid)
		}
	}
}

// serveShutdownWithActiveRun runs the shutdown scenario with the given action
// and returns the pid the script wrote to its out directory (0 if none).
func serveShutdownWithActiveRun(t *testing.T, actionYAML string) int {
	t.Helper()
	needLandlock(t) // the run's script must start for the shutdown to interrupt it
	addr := freePort(t)
	cfg, dir := writeConfig(t, addr)
	if err := os.WriteFile(filepath.Join(dir, "actions", "slow.yaml"), []byte(actionYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPROK_BOOTSTRAP_USER", "boot")
	bootFile := filepath.Join(t.TempDir(), "bootstrap.password")
	if err := os.WriteFile(bootFile, []byte("bootstrap password 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPROK_BOOTSTRAP_PASSWORD_FILE", bootFile)
	var errb bytes.Buffer
	done, stop := startServe(t, &errb, "-config", cfg)
	var stopped atomic.Bool
	t.Cleanup(func() { // do not leave the service running when the test fails early
		if !stopped.Load() {
			stop()
		}
	})
	base := "http://" + addr
	waitReady(t, base, &errb)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Jar: jar}
	var login struct {
		CSRF string `json:"csrf_token"`
	}
	postJSON(t, c, base+"/api/v1/auth/login", "", `{"username":"boot","password":"bootstrap password 1"}`, &login)
	var created struct {
		ID string `json:"run_id"`
	}
	postJSON(t, c, base+"/api/v1/actions/slow/runs", login.CSRF, `{"reason":"shutdown test"}`, &created)
	if created.ID == "" {
		t.Fatal("no run id")
	}
	waitRunState(t, c, base, created.ID, "running")
	time.Sleep(500 * time.Millisecond) // the script has started and installed its trap

	// Open the live log and keep it open: a stream like this must not hold
	// the shutdown back.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/api/v1/runs/"+created.ID+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	rd := bufio.NewReader(resp.Body)
	if line, err := rd.ReadString('\n'); err != nil || !strings.HasPrefix(line, "event:") {
		t.Fatalf("live log: first line %q, err %v", line, err)
	}

	start := time.Now()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		stopped.Store(true)
		if code != 0 {
			t.Fatalf("exit code %d, want 0; log:\n%s", code, errb.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("no shutdown within 30 s; log:\n%s", errb.String())
	}
	if took := time.Since(start); took > shutdownBudget {
		t.Errorf("shutdown took %v, want at most %v; log:\n%s", took.Round(time.Millisecond), shutdownBudget, errb.String())
	}

	// The run is recorded as interrupted and keeps its lock.
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(dir, "data", "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r, err := st.GetRun(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != store.StateInterrupted {
		t.Errorf("run state after shutdown = %q, want %q", r.State, store.StateInterrupted)
	}
	locks, err := st.LocksOf(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(locks) != 1 {
		t.Errorf("locks after shutdown = %v, want the one target kept", locks)
	}
	return scriptPID(t, dir)
}

// scriptPID returns the pid a script wrote to "pid" in its out directory.
func scriptPID(t *testing.T, dir string) (pid int) {
	t.Helper()
	_ = filepath.WalkDir(filepath.Join(dir, "work"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "pid" {
			if b, err := os.ReadFile(p); err == nil {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			}
		}
		return nil
	})
	return pid
}

// waitReady waits until the serve that logs to log answers /readyz with 200.
// A probe counts only once that serve has bound its socket (serveListening).
func waitReady(t *testing.T, base string, log *bytes.Buffer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		if serveListening(log) {
			resp, err := http.Get(base + "/readyz")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return
				}
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("server did not start: ", log.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func postJSON(t *testing.T, c *http.Client, url, csrf, body string, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("POST %s = %d: %s", url, resp.StatusCode, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("POST %s: bad JSON %q: %v", url, b, err)
		}
	}
}

func waitRunState(t *testing.T, c *http.Client, base, id, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/api/v1/runs/"+id, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Run struct {
				State string `json:"state"`
			} `json:"run"`
		}
		err = json.NewDecoder(resp.Body).Decode(&v)
		resp.Body.Close()
		if err == nil {
			if last = v.Run.State; last == want {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("run %s: state %q, want %q", id, last, want)
}

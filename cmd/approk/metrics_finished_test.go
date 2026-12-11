package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Runs that end as denied or expired must be counted in
// approk_runs_finished_total, like every other final state.
func TestMetricsCountDeniedRunsAsFinished(t *testing.T) {
	m := startMetricsServe(t, map[string]string{"APPROK_METRICS_TOKEN": testMetricsSecret})
	c, csrf, _ := m.login("metrics test password")
	id := m.request(c, csrf)
	postJSON(t, c, m.base+"/api/v1/approvals/"+id+"/deny", csrf, `{"reason":"no"}`, nil)
	var body string
	eventually(func() bool {
		_, _, body = fetch(t, m.base+"/metrics", "Bearer "+testMetricsSecret)
		return strings.Contains(body, `approk_runs_finished_total{state="denied"} 1`)
	})
	if !strings.Contains(body, `approk_runs_finished_total{state="denied"} 1`) {
		t.Errorf("metrics lack approk_runs_finished_total{state=\"denied\"} 1:\n%s", body)
	}
	if !strings.Contains(body, `approk_approval_requests_decided_total{outcome="denied"} 1`) {
		t.Errorf("metrics lack the denied decision:\n%s", body)
	}
}

func TestMetricsCountExpiredRunsAsFinished(t *testing.T) {
	m := startMetricsServeShortTTL(t)
	c, csrf, _ := m.login("metrics test password")
	m.request(c, csrf)
	// The sweep that expires approvals runs every 30 s.
	var body string
	ok := eventuallyLong(func() bool {
		_, _, body = fetch(t, m.base+"/metrics", "Bearer "+testMetricsSecret)
		return strings.Contains(body, `approk_runs_finished_total{state="expired"} 1`)
	})
	if !ok {
		t.Errorf("metrics lack approk_runs_finished_total{state=\"expired\"} 1:\n%s", body)
	}
	if !strings.Contains(body, `approk_approval_requests_decided_total{outcome="expired"} 1`) {
		t.Errorf("metrics lack the expired decision:\n%s", body)
	}
}

// eventuallyLong retries check for up to 45 s (the expiry sweep runs every 30 s).
func eventuallyLong(check func() bool) bool {
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return check()
}

// startMetricsServeShortTTL starts the service like startMetricsServe with an
// approval deadline of one second. It is a copy of that helper so that the
// existing test file stays untouched.
func startMetricsServeShortTTL(t *testing.T) *metricsEnv {
	t.Helper()
	addr := freePort(t)
	cfg, dir := writeConfig(t, addr)
	if code, _, e := cli(t, "metrics test password\n", "-config", cfg, "user", "add", "boss", "admin"); code != 0 {
		t.Fatalf("user add: %d %s", code, e)
	}
	for name, content := range map[string]string{
		filepath.Join(dir, "actions", "approve-me.yaml"): approvalAction,
	} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("approvals:\n  ttl: 1s\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, k := range []string{"APPROK_METRICS_TOKEN_FILE", "APPROK_METRICS_LISTEN"} {
		t.Setenv(k, "")
	}
	t.Setenv("APPROK_METRICS_TOKEN", testMetricsSecret)
	m := &metricsEnv{t: t, base: "http://" + addr, addr: addr, log: &bytes.Buffer{}, done: make(chan int, 1)}
	go func() {
		m.done <- run(t.Context(), []string{"-config", cfg, "serve"}, strings.NewReader(""), io.Discard, m.log)
	}()
	t.Cleanup(func() {
		if !m.stop.Load() {
			m.halt()
		}
	})
	waitReady(t, m.base, m.log)
	return m
}

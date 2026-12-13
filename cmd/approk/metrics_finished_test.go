package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scrapeUntil fetches /metrics until one scrape contains every wanted line
// and returns that scrape. Counters are read one after the other, so a
// scrape that overlaps a decision can show one counter of the decision but
// not yet the other; the lines are only checked together in one scrape.
func scrapeUntil(t *testing.T, base string, wait func(check func() bool) bool, want ...string) (body string, ok bool) {
	t.Helper()
	ok = wait(func() bool {
		_, _, body = fetch(t, base+"/metrics", "Bearer "+testMetricsSecret)
		for _, w := range want {
			if !strings.Contains(body, w) {
				return false
			}
		}
		return true
	})
	return body, ok
}

// Runs that end as denied or expired must be counted in
// approk_runs_finished_total, like every other final state.
func TestMetricsCountDeniedRunsAsFinished(t *testing.T) {
	m := startMetricsServe(t, map[string]string{"APPROK_METRICS_TOKEN": testMetricsSecret})
	c, csrf, _ := m.login("metrics test password")
	id := m.request(c, csrf)
	postJSON(t, c, m.base+"/api/v1/approvals/"+id+"/deny", csrf, `{"reason":"no"}`, nil)
	body, ok := scrapeUntil(t, m.base, eventually, `approk_runs_finished_total{state="denied"} 1`, `approk_approval_requests_decided_total{outcome="denied"} 1`)
	if !ok {
		t.Errorf("metrics lack the denied run and its decision:\n%s", body)
	}
}

func TestMetricsCountExpiredRunsAsFinished(t *testing.T) {
	m := startMetricsServeShortTTL(t)
	c, csrf, _ := m.login("metrics test password")
	m.request(c, csrf)
	// The sweep that expires approvals runs every 30 s.
	body, ok := scrapeUntil(t, m.base, eventuallyLong, `approk_runs_finished_total{state="expired"} 1`, `approk_approval_requests_decided_total{outcome="expired"} 1`)
	if !ok {
		t.Errorf("metrics lack the expired run and its decision:\n%s", body)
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
	m := &metricsEnv{t: t, base: "http://" + addr, addr: addr, log: &bytes.Buffer{}}
	m.done, m.stopServe = startServe(t, m.log, "-config", cfg)
	waitReady(t, m.base, m.log)
	return m
}

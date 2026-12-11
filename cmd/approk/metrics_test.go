package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const testMetricsSecret = "metrics-secret-0123456789"

const approvalAction = `id: approve-me
title: Needs approval
description: Waits for a human before it runs.
approval: required
parts:
  - id: touch
    title: Touch
    purpose: Do something small
    category: safe
    executor: local
    language: bash
    timeout: 30s
    targets: ["file:/tmp/approk-metrics-test"]
    code: |
      # --- Nothing ---
      true
    test:
      run: |
        # --- Nothing to check ---
        true
`

// metricsEnv is a running `approk serve` for the metrics tests.
type metricsEnv struct {
	t    *testing.T
	base string
	addr string
	log  *bytes.Buffer
	done chan int
	stop atomic.Bool
}

// startMetricsServe creates an admin with the command line, writes an action
// that needs approval and starts the service on a free address.
func startMetricsServe(t *testing.T, env map[string]string) *metricsEnv {
	t.Helper()
	addr := freePort(t)
	cfg, dir := writeConfig(t, addr)
	if code, _, e := cli(t, "metrics test password\n", "-config", cfg, "user", "add", "boss", "admin"); code != 0 {
		t.Fatalf("user add: %d %s", code, e)
	}
	if err := os.WriteFile(filepath.Join(dir, "actions", "approve-me.yaml"), []byte(approvalAction), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"APPROK_METRICS_TOKEN", "APPROK_METRICS_TOKEN_FILE", "APPROK_METRICS_LISTEN"} {
		t.Setenv(k, "")
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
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

func (m *metricsEnv) halt() string {
	m.t.Helper()
	m.stop.Store(true)
	_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case <-m.done:
	case <-time.After(20 * time.Second):
		m.t.Fatal("no graceful shutdown")
	}
	return m.log.String()
}

func fetch(t *testing.T, url, auth string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// login signs in as boss and returns the client and its CSRF token.
func (m *metricsEnv) login(password string) (*http.Client, string, int) {
	m.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	body, _ := json.Marshal(map[string]string{"username": "boss", "password": password})
	resp, err := c.Post(m.base+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		m.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return c, out.CSRF, resp.StatusCode
}

// request asks for a run of approve-me and returns the approval ID.
func (m *metricsEnv) request(c *http.Client, csrf string) string {
	m.t.Helper()
	postJSON(m.t, c, m.base+"/api/v1/actions/approve-me/runs", csrf, `{"reason":"metrics test"}`, nil)
	req, _ := http.NewRequestWithContext(m.t.Context(), http.MethodGet, m.base+"/api/v1/approvals", nil)
	resp, err := c.Do(req)
	if err != nil {
		m.t.Fatal(err)
	}
	defer resp.Body.Close()
	var list struct {
		Approvals []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"approvals"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		m.t.Fatal(err)
	}
	for _, a := range list.Approvals {
		if a.Type == "run" {
			return a.ID
		}
	}
	m.t.Fatalf("no open approval: %+v", list)
	return ""
}

// eventually retries check until it returns true or 10 s passed.
func eventually(check func() bool) bool {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return check()
}

func TestMetricsAreOffByDefault(t *testing.T) {
	m := startMetricsServe(t, nil)
	for _, auth := range []string{"", "Bearer " + testMetricsSecret} {
		if code, _, body := fetch(t, m.base+"/metrics", auth); code != http.StatusNotFound {
			t.Errorf("GET /metrics = %d %q, want 404 while metrics are off", code, body)
		}
	}
}

func TestMetricsWithToken(t *testing.T) {
	m := startMetricsServe(t, map[string]string{"APPROK_METRICS_TOKEN": testMetricsSecret})
	c, csrf, code := m.login("metrics test password")
	if code != http.StatusOK {
		t.Fatalf("login = %d", code)
	}
	if _, _, code := m.login("wrong password here"); code != http.StatusUnauthorized {
		t.Errorf("wrong login = %d, want 401", code)
	}
	id := m.request(c, csrf)
	if _, _, body := fetch(t, m.base+"/metrics", "Bearer "+testMetricsSecret); !strings.Contains(body, "approk_approval_requests_pending 1\n") {
		t.Errorf("pending gauge is not 1:\n%s", body)
	}
	postJSON(t, c, m.base+"/api/v1/approvals/"+id+"/approve", csrf, `{"categories":{"touch":"safe"}}`, nil)

	for name, auth := range map[string]string{"none": "", "wrong": "Bearer nope", "basic": "Basic " + testMetricsSecret, "prefix": "Bearer " + testMetricsSecret[:10]} {
		code, h, body := fetch(t, m.base+"/metrics", auth)
		if code != http.StatusUnauthorized || h.Get("WWW-Authenticate") == "" || strings.Contains(body, "approk_") {
			t.Errorf("%s: GET /metrics = %d %q, want 401 without metrics", name, code, body)
		}
	}
	var body string
	eventually(func() bool {
		var code int
		code, _, body = fetch(t, m.base+"/metrics", "Bearer "+testMetricsSecret)
		return code == 200 && strings.Contains(body, `approk_runs_finished_total{state="succeeded"} 1`)
	})
	code, h, _ := fetch(t, m.base+"/metrics", "Bearer "+testMetricsSecret)
	if code != 200 {
		t.Fatalf("GET /metrics with the token = %d", code)
	}
	if ct := h.Get("Content-Type"); ct != "text/plain; version=0.0.4; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	for _, want := range []string{
		`approk_build_info{version="` + version + `"} 1`,
		"approk_approval_requests_created_total 1\n",
		`approk_approval_requests_decided_total{outcome="approved"} 1`,
		"approk_approval_requests_pending 0\n",
		"approk_action_submissions_pending 0\n",
		"approk_runs_active 0\n",
		`approk_runs_finished_total{state="succeeded"} 1`,
		`approk_logins_total{outcome="succeeded"} 1`,
		`approk_logins_total{outcome="failed"} 1`,
		`approk_http_requests_total{route="api",status="2xx"} `,
		`approk_http_requests_total{route="probe",status="2xx"} `,
		"# TYPE approk_http_requests_total counter",
		"metrics_series_dropped_total 0\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q:\n%s", want, body)
		}
	}
	for _, secret := range []string{testMetricsSecret, "boss", "approve-me", "metrics test", "wrong password", id} {
		if strings.Contains(body, secret) {
			t.Errorf("metrics contain %q:\n%s", secret, body)
		}
	}
	for line := range strings.SplitSeq(body, "\n") {
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "{") {
			continue
		}
		labels := line[strings.Index(line, "{")+1 : strings.Index(line, "}")]
		for pair := range strings.SplitSeq(labels, ",") {
			name, _, _ := strings.Cut(pair, "=")
			switch name {
			case "outcome", "state", "result", "route", "status", "version":
			default:
				t.Errorf("unexpected label %q in %q", name, line)
			}
		}
	}
	log := m.halt()
	if strings.Contains(log, testMetricsSecret) {
		t.Errorf("the log contains the metrics token:\n%s", log)
	}
	if !strings.Contains(log, "metrics enabled") {
		t.Errorf("the start log does not say that metrics are on:\n%s", log)
	}
}

func TestMetricsCountDeniedAndCancelledApprovals(t *testing.T) {
	m := startMetricsServe(t, map[string]string{"APPROK_METRICS_TOKEN": testMetricsSecret})
	c, csrf, _ := m.login("metrics test password")
	id := m.request(c, csrf)
	postJSON(t, c, m.base+"/api/v1/approvals/"+id+"/deny", csrf, `{"reason":"no"}`, nil)
	m.request(c, csrf)
	var runs struct {
		Runs []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"runs"`
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, m.base+"/api/v1/runs", nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&runs)
	resp.Body.Close()
	for _, r := range runs.Runs {
		if r.State == "pending_approval" {
			postJSON(t, c, m.base+"/api/v1/runs/"+r.ID+"/cancel", csrf, `{}`, nil)
		}
	}
	var body string
	ok := eventually(func() bool {
		_, _, body = fetch(t, m.base+"/metrics", "Bearer "+testMetricsSecret)
		return strings.Contains(body, `approk_approval_requests_decided_total{outcome="cancelled"} 1`)
	})
	for _, want := range []string{
		"approk_approval_requests_created_total 2\n",
		`approk_approval_requests_decided_total{outcome="denied"} 1`,
		`approk_approval_requests_decided_total{outcome="cancelled"} 1`,
		"approk_approval_requests_pending 0\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q (cancelled found: %v):\n%s", want, ok, body)
		}
	}
}

func TestMetricsTokenFromFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "metrics")
	if err := os.WriteFile(f, []byte(testMetricsSecret+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	m := startMetricsServe(t, map[string]string{"APPROK_METRICS_TOKEN_FILE": f})
	if code, _, _ := fetch(t, m.base+"/metrics", ""); code != http.StatusUnauthorized {
		t.Errorf("without token = %d, want 401", code)
	}
	if code, _, body := fetch(t, m.base+"/metrics", "Bearer "+testMetricsSecret); code != 200 || !strings.Contains(body, "approk_build_info") {
		t.Errorf("with the token from the file = %d %q", code, body)
	}
}

func TestMetricsOnSeparateAddress(t *testing.T) {
	for name, secret := range map[string]string{"without token": "", "with token": testMetricsSecret} {
		t.Run(name, func(t *testing.T) {
			addr := freePort(t)
			env := map[string]string{"APPROK_METRICS_LISTEN": addr}
			auth := ""
			if secret != "" {
				env["APPROK_METRICS_TOKEN"] = secret
				auth = "Bearer " + secret
			}
			m := startMetricsServe(t, env)
			if code, _, _ := fetch(t, m.base+"/metrics", auth); code != http.StatusNotFound {
				t.Errorf("main address GET /metrics = %d, want 404", code)
			}
			var code int
			var body string
			eventually(func() bool {
				code, _, body = fetch(t, "http://"+addr+"/metrics", auth)
				return code == 200
			})
			if code != 200 || !strings.Contains(body, "approk_build_info") {
				t.Errorf("GET %s/metrics = %d %q", addr, code, body)
			}
			if secret != "" {
				if code, _, _ := fetch(t, "http://"+addr+"/metrics", ""); code != http.StatusUnauthorized {
					t.Errorf("without the token = %d, want 401", code)
				}
			}
			for _, path := range []string{"/livez", "/readyz", "/", "/api/v1/me"} {
				if code, _, _ := fetch(t, "http://"+addr+path, auth); code != http.StatusNotFound {
					t.Errorf("GET %s on the metrics address = %d, want 404", path, code)
				}
			}
		})
	}
}

func TestMetricsListenBusyFailsStart(t *testing.T) {
	busy := freePortListener(t)
	addr := freePort(t)
	cfg, _ := writeConfig(t, addr)
	t.Setenv("APPROK_METRICS_LISTEN", busy)
	code, _, e := cli(t, "", "-config", cfg, "serve")
	if code != 1 || !strings.Contains(e, "metrics listen") {
		t.Errorf("serve = %d, log %q; want exit 1 naming the metrics listener", code, e)
	}
}

func freePortListener(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l.Addr().String()
}

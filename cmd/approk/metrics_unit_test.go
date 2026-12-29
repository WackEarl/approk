package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

func TestRouteClass(t *testing.T) {
	tests := []struct{ path, mcp, want string }{
		{"/livez", "/mcp", "probe"},
		{"/readyz", "/mcp", "probe"},
		{"/metrics", "/mcp", "probe"},
		{"/api/v1/runs", "/mcp", "api"},
		{"/mcp", "/mcp", "mcp"},
		{"/hub", "/hub", "mcp"},
		{"/static/app.css", "/mcp", "static"},
		{"/sw.js", "/mcp", "static"},
		{"/", "/mcp", "web"},
		{"/login", "/mcp", "web"},
		{"/runs/01ABC", "/mcp", "web"},
		{"/wp-login.php", "/mcp", "other"},
		{"/loginx", "/mcp", "other"},
		{"/decisions", "/mcp", "web"},
		{"/decisions/x", "/mcp", "web"},
		{"/status", "/mcp", "web"},
		{"/inbox/documents/seen", "/mcp", "web"},
		{"/statusx", "/mcp", "other"},
	}
	for _, tt := range tests {
		if got := routeClass(tt.path, tt.mcp); got != tt.want {
			t.Errorf("routeClass(%q, %q) = %q, want %q", tt.path, tt.mcp, got, tt.want)
		}
	}
}

// The live log streams with http.ResponseController, which must still reach
// the real writer through the metrics wrapper.
func TestMetricsWrapperKeepsFlushing(t *testing.T) {
	m := newApprokMetrics("test", openTestStore(t))
	var flushed bool
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		flushed = http.NewResponseController(w).Flush() == nil
	})
	rec := httptest.NewRecorder()
	m.handler(inner, "/mcp", nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/x/stream", nil))
	if !flushed || rec.Code != http.StatusTeapot {
		t.Errorf("flushed = %v, status = %d; want true, 418", flushed, rec.Code)
	}
	var b = &strings.Builder{}
	m.reg.WriteTo(b)
	if got := b.String(); !strings.Contains(got, `approk_http_requests_total{route="api",status="4xx"} 1`) {
		t.Errorf("request not counted by status class:\n%s", got)
	}
	// Without metrics on the main address, /metrics is counted as a 404.
	m.handler(inner, "/mcp", nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/metrics", nil))
	b.Reset()
	m.reg.WriteTo(b)
	if got := b.String(); !strings.Contains(got, `approk_http_requests_total{route="probe",status="4xx"} 1`) {
		t.Errorf("/metrics 404 not counted:\n%s", got)
	}
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestCountRunsInStates(t *testing.T) {
	st := openTestStore(t)
	if n, err := st.CountRunsInStates(t.Context(), activeStates); err != nil || n != 0 {
		t.Errorf("CountRunsInStates(empty) = %d, %v; want 0", n, err)
	}
	if n, err := st.CountRunsInStates(t.Context(), nil); err != nil || n != 0 {
		t.Errorf("CountRunsInStates(nil) = %d, %v; want 0", n, err)
	}
}

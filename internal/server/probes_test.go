package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func getProbe(t *testing.T, url string) (int, map[string]string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var body map[string]string
	if err := json.Unmarshal(b, &body); err != nil {
		t.Fatalf("%s: body %q: %v", url, b, err)
	}
	return resp.StatusCode, body
}

func TestProbes(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	for _, path := range []string{"/livez", "/healthz"} {
		if st, body := getProbe(t, en.srv.URL+path); st != http.StatusOK || body["status"] != "ok" {
			t.Errorf("%s: %d %v, want 200 ok", path, st, body)
		}
	}
	if st, body := getProbe(t, en.srv.URL+"/readyz"); st != http.StatusOK || body["status"] != "ok" {
		t.Errorf("/readyz: %d %v, want 200 ok", st, body)
	}

	// Before startup finished (or after shutdown began) the service is not ready.
	en.e.Shutdown(5 * time.Second)
	if st, body := getProbe(t, en.srv.URL+"/readyz"); st != http.StatusServiceUnavailable || body["status"] != "not ready" {
		t.Errorf("/readyz after shutdown: %d %v, want 503 not ready", st, body)
	}
	if st, _ := getProbe(t, en.srv.URL+"/livez"); st != http.StatusOK {
		t.Errorf("/livez after shutdown: %d, want 200", st)
	}
}

func TestReadyzDatabaseClosed(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	if err := en.st.Close(); err != nil {
		t.Fatal(err)
	}
	st, body := getProbe(t, en.srv.URL+"/readyz")
	if st != http.StatusServiceUnavailable || body["status"] != "not ready" || len(body) != 1 {
		t.Errorf("/readyz with closed database: %d %v, want 503 {\"status\":\"not ready\"}", st, body)
	}
	for k, v := range body {
		if strings.Contains(strings.ToLower(v), "sql") || strings.Contains(strings.ToLower(k), "error") {
			t.Errorf("readiness response leaks details: %v", body)
		}
	}
	if st, _ := getProbe(t, en.srv.URL+"/livez"); st != http.StatusOK {
		t.Errorf("/livez with closed database: %d, want 200", st)
	}
}

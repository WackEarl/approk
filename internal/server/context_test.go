package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// Handlers pass the request context down to the engine and the store: a
// request whose client is already gone creates no run.
func TestCancelledRequestContextReachesStore(t *testing.T) {
	en := newEnv(t, hello())
	tok := en.client("bot", store.Permissions{Actions: []string{"hello"}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/actions/hello/runs", strings.NewReader(`{"reason":"because"}`))
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	en.s.ServeHTTP(w, r)
	if w.Code == http.StatusCreated || w.Code == http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	runs, err := en.st.ListRuns(t.Context(), store.RunFilter{Limit: 10})
	if err != nil || len(runs) != 0 {
		t.Fatalf("runs %d, %v", len(runs), err)
	}

	// The same request with a live context works.
	r = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/actions/hello/runs", strings.NewReader(`{"reason":"because"}`))
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	en.s.ServeHTTP(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
}

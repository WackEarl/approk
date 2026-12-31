package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// Handlers pass the request context down to the engine and the store: a
// request whose client is already gone creates no run.
func TestCancelledRequestContextReachesStore(t *testing.T) {
	t.Parallel()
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

// A client that goes away cancels its request context. The engine and the
// store return context.Canceled; this is not a server failure: it is not
// logged as an error and does not answer 500.
func TestCancelledRequestIsNotAServerError(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	var logged bytes.Buffer
	en.s.log = slog.New(slog.NewTextHandler(&logged, nil))
	ae := en.s.toAPIError(fmt.Errorf("load run: %w", context.Canceled))
	if ae.status == http.StatusInternalServerError || ae.status != statusClientClosed {
		t.Fatalf("status %d, want %d", ae.status, statusClientClosed)
	}
	if logged.Len() != 0 {
		t.Fatalf("a cancelled request was logged: %s", logged.String())
	}
	// Real failures still answer 500 and are logged.
	if ae := en.s.toAPIError(errors.New("disk on fire")); ae.status != http.StatusInternalServerError || !strings.Contains(logged.String(), "disk on fire") {
		t.Fatalf("status %d, log %q", ae.status, logged.String())
	}
}

// The audit entry of a failed login survives a client that goes away.
func TestAuditSurvivesCancelledContext(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	en.s.audit(ctx, "user:alice", "login_failed", "", "", "")
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Limit: 10})
	if err != nil || len(es) == 0 || es[0].Event != "login_failed" {
		t.Fatalf("audit %v, %v", es, err)
	}
}

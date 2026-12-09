package callback

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/engine"
)

// Cancelling the lifetime context passed to Start ends a delivery that
// waits for its next attempt, and the outcome is still audited: lookups
// and audit entries do not use the cancelled context.
func TestStartContextStopsDeliveriesAndKeepsAudit(t *testing.T) {
	en := newEnv(t, true)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	en.client(t, srv.URL+"/hook")
	runID := en.run(t)
	waiting := make(chan struct{}, 1)
	en.d.Sleep = func(ctx context.Context, _ time.Duration) error {
		waiting <- struct{}{}
		<-ctx.Done() // a long backoff that only a shutdown ends
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	en.d.Start(ctx)
	en.d.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: runID})
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("no first attempt")
	}
	cancel()
	stopped := make(chan struct{})
	go func() { en.d.wg.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery loop still running after the lifetime context was cancelled")
	}
	a := en.waitAudit(t, "callback_failed")
	if !strings.Contains(a.Details, "HTTP 502") || calls.Load() != 1 {
		t.Fatalf("%s calls=%d", a.Details, calls.Load())
	}
}

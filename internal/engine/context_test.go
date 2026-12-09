package engine

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
)

// A run outlives the request that started it: cancelling the context of
// the approving request (the client went away) must not stop the run.
func TestRequestCancelDoesNotStopStartedRun(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "slow", Title: "t",
		Parts: []action.Part{part("a", action.Reversible, "sleep 300ms\nexit 0")}})
	r := en.request("slow", nil)
	ap, err := en.st.ApprovalByRun(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := en.e.Approve(ctx, ap.ID, approver, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.waitState(r.ID, store.StateRunning)
	cancel()
	if got := en.wait(r.ID); got.State != store.StateSucceeded {
		t.Fatalf("state %s (%s), parts %v", got.State, got.Message, partStates(got))
	}
}

// The same holds for runs without approval, started by the request itself.
func TestRequestCancelDoesNotStopApprovalFreeRun(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "auto", Title: "t", Approval: action.ApprovalNone,
		Parts: []action.Part{part("a", action.Reversible, "sleep 300ms\nexit 0")}})
	ctx, cancel := context.WithCancel(t.Context())
	c, err := en.e.RequestFixed(ctx, bot, "auto", nil, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if got := en.wait(c.Run.ID); got.State != store.StateSucceeded {
		t.Fatalf("state %s (%s), parts %v", got.State, got.Message, partStates(got))
	}
}

// A request whose context is already gone creates nothing.
func TestCancelledRequestCreatesNoRun(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Reversible, "exit 0")}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := en.e.RequestFixed(ctx, bot, "act", nil, "because", "", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	runs, err := en.st.ListRuns(t.Context(), store.RunFilter{Limit: 10})
	if err != nil || len(runs) != 0 {
		t.Fatalf("runs %d, %v", len(runs), err)
	}
}

// blockingChecker is an executor whose call check waits for its context.
type blockingChecker struct{ *fakeExec }

func (blockingChecker) CheckCalls(ctx context.Context, _ string, _ map[string]string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// The call check of a request runs under the request's context, so a
// client that goes away stops it at once instead of after the check timeout.
func TestCallCheckUsesRequestContext(t *testing.T) {
	en := newEnv(t, nil)
	en.e.execs["chk"] = blockingChecker{en.fake}
	a := &action.Action{ID: "x", Parts: []action.Part{{ID: "p", Executor: "chk", Language: "bash", Code: "true"}}}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	_, err := en.e.checkCalls(ctx, a, nil)
	if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("err %v, want the cancellation", err)
	}
	if d := time.Since(start); d > callCheckTimeout/2 {
		t.Fatalf("check took %s, the request cancel was ignored", d)
	}
}

// Cancelling the context passed to Start (the server lifetime) stops the
// background jobs, as the first step of Shutdown does.
func TestStartContextStopsBackgroundJobs(t *testing.T) {
	en := newEnv(t, nil)
	e := New(en.cfg, en.st, map[string]executor.Executor{"fake": en.fake}, nil, secretbox.New("test-key"), slog.New(slog.DiscardHandler))
	e.SweepInterval, e.ReloadPoll = time.Hour, time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { e.bg.Wait(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("background jobs stopped before the context was cancelled")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("background jobs still running after the lifetime context was cancelled")
	}
	if e.ctx.Err() == nil {
		t.Fatal("engine context not cancelled")
	}
	e.Shutdown(time.Second)
}

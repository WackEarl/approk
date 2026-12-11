package main

import (
	"bytes"
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type countingPruner struct{ calls atomic.Int32 }

func (c *countingPruner) PruneDocuments(context.Context) (int, error) {
	c.calls.Add(1)
	return 0, nil
}

// The pruning goroutine must prune at start and then hourly, and it must end
// when its context is cancelled (it used to run until the process exited).
func TestPruneDocumentsRunsHourlyAndStopsOnCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		p := &countingPruner{}
		done := make(chan struct{})
		go func() {
			defer close(done)
			pruneDocuments(ctx, p, slog.New(slog.DiscardHandler))
		}()

		synctest.Wait()
		if got := p.calls.Load(); got != 1 {
			t.Fatalf("calls at start = %d, want 1", got)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if got := p.calls.Load(); got != 2 {
			t.Fatalf("calls after one hour = %d, want 2", got)
		}
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("pruneDocuments still running after cancel")
		}
	})
}

type failingPruner struct{}

func (failingPruner) PruneDocuments(ctx context.Context) (int, error) { return 0, ctx.Err() }

// A prune that fails because the service is going down is not logged: the
// log may be gone by then (and the failure says nothing).
func TestPruneDocumentsDoesNotLogTheCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var buf bytes.Buffer
	pruneDocuments(ctx, failingPruner{}, slog.New(slog.NewTextHandler(&buf, nil)))
	if buf.Len() != 0 {
		t.Errorf("logged on cancellation: %s", buf.String())
	}
}

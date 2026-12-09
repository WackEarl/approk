package push

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

// Cancelling the lifetime context passed to Start ends the delivery loop,
// like Stop does.
func TestStartContextStopsDeliveryLoop(t *testing.T) {
	en := newEnv(t)
	svc, err := New(en.st, slog.New(slog.DiscardHandler), Options{Keys: en.vapid, Subject: "mailto:ops@example.org", Client: en.fake.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	svc.Start(ctx)
	stopped := make(chan struct{})
	go func() { svc.wg.Wait(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("delivery loop ended before the context was cancelled")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery loop still running after the lifetime context was cancelled")
	}
}

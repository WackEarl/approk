package callback

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// clientNamed creates a client with a callback URL; its run is made with
// runFor.
func (en *env) clientNamed(t *testing.T, id, name, url string) {
	t.Helper()
	c := &store.Client{ID: id, Name: name, TokenPrefix: id, TokenHash: "h" + id}
	if err := en.st.CreateClient(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	sealed, _ := en.box.Seal([]byte(NewSecret()))
	if err := en.st.SetClientCallback(t.Context(), id, url, sealed); err != nil {
		t.Fatal(err)
	}
}

// runFor stores a run of the client and returns its ID.
func (en *env) runFor(t *testing.T, runID, clientID string) string {
	t.Helper()
	exit := 0
	r := &store.Run{ID: runID, ActionID: "hello", Kind: "fixed", Title: "Hello", Category: "safe", ClientID: clientID,
		State: store.StatePendingApproval, CodeHash: "x", ArchivePath: t.TempDir(),
		Parts: []*store.RunPart{{Idx: 0, PartID: "greet", Category: "safe", Executor: "local", State: "pending", ExitCode: &exit}}}
	if err := en.st.CreateRun(t.Context(), r, &store.Approval{ID: "ap-" + runID, State: "pending", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func notify(en *env, runID string, n int) {
	for range n {
		en.d.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: runID})
	}
}

// blockSleep makes every backoff last until the dispatcher stops.
func blockSleep(en *env) {
	en.d.Sleep = func(ctx context.Context, _ time.Duration) error {
		<-ctx.Done()
		return ctx.Err()
	}
}

// eventually polls cond for up to 5 seconds.
func eventually(cond func() bool) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

func status(code int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
}

// A target that keeps failing and is in backoff must not delay the callbacks
// of another client.
func TestFairnessSlowClientDoesNotBlockFastClient(t *testing.T) {
	en := newEnv(t, true)
	blockSleep(en)
	slow := httptest.NewServer(status(http.StatusInternalServerError))
	defer slow.Close()
	fast := httptest.NewServer(status(http.StatusNoContent))
	defer fast.Close()
	en.clientNamed(t, "ca", "slow", slow.URL+"/hook")
	en.clientNamed(t, "cb", "fast", fast.URL+"/hook")
	runA, runB := en.runFor(t, "ra", "ca"), en.runFor(t, "rb", "cb")
	en.d.Start(t.Context())
	notify(en, runA, 10)
	notify(en, runB, 1)
	if !eventually(func() bool {
		es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "callback_delivered", Limit: 10})
		return len(es) > 0
	}) {
		t.Fatal("fast client got nothing while 8 slow deliveries wait in backoff")
	}
}

// A delivery in backoff holds no slot: all first attempts reach the target.
func TestFairnessBackoffHoldsNoSlot(t *testing.T) {
	en := newEnv(t, true)
	blockSleep(en)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	en.clientNamed(t, "ca", "slow", srv.URL+"/hook")
	run := en.runFor(t, "ra", "ca")
	en.d.Start(t.Context())
	notify(en, run, 20)
	if !eventually(func() bool { return calls.Load() >= 20 }) {
		t.Fatalf("%d of 20 first attempts arrived while none of the deliveries is finished", calls.Load())
	}
}

// A client has at most maxPerClient requests in flight, and the others are
// not held back by it.
func TestFairnessPerClientLimit(t *testing.T) {
	en := newEnvWith(t, true, func(c *config.Config) { c.Callbacks.Timeout = action.Duration(30 * time.Second) })
	blockSleep(en)
	release := make(chan struct{})
	var cur, peak atomic.Int32
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		cur.Add(-1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hung.Close()
	defer close(release) // runs first: the server cannot close with requests open
	fast := httptest.NewServer(status(http.StatusNoContent))
	defer fast.Close()
	en.clientNamed(t, "ca", "slow", hung.URL+"/hook")
	en.clientNamed(t, "cb", "fast", fast.URL+"/hook")
	runA, runB := en.runFor(t, "ra", "ca"), en.runFor(t, "rb", "cb")
	en.d.Start(t.Context())
	notify(en, runA, 6)
	if !eventually(func() bool { return cur.Load() >= 2 }) {
		t.Fatal("no two requests in flight")
	}
	notify(en, runB, 1)
	en.waitAudit(t, "callback_delivered") // only client B can deliver
	time.Sleep(200 * time.Millisecond)    // time for a third request to show up
	if p := peak.Load(); p != int32(maxPerClient) {
		t.Fatalf("most requests at the same time to one client: %d, want %d", p, maxPerClient)
	}
}

// More waiting deliveries than maxPending are dropped and counted.
func TestFairnessPendingLimitDrops(t *testing.T) {
	en := newEnvWith(t, true, func(c *config.Config) { c.Callbacks.Timeout = action.Duration(30 * time.Second) })
	blockSleep(en)
	en.d.maxPending = 3
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	var dropped atomic.Int32
	en.d.SetResultObserver(func(o string) {
		if o == "dropped" {
			dropped.Add(1)
		}
	})
	en.clientNamed(t, "ca", "slow", srv.URL+"/hook")
	run := en.runFor(t, "ra", "ca")
	en.d.Start(t.Context())
	notify(en, run, 5)
	if !eventually(func() bool { return dropped.Load() >= 2 }) {
		t.Fatalf("dropped %d, want 2", dropped.Load())
	}
	time.Sleep(100 * time.Millisecond)
	if n := dropped.Load(); n != 2 {
		t.Fatalf("dropped %d, want 2", n)
	}
}

// Stop does not hang on deliveries that wait for a slot.
func TestFairnessStopWhileWaitingForSlot(t *testing.T) {
	en := newEnvWith(t, true, func(c *config.Config) { c.Callbacks.Timeout = action.Duration(30 * time.Second) })
	blockSleep(en)
	release := make(chan struct{})
	var cur atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		cur.Add(1)
		<-release
	}))
	defer srv.Close()
	defer close(release)
	en.clientNamed(t, "ca", "slow", srv.URL+"/hook")
	run := en.runFor(t, "ra", "ca")
	en.d.Start(t.Context())
	notify(en, run, 5) // two in flight, three wait for the client slot
	if !eventually(func() bool { return cur.Load() >= 2 }) {
		t.Fatal("no two requests in flight")
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	en.d.Stop(2 * time.Second)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Stop took %s", d)
	}
	stopped := make(chan struct{})
	go func() { en.d.wg.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("deliveries still running after Stop")
	}
}

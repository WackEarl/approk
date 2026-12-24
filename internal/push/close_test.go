package push

import (
	"context"
	"net/http"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

var topicRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// decide ends the approval of run r1 the way the engine does for each way an
// approval can end, and returns the event the engine emits for it.
func (en *env) decide(t *testing.T, how string) engine.Event {
	t.Helper()
	ctx := t.Context()
	switch how {
	case "approved":
		if err := en.st.Approve(ctx, &store.Approval{ID: "ap-r1", RunID: "r1", DecidedBy: "user:alice"}); err != nil {
			t.Fatal(err)
		}
		return engine.Event{Name: engine.EventApproved, RunID: "r1"}
	case "denied":
		if err := en.st.CloseApproval(ctx, "ap-r1", store.StateDenied, "user:alice", "no", store.StateDenied, "no"); err != nil {
			t.Fatal(err)
		}
		return engine.Event{Name: engine.EventDenied, RunID: "r1"}
	case "expired":
		if err := en.st.CloseApproval(ctx, "ap-r1", store.StateExpired, "system", "", store.StateExpired, "deadline"); err != nil {
			t.Fatal(err)
		}
		return engine.Event{Name: engine.EventExpired, RunID: "r1"}
	case "cancelled": // Cancel closes the approval as cancelled and the run as cancelled; the event is run_finished
		if err := en.st.CloseApproval(ctx, "ap-r1", store.ApprovalCancelled, "client:bot", "cancelled", store.StateCancelled, "cancelled"); err != nil {
			t.Fatal(err)
		}
		return engine.Event{Name: engine.EventRunFinished, RunID: "r1"}
	case "stale": // the isolation changed: the approval is closed as stale, the event is run_finished
		if err := en.st.CloseApproval(ctx, "ap-r1", store.StateStale, "system", "changed", store.StateStale, "changed"); err != nil {
			t.Fatal(err)
		}
		return engine.Event{Name: engine.EventRunFinished, RunID: "r1"}
	}
	t.Fatalf("unknown decision %q", how)
	return engine.Event{}
}

// settle waits until no delivery is waiting or running.
func (en *env) settle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		en.svc.mu.Lock()
		n := en.svc.pending
		en.svc.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("deliveries did not finish")
}

func TestEveryEndOfAnApprovalWithdrawsItsNotification(t *testing.T) {
	for _, how := range []string{"approved", "denied", "expired", "cancelled", "stale"} {
		t.Run(how, func(t *testing.T) {
			en := newEnv(t)
			en.subscribe(t, "ua", "/push/p")
			en.run(t, "r1", "act", store.StatePendingApproval, true)
			en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
			shown := wait(t, en.fake)
			if shown.msg.Close || shown.msg.Tag != "approval:ap-r1" {
				t.Fatalf("announcement %+v", shown.msg)
			}

			en.svc.Notify(en.decide(t, how))
			got := wait(t, en.fake)
			if !got.msg.Close || got.msg.Tag != shown.msg.Tag || got.msg.Kind != KindApproval || got.msg.URL != "/approvals/ap-r1" {
				t.Fatalf("close message %+v, want close=true with the tag %q", got.msg, shown.msg.Tag)
			}
			if topic := got.header.Get("Topic"); topic == "" || topic != shown.header.Get("Topic") {
				t.Fatalf("Topic of the close message %q, of the announcement %q: they must be equal so that the close replaces an undelivered announcement", topic, shown.header.Get("Topic"))
			}
			en.fake.ExpectNone(t)
		})
	}
}

func TestAnOpenApprovalIsNotWithdrawn(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	for _, name := range []string{engine.EventApproved, engine.EventDenied, engine.EventExpired, engine.EventRunFinished} {
		en.svc.Notify(engine.Event{Name: name, RunID: "r1"})
	}
	en.fake.ExpectNone(t)
}

// The run_finished event of a run whose approval was approved or has no
// approval at all closes nothing: its notification was withdrawn with the
// decision, and every finished run emits this event.
func TestFinishedRunsDoNotSendCloseMessages(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.decide(t, "approved")
	en.run(t, "r2", "act", store.StateSucceeded, false)
	en.svc.Notify(engine.Event{Name: engine.EventRunFinished, RunID: "r1"})
	en.svc.Notify(engine.Event{Name: engine.EventRunFinished, RunID: "r2"})
	en.fake.ExpectNone(t)
}

func TestReviewDecisionWithdrawsItsNotification(t *testing.T) {
	for _, how := range []string{"approved", "denied", "expired"} {
		t.Run(how, func(t *testing.T) {
			en := newEnv(t)
			en.subscribe(t, "ua", "/push/p")
			v := &store.SavedVersion{ID: "s1", ActionID: "new-action", Definition: "{}", CodeHash: "c", Version: "v", ExpiresAt: time.Now().Add(time.Hour)}
			if err := en.st.CreateSavedVersion(t.Context(), v); err != nil {
				t.Fatal(err)
			}
			en.svc.Notify(engine.Event{Name: engine.EventSubmissionRequested, SubmissionID: "s1"})
			shown := wait(t, en.fake)

			ev := engine.Event{SubmissionID: "s1"}
			switch how {
			case "approved":
				ev.Name = engine.EventSubmissionApproved
				if err := en.st.ActivateSavedVersion(t.Context(), "s1", "user:alice"); err != nil {
					t.Fatal(err)
				}
			case "denied":
				ev.Name = engine.EventSubmissionDenied
				if err := en.st.CloseSavedVersion(t.Context(), "s1", store.VersionDenied, "user:alice", "no"); err != nil {
					t.Fatal(err)
				}
			case "expired":
				ev.Name = engine.EventSubmissionExpired
				if err := en.st.CloseSavedVersion(t.Context(), "s1", store.VersionExpired, "system", ""); err != nil {
					t.Fatal(err)
				}
			}
			en.svc.Notify(ev)
			got := wait(t, en.fake)
			if !got.msg.Close || got.msg.Tag != shown.msg.Tag || got.msg.Kind != KindReview {
				t.Fatalf("close message %+v", got.msg)
			}
			if got.header.Get("Topic") == "" || got.header.Get("Topic") != shown.header.Get("Topic") {
				t.Fatalf("Topic %q and %q", got.header.Get("Topic"), shown.header.Get("Topic"))
			}
		})
	}
}

// Every device that could have the notification gets the close message, the
// ones that opted out of nothing a new approval always notifies.
func TestCloseMessageGoesToEveryApproverDevice(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/phone")
	en.subscribe(t, "ua", "/push/laptop")
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	wait(t, en.fake)
	wait(t, en.fake)
	en.svc.Notify(en.decide(t, "denied"))
	paths := map[string]bool{}
	for range 2 {
		r := wait(t, en.fake)
		if !r.msg.Close {
			t.Fatalf("%+v", r.msg)
		}
		paths[r.path] = true
	}
	if len(paths) != 2 {
		t.Fatalf("devices reached: %v", paths)
	}
}

// A retry waits for its backoff; if the approval is decided meanwhile, the
// next attempt must not announce it. The close message still goes out.
func TestRetryAfterTheDecisionSendsNothing(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.fake.Status = func(_ string, n int) (int, string) {
		if n == 1 {
			return http.StatusServiceUnavailable, ""
		}
		return http.StatusCreated, ""
	}
	var once sync.Once
	slept := make(chan struct{})
	en.svc.Sleep = func(context.Context, time.Duration) error {
		once.Do(func() {
			en.decide(t, "denied") // the approver decides while the retry waits
			close(slept)
		})
		return nil
	}
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	select {
	case <-slept:
	case <-time.After(5 * time.Second):
		t.Fatal("the first attempt did not fail")
	}
	en.settle(t)
	if got := en.fake.Hits.Load(); got != 1 {
		t.Fatalf("%d requests: the retry after the decision must not be sent", got)
	}
	en.fake.ExpectNone(t)
}

func TestApprovalDecidedBeforeTheFirstAttemptIsDropped(t *testing.T) {
	en := newEnv(t)
	_, sub := en.subscribe(t, "ua", "/push/p")
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	o := en.svc.message(t.Context(), engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	if o == nil {
		t.Fatal("no message for an open approval")
	}
	en.decide(t, "expired") // between the check in message and the delivery
	en.svc.dispatch(sub, o)
	en.settle(t)
	if got := en.fake.Hits.Load(); got != 0 {
		t.Fatalf("%d requests for a decided approval", got)
	}
}

func TestReviewDecidedBeforeTheAttemptIsDropped(t *testing.T) {
	en := newEnv(t)
	_, sub := en.subscribe(t, "ua", "/push/p")
	v := &store.SavedVersion{ID: "s1", ActionID: "a", Definition: "{}", CodeHash: "c", Version: "v", ExpiresAt: time.Now().Add(time.Hour)}
	if err := en.st.CreateSavedVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	o := en.svc.message(t.Context(), engine.Event{Name: engine.EventSubmissionRequested, SubmissionID: "s1"})
	if err := en.st.CloseSavedVersion(t.Context(), "s1", store.VersionDenied, "user:alice", "no"); err != nil {
		t.Fatal(err)
	}
	en.svc.dispatch(sub, o)
	en.settle(t)
	if got := en.fake.Hits.Load(); got != 0 {
		t.Fatalf("%d requests for a decided review", got)
	}
}

func TestTopicHeader(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.run(t, "r2", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r2"})
	a, b := wait(t, en.fake), wait(t, en.fake)
	ta, tb := a.header.Get("Topic"), b.header.Get("Topic")
	if !topicRE.MatchString(ta) || !topicRE.MatchString(tb) {
		t.Fatalf("Topic must be 1 to 32 URL-safe base64 characters (RFC 8030): %q %q", ta, tb)
	}
	if ta == tb {
		t.Fatalf("two approvals share the topic %q: one would replace the other", ta)
	}
}

func TestTopicForIsStableAndWithinTheLimit(t *testing.T) {
	for _, tag := range []string{"approval:ap1", "review:s1", "halted:" + string(make([]byte, 500)), ""} {
		topic := topicFor(tag)
		if len(topic) != 32 || !topicRE.MatchString(topic) {
			t.Errorf("topicFor(%q) = %q, want 32 URL-safe base64 characters", tag, topic)
		}
		if topicFor(tag) != topic {
			t.Errorf("topicFor(%q) is not stable", tag)
		}
	}
	if topicFor("approval:a") == topicFor("approval:b") {
		t.Error("topicFor must tell tags apart")
	}
}

func TestTestNotificationHasNoTopic(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	if _, err := en.svc.SendTest(t.Context(), "ua", ""); err != nil {
		t.Fatal(err)
	}
	if got := wait(t, en.fake).header.Get("Topic"); got != "" {
		t.Fatalf("Topic %q: a test notification must not replace another one", got)
	}
}

// gate holds the first request until released, to keep a delivery in flight.
type gate struct {
	base    webpushClient
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

type webpushClient interface {
	Do(*http.Request) (*http.Response, error)
}

func (g *gate) Do(r *http.Request) (*http.Response, error) {
	g.once.Do(func() {
		close(g.started)
		<-g.release
	})
	return g.base.Do(r)
}

// The announcement of an approval is still on its way when the approval is
// decided. The close message must not overtake it: with the same Topic the
// push service keeps the one that arrives last, and that has to be the close
// message.
func TestCloseMessageDoesNotOvertakeAnAnnouncementInFlight(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	g := &gate{base: en.fake.Client(), started: make(chan struct{}), release: make(chan struct{})}
	en.svc.o.Client = g
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	select {
	case <-g.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the announcement was not sent")
	}
	en.svc.Notify(en.decide(t, "denied"))
	time.Sleep(100 * time.Millisecond) // the close message is queued behind the announcement
	close(g.release)
	first, second := wait(t, en.fake), wait(t, en.fake)
	if first.msg.Close || !second.msg.Close {
		t.Fatalf("order: close=%v then close=%v, want the announcement first and the close message last", first.msg.Close, second.msg.Close)
	}
}

func TestTopicLocksAreReleasedAndForgotten(t *testing.T) {
	en := newEnv(t)
	unlock := en.svc.lockTopic("k")
	got := make(chan struct{})
	go func() {
		defer en.svc.lockTopic("k")()
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("a second holder got the lock while the first one has it")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the lock was not handed over")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		en.svc.mu.Lock()
		n := len(en.svc.topics)
		en.svc.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d topic locks left", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

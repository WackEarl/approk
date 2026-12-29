package push

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

func (en *env) decision(t *testing.T, id, question, doc string, ttl time.Duration) {
	t.Helper()
	d := &store.Decision{ID: id, ClientID: "c1", Question: question, DocumentID: doc, AllowComment: true, ExpiresAt: time.Now().Add(ttl),
		Options: []store.DecisionOption{{Key: "a", Label: "A"}, {Key: "b", Label: "B"}}}
	if err := en.st.CreateDecision(t.Context(), d, 0, 0); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionNotificationShowsTheQuestion(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.decision(t, "d1", "Which variant?", "", time.Hour)
	en.svc.Notify(engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
	got := wait(t, en.fake)
	m := got.msg
	if m.Title != "Decision needed" || m.Body != "Which variant?" || m.URL != "/decisions/d1" || m.Tag != "decision:d1" || m.Kind != "decision" || m.Doc != "" || m.Close {
		t.Fatalf("message = %+v", m)
	}
	if strings.Contains(got.raw, "\"doc\"") {
		t.Errorf("a decision without a document names one: %s", got.raw)
	}
	if topic := got.header.Get("Topic"); !topicRE.MatchString(topic) || topic != topicFor("decision:d1") {
		t.Errorf("Topic = %q", topic)
	}
}

func TestDecisionNotificationCutsTheQuestionAndLinksTheDocument(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.decision(t, "d1", strings.Repeat("q", 250), "doc9", time.Hour)
	en.svc.Notify(engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
	m := wait(t, en.fake).msg
	if n := len([]rune(m.Body)); n != maxActionRunes || !strings.HasSuffix(m.Body, "…") {
		t.Errorf("body has %d characters: %q", n, m.Body)
	}
	if m.Doc != "/documents/doc9" {
		t.Errorf("doc = %q", m.Doc)
	}
}

// Viewers never get it, approvers and admins with a device do.
func TestDecisionNotificationGoesToApproversOnly(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/approver")
	en.subscribe(t, "ub", "/push/viewer")
	en.decision(t, "d1", "q", "", time.Hour)
	en.svc.Notify(engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
	if got := wait(t, en.fake); got.path != "/push/approver" {
		t.Fatalf("delivered to %s", got.path)
	}
	en.settle(t)
	en.fake.ExpectNone(t)
}

func TestDecisionAnsweredOrExpiredWithdrawsItsNotification(t *testing.T) {
	for _, how := range []string{"answered", "withdrawn", "expired"} {
		t.Run(how, func(t *testing.T) {
			en := newEnv(t)
			en.subscribe(t, "ua", "/push/p")
			en.decision(t, "d1", "q", "", time.Hour)
			en.svc.Notify(engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
			shown := wait(t, en.fake)

			ev := engine.Event{DecisionID: "d1"}
			switch how {
			case "answered":
				ev.Name = engine.EventDecisionAnswered
				if ok, err := en.st.AnswerDecision(t.Context(), "d1", "a", "", "alice"); err != nil || !ok {
					t.Fatal(ok, err)
				}
			case "withdrawn":
				ev.Name = engine.EventDecisionCancelled
				en.withdraw(t, "d1")
			default:
				ev.Name = engine.EventDecisionExpired
				en.decision(t, "old", "q", "", -time.Minute)
				if _, err := en.st.ExpireDecisionsBefore(t.Context(), time.Now()); err != nil {
					t.Fatal(err)
				}
				ev.DecisionID = "old"
				// d1 stays open, so the event of "old" must not withdraw d1; its own
				// notification was never sent, so the close message names "old".
			}
			en.svc.Notify(ev)
			got := wait(t, en.fake)
			wantTag := shown.msg.Tag
			if how == "expired" {
				wantTag = "decision:old"
			}
			if !got.msg.Close || got.msg.Tag != wantTag || got.msg.Kind != KindDecision || got.msg.Title != "Decision closed" {
				t.Fatalf("close message %+v", got.msg)
			}
			if got.header.Get("Topic") != topicFor(wantTag) {
				t.Errorf("Topic %q", got.header.Get("Topic"))
			}
		})
	}
}

// withdraw takes a decision back as the client that asked it.
func (en *env) withdraw(t *testing.T, id string) {
	t.Helper()
	d, err := en.st.DecisionByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := en.st.CancelDecision(t.Context(), id, d.ClientID); err != nil || !ok {
		t.Fatal(ok, err)
	}
}

func TestDecisionStillOpenIsNotWithdrawn(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.decision(t, "d1", "q", "", time.Hour)
	en.svc.Notify(engine.Event{Name: engine.EventDecisionAnswered, DecisionID: "d1"})
	en.svc.Notify(engine.Event{Name: engine.EventDecisionExpired, DecisionID: "d1"})
	en.svc.Notify(engine.Event{Name: engine.EventDecisionCancelled, DecisionID: "d1"})
	en.settle(t)
	en.fake.ExpectNone(t)
}

// An unknown, answered, withdrawn or expired decision is not announced.
func TestDecisionNotOpenIsNotAnnounced(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.decision(t, "answered", "q", "", time.Hour)
	en.st.AnswerDecision(t.Context(), "answered", "a", "", "alice")
	en.decision(t, "late", "q", "", -time.Minute)
	en.decision(t, "withdrawn", "q", "", time.Hour)
	en.withdraw(t, "withdrawn")
	for _, id := range []string{"answered", "withdrawn", "late", "unknown"} {
		en.svc.Notify(engine.Event{Name: engine.EventDecisionRequested, DecisionID: id})
	}
	en.settle(t)
	if got := en.fake.Hits.Load(); got != 0 {
		t.Fatalf("%d notifications for decisions that are not open", got)
	}
}

func TestDecisionAnsweredBeforeTheFirstAttemptIsDropped(t *testing.T) {
	en := newEnv(t)
	_, sub := en.subscribe(t, "ua", "/push/p")
	en.decision(t, "d1", "q", "", time.Hour)
	o := en.svc.message(t.Context(), engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
	if o == nil {
		t.Fatal("no message for an open decision")
	}
	en.st.AnswerDecision(t.Context(), "d1", "a", "", "alice") // between the check in message and the delivery
	en.svc.dispatch(sub, o)
	en.settle(t)
	if got := en.fake.Hits.Load(); got != 0 {
		t.Fatalf("%d requests for an answered decision", got)
	}
}

func TestDecisionWithdrawnBeforeTheFirstAttemptIsDropped(t *testing.T) {
	en := newEnv(t)
	_, sub := en.subscribe(t, "ua", "/push/p")
	en.decision(t, "d1", "q", "", time.Hour)
	o := en.svc.message(t.Context(), engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
	if o == nil {
		t.Fatal("no message for an open decision")
	}
	en.withdraw(t, "d1")
	en.svc.dispatch(sub, o)
	en.settle(t)
	if got := en.fake.Hits.Load(); got != 0 {
		t.Fatalf("%d requests for a withdrawn decision", got)
	}
}

func TestDecisionRetryAfterTheAnswerSendsNothing(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.decision(t, "d1", "q", "", time.Hour)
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
			en.st.AnswerDecision(t.Context(), "d1", "a", "", "alice") // answered while the retry waits
			close(slept)
		})
		return nil
	}
	en.svc.Notify(engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
	select {
	case <-slept:
	case <-time.After(5 * time.Second):
		t.Fatal("the first attempt did not fail")
	}
	en.settle(t)
	if got := en.fake.Hits.Load(); got != 1 {
		t.Fatalf("%d requests: the retry after the answer must not be sent", got)
	}
}

// While an answer can be taken back nothing is closed and nothing is
// announced; the notification is closed when the answer is final.
func TestDecisionProvisionalAnswerIsQuiet(t *testing.T) {
	en := newEnv(t)
	_, sub := en.subscribe(t, "ua", "/push/p")
	en.decision(t, "d1", "q", "", time.Hour)
	o := en.svc.message(t.Context(), engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
	if o == nil {
		t.Fatal("no message for an open decision")
	}
	if ok, err := en.st.HoldAnswer(t.Context(), "d1", "a", "", "alice", 200*time.Millisecond); err != nil || !ok {
		t.Fatal(ok, err)
	}
	en.svc.dispatch(sub, o) // it was not delivered before the answer
	en.svc.Notify(engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
	en.svc.Notify(engine.Event{Name: engine.EventDecisionAnswered, DecisionID: "d1"})
	en.settle(t)
	if got := en.fake.Hits.Load(); got != 0 {
		t.Fatalf("%d requests while the answer can be taken back", got)
	}
	time.Sleep(250 * time.Millisecond)
	if ds, err := en.st.FinishAnswers(t.Context()); err != nil || len(ds) != 1 {
		t.Fatal(ds, err)
	}
	en.svc.Notify(engine.Event{Name: engine.EventDecisionAnswered, DecisionID: "d1"})
	if got := wait(t, en.fake); !got.msg.Close || got.msg.Tag != "decision:d1" {
		t.Errorf("close message %+v", got.msg)
	}
}

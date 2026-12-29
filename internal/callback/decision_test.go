package callback

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// receiver is a fake target that keeps what it gets.
type receiver struct {
	mu  sync.Mutex
	got []received
	srv *httptest.Server
}

type received struct {
	body    []byte
	sig     string
	event   string
	payload map[string]any
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		var p map[string]any
		_ = json.Unmarshal(b, &p)
		r.mu.Lock()
		r.got = append(r.got, received{body: b, sig: req.Header.Get(HeaderSignature), event: req.Header.Get(HeaderEvent), payload: p})
		r.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.got) }

func (r *receiver) wait(t *testing.T, n int) []received {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if r.count() >= n {
			break
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.got) < n {
		t.Fatalf("the receiver got %d callbacks, want %d", len(r.got), n)
	}
	return append([]received(nil), r.got...)
}

func (en *env) decision(t *testing.T, id, clientID string, ttl time.Duration) {
	t.Helper()
	d := &store.Decision{ID: id, ClientID: clientID, Question: "Ship it?", AllowComment: true, ExpiresAt: time.Now().Add(ttl),
		Options: []store.DecisionOption{{Key: "yes", Label: "Yes"}, {Key: "no", Label: "No"}}, DocumentID: "doc-with-the-context"}
	if err := en.st.CreateDecision(t.Context(), d, 0, 0); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionAnsweredCallbackGoesToTheAskingClient(t *testing.T) {
	asker, bystander := newReceiver(t), newReceiver(t)
	en := newEnvWith(t, true, nil)
	secret := en.client(t, asker.srv.URL+"/hook")
	en.clientNamed(t, "c2", "other", bystander.srv.URL+"/hook")
	en.decision(t, "d1", "c1", time.Hour)
	if ok, err := en.st.AnswerDecision(t.Context(), "d1", "yes", "go ahead", "alice"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventDecisionAnswered, DecisionID: "d1"})

	got := asker.wait(t, 1)[0]
	if !Verify(secret, got.sig, got.body, time.Now(), time.Minute) {
		t.Errorf("the signature %q does not verify", got.sig)
	}
	p := got.payload
	if got.event != "decision_answered" || p["event"] != "decision_answered" || p["decision_id"] != "d1" || p["answer"] != "yes" || p["comment"] != "go ahead" ||
		p["title"] != "Ship it?" || p["state"] != "answered" || p["decision_url"] != "https://approk.example/decisions/d1" || p["delivery_id"] == "" {
		t.Errorf("payload = %s", got.body)
	}
	if a, ok := p["action"]; !ok || a != "" {
		t.Errorf("action = %v (present: %v), want an empty string", a, ok)
	}
	if strings.Contains(string(got.body), "doc-with-the-context") || p["run_id"] != nil {
		t.Errorf("payload holds the context or a run: %s", got.body)
	}
	time.Sleep(200 * time.Millisecond)
	if n := bystander.count(); n != 0 {
		t.Errorf("another client got %d callbacks", n)
	}
}

// answer is the text and answers the list of the picked options, also when only
// one can be picked.
func TestDecisionAnswersInCallback(t *testing.T) {
	asker := newReceiver(t)
	en := newEnvWith(t, true, nil)
	en.client(t, asker.srv.URL+"/hook")
	en.d.Start(t.Context())
	for i, tt := range []struct {
		key  string
		list []any
	}{{"a", []any{"a"}}, {"a,b", []any{"a", "b"}}} {
		d := &store.Decision{ID: "d-" + tt.key, ClientID: "c1", Question: "Which?", ExpiresAt: time.Now().Add(time.Hour), Multiple: len(tt.list) > 1, MinChoices: 1, MaxChoices: 2,
			Options: []store.DecisionOption{{Key: "a", Label: "A"}, {Key: "b", Label: "B"}}}
		if err := en.st.CreateDecision(t.Context(), d, 0, 0); err != nil {
			t.Fatal(err)
		}
		if ok, err := en.st.AnswerDecision(t.Context(), d.ID, tt.key, "", "alice"); err != nil || !ok {
			t.Fatal(ok, err)
		}
		en.d.Notify(engine.Event{Name: engine.EventDecisionAnswered, DecisionID: d.ID})
		got := asker.wait(t, i+1)[i]
		if got.payload["answer"] != tt.key || !reflect.DeepEqual(got.payload["answers"], tt.list) {
			t.Errorf("%s: payload = %s", tt.key, got.body)
		}
	}
}

// An answer that is none of the options has other and the text, and no answer;
// another one has no other.
func TestDecisionOtherInCallback(t *testing.T) {
	asker := newReceiver(t)
	en := newEnvWith(t, true, nil)
	en.client(t, asker.srv.URL+"/hook")
	en.d.Start(t.Context())
	for i, key := range []string{"", "a"} {
		d := &store.Decision{ID: "d-" + key, ClientID: "c1", Question: "Which?", ExpiresAt: time.Now().Add(time.Hour), AllowOther: true,
			Options: []store.DecisionOption{{Key: "a", Label: "A"}, {Key: "b", Label: "B"}}}
		if err := en.st.CreateDecision(t.Context(), d, 0, 0); err != nil {
			t.Fatal(err)
		}
		if ok, err := en.st.AnswerDecision(t.Context(), d.ID, key, "wait until Monday", "alice"); err != nil || !ok {
			t.Fatal(ok, err)
		}
		en.d.Notify(engine.Event{Name: engine.EventDecisionAnswered, DecisionID: d.ID})
		got := asker.wait(t, i+1)[i]
		_, answer := got.payload["answer"]
		_, answers := got.payload["answers"]
		other, has := got.payload["other"]
		own := key == ""
		if answer == own || answers == own || has != own || (own && other != true) || got.payload["comment"] != "wait until Monday" || got.payload["state"] != "answered" {
			t.Errorf("key %q: payload = %s", key, got.body)
		}
	}
}

func TestDecisionExpiredCallback(t *testing.T) {
	asker := newReceiver(t)
	en := newEnvWith(t, true, nil)
	secret := en.client(t, asker.srv.URL+"/hook")
	en.decision(t, "d1", "c1", -time.Minute)
	if ds, err := en.st.ExpireDecisionsBefore(t.Context(), time.Now()); err != nil || len(ds) != 1 {
		t.Fatal(ds, err)
	}
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventDecisionExpired, DecisionID: "d1"})
	got := asker.wait(t, 1)[0]
	p := got.payload
	if !Verify(secret, got.sig, got.body, time.Now(), time.Minute) || p["event"] != "decision_expired" || p["state"] != "expired" || p["decision_id"] != "d1" {
		t.Errorf("payload = %s", got.body)
	}
	if _, ok := p["answers"]; ok || p["answer"] != nil || p["comment"] != nil {
		t.Errorf("an expired decision has no answer: %s", got.body)
	}
}

func TestDecisionRequestedIsNoCallback(t *testing.T) {
	asker := newReceiver(t)
	en := newEnvWith(t, true, nil)
	en.client(t, asker.srv.URL+"/hook")
	en.decision(t, "d1", "c1", time.Hour)
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventDecisionRequested, DecisionID: "d1"})
	time.Sleep(300 * time.Millisecond)
	if n := asker.count(); n != 0 {
		t.Errorf("decision_requested sent %d callbacks, want none", n)
	}
}

func TestDecisionCancelledIsNoCallback(t *testing.T) {
	asker := newReceiver(t)
	en := newEnvWith(t, true, nil)
	en.client(t, asker.srv.URL+"/hook")
	en.decision(t, "d1", "c1", time.Hour)
	if ok, err := en.st.CancelDecision(t.Context(), "d1", "c1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventDecisionCancelled, DecisionID: "d1"})
	time.Sleep(300 * time.Millisecond)
	if n := asker.count(); n != 0 {
		t.Errorf("decision_cancelled sent %d callbacks, want none", n)
	}
	if slices.Contains(config.CallbackEvents, engine.EventDecisionCancelled) {
		t.Error("decision_cancelled is only for local listeners")
	}
}

func TestDecisionCallbackFollowsTheEventFilter(t *testing.T) {
	asker := newReceiver(t)
	en := newEnvWith(t, true, clientBearer("bot", config.CallbackClient{Events: []string{engine.EventDecisionExpired}}))
	en.client(t, asker.srv.URL+"/hook")
	en.decision(t, "d1", "c1", time.Hour)
	en.st.AnswerDecision(t.Context(), "d1", "no", "", "alice")
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventDecisionAnswered, DecisionID: "d1"})
	time.Sleep(300 * time.Millisecond)
	if n := asker.count(); n != 0 {
		t.Errorf("a filter without decision_answered still got %d callbacks", n)
	}
}

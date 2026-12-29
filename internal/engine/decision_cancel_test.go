package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// names lists the events for one decision.
func (l *eventLog) names(id string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []string{}
	for _, ev := range l.got {
		if ev.DecisionID == id {
			out = append(out, ev.Name)
		}
	}
	return out
}

// decisionActors lists the actors of the audit entries of one event and decision.
func (en *env) decisionActors(event, id string) []string {
	en.t.Helper()
	out := []string{}
	for _, a := range en.decisionAudit(event) {
		if a.Details == "decision="+id || strings.HasPrefix(a.Details, "decision="+id+" ") {
			out = append(out, a.Actor)
		}
	}
	return out
}

func (en *env) mustAsk(c *store.Client, tweak func(*DecisionRequest)) *store.Decision {
	en.t.Helper()
	d, err := en.ask(c, tweak)
	if err != nil {
		en.t.Fatal(err)
	}
	return d
}

func TestDecisionCancelOwn(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	log := en.events()
	d := en.mustAsk(c, func(in *DecisionRequest) { in.Context = "Why." })
	for i := range 2 { // the second time is the same result and nothing more
		got, err := en.e.CancelDecision(t.Context(), c, d.ID)
		if err != nil || got.State != store.DecisionCancelled || got.ID != d.ID {
			t.Fatalf("cancel %d: %+v, %v", i, got, err)
		}
	}
	if a := en.decisionActors("decision_cancelled", d.ID); !slices.Equal(a, []string{"client:bot-c1"}) {
		t.Errorf("audit = %q", a)
	}
	if got := log.names(d.ID); !slices.Equal(got, []string{EventDecisionRequested, EventDecisionCancelled}) {
		t.Errorf("events = %q", got)
	}
	if _, err := en.e.AnswerDecision(t.Context(), d.ID, DecisionAnswer{Keys: []string{"a"}}, "alice"); !errors.Is(err, ErrConflict) {
		t.Errorf("answer after the withdrawal: %v", err)
	}
	if _, err := en.st.DocumentByID(t.Context(), d.DocumentID); err != nil {
		t.Errorf("the context document: %v", err)
	}
	for state, want := range map[string]int{store.DecisionOpen: 0, store.DecisionCancelled: 1, "": 1} {
		if ds, err := en.e.Decisions(t.Context(), c.ID, state); err != nil || len(ds) != want {
			t.Errorf("state %q: %d decisions, want %d, %v", state, len(ds), want, err)
		}
	}
	// The sweep leaves it alone, and it stays withdrawn after its time.
	if ds, err := en.st.ExpireDecisionsBefore(t.Context(), time.Now().Add(48*time.Hour)); err != nil || len(ds) != 0 {
		t.Errorf("the sweep took %d, %v", len(ds), err)
	}
	if _, err := en.e.Decisions(t.Context(), "", "bogus"); err == nil || !strings.Contains(err.Error(), "state must be open, answered, expired or cancelled") {
		t.Errorf("bogus state: %v", err)
	}
}

// Withdrawing a withdrawn decision is also fine when its time has passed.
func TestDecisionCancelAgainAfterExpiry(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	log := en.events()
	en.storeDecision("short", c.ID, 300*time.Millisecond)
	if _, err := en.e.CancelDecision(t.Context(), c, "short"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(350 * time.Millisecond)
	if d, err := en.e.CancelDecision(t.Context(), c, "short"); err != nil || d.State != store.DecisionCancelled {
		t.Errorf("again after its time: %+v, %v", d, err)
	}
	if got := log.names("short"); !slices.Equal(got, []string{EventDecisionCancelled}) {
		t.Errorf("events = %q", got)
	}
}

func TestDecisionCancelRefused(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	reader := en.decisionClient("c2", true)
	reader.Permissions.ReadAllDecisions = true
	plain := en.decisionClient("c3", false)
	plain.Permissions.ReadAllDecisions = true
	log := en.events()

	open, answered := en.mustAsk(c, nil), en.mustAsk(c, nil)
	if _, err := en.e.AnswerDecision(t.Context(), answered.ID, DecisionAnswer{Keys: []string{"b"}, Comment: "note"}, "alice"); err != nil {
		t.Fatal(err)
	}
	en.storeDecision("swept", c.ID, -time.Minute)
	en.e.ExpireDecisions(t.Context())
	en.storeDecision("unswept", c.ID, -time.Minute)

	for _, tt := range []struct {
		name  string
		c     *store.Client
		id    string
		want  error
		state string // in the table, afterwards
	}{
		{"of another client", reader, open.ID, ErrNotFound, store.DecisionOpen},
		{"unknown", c, "nope", ErrNotFound, ""},
		{"without the right", plain, open.ID, ErrForbidden, store.DecisionOpen},
		{"answered", c, answered.ID, ErrConflict, store.DecisionAnswered},
		{"expired", c, "swept", ErrConflict, store.DecisionExpired},
		{"past its time, not swept", c, "unswept", ErrConflict, store.DecisionOpen},
	} {
		if _, err := en.e.CancelDecision(t.Context(), tt.c, tt.id); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
		if d, err := en.st.DecisionByID(t.Context(), tt.id); tt.state != "" && (err != nil || d.State != tt.state) {
			t.Errorf("%s: state %q afterwards, want %q (%v)", tt.name, d.State, tt.state, err)
		}
		if slices.Contains(log.names(tt.id), EventDecisionCancelled) || len(en.decisionActors("decision_cancelled", tt.id)) != 0 {
			t.Errorf("%s: a refused withdrawal has an event or an audit entry", tt.name)
		}
	}
	if d, _ := en.st.DecisionByID(t.Context(), answered.ID); d.AnswerKey != "b" || d.AnswerNote != "note" {
		t.Errorf("the answer changed: %+v", d)
	}
}

// Of an answer and a withdrawal at the same time exactly one wins, and only
// the winner is told.
func TestDecisionCancelAgainstAnswer(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	log := en.events()
	for i := range 40 {
		d := en.mustAsk(c, nil)
		var wg sync.WaitGroup
		var answer, cancel error
		wg.Go(func() {
			_, answer = en.e.AnswerDecision(context.Background(), d.ID, DecisionAnswer{Keys: []string{"a"}}, "alice")
		})
		wg.Go(func() { _, cancel = en.e.CancelDecision(context.Background(), c, d.ID) })
		wg.Wait()
		if (answer == nil) == (cancel == nil) {
			t.Fatalf("round %d: answer %v, cancel %v", i, answer, cancel)
		}
		state, event, loser := store.DecisionAnswered, EventDecisionAnswered, cancel
		if cancel == nil {
			state, event, loser = store.DecisionCancelled, EventDecisionCancelled, answer
		}
		if !errors.Is(loser, ErrConflict) {
			t.Errorf("round %d: the loser got %v", i, loser)
		}
		if got, _ := en.st.DecisionByID(t.Context(), d.ID); got.State != state || (got.AnswerKey != "") != (answer == nil) {
			t.Errorf("round %d: %+v, want %s", i, got, state)
		}
		if got := log.names(d.ID); !slices.Equal(got, []string{EventDecisionRequested, event}) {
			t.Errorf("round %d: events %q", i, got)
		}
	}
}

func TestDecisionCancelFreesThePlace(t *testing.T) {
	en := newEnv(t, nil)
	en.cfg.Decisions.MaxOpenPerClient = 1
	c := en.decisionClient("c1", true)
	d := en.mustAsk(c, nil)
	if _, err := en.ask(c, nil); !errors.Is(err, ErrRateLimited) || !strings.Contains(err.Error(), "too many open decisions (1)") {
		t.Fatalf("second open one: %v", err)
	}
	if _, err := en.e.CancelDecision(t.Context(), c, d.ID); err != nil {
		t.Fatal(err)
	}
	en.mustAsk(c, nil)
}

// Withdrawing frees the place of an open decision but not the one in the hour.
func TestDecisionHourLimit(t *testing.T) {
	en := newEnv(t, nil) // the default limits: 10 open, 60 in an hour
	c, other := en.decisionClient("c1", true), en.decisionClient("c2", true)
	for range 60 {
		if _, err := en.e.CancelDecision(t.Context(), c, en.mustAsk(c, nil).ID); err != nil {
			t.Fatal(err)
		}
	}
	_, err := en.ask(c, func(in *DecisionRequest) { in.Context = "The background." })
	if !errors.Is(err, ErrRateLimited) || !strings.Contains(err.Error(), "too many decisions in the last hour (60)") {
		t.Fatalf("61st decision of the hour: %v", err)
	}
	if docs, err := en.st.Documents(t.Context(), 10); err != nil || len(docs) != 0 {
		t.Errorf("the refused decision left %d documents (%v)", len(docs), err)
	}
	a := en.decisionAudit("rate_limited")
	if len(a) != 1 || a[0].Actor != "client:bot-c1" || a[0].Details != "too many decisions in the last hour" {
		t.Errorf("audit = %+v", a)
	}
	en.mustAsk(other, nil)
}

// The hour moves on: only decisions of the last hour count. The limit of the
// open ones is checked first, and 0 is no limit.
func TestDecisionHourLimitCountsTheLastHour(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	for i := range 3 {
		en.storeDecision(fmt.Sprint("d", i), c.ID, time.Hour)
	}
	create := func(open, hour int) error {
		return en.st.CreateDecision(t.Context(), &store.Decision{ID: "more", ClientID: c.ID, Options: abOptions(), ExpiresAt: time.Now().Add(time.Hour)}, open, hour)
	}
	for _, tt := range []struct{ open, hour, index int }{{3, 3, store.DecisionLimitOpen}, {0, 3, store.DecisionLimitHour}, {4, 3, store.DecisionLimitHour}} {
		var le *store.LimitError
		if err := create(tt.open, tt.hour); !errors.As(err, &le) || le.Index != tt.index || le.Count != 3 {
			t.Errorf("limits %d and %d: %v, want limit %d", tt.open, tt.hour, err, tt.index)
		}
	}
	en.execOn(`UPDATE decisions SET created_at = strftime('%Y-%m-%dT%H:%M:%f000000Z', 'now', '-61 minutes') WHERE id = 'd0'`)
	if err := create(4, 3); err != nil {
		t.Errorf("one of the three is older than an hour: %v", err)
	}
}

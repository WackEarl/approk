package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// undoEnv is an engine on which an answer can be taken back for the time
// window, with a client that asks.
func undoEnv(t *testing.T, window time.Duration) (*env, *store.Client, *eventLog) {
	t.Helper()
	en := newEnv(t, func(c *config.Config) { c.Decisions.UndoWindow = new(config.Duration(window)) })
	return en, en.decisionClient("c1", true), en.events()
}

func (en *env) mustAnswer(id string, in DecisionAnswer) *store.Decision {
	en.t.Helper()
	d, err := en.e.AnswerDecision(en.t.Context(), id, in, "alice")
	if err != nil {
		en.t.Fatal(err)
	}
	return d
}

// stored is the row of a decision, not what somebody sees of it.
func (en *env) stored(id string) *store.Decision {
	en.t.Helper()
	d, err := en.st.DecisionByID(en.t.Context(), id)
	if err != nil {
		en.t.Fatal(err)
	}
	return d
}

// waitAnswered waits until the answer of a decision is final and told, and then
// long enough to notice a second time.
func (en *env) waitAnswered(log *eventLog, id string) {
	en.t.Helper()
	for end := time.Now().Add(5 * time.Second); !slices.Contains(log.names(id), EventDecisionAnswered); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			en.t.Fatalf("the answer of %s never became final: %+v", id, en.stored(id))
		}
	}
	time.Sleep(100 * time.Millisecond)
	en.e.finishAnswers()
	if n := count(log.names(id), EventDecisionAnswered); n != 1 {
		en.t.Errorf("%s: %d events for one answer", id, n)
	}
	if a := en.decisionActors("decision_answered", id); !slices.Equal(a, []string{"user:alice"}) {
		en.t.Errorf("%s: audit of the answer = %q", id, a)
	}
	if d := en.stored(id); d.State != store.DecisionAnswered || !d.AnswerFinalAt.IsZero() {
		en.t.Errorf("%s: stored %+v", id, d)
	}
}

func count(names []string, name string) (n int) {
	for _, s := range names {
		if s == name {
			n++
		}
	}
	return n
}

var pickA = DecisionAnswer{Keys: []string{"a"}}

// The event and the audit entry come once, and only when the time to take the
// answer back is over.
func TestDecisionUndoWindowHoldsTheAnswer(t *testing.T) {
	en, c, log := undoEnv(t, 400*time.Millisecond)
	for name, tt := range map[string]struct {
		in      DecisionAnswer
		details string
	}{
		"option": {DecisionAnswer{Keys: []string{"a"}, Comment: "note"}, " key=a comment_chars=4"},
		"own":    {DecisionAnswer{Other: true, Comment: "neither"}, " other=true comment_chars=7"},
	} {
		t.Run(name, func(t *testing.T) {
			d := en.mustAsk(c, func(in *DecisionRequest) { in.AllowOther = true })
			before := time.Now()
			got := en.mustAnswer(d.ID, tt.in)
			if got.State != store.DecisionAnswered || got.AnswerNote != tt.in.Comment || got.AnsweredBy != "alice" || got.AnsweredOther() != tt.in.Other {
				t.Errorf("the person sees %+v", got)
			}
			if w := got.AnswerFinalAt.Sub(before); w < 400*time.Millisecond || w > time.Second || got.AnsweredAt.Before(before.Add(-time.Millisecond)) {
				t.Errorf("final after %s, answered at %s (tap %s)", w, got.AnsweredAt, before)
			}
			if names := log.names(d.ID); slices.Contains(names, EventDecisionAnswered) || len(en.decisionActors("decision_answered", d.ID)) != 0 {
				t.Errorf("told before the time was over: %q", names)
			}
			en.waitAnswered(log, d.ID)
			if late := time.Now(); late.Before(got.AnswerFinalAt) {
				t.Errorf("final %s too early", got.AnswerFinalAt.Sub(late))
			}
			if at := en.stored(d.ID).AnsweredAt; !at.Equal(got.AnsweredAt) {
				t.Errorf("answered_at moved from the tap %s to %s", got.AnsweredAt, at)
			}
			i := slices.IndexFunc(en.decisionAudit("decision_answered"), func(a store.AuditEntry) bool { return a.Details == "decision="+d.ID+tt.details })
			if i < 0 {
				t.Errorf("no audit entry with %q", tt.details)
			}
		})
	}
}

func TestDecisionUndoReopens(t *testing.T) {
	en, c, log := undoEnv(t, 300*time.Millisecond)
	d := en.mustAsk(c, nil)
	en.mustAnswer(d.ID, DecisionAnswer{Keys: []string{"b"}, Comment: "typo secret"})
	was, err := en.e.UndoDecision(t.Context(), d.ID, "alice")
	if err != nil || was.AnswerKey != "b" || was.AnswerNote != "typo secret" {
		t.Fatalf("undo = %+v, %v", was, err)
	}
	if got := en.stored(d.ID); got.State != store.DecisionOpen || got.Provisional() || got.AnswerKey+got.AnswerNote+got.AnsweredBy != "" || !got.AnsweredAt.IsZero() {
		t.Errorf("stored after the undo: %+v", got)
	}
	time.Sleep(400 * time.Millisecond) // the timer of the answer
	if names := log.names(d.ID); !slices.Equal(names, []string{EventDecisionRequested}) {
		t.Errorf("events = %q", names)
	}
	if a := en.decisionActors("decision_answer_undone", d.ID); !slices.Equal(a, []string{"user:alice"}) || len(en.decisionActors("decision_answered", d.ID)) != 0 {
		t.Errorf("audit = %q", a)
	}
	for _, a := range en.decisionAudit("decision_answer_undone") {
		if a.Details != "decision="+d.ID {
			t.Errorf("details = %q", a.Details)
		}
	}
	if _, err := en.e.UndoDecision(t.Context(), d.ID, "alice"); !errors.Is(err, ErrUndoNothing) || !errors.Is(err, ErrConflict) {
		t.Errorf("second undo: %v", err)
	}
	if _, err := en.e.CancelDecision(t.Context(), c, d.ID); err != nil {
		t.Errorf("withdraw after the undo: %v", err)
	}
}

// The timer of an answer that was taken back does not end the time of the
// next one.
func TestDecisionUndoThenNewAnswer(t *testing.T) {
	en, c, log := undoEnv(t, 600*time.Millisecond)
	d := en.mustAsk(c, nil)
	first := en.mustAnswer(d.ID, pickA)
	time.Sleep(300 * time.Millisecond)
	if _, err := en.e.UndoDecision(t.Context(), d.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	second := en.mustAnswer(d.ID, DecisionAnswer{Keys: []string{"b"}})
	time.Sleep(time.Until(first.AnswerFinalAt) + 100*time.Millisecond)
	if time.Now().After(second.AnswerFinalAt) {
		t.Skip("the machine is too slow for this test")
	}
	if got := en.stored(d.ID); !got.Provisional() || slices.Contains(log.names(d.ID), EventDecisionAnswered) {
		t.Errorf("the first timer ended the second answer: %+v", got)
	}
	en.waitAnswered(log, d.ID)
	if got := en.stored(d.ID); got.AnswerKey != "b" {
		t.Errorf("answer = %q", got.AnswerKey)
	}
}

func TestDecisionUndoRefusals(t *testing.T) {
	en, c, log := undoEnv(t, time.Minute)
	d := en.mustAsk(c, nil)
	en.mustAnswer(d.ID, pickA)
	if _, err := en.e.UndoDecision(t.Context(), d.ID, "bob"); !errors.Is(err, ErrForbidden) {
		t.Errorf("undo by another person: %v", err)
	}
	if _, err := en.e.AnswerDecision(t.Context(), d.ID, DecisionAnswer{Keys: []string{"b"}}, "bob"); !errors.Is(err, ErrConflict) {
		t.Errorf("second answer: %v", err)
	}
	if _, err := en.e.CancelDecision(t.Context(), c, d.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "a person has just answered") {
		t.Errorf("withdraw: %v", err)
	}
	if got := en.stored(d.ID); !got.Provisional() || got.AnswerKey != "a" || got.AnsweredBy != "alice" {
		t.Errorf("after the refusals: %+v", got)
	}
	// Too late, but nothing has made it final yet: still too late.
	en.execOn(`UPDATE decisions SET answer_final_at = created_at`)
	if _, err := en.e.UndoDecision(t.Context(), d.ID, "alice"); !errors.Is(err, ErrUndoLate) {
		t.Errorf("after its time: %v", err)
	}
	en.finishNow(log, d.ID)
	for _, user := range []string{"alice", "bob"} {
		if _, err := en.e.UndoDecision(t.Context(), d.ID, user); !errors.Is(err, ErrUndoLate) || !errors.Is(err, ErrConflict) {
			t.Errorf("final, by %s: %v", user, err)
		}
	}
	open, gone := en.mustAsk(c, nil), en.mustAsk(c, nil)
	if _, err := en.e.CancelDecision(t.Context(), c, gone.ID); err != nil {
		t.Fatal(err)
	}
	en.storeDecision("old", c.ID, -time.Minute)
	for id, want := range map[string]error{open.ID: ErrUndoNothing, gone.ID: ErrUndoNothing, "old": ErrUndoNothing, "nope": ErrNotFound} {
		if _, err := en.e.UndoDecision(t.Context(), id, "alice"); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", id, err, want)
		}
	}
}

// finishNow is waitAnswered for an answer that is due and has no timer.
func (en *env) finishNow(log *eventLog, id string) {
	en.t.Helper()
	en.e.finishAnswers()
	en.waitAnswered(log, id)
}

// Of an undo and the end of the time exactly one wins.
func TestDecisionUndoAgainstTheEnd(t *testing.T) {
	en, c, log := undoEnv(t, 300*time.Millisecond)
	undone := 0
	for i := range 30 {
		d := en.mustAsk(c, nil)
		final := en.mustAnswer(d.ID, pickA).AnswerFinalAt
		var wg sync.WaitGroup
		var undo error
		wg.Go(func() {
			time.Sleep(time.Until(final.Add(time.Duration(i-20) * 8 * time.Millisecond)))
			_, undo = en.e.UndoDecision(context.Background(), d.ID, "alice")
		})
		wg.Go(func() { time.Sleep(time.Until(final)); en.e.finishAnswers() })
		wg.Wait()
		if undo != nil {
			if !errors.Is(undo, ErrUndoLate) {
				t.Errorf("round %d: %v", i, undo)
			}
			en.finishNow(log, d.ID)
			continue
		}
		undone++
		time.Sleep(20 * time.Millisecond)
		if got := en.stored(d.ID); got.State != store.DecisionOpen || slices.Contains(log.names(d.ID), EventDecisionAnswered) {
			t.Errorf("round %d: undone and told: %+v", i, got)
		}
		if _, err := en.e.CancelDecision(t.Context(), c, d.ID); err != nil { // frees the place
			t.Fatal(err)
		}
	}
	if undone == 0 || undone == 30 {
		t.Errorf("%d of 30 were undone: the two never met", undone)
	}
}

// A decision that expires in the window is answered, never expired, and the
// client sees it open until then.
func TestDecisionUndoWindowEndsAtTheDeadline(t *testing.T) {
	en, c, log := undoEnv(t, time.Minute)
	en.storeDecision("soon", c.ID, 400*time.Millisecond)
	d := en.mustAnswer("soon", pickA)
	if !d.AnswerFinalAt.Equal(d.ExpiresAt) {
		t.Errorf("final at %s, expires at %s", d.AnswerFinalAt, d.ExpiresAt)
	}
	en.waitAnswered(log, "soon")

	// The same when the sweep comes before anything made the answer final.
	en.storeDecision("late", c.ID, time.Hour)
	en.mustAnswer("late", pickA)
	en.execOn(`UPDATE decisions SET expires_at = created_at, answer_final_at = created_at WHERE id = 'late'`)
	if seen, err := en.e.Decision(t.Context(), "late", c.ID); err != nil || seen.State != store.DecisionOpen {
		t.Errorf("the client sees %+v, %v", seen, err)
	}
	en.e.ExpireDecisions(t.Context())
	if slices.Contains(log.names("late"), EventDecisionExpired) || en.stored("late").State == store.DecisionExpired {
		t.Error("an answered decision expired")
	}
	en.finishNow(log, "late")
}

// restart stops the engine and opens it again on the same database.
func (en *env) restart() *eventLog {
	en.t.Helper()
	en.e.Shutdown(5 * time.Second)
	en.st.Close()
	en.open()
	return en.events()
}

func TestDecisionUndoRestartInTheWindow(t *testing.T) {
	en, c, before := undoEnv(t, 3*time.Second)
	a, b := en.mustAsk(c, nil), en.mustAsk(c, nil)
	en.mustAnswer(a.ID, pickA)
	final := en.mustAnswer(b.ID, pickA).AnswerFinalAt
	start := time.Now()
	log := en.restart()
	if time.Now().After(final.Add(-200 * time.Millisecond)) {
		t.Skipf("the restart took %s", time.Since(start))
	}
	if _, err := en.e.UndoDecision(t.Context(), a.ID, "alice"); err != nil {
		t.Errorf("undo after the restart: %v", err)
	}
	en.waitAnswered(log, b.ID) // SweepInterval is an hour: only a timer does it
	if slices.Contains(before.names(b.ID), EventDecisionAnswered) || en.stored(a.ID).State != store.DecisionOpen {
		t.Error("told before the restart, or the undone answer is back")
	}
}

func TestDecisionUndoRestartAfterTheWindow(t *testing.T) {
	en, c, _ := undoEnv(t, 300*time.Millisecond)
	d := en.mustAsk(c, nil)
	final := en.mustAnswer(d.ID, pickA).AnswerFinalAt
	en.e.Shutdown(5 * time.Second)
	en.st.Close()
	time.Sleep(time.Until(final) + 50*time.Millisecond)
	en.open()
	// Start itself makes it final, before a listener of this test can exist.
	if got := en.stored(d.ID); got.State != store.DecisionAnswered || !got.AnswerFinalAt.IsZero() {
		t.Errorf("after the start: %+v", got)
	}
	if a := en.decisionActors("decision_answered", d.ID); !slices.Equal(a, []string{"user:alice"}) {
		t.Errorf("audit = %q", a)
	}
}

// What no timer made final the sweep does.
func TestDecisionUndoSweep(t *testing.T) {
	en := newEnvSweep(t, 50*time.Millisecond, func(c *config.Config) { c.Decisions.UndoWindow = new(config.Duration(time.Minute)) })
	c, log := en.decisionClient("c1", true), en.events()
	d := en.mustAsk(c, nil)
	en.mustAnswer(d.ID, pickA)
	en.execOn(`UPDATE decisions SET answer_final_at = created_at`)
	en.waitAnswered(log, d.ID)
}

func TestDecisionUndoShutdownDoesNotWait(t *testing.T) {
	en, c, log := undoEnv(t, time.Minute)
	d := en.mustAsk(c, nil)
	en.mustAnswer(d.ID, pickA)
	start := time.Now()
	en.e.Shutdown(20 * time.Second)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the shutdown took %s", took)
	}
	if got := en.stored(d.ID); !got.Provisional() || slices.Contains(log.names(d.ID), EventDecisionAnswered) {
		t.Errorf("after the shutdown: %+v", got)
	}
}

// undo_window: 0 is an answer that is final at once.
func TestDecisionUndoWindowZero(t *testing.T) {
	en, c, log := undoEnv(t, 0)
	d := en.mustAsk(c, nil)
	if got := en.mustAnswer(d.ID, pickA); got.State != store.DecisionAnswered || !got.AnswerFinalAt.IsZero() {
		t.Errorf("answer = %+v", got)
	}
	if names := log.names(d.ID); !slices.Equal(names, []string{EventDecisionRequested, EventDecisionAnswered}) {
		t.Errorf("events right after the answer = %q", names)
	}
	if _, err := en.e.UndoDecision(t.Context(), d.ID, "alice"); !errors.Is(err, ErrUndoLate) {
		t.Errorf("undo: %v", err)
	}
}

// A client sees an open decision without a trace of the answer, whichever way
// it reads; a user sees the answer. The filter and the state shown agree.
func TestDecisionUndoWhoSeesTheAnswer(t *testing.T) {
	en, c, _ := undoEnv(t, time.Minute)
	d := en.mustAsk(c, nil)
	en.mustAnswer(d.ID, DecisionAnswer{Keys: []string{"b"}, Comment: "typo"})
	list := func(user bool, clientID, state string) (plain, paged []*store.Decision) {
		t.Helper()
		var err error
		if user {
			plain, err = en.e.UserDecisions(t.Context(), state)
		} else {
			plain, err = en.e.Decisions(t.Context(), clientID, state)
		}
		if err != nil {
			t.Fatal(err)
		}
		if paged, _, err = en.e.ListDecisions(t.Context(), DecisionSearch{ClientID: clientID, User: user, State: state, Limit: 10}); err != nil {
			t.Fatal(err)
		}
		return plain, paged
	}
	for _, clientID := range []string{c.ID, ""} { // its own, and with read_all_decisions
		one, err := en.e.Decision(t.Context(), d.ID, clientID)
		if err != nil {
			t.Fatal(err)
		}
		seen := []*store.Decision{one}
		for state, want := range map[string]int{"": 1, store.DecisionOpen: 1, store.DecisionAnswered: 0, store.DecisionExpired: 0} {
			plain, paged := list(false, clientID, state)
			if len(plain) != want || len(paged) != want {
				t.Errorf("client %q, state %q: %d and %d, want %d", clientID, state, len(plain), len(paged), want)
			}
			seen = append(append(seen, plain...), paged...)
		}
		for _, s := range seen {
			if s.State != store.DecisionOpen || s.AnswerKey+s.AnswerNote+s.AnsweredBy != "" || !s.AnsweredAt.IsZero() || !s.AnswerFinalAt.IsZero() {
				t.Errorf("client %q sees %+v", clientID, s)
			}
		}
	}
	one, err := en.e.UserDecision(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := []*store.Decision{one}
	for state, want := range map[string]int{"": 1, store.DecisionOpen: 0, store.DecisionAnswered: 1, store.DecisionExpired: 0} {
		plain, paged := list(true, "", state)
		if len(plain) != want || len(paged) != want {
			t.Errorf("user, state %q: %d and %d, want %d", state, len(plain), len(paged), want)
		}
		seen = append(append(seen, plain...), paged...)
	}
	for _, s := range seen {
		if s.State != store.DecisionAnswered || s.AnswerKey != "b" || s.AnswerNote != "typo" || s.AnswerFinalAt.IsZero() {
			t.Errorf("a user sees %+v", s)
		}
	}
}

// A provisional answer keeps its place among the open decisions: it may come
// back.
func TestDecisionUndoCountsAsOpen(t *testing.T) {
	en, c, _ := undoEnv(t, time.Minute)
	en.cfg.Decisions.MaxOpenPerClient = 1
	d := en.mustAsk(c, nil)
	en.mustAnswer(d.ID, pickA)
	if _, err := en.ask(c, nil); !errors.Is(err, ErrRateLimited) {
		t.Errorf("second decision: %v", err)
	}
}

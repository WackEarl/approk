package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// askMultiple asks a decision with the options a, b, c and d; lo and hi of -1
// are not sent.
func (en *env) askMultiple(c *store.Client, lo, hi int, tweak func(*DecisionRequest)) (*store.Decision, error) {
	return en.ask(c, func(in *DecisionRequest) {
		in.Options = []store.DecisionOption{{Key: "a", Label: "A"}, {Key: "b", Label: "B"}, {Key: "c", Label: "C"}, {Key: "d", Label: "D"}}
		in.Multiple = true
		if lo != -1 {
			in.MinChoices = &lo
		}
		if hi != -1 {
			in.MaxChoices = &hi
		}
		if tweak != nil {
			tweak(in)
		}
	})
}

func (en *env) pick(id string, keys ...string) (*store.Decision, error) {
	return en.e.AnswerDecision(context.Background(), id, DecisionAnswer{Keys: keys}, "alice")
}

func TestDecisionMultipleLimits(t *testing.T) {
	en := newEnv(t, nil)
	en.cfg.Decisions.MaxOpenPerClient = 0
	c := en.decisionClient("c1", true)
	for _, tt := range []struct{ lo, hi, wantLo, wantHi int }{
		{-1, -1, 1, 4}, {2, -1, 2, 4}, {-1, 2, 1, 2}, {2, 3, 2, 3}, {4, 4, 4, 4}, {1, 1, 1, 1},
	} {
		d, err := en.askMultiple(c, tt.lo, tt.hi, nil)
		if err != nil || !d.Multiple || d.MinChoices != tt.wantLo || d.MaxChoices != tt.wantHi {
			t.Errorf("min %d, max %d: %+v, %v", tt.lo, tt.hi, d, err)
		}
	}
	for _, tt := range [][2]int{{0, -1}, {-1, 0}, {0, 0}, {-2, 2}, {3, 2}, {5, -1}, {-1, 5}, {1, 5}} {
		if _, err := en.askMultiple(c, tt[0], tt[1], nil); !isValidation(err) {
			t.Errorf("min %d, max %d: %v, want a validation error", tt[0], tt[1], err)
		}
	}
	// Without multiple a sent limit is refused, whatever its value.
	for _, n := range []int{0, 1, 2} {
		if _, err := en.ask(c, func(in *DecisionRequest) { in.MinChoices = &n }); !isValidation(err) {
			t.Errorf("min_choices %d without multiple: %v", n, err)
		}
		if _, err := en.ask(c, func(in *DecisionRequest) { in.MaxChoices = &n }); !isValidation(err) {
			t.Errorf("max_choices %d without multiple: %v", n, err)
		}
	}
	if d, err := en.ask(c, nil); err != nil || d.Multiple || d.MinChoices != 1 || d.MaxChoices != 1 {
		t.Errorf("without the fields: %+v, %v", d, err)
	}
}

func TestDecisionMultipleRecommended(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	recommend := func(n int) func(*DecisionRequest) {
		return func(in *DecisionRequest) {
			for i := range n {
				in.Options[i].Recommended = true
			}
		}
	}
	if _, err := en.askMultiple(c, -1, 2, recommend(2)); err != nil {
		t.Errorf("two of at most two: %v", err)
	}
	if _, err := en.askMultiple(c, -1, 2, recommend(3)); !isValidation(err) {
		t.Errorf("three of at most two: %v", err)
	}
	if _, err := en.askMultiple(c, -1, -1, recommend(4)); err != nil {
		t.Errorf("all of all: %v", err)
	}
}

func TestDecisionMultipleAnswer(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	d, err := en.askMultiple(c, 2, 3, func(in *DecisionRequest) { in.Options[2].Recommended = true })
	if err != nil {
		t.Fatal(err)
	}
	for name, keys := range map[string][]string{
		"none": nil, "empty key": {""}, "too few": {"a"}, "too many": {"a", "b", "c", "d"}, "twice": {"a", "a"}, "twice and another": {"a", "b", "a"},
		"unknown": {"a", "zzz"}, "joined": {"a,b"}, "joined and one": {"a,b", "c"},
	} {
		_, err := en.pick(d.ID, keys...)
		var ae *AnswerError
		if !isValidation(err) || !errors.As(err, &ae) || ae.Problem != AnswerChoice {
			t.Errorf("%s: %v, want a validation error about the choice", name, err)
		}
		if got, _ := en.e.Decision(context.Background(), d.ID, ""); got.State != store.DecisionOpen || got.AnswerKey != "" {
			t.Fatalf("%s: the decision is %s with %q", name, got.State, got.AnswerKey)
		}
	}
	// The order is the one of the request, not the one of the answer or of the
	// page (which has the recommended option first).
	got, err := en.pick(d.ID, "d", "c", "a")
	if err != nil || got.State != store.DecisionAnswered || !slices.Equal(got.AnswerKeys(), []string{"a", "c", "d"}) || got.AnswerKey != "a,c,d" {
		t.Fatalf("answered: %+v, %v", got, err)
	}
	if _, err := en.pick(d.ID, "a", "b"); !errors.Is(err, ErrConflict) {
		t.Errorf("second answer: %v", err)
	}
	// The input is checked before the state, as before.
	if _, err := en.pick(d.ID, "a"); !isValidation(err) {
		t.Errorf("wrong input on an answered decision: %v", err)
	}

	single, _ := en.ask(c, nil)
	for _, keys := range [][]string{nil, {"a", "b"}, {"a", "a"}, {"a,b"}} {
		if _, err := en.pick(single.ID, keys...); !isValidation(err) {
			t.Errorf("%q without multiple: %v", keys, err)
		}
	}
}

func TestDecisionMultipleConcurrentAnswers(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	for range 20 {
		d, err := en.askMultiple(c, -1, -1, nil)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		var won []string
		for _, keys := range [][]string{{"a", "b"}, {"c", "d"}} {
			wg.Go(func() {
				_, err := en.pick(d.ID, keys...)
				if err != nil && !errors.Is(err, ErrConflict) {
					t.Errorf("answer: %v", err)
				}
				if err == nil {
					mu.Lock()
					won = append(won, strings.Join(keys, ","))
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if got, _ := en.e.Decision(context.Background(), d.ID, ""); len(won) != 1 || got.AnswerKey != won[0] {
			t.Errorf("winners %q, stored %q", won, got.AnswerKey)
		}
	}
}

func TestDecisionMultipleAudit(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	plain, _ := en.ask(c, nil)
	if _, err := en.pick(plain.ID, "b"); err != nil {
		t.Fatal(err)
	}
	d, _ := en.askMultiple(c, -1, -1, nil)
	if _, err := en.pick(d.ID, "b", "a"); err != nil {
		t.Fatal(err)
	}
	details := func(event string) (out []string) {
		for _, e := range en.decisionAudit(event) {
			out = append(out, e.Details)
		}
		slices.Sort(out)
		return out
	}
	want := func(event string, lines ...string) {
		t.Helper()
		slices.Sort(lines)
		if got := details(event); !slices.Equal(got, lines) {
			t.Errorf("%s = %q, want %q", event, got, lines)
		}
	}
	want("decision_asked", "decision="+plain.ID+" options=2 document=-", "decision="+d.ID+" options=4 document=- multiple=true")
	want("decision_answered", "decision="+plain.ID+" key=b comment_chars=0", "decision="+d.ID+" key=a,b comment_chars=0")
}

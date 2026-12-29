package store

import (
	"testing"
	"time"
)

// An answer that is none of the options is an answered decision without a key.
func TestDecisionOtherRoundTrip(t *testing.T) {
	s := open(t)
	for _, allow := range []bool{false, true} {
		d := newDecision("c1", time.Hour)
		d.AllowOther = allow
		if err := s.CreateDecision(t.Context(), d, 0, 0); err != nil {
			t.Fatal(err)
		}
		got, err := s.DecisionByID(t.Context(), d.ID)
		if err != nil || got.AllowOther != allow || got.AnsweredOther() {
			t.Fatalf("allow %v, open: %+v, %v", allow, got, err)
		}
		key := "a"
		if allow {
			key = ""
		}
		if ok, err := s.AnswerDecision(t.Context(), d.ID, key, "line 1\nline 2", "alice"); err != nil || !ok {
			t.Fatal(ok, err)
		}
		got, err = s.DecisionByID(t.Context(), d.ID)
		if err != nil || got.State != DecisionAnswered || got.AnsweredOther() != allow || got.AnswerNote != "line 1\nline 2" {
			t.Errorf("allow %v, answered: %+v, %v", allow, got, err)
		}
		if k, l := got.AnswerKeys(), got.AnswerLabels(); allow && (k == nil || len(k) != 0 || l == nil || len(l) != 0) {
			t.Errorf("keys %#v, labels %#v, want empty lists", k, l)
		}
		if ok, err := s.AnswerDecision(t.Context(), d.ID, "a", "", "bob"); err != nil || ok {
			t.Errorf("allow %v, second answer: %v, %v", allow, ok, err)
		}
	}
	// An expired decision has no key either, but no answer.
	if (&Decision{State: DecisionExpired}).AnsweredOther() {
		t.Error("an expired decision counts as answered")
	}
}

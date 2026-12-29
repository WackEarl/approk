package store

import (
	"fmt"
	"testing"
	"time"
)

// addDecision records a decision of client that was asked at the given time.
func addDecision(t *testing.T, s *Store, id, client string, asked time.Time, ttl time.Duration, tweak func(*Decision)) {
	t.Helper()
	old := now
	now = asked.UTC
	defer func() { now = old }()
	d := newDecision(client, ttl)
	d.ID = id
	if tweak != nil {
		tweak(d)
	}
	if err := s.CreateDecision(t.Context(), d, 0, 0); err != nil {
		t.Fatal(err)
	}
}

func decisionIDs(ds []*Decision) []string {
	out := []string{}
	for _, d := range ds {
		out = append(out, d.ID)
	}
	return out
}

// The state is the one at this moment, and it is applied before the limit.
func TestDecisionsOpenAreComplete(t *testing.T) {
	s, err := Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Now().Add(-2 * time.Hour)
	addDecision(t, s, "waits", "c1", start, 24*time.Hour, nil)
	for i := range 30 {
		addDecision(t, s, fmt.Sprintf("past-%02d", i), "c2", start.Add(time.Duration(i+1)*time.Second), time.Minute, nil)
	}
	addDecision(t, s, "past-own", "c1", start.Add(time.Minute), time.Minute, nil)

	list := func(client, state string, limit int) []string {
		t.Helper()
		ds, err := s.Decisions(t.Context(), client, state, limit)
		if err != nil {
			t.Fatal(err)
		}
		return decisionIDs(ds)
	}
	if got := list("", DecisionOpen, 10); fmt.Sprint(got) != "[waits]" {
		t.Errorf("open = %v, want only the one that waits", got)
	}
	// The sweep has not run: the state column still says open for all of them.
	checkExpired := func(when string) {
		t.Helper()
		if got := list("", DecisionExpired, 200); len(got) != 31 || got[0] != "past-own" {
			t.Errorf("%s: %d expired, first %v; want 31, the newest first", when, len(got), got[:1])
		}
		if got := list("c1", DecisionExpired, 200); fmt.Sprint(got) != "[past-own]" {
			t.Errorf("%s: expired of c1 = %v, want only its own", when, got)
		}
	}
	checkExpired("before the sweep")
	if _, err := s.ExpireDecisionsBefore(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	checkExpired("after the sweep")

	// More open ones than the limit: the oldest stay, the newest comes first.
	for i := range 3 {
		addDecision(t, s, fmt.Sprintf("new-%d", i), "c2", start.Add(time.Hour+time.Duration(i)*time.Second), 24*time.Hour, nil)
	}
	if got := list("", DecisionOpen, 3); fmt.Sprint(got) != "[new-1 new-0 waits]" {
		t.Errorf("open with limit 3 = %v", got)
	}
}

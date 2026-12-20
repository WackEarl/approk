package store

import (
	"fmt"
	"testing"
)

// The list of a reviewer is newest first, the limit cuts the oldest, and a
// state is part of the query: the limit counts the reviews in that state.
func TestReviewsOfClientStateComesBeforeTheLimit(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	newReviewClient(t, s, "c1", "alpha", false)
	const total = 12
	for i := 1; i <= total; i++ {
		run := fmt.Sprintf("r%02d", i)
		if err := s.CreateRun(ctx, twoPartRun(run, StatePendingApproval), nil); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateReview(ctx, &Review{ID: fmt.Sprintf("v%02d", i), RunID: run, ReviewerClientID: "c1", RequestedBy: "system"}); err != nil {
			t.Fatal(err)
		}
	}
	// The oldest one is answered: it is no longer open and has a state ok.
	if err := s.DecideReview(ctx, "v01", ReviewOK, ""); err != nil {
		t.Fatal(err)
	}
	ids := func(open bool, state string, limit int) []string {
		t.Helper()
		list, err := s.ReviewsOfClientState(ctx, "c1", open, state, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, v := range list {
			out = append(out, v.ID)
		}
		return out
	}
	equal := func(name string, got []string, want ...string) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}

	// Newest first, and the limit cuts the oldest.
	equal("all, limit 3", ids(false, "", 3), "v12", "v11", "v10")
	equal("open, limit 2", ids(true, "", 2), "v12", "v11")
	if got := ids(false, "", 100); len(got) != total || got[0] != "v12" || got[total-1] != "v01" {
		t.Errorf("all: %v", got)
	}
	if got := ids(true, "", 100); len(got) != total-1 || got[total-2] != "v02" {
		t.Errorf("open: %v", got)
	}

	// The state comes before the limit: v01 is the oldest of 12, and still the
	// one review in its state.
	equal("state ok, limit 3", ids(false, ReviewOK, 3), "v01")
	equal("state failed", ids(false, ReviewFailed, 3))
	if got := ids(false, ReviewRequested, 3); fmt.Sprint(got) != "[v12 v11 v10]" {
		t.Errorf("state requested, limit 3: %v", got)
	}
	// "Open" is a review without an answer: with a state of an answer it is empty.
	equal("open, state ok", ids(true, ReviewOK, 3))
	equal("open, state requested", ids(true, ReviewRequested, 2), "v12", "v11")

	// ReviewsOfClient is the same as without a state.
	plain, err := s.ReviewsOfClient(ctx, "c1", false, 3)
	if err != nil || len(plain) != 3 || plain[0].ID != "v12" {
		t.Errorf("ReviewsOfClient: %d reviews %v", len(plain), err)
	}
}

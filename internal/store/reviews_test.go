package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

func newReviewClient(t *testing.T, s *Store, id, name string, revoke bool) {
	t.Helper()
	c := &Client{ID: id, Name: name, TokenPrefix: "p" + id, TokenHash: "h" + id, Permissions: Permissions{Review: true}}
	if err := s.CreateClient(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if revoke {
		if err := s.RevokeClient(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
}

// A review is created once per run and reviewer, is listed for the run and
// for the reviewer, and can be answered only while the run waits.
func TestReviewLifecycle(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	newReviewClient(t, s, "c1", "alpha", false)
	newReviewClient(t, s, "c2", "beta", false)
	if err := s.CreateRun(ctx, twoPartRun("r1", StatePendingApproval), nil); err != nil {
		t.Fatal(err)
	}
	r, _ := s.GetRun(ctx, "r1")

	v := &Review{ID: "v1", RunID: "r1", ReviewerClientID: "c1", CodeHash: r.CodeHash, ParamsHash: ParamsViewHash(r.Params), RequestedBy: "user:alice"}
	if err := s.CreateReview(ctx, v); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateReview(ctx, &Review{ID: "v1b", RunID: "r1", ReviewerClientID: "c1", RequestedBy: "x"}); !errors.Is(err, ErrReviewExists) {
		t.Fatalf("a second review of the same client: %v", err)
	}
	if err := s.CreateReview(ctx, &Review{ID: "v2", RunID: "r1", ReviewerClientID: "c2", CodeHash: r.CodeHash, ParamsHash: ParamsViewHash(r.Params), RequestedBy: "user:alice"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReviewByID(ctx, "v1")
	if err != nil || got.State != ReviewRequested || got.ReviewerName != "alpha" || !got.ValidFor(r) || !got.DecidedAt.IsZero() {
		t.Fatalf("review %+v %v", got, err)
	}
	if _, err := s.ReviewByID(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown review: %v", err)
	}
	all, err := s.ReviewsOfRun(ctx, "r1")
	if err != nil || len(all) != 2 || all[0].ID != "v1" || all[1].ID != "v2" {
		t.Fatalf("reviews of the run %v %v", all, err)
	}
	open1, _ := s.ReviewsOfClient(ctx, "c1", true, 10)
	if len(open1) != 1 || open1[0].ID != "v1" {
		t.Fatalf("open reviews of c1 %v", open1)
	}

	if err := s.DecideReview(ctx, "v1", ReviewFailed, "wrong target"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ReviewByID(ctx, "v1")
	if got.State != ReviewFailed || got.Comment != "wrong target" || got.DecidedAt.IsZero() {
		t.Fatalf("decided review %+v", got)
	}
	if open1, _ = s.ReviewsOfClient(ctx, "c1", true, 10); len(open1) != 0 {
		t.Fatalf("an answered review is open: %v", open1)
	}
	if every, _ := s.ReviewsOfClient(ctx, "c1", false, 10); len(every) != 1 {
		t.Fatalf("all reviews of c1: %v", every)
	}
	// Another reviewer's list does not contain it.
	if other, _ := s.ReviewsOfClient(ctx, "c2", false, 10); len(other) != 1 || other[0].ID != "v2" {
		t.Fatalf("reviews of c2 %v", other)
	}

	// A run that no longer waits takes no answer and drops out of the open list.
	if ok, err := s.SetRunState(ctx, "r1", []string{StatePendingApproval}, StateDenied, "no"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := s.DecideReview(ctx, "v2", ReviewOK, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an answer for a run that does not wait: %v", err)
	}
	if open2, _ := s.ReviewsOfClient(ctx, "c2", true, 10); len(open2) != 0 {
		t.Fatalf("open reviews of a denied run: %v", open2)
	}
}

func TestReviewValidFor(t *testing.T) {
	r := &Run{CodeHash: "c", Params: map[string]string{"a": "1", "token": "***"}}
	p := ParamsViewHash(r.Params)
	for name, tc := range map[string]struct {
		v    Review
		run  *Run
		want bool
	}{
		"same":         {Review{CodeHash: "c", ParamsHash: p}, r, true},
		"other code":   {Review{CodeHash: "x", ParamsHash: p}, r, false},
		"other params": {Review{CodeHash: "c", ParamsHash: ParamsViewHash(map[string]string{"a": "2", "token": "***"})}, r, false},
		"no run":       {Review{CodeHash: "c", ParamsHash: p}, nil, false},
	} {
		if got := tc.v.ValidFor(tc.run); got != tc.want {
			t.Errorf("%s: ValidFor = %v, want %v", name, got, tc.want)
		}
	}
}

func TestActiveClientByName(t *testing.T) {
	s := open(t)
	newReviewClient(t, s, "c1", "gone", true)
	if _, err := s.ActiveClientByName(t.Context(), "gone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a revoked client: %v", err)
	}
	newReviewClient(t, s, "c2", "here", false)
	if c, err := s.ActiveClientByName(t.Context(), "here"); err != nil || c.ID != "c2" {
		t.Fatalf("%v %v", c, err)
	}
}

// The migration keeps one review per run and reviewer and a state that is
// one of the three.
func TestReviewTableConstraints(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	newReviewClient(t, s, "c1", "alpha", false)
	if err := s.CreateRun(ctx, twoPartRun("r1", StatePendingApproval), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO run_reviews (id, run_id, reviewer_client_id, state, code_hash, params_hash, requested_by, requested_at) VALUES ('x', 'r1', 'c1', 'maybe', '', '', '', '')`); err == nil {
		t.Error("a state that is none of requested, ok, failed was accepted")
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO run_reviews (id, run_id, reviewer_client_id, state, code_hash, params_hash, requested_by, requested_at) VALUES ('x', 'nope', 'c1', 'ok', '', '', '', '')`); err == nil {
		t.Error("a review of a run that does not exist was accepted")
	}
}

// The hash that a reviewer gets is over the masked parameters: it is not the
// hash of the real values (which would let a reviewer guess a short secret
// offline), and it does not change with the secret.
func TestParamsViewHash(t *testing.T) {
	masked := map[string]string{"who": "world", "token": "***"}
	if ParamsViewHash(masked) != ParamsViewHash(map[string]string{"token": "***", "who": "world"}) {
		t.Error("the hash depends on the order")
	}
	if ParamsViewHash(masked) == ParamsViewHash(map[string]string{"who": "moon", "token": "***"}) {
		t.Error("a visible parameter is not part of the hash")
	}
	if ParamsViewHash(nil) != ParamsViewHash(map[string]string{}) {
		t.Error("no parameters and empty parameters differ")
	}
	plain := sha256.Sum256([]byte(`{"token":"hunter2","who":"world"}`))
	if ParamsViewHash(masked) == hex.EncodeToString(plain[:]) {
		t.Error("the hash is that of the real values")
	}
}

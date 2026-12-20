package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// newReviewClient creates an API client; review sets the right "review".
func (en *env) newReviewClient(id, name string, review bool) *store.Client {
	en.t.Helper()
	c := &store.Client{ID: id, Name: name, TokenPrefix: "p" + id, TokenHash: "h" + id, Permissions: store.Permissions{Review: review}}
	if err := en.st.CreateClient(context.Background(), c); err != nil {
		en.t.Fatal(err)
	}
	return c
}

// pendingRun requests a run that waits for approval; the requester is the
// client "c1" (bot).
func (en *env) pendingRun() *store.Run {
	en.t.Helper()
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	return en.request("act", nil)
}

func (en *env) answer(c *store.Client, v *store.Review, result, comment string) (*store.Review, error) {
	return en.e.SubmitReview(context.Background(), c, v.ID, ReviewInput{Result: result, Comment: comment, CodeHash: v.CodeHash, ParamsHash: v.ParamsHash})
}

func (en *env) events() *eventLog {
	l := &eventLog{}
	en.e.OnEvent(l.add)
	return l
}

type eventLog struct {
	mu  sync.Mutex
	got []Event
}

func (l *eventLog) add(ev Event) { l.mu.Lock(); l.got = append(l.got, ev); l.mu.Unlock() }

func (l *eventLog) named(name string) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Event
	for _, ev := range l.got {
		if ev.Name == name {
			out = append(out, ev)
		}
	}
	return out
}

// A review is asked, answered, and shown; it never gets in the way of an
// approval, and the audit log has each step.
func TestReviewRequestAnswerAndApprove(t *testing.T) {
	en := newEnv(t, nil)
	rev := en.newReviewClient("r1", "reviewer", true)
	log := en.events()
	r := en.pendingRun()

	v, err := en.e.RequestReview(t.Context(), approver, r.ID, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if v.State != store.ReviewRequested || v.CodeHash != r.CodeHash || v.ParamsHash != store.ParamsViewHash(r.Params) || v.RequestedBy != "user:alice" || v.ReviewerName != "reviewer" {
		t.Fatalf("review %+v", v)
	}
	if evs := log.named(EventReviewRequested); len(evs) != 1 || evs[0].ReviewID != v.ID || evs[0].RunID != r.ID {
		t.Fatalf("events %+v", log.got)
	}
	// Open, with the reviewer as ID too.
	open, err := en.st.ReviewsOfClient(t.Context(), rev.ID, true, 10)
	if err != nil || len(open) != 1 {
		t.Fatalf("open reviews %v %v", open, err)
	}

	got, err := en.answer(rev, v, store.ReviewOK, "looks fine")
	if err != nil || got.State != store.ReviewOK || got.Comment != "looks fine" || got.DecidedAt.IsZero() {
		t.Fatalf("answered %+v %v", got, err)
	}
	if open, _ := en.st.ReviewsOfClient(t.Context(), rev.ID, true, 10); len(open) != 0 {
		t.Fatalf("an answered review is still open: %v", open)
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.wait(r.ID)
	ev := en.auditEvents(r.ID)
	for _, want := range []string{"review_requested", "review_submitted", "approved"} {
		if !slices.Contains(ev, want) {
			t.Errorf("audit %v lacks %s", ev, want)
		}
	}
	if slices.Contains(ev, "approved_despite_failed_review") {
		t.Errorf("audit %v: no review failed", ev)
	}
	es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{RunID: r.ID, Limit: 100})
	found := false
	for _, e := range es {
		found = found || (e.Event == "approved" && strings.Contains(e.Details, "reviews: ok=1 failed=0 pending=0 invalid=0"))
	}
	if !found {
		t.Errorf("the approval does not record the reviews: %+v", es)
	}
}

// A review that did not answer does not hold back the approval either.
func TestUnansweredReviewDoesNotBlockApproval(t *testing.T) {
	en := newEnv(t, nil)
	en.newReviewClient("r1", "reviewer", true)
	r := en.pendingRun()
	if _, err := en.e.RequestReview(t.Context(), approver, r.ID, "r1"); err != nil { // by ID
		t.Fatal(err)
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatalf("approve with an open review: %v", err)
	}
	en.wait(r.ID)
}

// A failed review needs one more confirmation, the answer needs a comment.
func TestFailedReviewNeedsConfirmation(t *testing.T) {
	en := newEnv(t, nil)
	rev := en.newReviewClient("r1", "reviewer", true)
	r := en.pendingRun()
	v, err := en.e.RequestReview(t.Context(), approver, r.ID, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	var ve *action.ValidationError
	if _, err := en.answer(rev, v, store.ReviewFailed, "  "); !errors.As(err, &ve) {
		t.Fatalf("a failed review without a comment: %v", err)
	}
	if _, err := en.answer(rev, v, "maybe", "x"); !errors.As(err, &ve) {
		t.Fatalf("an unknown result: %v", err)
	}
	if _, err := en.answer(rev, v, store.ReviewOK, strings.Repeat("x", MaxReviewComment+1)); !errors.As(err, &ve) {
		t.Fatalf("a long comment: %v", err)
	}
	if _, err := en.answer(rev, v, store.ReviewFailed, "rm -rf in line 3"); err != nil {
		t.Fatal(err)
	}
	err = en.approve(r.ID, ApprovalInput{})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "reviewer: rm -rf in line 3") || !strings.Contains(err.Error(), "confirm_failed_review") {
		t.Fatalf("approve without the confirmation: %v", err)
	}
	if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StatePendingApproval {
		t.Fatalf("the run left the approval: %s", got.State)
	}
	if err := en.approve(r.ID, ApprovalInput{ConfirmFailedReview: true}); err != nil {
		t.Fatal(err)
	}
	en.wait(r.ID)
	if ev := en.auditEvents(r.ID); !slices.Contains(ev, "approved_despite_failed_review") {
		t.Errorf("audit %v", ev)
	}
}

// The reviewer can change its answer while the run waits; the last one counts.
func TestReviewCanBeAnsweredAgainWhileTheRunWaits(t *testing.T) {
	en := newEnv(t, nil)
	rev := en.newReviewClient("r1", "reviewer", true)
	r := en.pendingRun()
	v, _ := en.e.RequestReview(t.Context(), approver, r.ID, "reviewer")
	if _, err := en.answer(rev, v, store.ReviewFailed, "typo"); err != nil {
		t.Fatal(err)
	}
	if _, err := en.answer(rev, v, store.ReviewOK, "fixed my mistake"); err != nil {
		t.Fatal(err)
	}
	if failed, _ := en.e.FailedReviews(t.Context(), r); len(failed) != 0 {
		t.Fatalf("failed reviews %v", failed)
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.wait(r.ID)
	// After the decision nothing can be answered any more.
	if _, err := en.answer(rev, v, store.ReviewFailed, "too late"); !errors.Is(err, ErrConflict) {
		t.Fatalf("answer after the approval: %v", err)
	}
}

// Who may ask whom.
func TestReviewRequestRules(t *testing.T) {
	en := newEnv(t, nil)
	en.newReviewClient("r1", "reviewer", true)
	en.newReviewClient("r2", "no-right", false)
	en.newReviewClient("c1", "requester", true) // the client of the run (bot)
	revoked := en.newReviewClient("r3", "gone", true)
	if err := en.st.RevokeClient(t.Context(), revoked.ID); err != nil {
		t.Fatal(err)
	}
	r := en.pendingRun()
	for name, tc := range map[string]struct {
		u        *store.User
		reviewer string
		want     error
	}{
		"viewer":            {viewer, "reviewer", ErrForbidden},
		"no user":           {nil, "reviewer", ErrForbidden},
		"unknown client":    {approver, "nobody", ErrConflict},
		"without right":     {approver, "no-right", ErrConflict},
		"the requester":     {approver, "requester", ErrConflict},
		"revoked":           {approver, "r3", ErrConflict},
		"disabled approver": {&store.User{ID: "u9", Username: "x", Role: "approver", Disabled: true}, "reviewer", ErrForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := en.e.RequestReview(t.Context(), tc.u, r.ID, tc.reviewer); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	if _, err := en.e.RequestReview(t.Context(), approver, "nope", "reviewer"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown run: %v", err)
	}
	if _, err := en.e.RequestReview(t.Context(), approver, r.ID, "reviewer"); err != nil {
		t.Fatal(err)
	}
	if _, err := en.e.RequestReview(t.Context(), approver, r.ID, "reviewer"); !errors.Is(err, ErrConflict) {
		t.Fatalf("asking twice: %v", err)
	}
	// Eligible reviewers: the ones with the right who were not asked, not the requester.
	list, err := en.e.Reviewers(t.Context(), r)
	if err != nil || len(list) != 0 {
		t.Fatalf("reviewers %v %v", list, err)
	}
	// A run that no longer waits cannot get a review.
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.wait(r.ID)
	en.newReviewClient("r4", "late", true)
	if _, err := en.e.RequestReview(t.Context(), approver, r.ID, "late"); !errors.Is(err, ErrConflict) {
		t.Fatalf("review of a finished run: %v", err)
	}
}

// Only the client that was asked can answer, only for what it was asked about.
func TestSubmitReviewBinding(t *testing.T) {
	en := newEnv(t, nil)
	rev := en.newReviewClient("r1", "reviewer", true)
	other := en.newReviewClient("r2", "other", true)
	r := en.pendingRun()
	v, _ := en.e.RequestReview(t.Context(), approver, r.ID, "reviewer")
	in := ReviewInput{Result: store.ReviewOK, CodeHash: v.CodeHash, ParamsHash: v.ParamsHash}

	if _, err := en.e.SubmitReview(t.Context(), other, v.ID, in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another client: %v", err)
	}
	if _, err := en.e.SubmitReview(t.Context(), rev, "nope", in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown review: %v", err)
	}
	for name, edit := range map[string]func(*ReviewInput){
		"other code":     func(i *ReviewInput) { i.CodeHash = "x" + i.CodeHash[1:] },
		"other params":   func(i *ReviewInput) { i.ParamsHash = "x" + i.ParamsHash[1:] },
		"no code hash":   func(i *ReviewInput) { i.CodeHash = "" },
		"no params hash": func(i *ReviewInput) { i.ParamsHash = "" },
	} {
		bad := in
		edit(&bad)
		_, err := en.e.SubmitReview(t.Context(), rev, v.ID, bad)
		var ve *action.ValidationError
		if !errors.Is(err, ErrConflict) && !errors.As(err, &ve) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, _ := en.st.ReviewByID(t.Context(), v.ID); got.State != store.ReviewRequested {
		t.Fatalf("a refused answer changed the review: %+v", got)
	}
	// The right can be taken away after the request.
	noRight := *rev
	noRight.Permissions.Review = false
	if _, err := en.e.SubmitReview(t.Context(), &noRight, v.ID, in); !errors.Is(err, ErrForbidden) {
		t.Fatalf("without the right: %v", err)
	}
	if _, err := en.e.SubmitReview(t.Context(), rev, v.ID, in); err != nil {
		t.Fatal(err)
	}
}

// A review whose hashes are not those of the run is shown but not counted,
// and it cannot be answered.
func TestReviewOfOtherHashesIsNotCounted(t *testing.T) {
	en := newEnv(t, nil)
	rev := en.newReviewClient("r1", "reviewer", true)
	r := en.pendingRun()
	// The engine never changes the code of a run; a review row with other
	// hashes is what a changed run would look like.
	v := &store.Review{ID: "rv1", RunID: r.ID, ReviewerClientID: rev.ID, CodeHash: "other-code", ParamsHash: store.ParamsViewHash(r.Params), RequestedBy: "system"}
	if err := en.st.CreateReview(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if err := en.st.DecideReview(t.Context(), v.ID, store.ReviewFailed, "bad"); err != nil {
		t.Fatal(err)
	}
	if v.ValidFor(r) {
		t.Fatal("the review is valid for other code")
	}
	if failed, _ := en.e.FailedReviews(t.Context(), r); len(failed) != 0 {
		t.Fatalf("a review of other code counts: %v", failed)
	}
	if _, err := en.e.SubmitReview(t.Context(), rev, v.ID, ReviewInput{Result: store.ReviewOK, CodeHash: v.CodeHash, ParamsHash: v.ParamsHash}); !errors.Is(err, ErrConflict) {
		t.Fatalf("an answer for a run that is not what was asked: %v", err)
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatalf("approve with a review of other code: %v", err)
	}
	en.wait(r.ID)
	es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{RunID: r.ID, Limit: 100})
	found := false
	for _, e := range es {
		found = found || (e.Event == "approved" && strings.Contains(e.Details, "failed=0 pending=0 invalid=1"))
	}
	if !found {
		t.Errorf("the approval does not count the invalid review: %+v", es)
	}
}

// review.required_for asks the configured reviewers when a run is created.
func TestReviewPolicy(t *testing.T) {
	en := newEnv(t, func(c *config.Config) {
		c.Review.RequiredFor = []string{"adhoc", "deploy-*"}
		c.Review.Reviewers = []string{"reviewer", "no-right", "missing", "requester"}
	})
	en.newReviewClient("r1", "reviewer", true)
	en.newReviewClient("r2", "no-right", false)
	en.newReviewClient("c1", "requester", true)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	en.addAction(action.Action{ID: "deploy-web", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	log := en.events()

	// A fixed action that the policy does not name: no review.
	plain := en.request("act", nil)
	if rs, _ := en.st.ReviewsOfRun(t.Context(), plain.ID); len(rs) != 0 {
		t.Fatalf("reviews of an action outside the policy: %v", rs)
	}
	// An action pattern.
	dep := en.request("deploy-web", nil)
	rs, _ := en.st.ReviewsOfRun(t.Context(), dep.ID)
	if len(rs) != 1 || rs[0].ReviewerName != "reviewer" || rs[0].RequestedBy != "system" || rs[0].State != store.ReviewRequested {
		t.Fatalf("reviews of deploy-web: %+v", rs)
	}
	// The kind adhoc.
	c, err := en.e.SubmitAdhoc(t.Context(), bot, &action.Submission{Title: "x", Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if rs, _ := en.st.ReviewsOfRun(t.Context(), c.Run.ID); len(rs) != 1 || rs[0].ReviewerName != "reviewer" {
		t.Fatalf("reviews of the ad-hoc run: %+v", rs)
	}
	if n := len(log.named(EventReviewRequested)); n != 2 {
		t.Fatalf("%d review_requested events, want 2", n)
	}
	// The ones that cannot review are skipped with an audit entry, the run goes on.
	skipped := 0
	es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{RunID: dep.ID, Limit: 100})
	for _, e := range es {
		if e.Event == "review_skipped" {
			skipped++
		}
	}
	if skipped != 3 {
		t.Fatalf("%d review_skipped entries, want 3 (no right, missing, the requester): %+v", skipped, es)
	}
	if got, _ := en.st.GetRun(t.Context(), dep.ID); got.State != store.StatePendingApproval {
		t.Fatalf("state %s", got.State)
	}
}

// A policy that names no kind and no pattern asks for nothing.
func TestReviewPolicyOff(t *testing.T) {
	en := newEnv(t, nil)
	en.newReviewClient("r1", "reviewer", true)
	r := en.pendingRun()
	if rs, _ := en.st.ReviewsOfRun(t.Context(), r.ID); len(rs) != 0 {
		t.Fatalf("reviews %v", rs)
	}
}

// The hash a reviewer gets is over the parameters as the reviewer sees them
// (secrets masked). The hash of the real values would let it guess a short
// secret offline, so it must never be given out.
func TestReviewParamsHashDoesNotRevealASecret(t *testing.T) {
	en := newEnv(t, nil)
	rev := en.newReviewClient("r1", "reviewer", true)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{
		{Name: "who", Type: "string"},
		{Name: "pin", Type: "string", Secret: true},
	}, Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	r1 := en.request("act", map[string]any{"who": "world", "pin": "1234"})
	r2 := en.request("act", map[string]any{"who": "world", "pin": "9999"})
	if r1.ID == r2.ID {
		t.Fatal("the runs were deduplicated")
	}
	if r1.ParamsHash == r2.ParamsHash {
		t.Fatal("the hash of the real values must differ for another secret (the run itself)")
	}
	v1, err := en.e.RequestReview(t.Context(), approver, r1.ID, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	v2, err := en.e.RequestReview(t.Context(), approver, r2.ID, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if v1.ParamsHash == r1.ParamsHash || v1.ParamsHash == paramsHash(map[string]string{"who": "world", "pin": "1234"}) {
		t.Fatalf("the review carries the hash of the real values: %s", v1.ParamsHash)
	}
	if v1.ParamsHash != v2.ParamsHash {
		t.Error("the review hash changes with the secret; it is over what the reviewer sees")
	}
	// The reviewer can still answer, and the answer is bound to what it saw.
	if _, err := en.answer(rev, v1, store.ReviewOK, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := en.e.SubmitReview(t.Context(), rev, v2.ID, ReviewInput{Result: store.ReviewOK, CodeHash: v2.CodeHash, ParamsHash: r2.ParamsHash}); !errors.Is(err, ErrConflict) {
		t.Fatalf("an answer with the hash of the real values: %v", err)
	}
}

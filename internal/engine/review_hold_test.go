package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// holdEnv is an engine whose policy asks the clients in names (all with the
// right "review") for a review of every run of deploy-*. The hold is on, as by
// default. The action "plain" is outside the policy. The sweeper has its real
// interval (30 s), which the length of a hold depends on, but it does not run
// during a test.
func holdEnv(t *testing.T, tweak func(c *config.Config), names ...string) (*env, *eventLog) {
	t.Helper()
	return holdEnvSweep(t, 30*time.Second, tweak, names...)
}

// holdEnvSweep is holdEnv with the interval of the sweeper of the engine.
func holdEnvSweep(t *testing.T, sweep time.Duration, tweak func(c *config.Config), names ...string) (*env, *eventLog) {
	t.Helper()
	en := newEnvSweep(t, sweep, func(c *config.Config) {
		c.Review.RequiredFor = []string{"deploy-*"}
		c.Review.Reviewers = names
		if tweak != nil {
			tweak(c)
		}
	})
	for i, n := range names {
		en.newReviewClient(fmt.Sprintf("r%d", i+1), n, true)
	}
	for _, id := range []string{"deploy-web", "plain"} {
		en.addAction(action.Action{ID: id, Title: id, Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	}
	return en, en.events()
}

func (en *env) approvalFor(r *store.Run) *store.Approval {
	en.t.Helper()
	ap, err := en.st.ApprovalByRun(context.Background(), r.ID)
	if err != nil {
		en.t.Fatal(err)
	}
	return ap
}

// reviewBy returns the review of the run that the client named name was asked for.
func (en *env) reviewBy(r *store.Run, name string) (*store.Client, *store.Review) {
	en.t.Helper()
	c, err := en.st.ActiveClientByName(context.Background(), name)
	if err != nil {
		en.t.Fatal(err)
	}
	all, err := en.st.ReviewsOfRun(context.Background(), r.ID)
	if err != nil {
		en.t.Fatal(err)
	}
	for _, v := range all {
		if v.ReviewerClientID == c.ID {
			return c, v
		}
	}
	en.t.Fatalf("no review of %s for %s", r.ID, name)
	return nil, nil
}

func (en *env) answerBy(r *store.Run, name, result string) {
	en.t.Helper()
	c, v := en.reviewBy(r, name)
	comment := ""
	if result == store.ReviewFailed {
		comment = "rm -rf looks wrong"
	}
	if _, err := en.answer(c, v, result, comment); err != nil {
		en.t.Fatal(err)
	}
}

// holdAuditOf returns the details of the audit entries of the run named event.
func (en *env) holdAuditOf(r *store.Run, event string) []string {
	en.t.Helper()
	es, err := en.st.SearchAudit(context.Background(), store.AuditFilter{RunID: r.ID, Limit: 200})
	if err != nil {
		en.t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		if e.Event == event {
			out = append(out, e.Details)
		}
	}
	return out
}

func names(evs []Event) string {
	var out []string
	for _, ev := range evs {
		out = append(out, ev.Name+":"+ev.Review)
	}
	return strings.Join(out, ",")
}

// A request that asked for reviews is held: it is not announced (no
// approval_requested event, which feeds the push, the callback and the
// metrics), it has an end of the hold that lies inside its deadline, the
// deadline is the one a request without a hold has, and the audit log says so.
func TestHoldKeepsTheApprovalBack(t *testing.T) {
	en, log := holdEnv(t, nil, "reviewer")
	r := en.request("deploy-web", nil)
	ap := en.approvalFor(r)

	if !ap.Held() || ap.HoldUntil.IsZero() || !ap.ReleasedAt.IsZero() {
		t.Fatalf("approval is not held: %+v", ap)
	}
	if d := ap.HoldUntil.Sub(ap.CreatedAt); d < 9*time.Minute || d > 10*time.Minute+time.Second {
		t.Errorf("hold lasts %s, want review.hold_timeout (10m)", d)
	}
	if d := ap.ExpiresAt.Sub(ap.CreatedAt); d < 24*time.Hour-time.Minute || d > 24*time.Hour+time.Minute {
		t.Errorf("deadline is %s after the request, want approvals.ttl (24h): the hold must not move it", d)
	}
	if got := log.named(EventApprovalRequested); len(got) != 0 {
		t.Errorf("approval_requested was emitted for a held approval: %s", names(got))
	}
	if got := log.named(EventReviewRequested); len(got) != 1 {
		t.Errorf("%d review_requested events, want 1 (the reviewer must be asked while the approval is held)", len(got))
	}
	if got := log.named(EventApprovalHeld); len(got) != 1 || got[0].RunID != r.ID {
		t.Errorf("approval_held events %v, want one (for the metrics)", got)
	}
	if got := en.holdAuditOf(r, "approval_held"); len(got) != 1 || !strings.Contains(got[0], "until ") {
		t.Errorf("audit approval_held: %v", got)
	}
	if got := en.holdAuditOf(r, "approval_released"); len(got) != 0 {
		t.Errorf("audit approval_released while held: %v", got)
	}
	if held, err := en.st.HeldApprovals(t.Context()); err != nil || len(held) != 1 || held[0].ID != ap.ID {
		t.Errorf("HeldApprovals = %v, %v", held, err)
	}
}

// The last answer ends the hold: the approval is announced once, with the
// result of the reviews, and the audit log says why.
func TestHoldEndsWithTheAnswer(t *testing.T) {
	for _, tc := range []struct{ result, want string }{
		{store.ReviewOK, HoldOK},
		{store.ReviewFailed, HoldFailed},
	} {
		t.Run(tc.result, func(t *testing.T) {
			en, log := holdEnv(t, nil, "reviewer")
			r := en.request("deploy-web", nil)
			en.answerBy(r, "reviewer", tc.result)

			ap := en.approvalFor(r)
			if ap.Held() || ap.ReleasedAt.IsZero() || ap.HoldUntil.IsZero() {
				t.Fatalf("approval is still held or lost its hold time: %+v", ap)
			}
			got := log.named(EventApprovalRequested)
			if len(got) != 1 || got[0].Review != tc.want || got[0].RunID != r.ID || !got[0].Released {
				t.Fatalf("events %s, want one approval_requested with review %q", names(got), tc.want)
			}
			if a := en.holdAuditOf(r, "approval_released"); len(a) != 1 || !strings.Contains(a[0], "reason=answered") || !strings.Contains(a[0], tc.result+"=1") {
				t.Errorf("audit approval_released: %v", a)
			}
			// A failed review is still only a hint: the approval stays open.
			if ap.State != "pending" {
				t.Errorf("approval state %s", ap.State)
			}
		})
	}
}

// With several reviewers the hold lasts until the last one answered. A failed
// review counts as the result even when others are ok.
func TestHoldWaitsForEveryReviewer(t *testing.T) {
	en, log := holdEnv(t, nil, "first", "second")
	r := en.request("deploy-web", nil)

	en.answerBy(r, "first", store.ReviewOK)
	if !en.approvalFor(r).Held() || len(log.named(EventApprovalRequested)) != 0 {
		t.Fatalf("released after one of two answers: %s", names(log.named(EventApprovalRequested)))
	}
	en.answerBy(r, "second", store.ReviewFailed)
	got := log.named(EventApprovalRequested)
	if en.approvalFor(r).Held() || len(got) != 1 || got[0].Review != HoldFailed {
		t.Fatalf("after the last answer: %s", names(got))
	}
}

// "Every review is answered" only counts once create has asked all reviews:
// before that (create is still asking, or the process died after the first
// review and before the others) the answered ones are not all there is. The
// hold then waits for its time.
func TestHoldDoesNotEndBeforeAllReviewsAreAsked(t *testing.T) {
	en, log := holdEnv(t, nil, "first", "second")
	en.addPartialHold("partial", time.Second, "first")
	r := en.runOf("partial")

	en.e.releaseHolds(t.Context())
	if !en.approvalFor(r).Held() || len(log.named(EventApprovalRequested)) != 0 {
		t.Fatal("the hold ended for \"all answered\" although the second review was never asked")
	}
	// After a restart too.
	en.reopen()
	log = en.events()
	if !en.approvalFor(r).Held() || len(log.named(EventApprovalRequested)) != 0 {
		t.Fatal("the start ended the hold of an approval whose reviews were not all asked")
	}
	// The time ends it, as for a hold without any review.
	time.Sleep(time.Until(en.approvalFor(r).HoldUntil) + 50*time.Millisecond)
	en.e.releaseHolds(t.Context())
	got := log.named(EventApprovalRequested)
	if en.approvalFor(r).Held() || len(got) != 1 {
		t.Fatalf("after the hold time: %s", names(got))
	}
	if a := en.holdAuditOf(r, "approval_released"); len(a) != 1 || !strings.Contains(a[0], "reason=timeout") {
		t.Errorf("audit approval_released: %v", a)
	}
}

// Once create has recorded that every review is asked, the answers count.
func TestHoldEndsOnceTheReviewsAreMarkedAsAsked(t *testing.T) {
	en, log := holdEnv(t, nil, "first", "second")
	en.addPartialHold("both", time.Hour, "first", "second")
	r := en.runOf("both")
	en.e.releaseHolds(t.Context())
	if !en.approvalFor(r).Held() {
		t.Fatal("released before create recorded that the reviews are asked")
	}
	if err := en.st.MarkReviewsAsked(t.Context(), en.approvalFor(r).ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	en.e.releaseHolds(t.Context())
	if got := log.named(EventApprovalRequested); en.approvalFor(r).Held() || len(got) != 1 || got[0].Review != HoldOK {
		t.Fatalf("after marking the reviews as asked: %s", names(got))
	}
}

// addPartialHold stores a held approval of the run id whose reviews create
// never recorded as asked (it died, or is still busy), with one answered
// review (ok) for each of the clients named.
func (en *env) addPartialHold(id string, hold time.Duration, reviewers ...string) {
	en.t.Helper()
	r := &store.Run{ID: id, ActionID: "deploy-web", Kind: "fixed", Title: "t", Category: "safe", State: store.StatePendingApproval,
		CodeHash: "x", ArchivePath: en.t.TempDir(), Params: map[string]string{}}
	ap := &store.Approval{ID: "ap-" + id, State: "pending", ExpiresAt: time.Now().Add(time.Hour), HoldUntil: time.Now().Add(hold)}
	if err := en.st.CreateRun(en.t.Context(), r, ap); err != nil {
		en.t.Fatal(err)
	}
	for _, name := range reviewers {
		c, err := en.st.ActiveClientByName(en.t.Context(), name)
		if err != nil {
			en.t.Fatal(err)
		}
		v := &store.Review{ID: "v-" + id + "-" + name, RunID: id, ReviewerClientID: c.ID, ReviewerName: name,
			CodeHash: r.CodeHash, ParamsHash: store.ParamsViewHash(r.Params), RequestedBy: "system"}
		if err := en.st.CreateReview(en.t.Context(), v); err != nil {
			en.t.Fatal(err)
		}
		if err := en.st.DecideReview(en.t.Context(), v.ID, store.ReviewOK, ""); err != nil {
			en.t.Fatal(err)
		}
	}
}

func (en *env) runOf(id string) *store.Run {
	en.t.Helper()
	r, err := en.st.GetRun(en.t.Context(), id)
	if err != nil {
		en.t.Fatal(err)
	}
	return r
}

// Without an answer the hold ends at its time, with the result "timeout"; a
// failed review is reported even then.
func TestHoldTimesOut(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failed bool
		want   string
	}{{"no answer", false, HoldTimeout}, {"one failed, one open", true, HoldFailed}} {
		t.Run(tc.name, func(t *testing.T) {
			en, log := holdEnv(t, func(c *config.Config) { c.Review.HoldTimeout = action.Duration(1500 * time.Millisecond) }, "first", "second")
			r := en.request("deploy-web", nil)
			if tc.failed {
				en.answerBy(r, "first", store.ReviewFailed)
			}
			en.e.releaseHolds(t.Context())
			if !en.approvalFor(r).Held() {
				t.Fatal("released before the hold time")
			}
			time.Sleep(time.Until(en.approvalFor(r).HoldUntil) + 50*time.Millisecond)
			en.e.releaseHolds(t.Context())
			got := log.named(EventApprovalRequested)
			if en.approvalFor(r).Held() || len(got) != 1 || got[0].Review != tc.want {
				t.Fatalf("after the hold time: %s, want review %q", names(got), tc.want)
			}
			if a := en.holdAuditOf(r, "approval_released"); len(a) != 1 || !strings.Contains(a[0], "reason=timeout") || !strings.Contains(a[0], "pending=") {
				t.Errorf("audit approval_released: %v", a)
			}
			// The sweeper runs again: nothing is announced a second time.
			en.e.releaseHolds(t.Context())
			if n := len(log.named(EventApprovalRequested)); n != 1 {
				t.Errorf("%d approval_requested events after a second sweep", n)
			}
		})
	}
}

// The deadline of a request is never moved by the hold, and a request that
// asked for a short deadline is held for half of it at most.
func TestHoldIsCappedByTheDeadline(t *testing.T) {
	en, _ := holdEnv(t, nil, "reviewer")
	req := bot
	req.ApprovalTTL = 2 * time.Minute
	c, err := en.e.RequestFixed(t.Context(), req, "deploy-web", nil, "because", "", false)
	if err != nil {
		t.Fatal(err)
	}
	ap := en.approvalFor(c.Run)
	if d := ap.ExpiresAt.Sub(ap.CreatedAt); d < 2*time.Minute-time.Second || d > 2*time.Minute+time.Second {
		t.Errorf("deadline %s after the request, want the 2m that it asked for", d)
	}
	if d := ap.HoldUntil.Sub(ap.CreatedAt); d < time.Minute-time.Second || d > time.Minute+time.Second {
		t.Errorf("hold lasts %s, want half of the 2m deadline (review.hold_timeout is 10m)", d)
	}
}

// review.hold_until_answered: false is the old behaviour: announced at once,
// before the reviewer is asked, nothing held.
func TestHoldOffAnnouncesAtOnce(t *testing.T) {
	en, log := holdEnv(t, func(c *config.Config) {
		off := false
		c.Review.HoldUntilAnswered = &off
	}, "reviewer")
	r := en.request("deploy-web", nil)
	ap := en.approvalFor(r)
	if ap.Held() || !ap.HoldUntil.IsZero() {
		t.Fatalf("held although hold_until_answered is false: %+v", ap)
	}
	if got := names(log.got); got != "approval_requested:,review_requested:" {
		t.Errorf("events %q, want approval_requested then review_requested", got)
	}
	if a := en.holdAuditOf(r, "approval_held"); len(a) != 0 {
		t.Errorf("audit approval_held: %v", a)
	}
}

// Only a request that asked for a review is held: other actions are announced
// at once, and so is a review that an approver asks for by hand (the approval
// is visible by then).
func TestHoldOnlyForRequestsThatAskedForReviews(t *testing.T) {
	en, log := holdEnv(t, nil, "reviewer")
	r := en.request("plain", nil)
	if ap := en.approvalFor(r); ap.Held() || !ap.HoldUntil.IsZero() {
		t.Fatalf("an action outside the policy is held: %+v", ap)
	}
	if got := log.named(EventApprovalRequested); len(got) != 1 || got[0].Review != "" {
		t.Fatalf("events %s", names(got))
	}
	if _, err := en.e.RequestReview(t.Context(), approver, r.ID, "reviewer"); err != nil {
		t.Fatal(err)
	}
	en.answerBy(r, "reviewer", store.ReviewOK)
	if n := len(log.named(EventApprovalRequested)); n != 1 {
		t.Errorf("%d approval_requested events: a review by hand must not announce again", n)
	}

	// No policy at all: nothing changes, whatever the hold setting is.
	en2 := newEnv(t, nil)
	log2 := en2.events()
	r2 := en2.pendingRun()
	if ap := en2.approvalFor(r2); ap.Held() || len(log2.named(EventApprovalRequested)) != 1 {
		t.Fatalf("held without a review policy: %+v", ap)
	}
}

// A reviewer that cannot review is skipped (review_skipped): nothing is waited
// for, the request goes through at once.
func TestHoldNotWhenNoReviewWasAsked(t *testing.T) {
	en := newEnv(t, func(c *config.Config) {
		c.Review.RequiredFor = []string{"deploy-*"}
		c.Review.Reviewers = []string{"no-right", "missing"}
	})
	en.newReviewClient("r1", "no-right", false)
	en.addAction(action.Action{ID: "deploy-web", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	log := en.events()
	r := en.request("deploy-web", nil)

	ap := en.approvalFor(r)
	if ap.Held() || ap.ReleasedAt.IsZero() {
		t.Fatalf("approval is held although no review was asked: %+v", ap)
	}
	if got := log.named(EventApprovalRequested); len(got) != 1 || got[0].Review != "" {
		t.Fatalf("events %s, want one approval_requested without a review result", names(got))
	}
	if a := en.holdAuditOf(r, "approval_released"); len(a) != 1 || !strings.Contains(a[0], "reason=no_review") {
		t.Errorf("audit approval_released: %v", a)
	}
	if a := en.holdAuditOf(r, "review_skipped"); len(a) != 2 {
		t.Errorf("audit review_skipped: %v", a)
	}
}

// The hold is in the database: after a restart the approval is still held, and
// an answer to the review ends the hold as before.
func TestHoldSurvivesARestart(t *testing.T) {
	en, _ := holdEnv(t, nil, "reviewer")
	r := en.request("deploy-web", nil)
	en.reopen()
	log := en.events()
	if !en.approvalFor(r).Held() || len(log.named(EventApprovalRequested)) != 0 {
		t.Fatal("the restart released the hold of a request whose time is not over")
	}
	en.answerBy(r, "reviewer", store.ReviewOK)
	if got := log.named(EventApprovalRequested); en.approvalFor(r).Held() || len(got) != 1 || got[0].Review != HoldOK {
		t.Fatalf("after the restart: %s", names(got))
	}
}

// A hold whose time ran out while approk was down is released at the start,
// not at the first sweep, and with an audit entry that says why.
func TestHoldPastItsTimeIsReleasedAtStart(t *testing.T) {
	en, _ := holdEnv(t, func(c *config.Config) { c.Review.HoldTimeout = action.Duration(time.Second) }, "reviewer")
	r := en.request("deploy-web", nil)
	time.Sleep(time.Until(en.approvalFor(r).HoldUntil) + 50*time.Millisecond)
	en.reopen()

	if ap := en.approvalFor(r); ap.Held() || ap.ReleasedAt.IsZero() {
		t.Fatalf("still held after the start: %+v", ap)
	}
	if a := en.holdAuditOf(r, "approval_released"); len(a) != 1 || !strings.Contains(a[0], "reason=timeout") {
		t.Errorf("audit approval_released: %v", a)
	}
}

// A held request can still be decided by a person who has its link: a review
// is a hint and the hold hides, it does not block. Such a request is never
// announced, because there is nothing left to ask.
func TestHoldDoesNotBlockADecision(t *testing.T) {
	en, log := holdEnv(t, nil, "reviewer")
	r := en.request("deploy-web", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatalf("approve while held: %v", err)
	}
	ap := en.approvalFor(r)
	if ap.State != "approved" || !ap.Unannounced() || ap.Held() {
		t.Fatalf("approval %+v", ap)
	}
	en.e.releaseHolds(t.Context())
	if got := log.named(EventApprovalRequested); len(got) != 0 {
		t.Errorf("a decided request was announced: %s", names(got))
	}
	if held, _ := en.st.HeldApprovals(t.Context()); len(held) != 0 {
		t.Errorf("HeldApprovals lists a decided approval: %v", held)
	}
}

// Two callers that end the same hold at the same moment (the answer and the
// sweeper) announce the request once.
func TestHoldIsReleasedOnce(t *testing.T) {
	en, log := holdEnv(t, nil, "reviewer")
	r := en.request("deploy-web", nil)
	_, v := en.reviewBy(r, "reviewer")
	// Answered in the store: the engine has not looked at the hold yet.
	if err := en.st.DecideReview(t.Context(), v.ID, store.ReviewOK, ""); err != nil {
		t.Fatal(err)
	}
	ap := en.approvalFor(r)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { en.e.evaluateHold(context.Background(), ap) })
	}
	wg.Wait()
	if got := log.named(EventApprovalRequested); len(got) != 1 {
		t.Fatalf("%d approval_requested events, want 1", len(got))
	}
	if a := en.holdAuditOf(r, "approval_released"); len(a) != 1 {
		t.Fatalf("%d approval_released entries, want 1", len(a))
	}
}

// The deadline passes a held request like any other, and it is never announced
// afterwards, neither by the sweeper (which expires before it releases) nor by
// a start (which releases without expiring first). The
// states are made by hand: no hold lasts to the deadline (TestHoldLeavesTwoSweeps).
func TestHoldExpiredApprovalIsNotAnnounced(t *testing.T) {
	en, log := holdEnv(t, nil, "reviewer")
	r := &store.Run{ID: "run-expired", ActionID: "deploy-web", Kind: "fixed", Title: "t", Category: "safe", State: store.StatePendingApproval,
		CodeHash: "x", ArchivePath: t.TempDir(), Params: map[string]string{}}
	ap := &store.Approval{ID: "ap-expired", State: "pending", ExpiresAt: time.Now().Add(time.Second), HoldUntil: time.Now().Add(500 * time.Millisecond)}
	if err := en.st.CreateRun(t.Context(), r, ap); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(ap.ExpiresAt) + 50*time.Millisecond)
	// Both times have passed and the approval is not expired yet: what a start
	// finds, or a release that comes before the expiry.
	en.e.releaseHolds(t.Context())
	if got := log.named(EventApprovalRequested); len(got) != 0 {
		t.Fatalf("a request past its deadline was announced by the release: %s", names(got))
	}
	en.e.ExpireApprovals(t.Context())
	en.e.releaseHolds(t.Context())
	if got := en.approvalFor(r); got.State != "expired" || !got.Unannounced() {
		t.Fatalf("approval %+v", got)
	}
	if got := log.named(EventApprovalRequested); len(got) != 0 {
		t.Errorf("an expired held request was announced: %s", names(got))
	}
	if got := log.named(EventExpired); len(got) != 1 {
		t.Errorf("%d expired events, want 1", len(got))
	}
}

// A request with a short deadline is held for less, or not at all, so that the
// hold ends in time for the sweeper to announce it before the deadline: two
// sweeps (a late one is not lost) stay between the end of the hold and the
// deadline. Without it a request of one minute (the shortest) with the 30
// seconds of the hold and of the sweep expired without a word.
func TestHoldLeavesTwoSweeps(t *testing.T) {
	const sweep = 30 * time.Second
	en, _ := holdEnv(t, nil, "reviewer")
	a := &action.Action{ID: "deploy-web"}
	for _, tc := range []struct {
		ttl, want time.Duration
	}{
		{MinApprovalTTL, 0},                  // the shortest deadline: no hold
		{69 * time.Second, 0},                // 9s are left for a hold: not worth it
		{70 * time.Second, 10 * time.Second}, // the shortest hold that review.hold_timeout allows
		{90 * time.Second, 30 * time.Second}, // two sweeps before the deadline
		{2 * time.Minute, time.Minute},       // half of it, and two sweeps
		{3 * time.Minute, 90 * time.Second},  // half of it
		{20 * time.Minute, 10 * time.Minute}, // review.hold_timeout
		{24 * time.Hour, 10 * time.Minute},
	} {
		if got := en.e.holdFor(a, tc.ttl); got != tc.want {
			t.Errorf("hold of a %s approval = %s, want %s", tc.ttl, got, tc.want)
		}
	}
	// Whatever the deadline: a hold is at most half of it, at least the
	// shortest hold_timeout, and two sweeps remain after it.
	for ttl := MinApprovalTTL; ttl <= 2*time.Hour; ttl += time.Second {
		h := en.e.holdFor(a, ttl)
		if h != 0 && (h < config.MinHoldTimeout || h > ttl/2 || ttl-h < 2*sweep) {
			t.Fatalf("approval of %s: hold %s", ttl, h)
		}
	}
	// The interval of the sweeper is the one that counts.
	fast, _ := holdEnvSweep(t, 5*time.Second, nil, "reviewer")
	if got := fast.e.holdFor(a, MinApprovalTTL); got != 30*time.Second {
		t.Errorf("hold of a 1m approval with a 5s sweep = %s, want 30s", got)
	}
}

// A request that asks for the shortest deadline is not held: it is announced
// at once, so that the deadline cannot pass over a request that nobody saw.
func TestShortestDeadlineIsAnnouncedAtOnce(t *testing.T) {
	en, log := holdEnv(t, nil, "reviewer")
	req := bot
	req.ApprovalTTL = MinApprovalTTL
	c, err := en.e.RequestFixed(t.Context(), req, "deploy-web", nil, "because", "", false)
	if err != nil {
		t.Fatal(err)
	}
	ap := en.approvalFor(c.Run)
	if ap.Held() || ap.Unannounced() || !ap.HoldUntil.IsZero() {
		t.Fatalf("approval of the shortest deadline is held: %+v", ap)
	}
	if got := log.named(EventApprovalRequested); len(got) != 1 || got[0].Released {
		t.Fatalf("announcement: %s", names(got))
	}
	if got := log.named(EventApprovalHeld); len(got) != 0 {
		t.Errorf("approval_held for a request that is not held: %s", names(got))
	}
	// The reviewer is still asked: a review is a hint, not a part of the hold.
	if got := log.named(EventReviewRequested); len(got) != 1 {
		t.Errorf("%d review_requested events, want 1", len(got))
	}
}

// A hold changes nothing of what the approver confirms: the binding hash of
// the decision on a held request is the one of the same request without a
// hold, and the run passes the check of that hash.
func TestHoldDoesNotChangeTheBindingHash(t *testing.T) {
	held, _ := holdEnv(t, nil, "reviewer")
	off := false
	plain, _ := holdEnv(t, func(c *config.Config) { c.Review.HoldUntilAnswered = &off }, "reviewer")
	rh, rp := held.request("deploy-web", nil), plain.request("deploy-web", nil)
	if !held.approvalFor(rh).Held() || plain.approvalFor(rp).Held() {
		t.Fatal("setup: one request must be held and the other not")
	}
	for _, en := range []*env{held, plain} {
		r := rh
		if en == plain {
			r = rp
		}
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatal(err)
		}
		if got := en.wait(r.ID); got.State != store.StateSucceeded {
			t.Fatalf("run ended %s: %s", got.State, got.Message) // a hash mismatch ends it
		}
	}
	hh, hp := held.approvalFor(rh).BindingHash, plain.approvalFor(rp).BindingHash
	if hh == "" || hh != hp {
		t.Fatalf("binding hash of the held request %q, of the request without a hold %q", hh, hp)
	}
}

// The audit log records the facts at the time they happen: approval_requested
// is the creation of the approval (as for every approval, held or not),
// approval_held says that it waits, approval_released is the announcement.
func TestHoldAuditOrder(t *testing.T) {
	en, _ := holdEnv(t, nil, "reviewer")
	r := en.request("deploy-web", nil)
	if got := en.auditEvents(r.ID); !slices.Equal(filterEvents(got, "approval_requested", "approval_held", "approval_released"), []string{"approval_requested", "approval_held"}) {
		t.Fatalf("audit while held: %v", got)
	}
	en.answerBy(r, "reviewer", store.ReviewOK)
	if got := en.auditEvents(r.ID); !slices.Equal(filterEvents(got, "approval_requested", "approval_held", "approval_released"), []string{"approval_requested", "approval_held", "approval_released"}) {
		t.Fatalf("audit after the release: %v", got)
	}
}

func filterEvents(all []string, keep ...string) []string {
	var out []string
	for _, e := range all {
		if slices.Contains(keep, e) {
			out = append(out, e)
		}
	}
	return out
}

// The sweeper of the engine ends a hold by itself: here the reviewer answered
// in the database, and nobody told the engine.
func TestHoldIsReleasedByTheSweeper(t *testing.T) {
	en, _ := holdEnv(t, nil, "reviewer")
	en.sweep = 20 * time.Millisecond
	en.reopen()
	log := en.events()
	r := en.request("deploy-web", nil)
	_, v := en.reviewBy(r, "reviewer")
	if err := en.st.DecideReview(t.Context(), v.ID, store.ReviewFailed, "no"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(log.named(EventApprovalRequested)) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := log.named(EventApprovalRequested); len(got) != 1 || got[0].Review != HoldFailed {
		t.Fatalf("the sweeper did not announce the request: %s", names(got))
	}
}

// A held approval without any review (approk stopped between the approval and
// its reviews) is not released for "all answered" (there is nothing answered):
// it waits for its time.
func TestHoldWithoutAnyReviewWaitsForTheTimeout(t *testing.T) {
	en, log := holdEnv(t, func(c *config.Config) { c.Review.HoldTimeout = action.Duration(time.Second) }, "reviewer")
	r := &store.Run{ID: "run-without-reviews", ActionID: "deploy-web", Kind: "fixed", Title: "t", Category: "safe", State: store.StatePendingApproval,
		CodeHash: "x", ArchivePath: t.TempDir(), Params: map[string]string{}}
	ap := &store.Approval{ID: "ap-without-reviews", State: "pending", ExpiresAt: time.Now().Add(time.Hour), HoldUntil: time.Now().Add(time.Second)}
	if err := en.st.CreateRun(t.Context(), r, ap); err != nil {
		t.Fatal(err)
	}
	en.e.releaseHolds(t.Context())
	if !en.approvalFor(r).Held() {
		t.Fatal("released although no review was answered and the time is not over")
	}
	time.Sleep(time.Until(ap.HoldUntil) + 50*time.Millisecond)
	en.e.releaseHolds(t.Context())
	if got := log.named(EventApprovalRequested); en.approvalFor(r).Held() || len(got) != 1 || got[0].Review != "" {
		t.Fatalf("after the time: %s", names(got))
	}
}

// A reviewer that answers the moment it is asked (here: from the event of its
// own review) must not end the hold: the second reviewer is not asked yet.
func TestHoldDoesNotEndWhenTheFirstReviewerAnswersWhileTheSecondIsNotAskedYet(t *testing.T) {
	en, log := holdEnv(t, nil, "first", "second")
	fast, _ := en.st.ActiveClientByName(t.Context(), "first")
	answered := false
	en.e.OnEvent(func(ev Event) {
		if ev.Name != EventReviewRequested || answered {
			return
		}
		v, err := en.st.ReviewByID(context.Background(), ev.ReviewID)
		if err != nil || v.ReviewerClientID != fast.ID {
			return
		}
		answered = true
		if _, err := en.answer(fast, v, store.ReviewOK, ""); err != nil {
			t.Error(err)
		}
	})
	r := en.request("deploy-web", nil)
	if !answered {
		t.Fatal("setup: the first reviewer did not answer")
	}
	if !en.approvalFor(r).Held() || len(log.named(EventApprovalRequested)) != 0 {
		t.Fatalf("the hold ended before the second reviewer was asked: %s", names(log.named(EventApprovalRequested)))
	}
	en.answerBy(r, "second", store.ReviewOK)
	if got := log.named(EventApprovalRequested); en.approvalFor(r).Held() || len(got) != 1 || got[0].Review != HoldOK {
		t.Fatalf("after both answers: %s", names(got))
	}
}

package engine

import (
	"context"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// A request that asked for reviews (review.required_for with review.reviewers)
// is held back from the approvers while the reviews are open
// (review.hold_until_answered, on by default): no entry in the inbox, no push
// notification and no approval_requested callback, so a person is not asked to
// decide before the reviewer has looked. The hold ends when every asked review
// is answered or after review.hold_timeout, whichever comes first. Then the
// request is announced as any other (event approval_requested), with the
// result of the reviews. A hold only hides; it never decides: the reviews stay
// a hint, the deadline of the approval does not move, and a person who has
// the link can still open and decide the request.

// Results of the reviews of a held approval (Event.Review).
const (
	// HoldOK: every valid review that was asked is ok.
	HoldOK = "ok"
	// HoldFailed: a valid review failed.
	HoldFailed = "failed"
	// HoldTimeout: the hold timed out and a valid review is still open.
	HoldTimeout = "timeout"
)

// Reasons the hold ended, for the audit entry approval_released.
const (
	releasedAnswered = "answered"
	releasedTimeout  = "timeout"
	releasedNoReview = "no_review"
)

// holdFor is how long a new approval of a is held: zero when it is not held.
// It is the timeout, but at most half of the lifetime of the approval, so that
// a request that asked for a short deadline is not spent waiting. The
// deadline itself never moves.
func (e *Engine) holdFor(a *action.Action, ttl time.Duration) time.Duration {
	if !e.cfg.HoldReviews() || len(e.cfg.Review.Reviewers) == 0 || !e.reviewRequired(a) {
		return 0
	}
	return min(e.cfg.Review.HoldTimeout.D(), ttl/2)
}

// holdResult is the result of the reviews of r for the notification.
func holdResult(all []*store.Review, r *store.Run) string {
	valid, open := 0, 0
	for _, v := range all {
		if !v.ValidFor(r) {
			continue
		}
		valid++
		if v.State == store.ReviewRequested {
			open++
		}
	}
	switch {
	case len(failedOf(all, r)) > 0:
		return HoldFailed
	case open > 0:
		return HoldTimeout
	case valid > 0:
		return HoldOK
	}
	return ""
}

// openReviews counts the reviews of r that wait for an answer. A review whose
// hashes no longer match the run cannot be answered and is not waited for.
func openReviews(all []*store.Review, r *store.Run) int {
	n := 0
	for _, v := range all {
		if v.State == store.ReviewRequested && v.ValidFor(r) {
			n++
		}
	}
	return n
}

// settleHold is called by create when it has asked the reviews of a held
// approval: with none asked (every reviewer was skipped) nothing is waited
// for and the approval is announced at once; an answer that came in while the
// reviews were asked is taken into account.
func (e *Engine) settleHold(ctx context.Context, approvalID string, asked int) {
	ap, err := e.store.GetApproval(ctx, approvalID)
	if err != nil {
		e.logStoreErr("read held approval", approvalID, err)
		return
	}
	if !ap.Held() {
		return
	}
	if asked == 0 {
		e.releaseHold(ctx, ap, releasedNoReview)
		return
	}
	e.evaluateHold(ctx, ap)
}

// evaluateHold ends the hold of ap when every review is answered or the
// timeout has passed, and does nothing otherwise. Without any review (the
// process died between the approval and its reviews) it waits for the
// timeout.
func (e *Engine) evaluateHold(ctx context.Context, ap *store.Approval) {
	if _, busy := e.opening.Load(ap.ID); busy {
		return // create is still asking the reviews
	}
	r, err := e.store.GetRun(ctx, ap.RunID)
	if err != nil {
		e.logStoreErr("read run of held approval", ap.RunID, err)
		return
	}
	all, err := e.store.ReviewsOfRun(ctx, r.ID)
	if err != nil {
		e.logStoreErr("read reviews of held approval", r.ID, err)
		return
	}
	switch {
	case len(all) > 0 && openReviews(all, r) == 0:
		e.releaseHold(ctx, ap, releasedAnswered)
	case !time.Now().Before(ap.HoldUntil):
		e.releaseHold(ctx, ap, releasedTimeout)
	}
}

// releaseHold ends the hold and announces the approval, once: the store tells
// the caller that did it. The audit entry says why and what the reviews said.
func (e *Engine) releaseHold(ctx context.Context, ap *store.Approval, reason string) {
	r, err := e.store.GetRun(ctx, ap.RunID)
	if err != nil {
		e.logStoreErr("read run of held approval", ap.RunID, err)
		return
	}
	all, err := e.store.ReviewsOfRun(ctx, r.ID)
	if err != nil {
		e.logStoreErr("read reviews of held approval", r.ID, err)
		return
	}
	released, err := e.store.ReleaseHold(ctx, ap.ID, time.Now())
	if err != nil {
		e.logStoreErr("release held approval", r.ID, err) // the next sweep tries again
		return
	}
	if !released {
		return
	}
	detail := "reason=" + reason
	if s := reviewSummary(all, r); s != "" {
		detail += " " + s
	}
	e.audit(ctx, "system", "approval_released", r.ID, r.ActionID, detail)
	e.emit(Event{Name: EventApprovalRequested, RunID: r.ID, Review: holdResult(all, r), Released: true})
}

// releaseHolds checks every held approval: the sweeper calls it, and Start
// does, so that a hold that ended while approk was down is released at once.
func (e *Engine) releaseHolds(ctx context.Context) {
	list, err := e.store.HeldApprovals(ctx)
	if err != nil {
		e.log.Error("list held approvals failed", "error", err)
		return
	}
	for _, ap := range list {
		e.evaluateHold(ctx, ap)
	}
}

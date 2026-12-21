package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// A review is the opinion of a second API client (a bot) about a run that
// waits for approval. It is a hint for the approver and never decides: an
// approval stays possible with every review state. Only a review that failed
// needs one more confirmation when the run is approved. A review is bound to
// the code hash and the parameters hash of the run it was asked about.

// MaxReviewComment is the longest comment of a review, in characters.
const MaxReviewComment = 2000

// ReviewInput is the answer of a reviewer.
type ReviewInput struct {
	// Result is "ok" or "failed".
	Result string
	// Comment is required for "failed".
	Comment string
	// CodeHash and ParamsHash are the hashes of what the reviewer looked at,
	// as the review shows them. They have to match the run.
	CodeHash   string
	ParamsHash string
}

// reviewRequired reports whether review.required_for asks for a review of a.
func (e *Engine) reviewRequired(a *action.Action) bool {
	for _, p := range e.cfg.Review.RequiredFor {
		switch p {
		case "adhoc", "fixed", "revert":
			if a.Kind == p {
				return true
			}
		default:
			if AllowedAction([]string{p}, a) {
				return true
			}
		}
	}
	return false
}

// requestPolicyReviews asks the clients of review.reviewers for a review of
// a run that was just created and waits for approval. A reviewer that cannot
// review (unknown, revoked, without the right, or the requester itself) is
// skipped with an audit entry: the review is a hint, the run goes on. It
// returns how many reviews were asked.
func (e *Engine) requestPolicyReviews(ctx context.Context, r *store.Run, a *action.Action) int {
	if !e.reviewRequired(a) {
		return 0
	}
	asked := 0
	for _, name := range e.cfg.Review.Reviewers {
		c, err := e.store.ActiveClientByName(ctx, name)
		if err == nil {
			_, err = e.addReview(ctx, r, c, "system")
		} else if errors.Is(err, store.ErrNotFound) {
			err = errors.New("no such client")
		}
		if err != nil {
			e.audit(ctx, "system", "review_skipped", r.ID, r.ActionID, fmt.Sprintf("reviewer %s: %v", name, err))
			continue
		}
		asked++
	}
	return asked
}

// addReview creates the review request of c for the run and tells c. The
// run has to wait for approval, c must have the right "review" and must not
// be the client that requested the run.
func (e *Engine) addReview(ctx context.Context, r *store.Run, c *store.Client, by string) (*store.Review, error) {
	switch {
	case !store.ReviewableRun(r.State):
		return nil, fmt.Errorf("%w: run is %s, a review is only asked while it waits for approval", ErrConflict, r.State)
	case !c.RevokedAt.IsZero():
		return nil, fmt.Errorf("%w: client %s is revoked", ErrConflict, c.Name)
	case !c.Permissions.Review:
		return nil, fmt.Errorf("%w: client %s has no right to review", ErrConflict, c.Name)
	case c.ID == r.ClientID:
		return nil, fmt.Errorf("%w: the client that requested a run cannot review it", ErrConflict)
	}
	v := &store.Review{ID: ulid.New(), RunID: r.ID, ReviewerClientID: c.ID, ReviewerName: c.Name,
		CodeHash: r.CodeHash, ParamsHash: store.ParamsViewHash(r.Params), RequestedBy: by}
	if err := e.store.CreateReview(ctx, v); err != nil {
		if errors.Is(err, store.ErrReviewExists) {
			return nil, fmt.Errorf("%w: %w", ErrConflict, err)
		}
		return nil, err
	}
	e.audit(ctx, by, "review_requested", r.ID, r.ActionID, "reviewer="+c.Name+" review="+v.ID)
	e.emit(Event{Name: EventReviewRequested, RunID: r.ID, ReviewID: v.ID})
	return v, nil
}

// RequestReview lets an approver ask a client for a review of a run that
// waits for approval. reviewer is the name or the ID of the client.
func (e *Engine) RequestReview(ctx context.Context, u *store.User, runID, reviewer string) (*store.Review, error) {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return nil, ErrForbidden
	}
	r, err := e.store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	c, err := e.store.ClientByID(ctx, reviewer)
	if errors.Is(err, store.ErrNotFound) {
		c, err = e.store.ActiveClientByName(ctx, reviewer)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: no client %q", ErrConflict, reviewer)
	} else if err != nil {
		return nil, err
	}
	return e.addReview(ctx, r, c, "user:"+u.Username)
}

// Reviewers lists the clients that can be asked for a review of r: active,
// with the right "review", not the client that requested the run, and not
// asked yet.
func (e *Engine) Reviewers(ctx context.Context, r *store.Run) ([]*store.Client, error) {
	all, err := e.store.Clients(ctx)
	if err != nil {
		return nil, err
	}
	asked, err := e.store.ReviewsOfRun(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{r.ClientID: true}
	for _, v := range asked {
		taken[v.ReviewerClientID] = true
	}
	var out []*store.Client
	for _, c := range all {
		if c.RevokedAt.IsZero() && c.Permissions.Review && !taken[c.ID] {
			out = append(out, c)
		}
	}
	return out, nil
}

// SubmitReview records the answer of client c to a review request. Only the
// client that was asked can answer, only while the run waits for approval,
// and only for the code and parameters it was asked about. A client can
// answer again while the run waits; the last answer counts and every answer
// is audited.
func (e *Engine) SubmitReview(ctx context.Context, c *store.Client, reviewID string, in ReviewInput) (*store.Review, error) {
	v, err := e.store.ReviewByID(ctx, reviewID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && v.ReviewerClientID != c.ID) {
		return nil, ErrNotFound // another client's review does not exist for this one
	} else if err != nil {
		return nil, err
	}
	if !c.Permissions.Review {
		return nil, fmt.Errorf("%w: the client has no right to review", ErrForbidden)
	}
	comment := strings.TrimSpace(in.Comment)
	switch {
	case in.Result != store.ReviewOK && in.Result != store.ReviewFailed:
		return nil, &action.ValidationError{Problems: []string{`result must be "ok" or "failed"`}}
	case in.Result == store.ReviewFailed && comment == "":
		return nil, &action.ValidationError{Problems: []string{"a failed review needs a comment that says what is wrong"}}
	case utf8.RuneCountInString(comment) > MaxReviewComment:
		return nil, &action.ValidationError{Problems: []string{fmt.Sprintf("comment is limited to %d characters", MaxReviewComment)}}
	case in.CodeHash == "" || in.ParamsHash == "":
		return nil, &action.ValidationError{Problems: []string{"code_hash and params_hash are required: the hashes of the review you looked at"}}
	}
	r, err := e.store.GetRun(ctx, v.RunID)
	if err != nil {
		return nil, err
	}
	if in.CodeHash != v.CodeHash || in.ParamsHash != v.ParamsHash || !v.ValidFor(r) {
		return nil, fmt.Errorf("%w: code_hash and params_hash are not those of this review (the run is not what was asked)", ErrConflict)
	}
	if err := e.store.DecideReview(ctx, v.ID, in.Result, comment); errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: the run no longer waits for approval", ErrConflict)
	} else if err != nil {
		return nil, err
	}
	detail := "review=" + v.ID + " result=" + in.Result
	if in.Result == store.ReviewFailed {
		detail += " comment=" + oneLine(comment, 200)
	}
	e.audit(ctx, "client:"+c.Name, "review_submitted", r.ID, r.ActionID, detail)
	e.writeRunJSON(ctx, r.ID)
	// The answer may have been the last one that a held approval waits for.
	if ap, err := e.store.ApprovalByRun(ctx, r.ID); err == nil && ap.Held() {
		e.evaluateHold(ctx, ap)
	}
	return e.store.ReviewByID(ctx, v.ID)
}

// FailedReviews lists the reviews of r that failed and still cover the code
// and parameters of r. They need one more confirmation to approve.
func (e *Engine) FailedReviews(ctx context.Context, r *store.Run) ([]*store.Review, error) {
	all, err := e.store.ReviewsOfRun(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	return failedOf(all, r), nil
}

// failedOf returns the reviews that failed and still cover the code and the
// parameters of r. It is the one place of this rule: only these reviews need
// the extra confirmation of an approval.
func failedOf(all []*store.Review, r *store.Run) []*store.Review {
	var out []*store.Review
	for _, v := range all {
		if v.State == store.ReviewFailed && v.ValidFor(r) {
			out = append(out, v)
		}
	}
	return out
}

// reviewSummary counts the reviews of a run for the audit log, for example
// "ok=1 failed=1 pending=0 invalid=0"; "" when the run has none.
func reviewSummary(all []*store.Review, r *store.Run) string {
	if len(all) == 0 {
		return ""
	}
	var ok, failed, pending, invalid int
	for _, v := range all {
		switch {
		case !v.ValidFor(r):
			invalid++
		case v.State == store.ReviewOK:
			ok++
		case v.State == store.ReviewFailed:
			failed++
		default:
			pending++
		}
	}
	return fmt.Sprintf("reviews: ok=%d failed=%d pending=%d invalid=%d", ok, failed, pending, invalid)
}

// failedReviewError is the conflict that Approve returns while a failed
// review is not confirmed.
func failedReviewError(failed []*store.Review) error {
	var parts []string
	for _, v := range failed {
		parts = append(parts, fmt.Sprintf("%s: %s", v.ReviewerName, oneLine(v.Comment, 120)))
	}
	return fmt.Errorf("%w: a review failed (%s); approve again with confirm_failed_review to go on anyway", ErrConflict, strings.Join(parts, "; "))
}

// oneLine returns s on one line, cut to n characters.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// warnReviewers logs the reviewers of review.reviewers that cannot be asked,
// so a typo shows at start and not when the first run needs a review.
func (e *Engine) warnReviewers(ctx context.Context) {
	for _, name := range e.cfg.Review.Reviewers {
		c, err := e.store.ActiveClientByName(ctx, name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			e.log.Warn("review.reviewers names a client that does not exist or is revoked; no review is asked from it", "client", name)
		case err != nil:
			e.log.Warn("review.reviewers: cannot check the client", "client", name, "error", err)
		case !c.Permissions.Review:
			e.log.Warn("review.reviewers names a client without the right review; no review is asked from it (approk client add --review)", "client", name)
		}
	}
}

func reviewerNames(vs []*store.Review) string {
	names := make([]string, len(vs))
	for i, v := range vs {
		names[i] = v.ReviewerName
	}
	return strings.Join(names, ", ")
}

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// A review is the opinion of a second API client about a run that waits for
// approval (docs/api.md, "Reviews"). It is a hint: approving stays possible.

func (s *Server) routesReviews() {
	m := s.mux
	m.HandleFunc("GET /api/v1/reviews", s.api(anyCaller, s.apiReviews))
	m.HandleFunc("GET /api/v1/reviews/{id}", s.api(anyCaller, s.apiReview))
	m.HandleFunc("POST /api/v1/reviews/{id}", s.api(anyCaller, s.apiSubmitReview))
	m.HandleFunc("POST /api/v1/runs/{id}/reviews", s.api(approverReq, s.apiRequestReview))
	m.HandleFunc("POST /approvals/{id}/reviews", s.web(approverReq, s.webRequestReview))
}

// reviewEntry is a review as the approver sees it. Valid is false when the
// run no longer has the code and parameters the review was asked about: such
// a review is shown, but it is not counted.
type reviewEntry struct {
	store.Review
	Valid bool `json:"valid"`
}

func (s *Server) reviewEntries(ctx context.Context, run *store.Run) ([]reviewEntry, error) {
	all, err := s.st.ReviewsOfRun(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	out := make([]reviewEntry, len(all))
	for i, v := range all {
		out[i] = reviewEntry{Review: *v, Valid: v.ValidFor(run)}
	}
	return out, nil
}

// reviewStatus is what the reviews of a run say together: the lines of the
// approval page and the badge of the inbox.
type reviewStatus struct {
	Class   string // of the .state chip, as in the list of the reviews
	Head    string // "Review: failed", "Reviews: 1 of 2 failed"
	Extra   string // who, or how many in each state; may be empty
	Badge   string // Head as a chip of the inbox
	Link    string // what the link to the reviews says
	Comment string // of the first failed review
	OK      bool   // nothing to look at before deciding
}

// newReviewStatus sums up the reviews of a run, nil without any. The state is
// the first that applies: a valid review failed, a valid one has no answer, a
// review is invalid, all are ok.
func newReviewStatus(reviews []reviewEntry) *reviewStatus {
	if len(reviews) == 0 {
		return nil
	}
	var failed, open, invalid, ok, answers int
	comment := ""
	for _, v := range reviews {
		if v.State != store.ReviewRequested {
			answers++
		}
		switch {
		case !v.Valid:
			invalid++
		case v.State == store.ReviewFailed:
			if failed == 0 {
				comment = v.Comment
			}
			failed++
		case v.State == store.ReviewOK:
			ok++
		default:
			open++
		}
	}
	st := &reviewStatus{Comment: comment}
	var one, who, many string // the texts for one review and for several
	n := 0
	switch {
	case failed > 0:
		st.Class, one, who, many, n = "failed", "failed", "by ", "failed", failed
	case open > 0:
		st.Class, one, who, many, n = "queued", "no answer yet", "asked ", "answered", failed+ok
	case invalid > 0:
		st.Class, one, many, n = "stale", "invalid", "invalid", invalid
	default:
		st.Class, one, who, many, n, st.OK = "succeeded", "ok", "by ", "ok", ok, true
	}
	st.Link = "Show details"
	if len(reviews) == 1 {
		st.Head, st.Badge = "Review: "+one, "review: "+one
		if name := reviews[0].ReviewerName; who == "" {
			st.Extra = "the run is not what was reviewed"
		} else if name != "" {
			st.Extra = who + name
		}
		if answers > 0 {
			st.Link = "Read review"
		}
		return st
	}
	count := fmt.Sprintf("eviews: %d of %d %s", n, len(reviews), many)
	st.Head, st.Badge = "R"+count, "r"+count
	var counts []string
	for _, c := range []struct {
		n    int
		text string
	}{{failed, "failed"}, {open, "no answer yet"}, {invalid, "invalid"}, {ok, "ok"}} {
		if c.n > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", c.n, c.text))
		}
	}
	st.Extra = strings.Join(counts, ", ")
	if answers > 0 {
		st.Link = "Read reviews"
	}
	return st
}

// inboxReviews is the review status of the run approvals of the inbox page, by
// approval ID. It is a hint: a card whose reviews cannot be read has no badge.
func (s *Server) inboxReviews(ctx context.Context, items []approvalItem) map[string]*reviewStatus {
	out := map[string]*reviewStatus{}
	for _, it := range items {
		if it.Type != "run" {
			continue
		}
		run, err := s.st.GetRun(ctx, it.RunID)
		var reviews []reviewEntry
		if err == nil {
			reviews, err = s.reviewEntries(ctx, run)
		}
		if err != nil {
			s.log.Warn("inbox: reviews", "run", it.RunID, "error", err)
			continue
		}
		out[it.ID] = newReviewStatus(reviews)
	}
	return out
}

// reviewItem is a review in the list of its reviewer, with what the reviewer
// needs to find the run.
type reviewItem struct {
	store.Review
	Action   string `json:"action"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Reason   string `json:"reason,omitempty"`
	Ticket   string `json:"ticket,omitempty"`
	RunState string `json:"run_state"`
}

func newReviewItem(v *store.Review, r *store.Run) reviewItem {
	return reviewItem{Review: *v, Action: r.ActionID, Kind: r.Kind, Title: r.Title, Reason: r.Reason, Ticket: r.Ticket, RunState: r.State}
}

// reviewer returns the client of a request that may answer reviews.
func reviewer(p *principal) (*store.Client, error) {
	if p.client == nil || !p.client.Permissions.Review {
		return nil, engine.ErrForbidden
	}
	return p.client, nil
}

// apiReviews lists the reviews that are asked of the calling client: the ones
// without an answer whose run still waits for a decision, or with ?all=true
// every review of the client (newest first, at most 100).
func (s *Server) apiReviews(w http.ResponseWriter, r *http.Request, p *principal) error {
	out, err := s.reviewList(r.Context(), p, r.URL.Query().Get("all") == "true", "")
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"reviews": out})
	return nil
}

// reviewList is what GET /reviews and the MCP tool approk_list_reviews
// answer with: the reviews asked of the calling client, open ones only unless
// all is set (newest first, at most 100). A non-empty state (MCP only; REST
// passes "") keeps the reviews in that state, and the limit counts those: it
// is part of the query, so an old answered review is found with its state
// even when there are more than 100 newer ones. Only a client with the right
// review gets a list, and only its own reviews.
func (s *Server) reviewList(ctx context.Context, p *principal, all bool, state string) ([]reviewItem, error) {
	c, err := reviewer(p)
	if err != nil {
		return nil, err
	}
	list, err := s.st.ReviewsOfClientState(ctx, c.ID, !all, state, 100)
	if err != nil {
		return nil, err
	}
	out := make([]reviewItem, 0, len(list))
	for _, v := range list {
		run, err := s.st.GetRun(ctx, v.RunID)
		if err != nil {
			return nil, err
		}
		out = append(out, newReviewItem(v, run))
	}
	return out, nil
}

// apiReview shows one review of the calling client with what it is about:
// the run (parameters masked) and the action with its code, as the approver
// sees them. Another client's review does not exist.
func (s *Server) apiReview(w http.ResponseWriter, r *http.Request, p *principal) error {
	out, err := s.reviewDetail(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// reviewDetail is what GET /reviews/{id} and the MCP tool approk_get_review
// answer with: the review, whether it is still valid, the run with masked
// parameters, the archived action with its code, the deadline of the approval
// and the dry-run log. The review of another
// client does not exist for the caller.
func (s *Server) reviewDetail(ctx context.Context, p *principal, id string) (map[string]any, error) {
	c, err := reviewer(p)
	if err != nil {
		return nil, err
	}
	v, err := s.st.ReviewByID(ctx, id)
	if err != nil || v.ReviewerClientID != c.ID {
		return nil, engine.ErrNotFound
	}
	run, err := s.st.GetRun(ctx, v.RunID)
	if err != nil {
		return nil, err
	}
	a, err := engine.LoadArchivedAction(run)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"review": newReviewItem(v, run), "valid": v.ValidFor(run), "run": run, "action": action.WithoutSecretDefaults(a)}

	// What the approver reads with the approval and the reviewer needs to
	// judge the run: until when it waits, and the plan of the dry run (the log
	// has the secret values masked, as on the approval page). Only data of
	// this run. The hint about similar earlier approvals is not given: it
	// shows other runs of the requester and is for approvers only (SPEC 3.3).
	ap, err := s.st.ApprovalByRun(ctx, run.ID)
	switch {
	case err == nil:
		out["approval"] = map[string]any{"state": ap.State, "expires_at": ap.ExpiresAt}
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	log, truncated, err := readLog(run, a, "", 300, true)
	if err != nil {
		s.log.Warn("review: dry-run log", "run", run.ID, "error", err) // the plan is a help, the review works without it
	}
	out["dry_run_log"], out["dry_run_log_truncated"] = log, truncated
	return out, nil
}

// apiSubmitReview records the answer of the reviewer:
// {"result": "ok"|"failed", "comment": "...", "code_hash": "...", "params_hash": "..."}.
func (s *Server) apiSubmitReview(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Result     string `json:"result"`
		Comment    string `json:"comment"`
		CodeHash   string `json:"code_hash"`
		ParamsHash string `json:"params_hash"`
	}
	// The right is checked before the body is read, as it always was.
	if _, err := reviewer(p); err != nil {
		return err
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	v, err := s.reviewAnswer(r.Context(), p, r.PathValue("id"), engine.ReviewInput{Result: in.Result, Comment: in.Comment, CodeHash: in.CodeHash, ParamsHash: in.ParamsHash})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"review": v})
	return nil
}

// reviewAnswer records the answer of the calling client to a review: the one
// path of POST /reviews/{id} and the MCP tool approk_answer_review. The engine
// holds every rule (own review only, right, hashes, comment, run waiting) and
// writes the audit entry review_submitted.
func (s *Server) reviewAnswer(ctx context.Context, p *principal, id string, in engine.ReviewInput) (*store.Review, error) {
	c, err := reviewer(p)
	if err != nil {
		return nil, err
	}
	return s.e.SubmitReview(ctx, c, id, in)
}

// apiRequestReview lets an approver ask a client for a review:
// {"reviewer": "<client name or id>"}.
func (s *Server) apiRequestReview(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Reviewer string `json:"reviewer"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	v, err := s.e.RequestReview(r.Context(), p.user, r.PathValue("id"), in.Reviewer)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"review": v})
	return nil
}

// webRequestReview is the form "Request review" of the approval page.
func (s *Server) webRequestReview(w http.ResponseWriter, r *http.Request, p *principal) error {
	ap, err := s.st.GetApproval(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	name := strings.TrimSpace(r.PostFormValue("reviewer"))
	if _, err := s.e.RequestReview(r.Context(), p.user, ap.RunID, name); err != nil {
		return err
	}
	redirect(w, r, "/approvals/"+ap.ID, "Review requested from "+name+".")
	return nil
}

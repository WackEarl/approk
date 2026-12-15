package server

import (
	"context"
	"net/http"
	"strings"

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
	c, err := reviewer(p)
	if err != nil {
		return err
	}
	list, err := s.st.ReviewsOfClient(r.Context(), c.ID, r.URL.Query().Get("all") != "true", 100)
	if err != nil {
		return err
	}
	out := make([]reviewItem, 0, len(list))
	for _, v := range list {
		run, err := s.st.GetRun(r.Context(), v.RunID)
		if err != nil {
			return err
		}
		out = append(out, newReviewItem(v, run))
	}
	writeJSON(w, http.StatusOK, map[string]any{"reviews": out})
	return nil
}

// apiReview shows one review of the calling client with what it is about:
// the run (parameters masked) and the action with its code, as the approver
// sees them. Another client's review does not exist.
func (s *Server) apiReview(w http.ResponseWriter, r *http.Request, p *principal) error {
	c, err := reviewer(p)
	if err != nil {
		return err
	}
	v, err := s.st.ReviewByID(r.Context(), r.PathValue("id"))
	if err != nil || v.ReviewerClientID != c.ID {
		return engine.ErrNotFound
	}
	run, err := s.st.GetRun(r.Context(), v.RunID)
	if err != nil {
		return err
	}
	a, err := engine.LoadArchivedAction(run)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"review": newReviewItem(v, run), "valid": v.ValidFor(run), "run": run, "action": a})
	return nil
}

// apiSubmitReview records the answer of the reviewer:
// {"result": "ok"|"failed", "comment": "...", "code_hash": "...", "params_hash": "..."}.
func (s *Server) apiSubmitReview(w http.ResponseWriter, r *http.Request, p *principal) error {
	c, err := reviewer(p)
	if err != nil {
		return err
	}
	var in struct {
		Result     string `json:"result"`
		Comment    string `json:"comment"`
		CodeHash   string `json:"code_hash"`
		ParamsHash string `json:"params_hash"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	v, err := s.e.SubmitReview(r.Context(), c, r.PathValue("id"), engine.ReviewInput{Result: in.Result, Comment: in.Comment, CodeHash: in.CodeHash, ParamsHash: in.ParamsHash})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"review": v})
	return nil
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

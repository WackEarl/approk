package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// revertRunView is the section "Revert this run" of a succeeded run as the
// page shows it, and what the other side of the link shows.
type revertRunView struct {
	Plan engine.RevertRunPlan
	// Parts are the parts the revert would undo, in that order.
	Parts []partRef
	// Reverts are the revert runs of this run, newest first.
	Reverts []*store.Run
	// Of is the run that this run reverts, if it is a revert run.
	Of *store.Run
}

// Offered reports whether the run page has a section about reverting at all.
func (v revertRunView) Offered() bool {
	return v.Of != nil || len(v.Reverts) > 0 || v.Plan.Available() || v.Plan.OpenRevert != ""
}

func (s *Server) revertRunView(ctx context.Context, run *store.Run, a *action.Action) revertRunView {
	var v revertRunView
	if run.RevertOf != "" {
		v.Of, _ = s.st.GetRun(ctx, run.RevertOf)
		return v
	}
	if run.State == store.StateSucceeded {
		v.Plan = s.e.PlanRevertRun(ctx, run)
		title := map[string]string{}
		if a != nil {
			for _, p := range a.Parts {
				title[p.ID] = p.Title
			}
		}
		for _, id := range v.Plan.Parts {
			v.Parts = append(v.Parts, partRef{ID: id, Title: title[id]})
		}
	}
	v.Reverts, _ = s.st.RevertsOf(ctx, run.ID)
	return v
}

// revertRef names a revert run of a run in the API.
type revertRef struct {
	RunID     string    `json:"run_id"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
}

// revertCaller is the principal as the engine wants it.
func (p *principal) revertCaller() engine.RevertCaller {
	return engine.RevertCaller{User: p.user, Client: p.client}
}

// webRequestRevert is the button "Request revert" of a run that finished
// cleanly: a new run that reverts it, with its own approval. It never starts
// anything.
func (s *Server) webRequestRevert(w http.ResponseWriter, r *http.Request, p *principal) error {
	c, err := s.e.RequestRevert(r.Context(), p.revertCaller(), r.PathValue("id"), r.PostFormValue("reason"), "")
	if err != nil {
		return err
	}
	msg, kind := "Revert requested. It needs its own approval and does not start by itself.", ""
	if c.Deduped {
		msg, kind = "A revert request for this run is already open.", kindNote
	}
	if ap, err := s.st.ApprovalByRun(r.Context(), c.Run.ID); err == nil && c.Run.State == store.StatePendingApproval {
		redirectKind(w, r, "/approvals/"+ap.ID, kind, msg)
		return nil
	}
	redirectKind(w, r, "/runs/"+c.Run.ID, kind, msg)
	return nil
}

// apiRequestRevert is the same for the API. A client needs the permission
// request_revert. The optional body is {"reason": "...", "ticket": "..."}.
func (s *Server) apiRequestRevert(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Reason string `json:"reason"`
		Ticket string `json:"ticket"`
	}
	// The body is optional.
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		return &apiError{status: http.StatusBadRequest, code: "bad_request", msg: "invalid JSON body", details: err.Error()}
	}
	c, err := s.e.RequestRevert(r.Context(), p.revertCaller(), r.PathValue("id"), in.Reason, in.Ticket)
	if err != nil {
		return err
	}
	s.respondCreated(r.Context(), w, c)
	return nil
}

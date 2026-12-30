package server

import (
	"errors"
	"net/http"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// revertView is the button "Start remaining revert" of a halted run as the
// pages show it.
type revertView struct {
	// Parts are the parts that would be reverted, in the order of the
	// revert; Stay are the irreversible parts that stay as they are.
	Parts, Stay []partRef
	Blocked     string
	Plan        string
}

type partRef struct{ ID, Title string }

// Available reports whether the button is offered.
func (v revertView) Available() bool { return len(v.Parts) > 0 && v.Blocked == "" }

// Offered reports whether the run page has a section for it at all.
func (v revertView) Offered() bool { return len(v.Parts) > 0 }

func (s *Server) revertView(run *store.Run, a *action.Action) revertView {
	plan := s.e.RemainingRevert(run)
	title := map[string]string{}
	if a != nil {
		for _, p := range a.Parts {
			title[p.ID] = p.Title
		}
	}
	ref := func(ids []string) []partRef {
		var out []partRef
		for _, id := range ids {
			out = append(out, partRef{ID: id, Title: title[id]})
		}
		return out
	}
	return revertView{Parts: ref(plan.Parts), Stay: ref(plan.Irreversible), Blocked: plan.Blocked, Plan: plan.Plan}
}

// webRevert is the button "Start remaining revert". The first request shows
// exactly what will be reverted and asks for the confirmation; only the
// confirmed form (with the plan it showed) starts the revert. Pressing it
// twice never starts a second revert.
func (s *Server) webRevert(w http.ResponseWriter, r *http.Request, p *principal) error {
	id := r.PathValue("id")
	run, err := s.st.GetRun(r.Context(), id)
	if err != nil {
		return err
	}
	a, _ := engine.LoadArchivedAction(run)
	if r.PostFormValue("confirm") != "revert" {
		v := s.revertView(run, a)
		if !v.Available() {
			reason := v.Blocked
			if reason == "" {
				reason = "nothing is left to revert (the run is " + run.State + ")"
			}
			return &action.ValidationError{Problems: []string{reason}}
		}
		s.render(w, r, p, http.StatusOK, "revertconfirm", "Confirm revert", map[string]any{"R": run, "V": v})
		return nil
	}
	err = s.e.StartRemainingRevert(r.Context(), id, p.user, r.PostFormValue("plan"), true)
	if errors.Is(err, engine.ErrConflict) {
		if cur, gerr := s.st.GetRun(r.Context(), id); gerr == nil && cur.State == store.StateReverting {
			redirectKind(w, r, "/runs/"+id, kindNote, "The remaining revert is already running.")
			return nil
		}
	}
	if err != nil {
		return err
	}
	redirect(w, r, "/runs/"+id, "Remaining revert started.")
	return nil
}

// apiRevert starts the remaining revert: {"plan": "<plan of GET /runs/{id}>",
// "confirm": true}. It needs a user session of an approver or admin.
func (s *Server) apiRevert(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Plan    string `json:"plan"`
		Confirm bool   `json:"confirm"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	if err := s.e.StartRemainingRevert(r.Context(), r.PathValue("id"), p.user, in.Plan, in.Confirm); err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "remaining revert started"})
	return nil
}

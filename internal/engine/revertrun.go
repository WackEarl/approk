package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

// A revert run undoes a run that finished cleanly (state succeeded). It is a
// new run of kind "revert" that carries the ID of the original run
// (store.Run.RevertOf), and its parts are the stored revert steps of the
// original's reversible parts, last part first, each with its revert test.
//
// It is requested, not started: like every run it waits for its own approval
// and takes the locks of its targets when it executes. Its parts are
// irreversible parts, so the approval asks for the double confirmation and a
// failing revert halts the run instead of walking forward again. Everything
// it needs (code, tests, parameters) comes from the archive and the stored
// parameters of the original run; nothing is taken from the current action
// definition.

// RevertCaller is who asks for the revert of a run: a signed-in user or an
// API client.
type RevertCaller struct {
	User   *store.User
	Client *store.Client
}

func (c RevertCaller) requester() Requester {
	switch {
	case c.User != nil:
		return Requester{UserID: c.User.ID, Actor: "user:" + c.User.Username}
	case c.Client != nil:
		return Requester{ClientID: c.Client.ID, Actor: "client:" + c.Client.Name}
	}
	return Requester{}
}

// RevertRunPlan describes what the revert of a succeeded run would do.
type RevertRunPlan struct {
	// Parts are the IDs of the parts that are reverted, in the order of the
	// revert (the last part first). Empty when there is nothing to revert.
	Parts []string `json:"parts"`
	// Irreversible lists the irreversible parts that changed something and
	// stay as they are.
	Irreversible []string `json:"irreversible,omitempty"`
	// Warnings are things the approver should know, for example that the
	// outputs of the original run are gone.
	Warnings []string `json:"warnings,omitempty"`
	// Blocked is the reason a revert cannot be requested, if there is one.
	Blocked string `json:"blocked,omitempty"`
	// OpenRevert is the ID of the revert run that is already open for this
	// run, if there is one.
	OpenRevert string `json:"open_revert,omitempty"`
}

// Available reports whether a revert can be requested.
func (p RevertRunPlan) Available() bool { return len(p.Parts) > 0 && p.Blocked == "" }

// revertableParts returns the indexes of the parts a revert run undoes, last
// part first: reversible parts that ran their code (not skipped by their
// precheck) and passed their test, and were not reverted since.
func revertableParts(r *store.Run) []int {
	var idx []int
	for i, p := range slices.Backward(r.Parts) {
		if p.Category == string(action.Reversible) && p.State == PartOK && !p.Reverted {
			idx = append(idx, i)
		}
	}
	return idx
}

// PlanRevertRun computes what a revert request for r would do. It reads the
// archive and the store, and changes nothing.
func (e *Engine) PlanRevertRun(ctx context.Context, r *store.Run) RevertRunPlan {
	plan, _, _ := e.planRevertRun(ctx, r)
	return plan
}

// planRevertRun is PlanRevertRun that also returns the archived action and
// the parameters of the original run.
func (e *Engine) planRevertRun(ctx context.Context, r *store.Run) (RevertRunPlan, *action.Action, map[string]string) {
	var plan RevertRunPlan
	switch {
	case r.Kind == action.KindRevert:
		plan.Blocked = "this is a revert run itself; request the action again instead"
		return plan, nil, nil
	case r.State != store.StateSucceeded:
		plan.Blocked = "the run is " + r.State + "; only a run that finished successfully can be reverted this way"
		return plan, nil, nil
	}
	idx := revertableParts(r)
	for _, i := range idx {
		plan.Parts = append(plan.Parts, r.Parts[i].PartID)
	}
	plan.Irreversible = changedIrreversible(r)
	if len(idx) == 0 {
		plan.Blocked = "no part of this run changed something that has a revert"
		return plan, nil, nil
	}
	if open, err := e.store.OpenRevertOf(ctx, r.ID); err == nil {
		plan.OpenRevert = open.ID
		plan.Blocked = "a revert request for this run is already open (run " + open.ID + ")"
		return plan, nil, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		plan.Blocked = "the revert requests of this run cannot be read: " + err.Error()
		return plan, nil, nil
	}
	done, err := e.store.RevertsOf(ctx, r.ID)
	if err != nil {
		plan.Blocked = "the revert requests of this run cannot be read: " + err.Error()
		return plan, nil, nil
	}
	for _, d := range done {
		if d.State == store.StateSucceeded {
			plan.Blocked = "this run was already reverted by run " + d.ID
			return plan, nil, nil
		}
	}
	a, err := LoadArchivedAction(r)
	if err != nil {
		plan.Blocked = "the archived action cannot be read: " + err.Error()
		return plan, nil, nil
	}
	for _, i := range idx {
		p := a.Parts[i]
		switch {
		case p.Revert == nil || p.Revert.Test == nil:
			plan.Blocked = "part " + p.ID + " has no stored revert with a test"
			return plan, nil, nil
		case e.execs[p.Executor] == nil:
			plan.Blocked = fmt.Sprintf("executor %q of part %s is not configured any more", p.Executor, p.ID)
			return plan, nil, nil
		}
	}
	params, err := e.runParams(r)
	if err != nil {
		plan.Blocked = "the parameters of the run cannot be read: " + err.Error()
		return plan, nil, nil
	}
	var outs []string
	for _, p := range a.Parts[:idx[0]+1] {
		outs = append(outs, p.Outputs...)
	}
	if len(outs) > 0 {
		plan.Warnings = append(plan.Warnings, "the work directory of the original run is gone, so its outputs ("+strings.Join(outs, ", ")+") are not available to the revert scripts")
	}
	return plan, a, params
}

// revertAction builds the action of a revert run from the archived action of
// the original run: one part per reverted part, last part first.
func revertAction(r *store.Run, orig *action.Action, idx []int) *action.Action {
	a := &action.Action{
		ID:          orig.ID,
		Title:       "Revert: " + orig.Title,
		Description: "Reverts run " + r.ID + ".",
		Kind:        action.KindRevert,
		Approval:    action.ApprovalRequired,
		Params:      slices.Clone(orig.Params),
		Env:         orig.Env,
		Files:       slices.Clone(orig.Files),
	}
	noDryRun := false
	for _, i := range idx {
		p := orig.Parts[i]
		a.Parts = append(a.Parts, action.Part{
			ID:       p.ID,
			Title:    "Revert " + p.Title,
			Purpose:  "Undo part " + p.ID + " of run " + r.ID + ": " + p.Purpose,
			Category: action.Irreversible, // never undone automatically: a failing revert halts the run
			Executor: p.Executor,
			Language: p.Language,
			Targets:  slices.Clone(p.Targets),
			Timeout:  p.Revert.Timeout,
			Code:     p.Revert.Run,
			Test:     p.Revert.Test,
			DryRun:   &noDryRun, // the dry run of a revert would run revert code
		})
	}
	return a
}

// RequestRevert creates a request to revert a run that finished cleanly. The
// revert run waits for its own approval, never starts by itself, and is
// linked to the original run. Asking again while a revert request is open
// returns that request. reason and ticket are optional.
func (e *Engine) RequestRevert(ctx context.Context, caller RevertCaller, runID, reason, ticket string) (*Created, error) {
	r, err := e.store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	if err := e.authorizeRevert(caller, r); err != nil {
		return nil, err
	}
	req := caller.requester()
	ticket, err = e.checkRequestText(ctx, req, r.ActionID, reason, ticket)
	if err != nil {
		return nil, err
	}
	plan, orig, params := e.planRevertRun(ctx, r)
	if plan.OpenRevert != "" {
		return e.openRevert(ctx, plan.OpenRevert)
	}
	if plan.Blocked != "" {
		e.audit(ctx, req.Actor, "revert_refused", r.ID, r.ActionID, plan.Blocked)
		return nil, fmt.Errorf("%w: revert refused: %s", ErrConflict, plan.Blocked)
	}
	a := revertAction(r, orig, revertableParts(r))
	res, err := action.Validate(a, e.opts)
	if err != nil {
		e.audit(ctx, req.Actor, "validation_failed", r.ID, r.ActionID, err.Error())
		return nil, err
	}
	res.Warnings = append(res.Warnings, plan.Warnings...)
	reason = strings.TrimSpace(reason)
	note := "revert of run " + r.ID
	if reason == "" {
		reason = note
	} else if utf8.RuneCountInString(reason+" ("+note+")") <= maxRunText {
		reason += " (" + note + ")"
	}
	if ticket == "" {
		ticket = r.Ticket
	}
	c, err := e.create(ctx, req, a, params, reason, ticket, res, false, true, func(nr *store.Run) { nr.RevertOf = r.ID })
	if errors.Is(err, store.ErrRevertOpen) { // another request was faster
		if open, oerr := e.store.OpenRevertOf(ctx, r.ID); oerr == nil {
			return e.openRevert(ctx, open.ID)
		}
	}
	if err != nil {
		return nil, err
	}
	e.audit(ctx, req.Actor, "revert_requested", r.ID, r.ActionID, "revert run "+c.Run.ID+" for parts "+strings.Join(plan.Parts, ", "))
	e.audit(ctx, req.Actor, "revert_requested", c.Run.ID, c.Run.ActionID, "reverts run "+r.ID+"; parts: "+strings.Join(plan.Parts, ", ")+"; irreversible parts stay: "+list(plan.Irreversible))
	return c, nil
}

func (e *Engine) openRevert(ctx context.Context, id string) (*Created, error) {
	full, err := e.store.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	return &Created{Run: full, Warnings: full.Warnings, Deduped: true}, nil
}

// authorizeRevert decides who may request a revert of r:
//
//   - a signed-in user who may approve (approver or admin), like the other
//     manual run operations;
//   - an API client with the permission request_revert, for a run it can see
//     (its own, or any with read_all_runs) of an action it may use: an action
//     in its list for a fixed action, submit_adhoc for an ad-hoc script.
//
// A run the caller cannot see is reported as not found.
func (e *Engine) authorizeRevert(c RevertCaller, r *store.Run) error {
	switch {
	case c.User != nil:
		if c.User.Disabled || !auth.CanApprove(c.User.Role) {
			return fmt.Errorf("%w: only approvers and admins can request a revert", ErrForbidden)
		}
		return nil
	case c.Client != nil:
		perms := c.Client.Permissions
		if !c.Client.RevokedAt.IsZero() || (!perms.ReadAllRuns && r.ClientID != c.Client.ID) {
			return ErrNotFound
		}
		if !perms.RequestRevert {
			return fmt.Errorf("%w: this client may not request reverts", ErrForbidden)
		}
		if r.Kind == action.KindAdhoc {
			if !perms.SubmitAdhoc {
				return fmt.Errorf("%w: this client may not use ad-hoc scripts", ErrForbidden)
			}
			return nil
		}
		if a, ok := e.Catalog().Actions[r.ActionID]; !ok || !AllowedAction(perms.Actions, a) {
			return fmt.Errorf("%w: action %s is not allowed for this client", ErrForbidden, r.ActionID)
		}
		return nil
	}
	return ErrForbidden
}

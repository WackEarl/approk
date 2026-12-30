package engine

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// RequestAgain creates a new request from a stale one: the same action and
// parameters, checked against the configuration as it is now. The new run
// needs its own approval like any other request; this never approves, and
// it never starts anything: if the action no longer needs an approval, even
// if that changes while this request is being created, it is refused (that
// action can be run from the action page). Only a stale run can be requested
// again. Asking twice for the same stale run gives the same open request
// back.
func (e *Engine) RequestAgain(ctx context.Context, runID string, u *store.User) (*Created, error) {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return nil, ErrForbidden
	}
	r, err := e.store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	if r.RevertOf != "" {
		return nil, fmt.Errorf("%w: a revert request cannot be requested again; request the revert from the original run %s", ErrConflict, r.RevertOf)
	}
	if r.State != store.StateStale {
		return nil, fmt.Errorf("%w: run is %s, only a stale run can be requested again", ErrConflict, r.State)
	}
	params, err := e.runParams(r)
	if err != nil {
		return nil, err
	}
	// The document of the old request may be gone (the retention removes
	// documents): the new request then has none, it is not refused for it.
	docID, docGone := r.DocumentID, false
	if docID != "" {
		if _, err := e.store.DocumentByID(ctx, docID); errors.Is(err, store.ErrNotFound) {
			docID, docGone = "", true
		} else if err != nil {
			return nil, err
		}
	}
	req := Requester{UserID: u.ID, Actor: "user:" + u.Username, DocumentID: docID}
	reason := r.Reason
	note := " (requested again from run " + r.ID + ")"
	if docGone {
		note = " (requested again from run " + r.ID + "; its document is gone)"
	}
	if utf8.RuneCountInString(reason+note) <= maxRunText {
		reason += note
	}

	var c *Created
	if r.Kind == action.KindAdhoc {
		c, err = e.requestAdhocAgain(ctx, req, r, params, reason)
	} else {
		// Refuses early with a clear message; the check in create is the one
		// that cannot be overtaken by a reload.
		cur, ok := e.Catalog().Actions[r.ActionID]
		switch {
		case !ok:
			return nil, fmt.Errorf("%w: action %s does not exist any more", ErrConflict, r.ActionID)
		case e.Catalog().NoApproval(cur, time.Now()):
			return nil, fmt.Errorf("%w: action %s needs no approval any more; run it from the action page", ErrConflict, r.ActionID)
		}
		raw := make(map[string]any, len(params))
		for k, v := range params {
			raw[k] = v
		}
		c, err = e.requestFixed(ctx, req, r.ActionID, raw, reason, r.Ticket, false, true)
	}
	if err != nil {
		return nil, err
	}
	e.audit(ctx, req.Actor, "requested_again", c.Run.ID, c.Run.ActionID, "from stale run "+r.ID)
	return c, nil
}

// requestAdhocAgain submits the archived ad-hoc script of a stale run again.
// It is validated against the current configuration, as a new submission.
func (e *Engine) requestAdhocAgain(ctx context.Context, req Requester, r *store.Run, params map[string]string, reason string) (*Created, error) {
	old, err := LoadArchivedAction(r)
	if err != nil {
		return nil, fmt.Errorf("%w: the archived script cannot be read: %w", ErrConflict, err)
	}
	a := *old
	a.ID = "adhoc-" + ulid.New()
	res, err := action.Validate(&a, e.opts)
	if err != nil {
		e.audit(ctx, req.Actor, "validation_failed", "", "adhoc", err.Error())
		return nil, err
	}
	if a.Approval == action.ApprovalNone {
		return nil, fmt.Errorf("%w: the script needs no approval any more", ErrConflict)
	}
	raw := make(map[string]any, len(params))
	for k, v := range params {
		raw[k] = v
	}
	resolved, err := action.ResolveParams(a.Params, raw)
	if err != nil {
		return nil, err
	}
	return e.create(ctx, req, &a, resolved, reason, r.Ticket, res, false, false)
}

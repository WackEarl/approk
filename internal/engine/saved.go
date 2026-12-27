package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// rebuildCatalog merges the last YAML load with the saved actions from
// the database. An ID belongs to one source only: a YAML file that reuses
// the ID of a saved action is disabled.
func (e *Engine) rebuildCatalog(ctx context.Context) (*Catalog, error) {
	e.catMu.Lock()
	defer e.catMu.Unlock()
	heads, versions, err := e.store.SavedActions(ctx)
	if err != nil {
		return nil, err
	}
	pending, err := e.store.PendingSavedVersions(ctx)
	if err != nil {
		return nil, err
	}
	revoked, err := e.store.Revocations(ctx)
	if err != nil {
		return nil, err
	}
	c := &Catalog{Actions: map[string]*action.Action{}, Saved: map[string]*SavedInfo{}, Revoked: revoked, At: time.Now().UTC()}
	for i, h := range heads {
		v := versions[i]
		info := &SavedInfo{State: h.State}
		c.Saved[h.ID] = info
		a, err := decodeVersion(v)
		// A version that was stored when the check was not as strict as it
		// is now is not offered, like a YAML file that does not validate any
		// more. A disabled action is looked at when it is enabled again.
		var refused error
		if err == nil && h.State == store.SavedActive {
			refused = revalidateSaved(a)
		}
		l := action.Loaded{Path: "saved:" + h.ID, Action: a, Err: err}
		switch {
		case err != nil:
			e.audit(ctx, "system", "hash_mismatch", "", h.ID, fmt.Sprintf("version %d: %v", v.VersionNo, err))
		case refused != nil:
			l.Err = refused
			e.refuseSaved(ctx, h.ID, v.VersionNo, refused)
		default:
			c.Actions[h.ID] = a
		}
		c.Loaded = append(c.Loaded, l)
	}
	for _, p := range pending {
		if info, ok := c.Saved[p.ActionID]; ok {
			info.Pending = p
		}
	}
	for _, l := range e.yaml {
		if l.Err == nil {
			if _, taken := c.Saved[l.Action.ID]; taken {
				l.Err = fmt.Errorf("id %q belongs to a saved action", l.Action.ID)
			} else {
				c.Actions[l.Action.ID] = l.Action
			}
		}
		if l.Err != nil {
			e.log.Warn("action disabled", "file", l.Path, "error", l.Err)
		}
		c.Loaded = append(c.Loaded, l)
	}
	e.auditLapsedRevocations(ctx, e.cat.Load(), c)
	e.cat.Store(c)
	return c, nil
}

// refreshCatalog rebuilds the catalog after a change that is stored already
// (a submission, an expired one). The caller does not fail for it: the change
// stands, and the catalog is the old one until the next rebuild. That is
// logged, so an operator can see why a new version or an expiry does not show.
func (e *Engine) refreshCatalog(ctx context.Context, after string) {
	if _, err := e.rebuildCatalog(context.WithoutCancel(ctx)); err != nil {
		e.log.Error("rebuild catalog failed, the catalog is not up to date", "after", after, "error", err)
	}
}

// decodeVersion parses a stored version and checks its pinned hashes.
func decodeVersion(v *store.SavedVersion) (*action.Action, error) {
	var a action.Action
	if err := json.Unmarshal([]byte(v.Definition), &a); err != nil {
		return nil, fmt.Errorf("stored definition: %w", err)
	}
	if got := action.CodeHash(&a); got != v.CodeHash {
		return nil, errors.New("code hash differs from the reviewed version")
	}
	if got := action.Version(&a); got != v.Version || a.Version != v.Version {
		return nil, errors.New("version differs from the reviewed version")
	}
	a.Kind, a.Source, a.VersionNo = action.KindFixed, action.SourceSaved, v.VersionNo
	return &a, nil
}

// revalidateSaved applies to a stored version the rules that decide whether
// an action may run without a human. A stored version was checked when it
// was submitted, with the check of that time; a later release can be
// stricter (a pattern that now lets a metacharacter through), and the version
// stays as reviewed. approval: none is the one place where the check decides
// whether anybody looks at a run, so it is checked again whenever a version is
// read back: when the catalog is built, before a run starts, and when a
// pending version is approved. The error is the one that a YAML file gets
// from Validate.
//
// A hidden character in a text that the approver reads (see
// action.IsHiddenControl) is refused in every approval mode: a version that
// was stored before that check existed is not offered, and with approval:
// none nobody would read it at all.
func revalidateSaved(a *action.Action) error {
	problems := action.HiddenControlProblems(a)
	if a.Approval != action.ApprovalNone {
		if len(problems) == 0 {
			return nil
		}
		return &action.ValidationError{Problems: problems}
	}
	for _, p := range action.UnrestrictedParams(a.Params) {
		problems = append(problems, "approval: none needs restricted parameters: "+p)
	}
	if len(problems) == 0 {
		return nil
	}
	return &action.ValidationError{Problems: problems}
}

// refuseSaved logs and audits that a stored version is not offered any more.
// The audit entry is written once per version and reason: the catalog is
// built again after every change and at every start, and an entry per build
// or per start (a restart loop) would bury the one that matters. It is
// written again when the action was disabled, enabled or deleted since (the
// check did not apply to it in between), when another version is refused and
// when the reason changes.
func (e *Engine) refuseSaved(ctx context.Context, id string, versionNo int, err error) {
	e.log.Warn("saved action disabled", "action", id, "version", versionNo, "error", err)
	details := fmt.Sprintf("version %d: %v", versionNo, err)
	last, lerr := e.store.LatestAuditOf(context.WithoutCancel(ctx), id, auditSavedRefused, "saved_action_enabled", "saved_action_disabled", "saved_action_deleted")
	if lerr == nil && last != nil && last.Event == auditSavedRefused && last.Details == details {
		return
	}
	e.audit(ctx, "system", auditSavedRefused, "", id, details)
}

// auditSavedRefused is the audit event for a stored version that the check
// of this release refuses (revalidateSaved).
const auditSavedRefused = "saved_action_refused"

// pinEvent is the audit event for a stored version that checkSavedPin does
// not accept: a version that no longer passes the check is not a hash
// mismatch.
func pinEvent(err error) string {
	if _, ok := errors.AsType[*action.ValidationError](err); ok {
		return auditSavedRefused
	}
	return "hash_mismatch"
}

// SubmitAction records a client's action definition for review. Nothing
// is executed. Identical open submissions are deduplicated.
func (e *Engine) SubmitAction(ctx context.Context, req Requester, data []byte) (*store.SavedVersion, bool, error) {
	a, err := action.ParseDefinition(data)
	if err != nil {
		return nil, false, &action.ValidationError{Problems: []string{err.Error()}}
	}
	return e.submitParsed(ctx, req, a, nil)
}

// submitParsed is SubmitAction for a definition that is already parsed. A
// non-nil origin records that a person created the definition from an
// approved ad-hoc run (SaveRunAsAction); the storage review is the same.
func (e *Engine) submitParsed(ctx context.Context, req Requester, a *action.Action, origin *store.VersionOrigin) (*store.SavedVersion, bool, error) {
	res, err := action.Validate(a, e.opts)
	if err != nil {
		e.audit(ctx, req.Actor, "validation_failed", "", a.ID, err.Error())
		return nil, false, err
	}
	if err := action.CheckSubmitted(a); err != nil {
		e.audit(ctx, req.Actor, "validation_failed", "", a.ID, err.Error())
		return nil, false, err
	}
	e.catMu.Lock()
	for _, l := range e.yaml {
		if l.Action != nil && l.Action.ID == a.ID {
			e.catMu.Unlock()
			return nil, false, fmt.Errorf("%w: id %q is a YAML action", ErrConflict, a.ID)
		}
	}
	e.catMu.Unlock()
	if !a.ApprovalUntil.IsZero() && !time.Now().Before(a.ApprovalUntil) {
		err := &action.ValidationError{Problems: []string{"approval_until is in the past: the standing approval would be over before anybody can read it"}}
		e.audit(ctx, req.Actor, "validation_failed", "", a.ID, err.Error())
		return nil, false, err
	}
	codeHash := action.CodeHash(a)
	// The open submission of the action and the limit of open approvals are
	// checked twice, like the guard of create: here, to refuse early, and when
	// the version is recorded, in the same transaction as the insert. Only
	// that one holds against submissions at the same moment, which all pass
	// this check before any of them has recorded its version.
	guard := &store.CreateGuard{}
	if req.ClientID != "" {
		guard.Limits = []store.Limit{{Kind: store.LimitOpenWithReviews, ClientID: req.ClientID, Max: e.cfg.Limits.MaxPendingPerClient}}
	}
	if p, err := e.store.PendingSavedVersion(ctx, a.ID); err == nil {
		return openSubmission(p, a, codeHash)
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}
	if err := e.store.CheckGuard(ctx, guard); err != nil {
		if refusal := e.limitRefusal(ctx, req, a, err); refusal != nil {
			err = refusal
		}
		return nil, false, err
	}
	def, err := json.Marshal(a)
	if err != nil {
		return nil, false, err
	}
	v := &store.SavedVersion{
		ID: ulid.New(), ActionID: a.ID, Definition: string(def), CodeHash: codeHash, Version: a.Version,
		Warnings: res.Warnings, ClientID: req.ClientID, ExpiresAt: time.Now().Add(e.cfg.Approvals.TTL.D()), Origin: origin,
	}
	if e.beforeSubmitInsert != nil {
		e.beforeSubmitInsert()
	}
	if err := e.store.CreateSavedVersionGuarded(ctx, v, guard); err != nil {
		return e.recordRefused(ctx, req, a, codeHash, err)
	}
	e.audit(ctx, req.Actor, "action_submitted", "", a.ID, fmt.Sprintf("version=%d code_hash=%s", v.VersionNo, codeHash))
	for _, p := range res.PathHits {
		e.audit(ctx, req.Actor, "warn_path", "", a.ID, "mentions protected path "+p)
	}
	e.refreshCatalog(ctx, "submission")
	e.emit(Event{Name: EventSubmissionRequested, SubmissionID: v.ID})
	return v, false, nil
}

// openSubmission answers a submission while version p of the same action is
// waiting for review: the identical submission gets p (deduplicated), another
// one is a conflict.
func openSubmission(p *store.SavedVersion, a *action.Action, codeHash string) (*store.SavedVersion, bool, error) {
	if p.CodeHash == codeHash && p.Version == a.Version {
		return p, true, nil
	}
	return nil, false, fmt.Errorf("%w: version %d of %s is still waiting for review", ErrConflict, p.VersionNo, a.ID)
}

// limitRefusal is the refusal for a reached limit of open approvals, or nil
// if err is something else. The refusal is audited. The early check and the
// transaction of the insert give the same answer.
func (e *Engine) limitRefusal(ctx context.Context, req Requester, a *action.Action, err error) error {
	var lim *store.LimitError
	if !errors.As(err, &lim) {
		return nil
	}
	e.audit(ctx, req.Actor, "rate_limited", "", a.ID, "too many open approvals")
	return fmt.Errorf("%w: too many open approvals (%d)", ErrRateLimited, lim.Count)
}

// recordRefused turns what the transaction of the insert reported into the
// answer of submitParsed: another version of the action that was recorded in
// the meantime (an identical submission gets it as its answer), a limit that
// is reached in the meantime, or a failed insert. Nothing was recorded.
func (e *Engine) recordRefused(ctx context.Context, req Requester, a *action.Action, codeHash string, err error) (*store.SavedVersion, bool, error) {
	if pending, ok := errors.AsType[*store.PendingVersionError](err); ok {
		return openSubmission(pending.Pending, a, codeHash)
	}
	if refusal := e.limitRefusal(ctx, req, a, err); refusal != nil {
		return nil, false, refusal
	}
	return nil, false, fmt.Errorf("%w: %w", ErrConflict, err)
}

// SubmissionAction decodes the definition of a submission for display.
func SubmissionAction(v *store.SavedVersion) (*action.Action, error) {
	var a action.Action
	if err := json.Unmarshal([]byte(v.Definition), &a); err != nil {
		return nil, err
	}
	if action.CodeHash(&a) != v.CodeHash {
		return nil, errors.New("code hash differs from the submission")
	}
	a.Kind, a.Source, a.VersionNo = action.KindFixed, action.SourceSaved, v.VersionNo
	return &a, nil
}

// ApproveSubmission stores a reviewed version as the active fixed action.
func (e *Engine) ApproveSubmission(ctx context.Context, id string, u *store.User, comment string) error {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return ErrForbidden
	}
	v, err := e.store.SavedVersionByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	sa, err := SubmissionAction(v)
	if err != nil {
		e.audit(ctx, "user:"+u.Username, "hash_mismatch", "", v.ActionID, err.Error())
		return err
	}
	// A version that was submitted before the check got stricter: approving
	// it would only make it active and not offered at once. What is refused
	// in a submission is refused here too, but not in revalidateSaved: a
	// version that is active already stays offered.
	err = revalidateSaved(sa)
	if err == nil {
		err = action.CheckSubmitted(sa)
	}
	if err != nil {
		e.audit(ctx, "user:"+u.Username, "validation_failed", "", v.ActionID, err.Error())
		return err
	}
	e.catMu.Lock()
	for _, l := range e.yaml {
		if l.Action != nil && l.Action.ID == v.ActionID {
			e.catMu.Unlock()
			return fmt.Errorf("%w: id %q is now a YAML action", ErrConflict, v.ActionID)
		}
	}
	e.catMu.Unlock()
	required := e.RequiredApprovals()
	if required > 1 {
		// The person who saved a run as a template is its requester.
		o, err := e.store.OriginOfVersion(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound): // not saved from a run: no requester
		case err != nil:
			return err // never skip the check because the lookup failed
		case o.CreatedBy == "user:"+u.Username:
			return e.errOwnRequest("storage review")
		}
	}
	// Every approver's comment is stored with the vote; the one of the vote
	// that activates the version is the comment of the version.
	comment = clipComment(comment)
	voter := voteOf(u)
	voter.Comment = comment
	done, err := e.store.ActivateVote(ctx, id, voter, required)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	withComment := func(detail string) string {
		if comment != "" {
			detail += fmt.Sprintf(" comment=%q", comment)
		}
		return detail
	}
	if !done {
		e.audit(ctx, "user:"+u.Username, "action_submission_voted", "", v.ActionID, withComment(fmt.Sprintf("version=%d code_hash=%s required=%d", v.VersionNo, v.CodeHash, required)))
		e.emit(Event{Name: EventSubmissionVoted, SubmissionID: v.ID, Except: []string{u.ID}})
		return nil
	}
	e.audit(ctx, "user:"+u.Username, "action_submission_approved", "", v.ActionID, withComment(fmt.Sprintf("version=%d code_hash=%s", v.VersionNo, v.CodeHash)))
	e.emit(Event{Name: EventSubmissionApproved, SubmissionID: v.ID})
	_, err = e.rebuildCatalog(context.WithoutCancel(ctx))
	return err
}

// DenySubmission rejects a pending version; an active version stays.
func (e *Engine) DenySubmission(ctx context.Context, id string, u *store.User, reason string) error {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return ErrForbidden
	}
	v, err := e.store.SavedVersionByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	reason = clipComment(reason)
	if err := e.store.CloseSavedVersion(ctx, id, store.VersionDenied, "user:"+u.Username, reason); err != nil {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	voter := voteOf(u)
	voter.Comment = reason
	e.logStoreErr("record deny vote", "", e.store.RecordSubmissionDeny(ctx, id, voter))
	e.audit(ctx, "user:"+u.Username, "action_submission_denied", "", v.ActionID, fmt.Sprintf("version=%d code_hash=%s %s", v.VersionNo, v.CodeHash, reason))
	e.emit(Event{Name: EventSubmissionDenied, SubmissionID: v.ID})
	_, err = e.rebuildCatalog(context.WithoutCancel(ctx))
	return err
}

// SetSavedState disables, enables or deletes a saved action. Only humans
// (approver or admin) can do this.
func (e *Engine) SetSavedState(ctx context.Context, id, state string, u *store.User) error {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return ErrForbidden
	}
	if state != store.SavedActive && state != store.SavedDisabled && state != store.SavedDeleted {
		return fmt.Errorf("invalid state %q", state)
	}
	h, err := e.store.SavedActionByID(ctx, id)
	if err != nil || h.State == store.SavedDeleted {
		return ErrNotFound
	}
	// Enabling brings the stored version back into the catalog: a version
	// that the check refuses now is not offered, so the answer is the
	// refusal, not a success for an action that stays hidden. The state is
	// not changed then.
	if state == store.SavedActive {
		if v, err := e.store.ActiveSavedVersion(ctx, id); err == nil {
			if a, err := decodeVersion(v); err == nil {
				if err := revalidateSaved(a); err != nil {
					return err
				}
			}
		}
	}
	if err := e.store.SetSavedState(ctx, id, state); err != nil {
		return err
	}
	event := map[string]string{store.SavedActive: "saved_action_enabled", store.SavedDisabled: "saved_action_disabled", store.SavedDeleted: "saved_action_deleted"}[state]
	e.audit(ctx, "user:"+u.Username, event, "", id, fmt.Sprintf("version=%d", h.ActiveVersionNo))
	if state != store.SavedActive {
		// Open approvals of the action cannot be given any more: close them
		// now, not when somebody opens one.
		e.staleApprovals(context.WithoutCancel(ctx), id)
	}
	_, err = e.rebuildCatalog(context.WithoutCancel(ctx))
	return err
}

func (e *Engine) expireSubmissions(ctx context.Context) {
	list, err := e.store.ExpiredSavedVersions(ctx, time.Now())
	if err != nil {
		e.log.Error("expire submissions", "error", err)
		return
	}
	changed := false
	for _, v := range list {
		if err := e.store.CloseSavedVersion(ctx, v.ID, store.VersionExpired, "system", ""); err == nil {
			e.audit(ctx, "system", "action_submission_expired", "", v.ActionID, fmt.Sprintf("version=%d code_hash=%s", v.VersionNo, v.CodeHash))
			e.emit(Event{Name: EventSubmissionExpired, SubmissionID: v.ID})
			changed = true
		}
	}
	if changed {
		// A version was closed: the catalog must follow even during a shutdown.
		e.refreshCatalog(ctx, "submission expired")
	}
}

// checkSavedPin verifies that a saved action is still exactly the reviewed
// version (code hash and version) before a run is created or started.
func (e *Engine) checkSavedPin(ctx context.Context, actionID string, versionNo int, codeHash, version string, requireActive bool) error {
	var v *store.SavedVersion
	var err error
	if requireActive {
		v, err = e.store.ActiveSavedVersion(ctx, actionID)
	} else {
		var vs []*store.SavedVersion
		vs, err = e.store.SavedVersionsOf(ctx, actionID)
		for _, x := range vs {
			if x.VersionNo == versionNo {
				v = x
			}
		}
		if v == nil && err == nil {
			err = store.ErrNotFound
		}
	}
	if err != nil {
		return fmt.Errorf("saved action %s version %d not found", actionID, versionNo)
	}
	a, err := decodeVersion(v)
	if err != nil {
		return err
	}
	// A run that was created before an upgrade can still be waiting for its
	// turn: it does not start on a version that the check refuses now.
	if err := revalidateSaved(a); err != nil {
		return err
	}
	if v.VersionNo != versionNo || v.CodeHash != codeHash || v.Version != version {
		return fmt.Errorf("saved action %s differs from the reviewed version %d", actionID, v.VersionNo)
	}
	return nil
}

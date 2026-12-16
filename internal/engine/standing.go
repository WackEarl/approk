package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

// standingTarget checks that u may end or restore a standing approval and
// returns the action. Only approvers and admins can; clients never.
func (e *Engine) standingTarget(id string, u *store.User) (*action.Action, error) {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return nil, ErrForbidden
	}
	a, ok := e.Catalog().Actions[id]
	if !ok {
		return nil, ErrNotFound
	}
	if a.Approval != action.ApprovalNone {
		return nil, fmt.Errorf("%w: action %s has no standing approval (approval: %s)", ErrConflict, id, orDefault(a.Approval, action.ApprovalRequired))
	}
	return a, nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// RevokeStanding ends the standing approval (approval: none) of an action:
// from now on a request for it needs an approval, like with approval:
// required. It binds to the version of the definition that is active now; a
// new version (an edited YAML file, a new saved version, another
// approval_until) is a new standing approval that nobody revoked (audit
// standing_revocation_lapsed). Runs that were already created are not
// touched: they were decided when they were requested. The open ones
// (OpenRunStates) are returned, so that the caller can offer to cancel them.
// The revocation is saved when the error is nil, also when the list is
// Unknown. It is undone with
// RestoreStanding. A standing approval that has run out (approval_until)
// cannot be revoked: nothing is left to end.
func (e *Engine) RevokeStanding(ctx context.Context, id string, u *store.User) (OpenRuns, error) {
	a, err := e.standingTarget(id, u)
	if err != nil {
		return OpenRuns{}, err
	}
	if st := e.Catalog().StandingState(a, time.Now()); st == StandingExpired {
		return OpenRuns{}, fmt.Errorf("%w: the standing approval of %s ended already (approval_until has passed): a request needs an approval", ErrConflict, id)
	}
	if r := e.Catalog().Revocation(a); r != nil {
		return OpenRuns{}, fmt.Errorf("%w: the standing approval of %s is revoked already (by %s)", ErrConflict, id, strings.TrimPrefix(r.RevokedBy, "user:"))
	}
	recorded, err := e.store.RevokeStanding(ctx, id, a.Version, "user:"+u.Username)
	if err != nil {
		return OpenRuns{}, err
	}
	if !recorded { // somebody revoked it between the check and now
		return OpenRuns{}, fmt.Errorf("%w: the standing approval of %s is revoked already", ErrConflict, id)
	}
	e.audit(ctx, "user:"+u.Username, "standing_revoked", "", id, "version="+a.Version)
	if _, err = e.rebuildCatalog(context.WithoutCancel(ctx)); err != nil {
		return OpenRuns{}, err
	}
	// The revocation is saved. A list of the open runs that does not load is
	// no reason to answer with an error (the caller would revoke again): the
	// answer says that the list is unknown, and the failure is logged.
	return e.OpenRunsOf(ctx, id), nil
}

// OpenRunsLimit is how many open runs of an action a revocation names.
const OpenRunsLimit = 50

// OpenRunStates are the states of the runs a revocation does not stop: a
// queued run waits for its locks and a restarting one waits for approk to
// come back, and both go on as they were decided.
func OpenRunStates() []string {
	return []string{store.StateQueued, store.StateRestarting}
}

// OpenRuns is the answer to "which runs of the action does a revocation not
// stop": at most OpenRunsLimit of them, More when there are others, and
// Unknown when the list could not be read (then Runs is empty and More says
// nothing: do not read an empty list as "none are open").
type OpenRuns struct {
	Runs    []*store.Run
	More    bool
	Unknown bool
}

// OpenRunsOf lists the open runs (OpenRunStates) of an action.
func (e *Engine) OpenRunsOf(ctx context.Context, id string) OpenRuns {
	runs, err := e.store.ListRuns(ctx, store.RunFilter{ActionID: id, States: OpenRunStates(), Limit: OpenRunsLimit + 1})
	if err != nil {
		e.log.Warn("list the open runs of an action", "action", id, "err", err)
		return OpenRuns{Unknown: true}
	}
	if len(runs) > OpenRunsLimit {
		return OpenRuns{Runs: runs[:OpenRunsLimit], More: true}
	}
	return OpenRuns{Runs: runs}
}

// RestoreStanding takes the revocation of the current version back, so that
// the action runs without approval again as far as its definition says
// (approval_until included). version, when given, is the version the caller
// saw: a definition that changed in the meantime is a conflict, not a restore
// of something else. A revocation of an older version stays as it is. With
// approvals.min_approvals above 1 it is refused (ErrConflict): a revocation
// ends a standing approval by one person's decision, but bringing it back
// is a decision that needs as many approvals as a run.
func (e *Engine) RestoreStanding(ctx context.Context, id string, u *store.User, version string) error {
	a, err := e.standingTarget(id, u)
	if err != nil {
		return err
	}
	if version != "" && version != a.Version {
		return fmt.Errorf("%w: the definition of %s changed (now version %s, not %s): look at it again", ErrConflict, id, a.Version, version)
	}
	// One person ends a standing approval, but only the four-eyes principle
	// brings it back: with approvals.min_approvals above 1 a single Restore
	// would put an action back to "no approval" that two people have to
	// approve. A new definition (a storage review with min_approvals votes)
	// or a new approval_until does that.
	if n := e.RequiredApprovals(); n > 1 {
		instead := "change the definition in its file"
		if e.Catalog().Saved[id] != nil {
			instead = fmt.Sprintf("change the definition (a new storage review needs %d approvals)", n)
		}
		return fmt.Errorf("%w: approvals.min_approvals is %d: one person cannot restore a standing approval; %s instead", ErrConflict, n, instead)
	}
	switch e.Catalog().StandingState(a, time.Now()) {
	case StandingExpired:
		return fmt.Errorf("%w: the standing approval of %s ended already (approval_until has passed): there is nothing to restore", ErrConflict, id)
	case StandingRevoked:
	default:
		return fmt.Errorf("%w: the standing approval of %s is not revoked", ErrConflict, id)
	}
	had, err := e.store.RestoreStanding(ctx, id, a.Version)
	if err != nil {
		return err
	}
	if !had {
		return fmt.Errorf("%w: the standing approval of %s is not revoked", ErrConflict, id)
	}
	e.audit(ctx, "user:"+u.Username, "standing_restored", "", id, "version="+a.Version)
	_, err = e.rebuildCatalog(context.WithoutCancel(ctx))
	return err
}

// auditLapsedRevocations writes standing_revocation_lapsed for every action
// whose standing approval was revoked in the old catalog and whose new
// definition is another version that nobody revoked: the change lifted the
// revocation (a new standing approval), and the audit log says so.
func (e *Engine) auditLapsedRevocations(ctx context.Context, old, c *Catalog) {
	if old == nil {
		return
	}
	now := time.Now()
	for id, oa := range old.Actions {
		na, ok := c.Actions[id]
		// An action that is no longer approval: none has no standing
		// approval any more: nothing lapsed, it simply needs approvals.
		if !ok || na.Approval != action.ApprovalNone || na.Version == oa.Version || old.StandingState(oa, now) != StandingRevoked || c.Revocation(na) != nil {
			continue
		}
		r := old.Revocation(oa)
		e.audit(ctx, "system", "standing_revocation_lapsed", "", id,
			fmt.Sprintf("version %s -> %s, revoked by %s at %s", oa.Version, na.Version, r.RevokedBy, r.RevokedAt.UTC().Format(time.RFC3339)))
	}
}

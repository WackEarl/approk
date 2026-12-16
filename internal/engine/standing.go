package engine

import (
	"context"
	"fmt"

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
// approval_until) is a new standing approval. Runs that were already created
// are not touched: they were decided when they were requested. It is
// undone with RestoreStanding.
func (e *Engine) RevokeStanding(ctx context.Context, id string, u *store.User) error {
	a, err := e.standingTarget(id, u)
	if err != nil {
		return err
	}
	if err := e.store.RevokeStanding(ctx, id, a.Version, "user:"+u.Username); err != nil {
		return err
	}
	e.audit(ctx, "user:"+u.Username, "standing_revoked", "", id, "version="+a.Version)
	_, err = e.rebuildCatalog(context.WithoutCancel(ctx))
	return err
}

// RestoreStanding takes a revocation back, so that the action runs without
// approval again as far as its definition says (approval_until included).
func (e *Engine) RestoreStanding(ctx context.Context, id string, u *store.User) error {
	if _, err := e.standingTarget(id, u); err != nil {
		return err
	}
	had, err := e.store.RestoreStanding(ctx, id)
	if err != nil {
		return err
	}
	if !had {
		return fmt.Errorf("%w: the standing approval of %s was not revoked", ErrConflict, id)
	}
	e.audit(ctx, "user:"+u.Username, "standing_restored", "", id, "")
	_, err = e.rebuildCatalog(context.WithoutCancel(ctx))
	return err
}

package engine

import (
	"context"
	"fmt"

	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

// RequiredApprovals is how many different users must approve a request
// (approvals.min_approvals, at least 1). Only the configuration decides: no
// request carries the number, so no client and no requester can lower it.
func (e *Engine) RequiredApprovals() int { return max(e.cfg.Approvals.MinApprovals, 1) }

// errOwnRequest is the refusal when the requester tries to vote on their own
// request while several approvals are needed.
func (e *Engine) errOwnRequest(what string) error {
	return fmt.Errorf("%w: you requested this %s; with approvals.min_approvals %d the approvals must come from other people",
		ErrForbidden, what, e.RequiredApprovals())
}

// warnApprovers logs when fewer people can approve than a request needs, so
// that every request would wait until it expires.
func (e *Engine) warnApprovers(ctx context.Context) {
	required := e.RequiredApprovals()
	if required < 2 {
		return
	}
	users, err := e.store.Users(ctx)
	if err != nil {
		e.log.Warn("approvals.min_approvals: cannot count the approvers", "error", err)
		return
	}
	n := 0
	for _, u := range users {
		if auth.CanApprove(u.Role) && !u.Disabled {
			n++
		}
	}
	if n < required {
		e.log.Warn("approvals.min_approvals is higher than the number of users who can approve; requests cannot be approved",
			"min_approvals", required, "approvers", n)
	}
}

// voteOf is the vote record of a user.
func voteOf(u *store.User) *store.Vote { return &store.Vote{UserID: u.ID, Username: u.Username} }

// exceptVoters lists the users who get no notification about a vote: the one
// who voted and the one who requested.
func exceptVoters(voter, requester string) []string {
	if requester == "" || requester == voter {
		return []string{voter}
	}
	return []string{voter, requester}
}

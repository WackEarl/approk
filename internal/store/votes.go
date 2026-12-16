package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Errors of voting. A request needs several approvals when
// approvals.min_approvals is above 1.
var (
	// ErrAlreadyVoted: the user already voted on this request.
	ErrAlreadyVoted = errors.New("you already voted on this request")
	// ErrVoteMismatch: an earlier approval was given for another decision
	// (categories, backup), so the approvals do not confirm the same thing.
	ErrVoteMismatch = errors.New("an earlier approval confirmed a different decision (categories or backup); approve with the same choices, or deny the request and ask again")
)

// Vote is the decision of one user on an approval or a storage review.
type Vote struct {
	UserID   string `json:"-"`
	Username string `json:"user"`
	// Decision is "approve" or "deny".
	Decision string `json:"decision"`
	// BindingHash is the hash of the decision the user confirmed (approvals
	// of runs only). It is not shown; the approval has the final one.
	BindingHash         string            `json:"-"`
	ConfirmedCategories map[string]string `json:"categories,omitempty"`
	BackupEnabled       bool              `json:"backup,omitempty"`
	At                  time.Time         `json:"at"`
	// Comment is the optional text the user gave with the vote. It is not part
	// of what is approved.
	Comment string `json:"comment,omitempty"`
	// Counts says that the vote is counted: its user is still an active
	// approver (see voterActive). Only set when the votes are read.
	Counts bool `json:"counts"`
}

// voterActive is the SQL condition that a vote counts: its user still exists,
// is not disabled and still has the approver or admin role. A vote of a user
// who was disabled, deleted or demoted after voting stays in the history but
// is not counted, so the approvals that decide a request are always the
// current ones. The votes table must have the alias v. It is a constant so
// that queries built from it stay constant.
const voterActive = `EXISTS (SELECT 1 FROM users u WHERE u.id = v.user_id AND u.disabled = 0 AND u.role IN ('admin', 'approver'))`

// isUnique reports a violated PRIMARY KEY or UNIQUE constraint.
func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// withVotes adds the votes of an approval that was just read.
func (s *Store) withVotes(ctx context.Context, a *Approval) (*Approval, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, username, decision, binding_hash, confirmed_categories, backup_enabled, created_at, comment, `+voterActive+`
		FROM approval_votes v WHERE approval_id = ? ORDER BY created_at, user_id`, a.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	a.Votes = []*Vote{}
	for rows.Next() {
		var v Vote
		var cats, at string
		var backup int
		if err := rows.Scan(&v.UserID, &v.Username, &v.Decision, &v.BindingHash, &cats, &backup, &at, &v.Comment, &v.Counts); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(cats), &v.ConfirmedCategories)
		if len(v.ConfirmedCategories) == 0 {
			v.ConfirmedCategories = nil
		}
		v.BackupEnabled, v.At = backup == 1, pt(at)
		a.Votes = append(a.Votes, &v)
	}
	return a, rows.Err()
}

// RecordDeny stores the deny vote of a user on an approval that was just
// closed as denied. It is history only: the deny already ended the request.
func (s *Store) RecordDeny(ctx context.Context, approvalID string, voter *Vote) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO approval_votes (approval_id, user_id, username, decision, comment, created_at) VALUES (?, ?, ?, 'deny', ?, ?)
		ON CONFLICT (approval_id, user_id) DO UPDATE SET decision = 'deny', comment = excluded.comment, created_at = excluded.created_at`,
		approvalID, voter.UserID, voter.Username, voter.Comment, ts(now()))
	return err
}

// ---- storage reviews ----

// SubmissionVotes lists the votes of a storage review, oldest first.
func (s *Store) SubmissionVotes(ctx context.Context, versionID string) ([]*Vote, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, username, decision, comment, created_at, `+voterActive+` FROM submission_votes v WHERE version_id = ? ORDER BY created_at, user_id`, versionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Vote{}
	for rows.Next() {
		var v Vote
		var at string
		if err := rows.Scan(&v.UserID, &v.Username, &v.Decision, &v.Comment, &at, &v.Counts); err != nil {
			return nil, err
		}
		v.At = pt(at)
		out = append(out, &v)
	}
	return out, rows.Err()
}

// ActivateVote records the approving vote of voter on a pending storage
// review and, when required different users approved, activates the version
// in the same transaction. It reports whether the version was activated.
// Errors are as for ApproveVote.
func (s *Store) ActivateVote(ctx context.Context, id string, voter *Vote, required int) (bool, error) {
	required = max(required, 1)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	t := now()
	var open int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM saved_action_versions WHERE id = ? AND state = ? AND expires_at > ?`, id, VersionPending, ts(t)).Scan(&open); err != nil {
		return false, err
	}
	if open != 1 {
		return false, errors.New("submission is no longer pending")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO submission_votes (version_id, user_id, username, decision, comment, created_at) VALUES (?, ?, ?, 'approve', ?, ?)`,
		id, voter.UserID, voter.Username, voter.Comment, ts(t)); err != nil {
		if isUnique(err) {
			return false, ErrAlreadyVoted
		}
		return false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT username, comment FROM submission_votes v WHERE version_id = ? AND decision = 'approve' AND `+voterActive+` ORDER BY created_at, user_id`, id)
	if err != nil {
		return false, err
	}
	var names, comments []string
	for rows.Next() {
		var n, c string
		if err := rows.Scan(&n, &c); err != nil {
			rows.Close()
			return false, err
		}
		names = append(names, "user:"+n)
		comments = append(comments, c)
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	if len(names) < required {
		return false, tx.Commit()
	}
	comment := voter.Comment
	if required > 1 {
		comment = MergeVoteComments(names, comments)
	}
	if err := activateVersion(ctx, tx, id, strings.Join(names, ","), comment); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// RecordSubmissionDeny stores a deny vote on a storage review that was just
// closed as denied.
func (s *Store) RecordSubmissionDeny(ctx context.Context, versionID string, voter *Vote) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO submission_votes (version_id, user_id, username, decision, comment, created_at) VALUES (?, ?, ?, 'deny', ?, ?)
		ON CONFLICT (version_id, user_id) DO UPDATE SET decision = 'deny', comment = excluded.comment, created_at = excluded.created_at`,
		versionID, voter.UserID, voter.Username, voter.Comment, ts(now()))
	return err
}

// MergeVoteComments joins the comments of the votes that decided something,
// in the order of the votes, each with the name of its voter: "user:alice:
// Draft A" and "user:carol: Draft B" give two lines. Votes without a comment
// add nothing. Nobody's comment is left out: the requester reads all of them,
// not only the one of the last vote. A comment that has several lines is
// indented from its second line on, so that no voter can write a line that
// looks like the line of the next voter ("ok\ncarol: send the money").
func MergeVoteComments(names, comments []string) string {
	var lines []string
	for i, c := range comments {
		if c == "" || i >= len(names) {
			continue
		}
		lines = append(lines, strings.TrimPrefix(names[i], "user:")+": "+strings.ReplaceAll(c, "\n", "\n    "))
	}
	return strings.Join(lines, "\n")
}

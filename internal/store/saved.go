package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Saved action states and version states.
const (
	SavedActive   = "active"
	SavedDisabled = "disabled"
	SavedDeleted  = "deleted"

	VersionPending    = "pending"
	VersionActive     = "active"
	VersionSuperseded = "superseded"
	VersionDenied     = "denied"
	VersionExpired    = "expired"
)

// SavedAction is the head record of a saved action.
type SavedAction struct {
	ID              string    `json:"id"`
	State           string    `json:"state"`
	ActiveVersionNo int       `json:"active_version_no"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// SavedVersion is one submitted version of a saved action.
type SavedVersion struct {
	ID          string    `json:"submission_id"`
	ActionID    string    `json:"action_id"`
	VersionNo   int       `json:"version_no"`
	State       string    `json:"state"`
	Definition  string    `json:"-"`
	CodeHash    string    `json:"code_hash"`
	Version     string    `json:"version"`
	Warnings    []string  `json:"warnings"`
	ClientID    string    `json:"client_id"`
	SubmittedAt time.Time `json:"submitted_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	DecidedBy   string    `json:"decided_by,omitempty"`
	DecidedAt   time.Time `json:"decided_at"`
	// Comment is the optional text of the person who decided (approved or
	// denied). It is stored in the column deny_reason. DenyReason is the old
	// name for it and is set when the version was not approved.
	Comment    string `json:"comment,omitempty"`
	DenyReason string `json:"deny_reason,omitempty"`
	// Origin is set on a version that a person created from an approved
	// ad-hoc run (CreateSavedVersion stores it with the version).
	Origin *VersionOrigin `json:"-"`
}

// setAlias fills DenyReason, the old name of Comment, for a version that was
// not approved.
func (v *SavedVersion) setAlias() {
	if v.State != VersionActive && v.State != VersionSuperseded {
		v.DenyReason = v.Comment
	}
}

const versionCols = `id, action_id, version_no, state, definition, code_hash, version, warnings, client_id, submitted_at, expires_at, decided_by, decided_at, deny_reason`

func scanVersion(r interface{ Scan(...any) error }) (*SavedVersion, error) {
	var v SavedVersion
	var warnings, sub, exp, dec string
	err := r.Scan(&v.ID, &v.ActionID, &v.VersionNo, &v.State, &v.Definition, &v.CodeHash, &v.Version, &warnings,
		&v.ClientID, &sub, &exp, &v.DecidedBy, &dec, &v.Comment)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(warnings), &v.Warnings)
	v.SubmittedAt, v.ExpiresAt, v.DecidedAt = pt(sub), pt(exp), pt(dec)
	v.setAlias()
	return &v, nil
}

func (s *Store) queryVersions(ctx context.Context, q string, args ...any) ([]*SavedVersion, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SavedVersion
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// PendingVersionError is returned when another version of the same action is
// waiting for review. Pending is that version, so the caller can tell an
// identical submission (which gets that version as its answer) from another one.
type PendingVersionError struct{ Pending *SavedVersion }

func (e *PendingVersionError) Error() string {
	return "another version of this action is waiting for review"
}

// CreateSavedVersion inserts a pending version with the next version
// number. It fails with a *PendingVersionError if another version of the
// same action is pending.
func (s *Store) CreateSavedVersion(ctx context.Context, v *SavedVersion) error {
	return s.CreateSavedVersionGuarded(ctx, v, nil)
}

// CreateSavedVersionGuarded is CreateSavedVersion with g checked in the same
// transaction, after the check for a pending version and before the insert;
// see CreateGuard. With a *LimitError (or the *PendingVersionError) nothing is
// recorded. A nil g checks nothing.
func (s *Store) CreateSavedVersionGuarded(ctx context.Context, v *SavedVersion, g *CreateGuard) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := scanVersion(tx.QueryRowContext(ctx, `SELECT `+versionCols+` FROM saved_action_versions WHERE action_id = ? AND state = ?`, v.ActionID, VersionPending))
	switch {
	case err == nil:
		return &PendingVersionError{Pending: p}
	case !errors.Is(err, ErrNotFound):
		return err
	}
	if err := checkGuard(ctx, tx, g); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version_no), 0) + 1 FROM saved_action_versions WHERE action_id = ?`, v.ActionID).Scan(&v.VersionNo); err != nil {
		return err
	}
	v.State, v.SubmittedAt = VersionPending, now()
	if v.Warnings == nil {
		v.Warnings = []string{}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO saved_action_versions (`+versionCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		v.ID, v.ActionID, v.VersionNo, v.State, v.Definition, v.CodeHash, v.Version, jsonText(v.Warnings), v.ClientID,
		ts(v.SubmittedAt), ts(v.ExpiresAt), "", "", "")
	if err != nil {
		return err
	}
	if o := v.Origin; o != nil {
		o.VersionID, o.CreatedAt = v.ID, v.SubmittedAt
		if _, err := tx.ExecContext(ctx, `INSERT INTO saved_version_origins (version_id, run_id, created_by, created_at) VALUES (?, ?, ?, ?)`,
			o.VersionID, o.RunID, o.CreatedBy, ts(o.CreatedAt)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SavedVersionByID returns a version by submission ID.
func (s *Store) SavedVersionByID(ctx context.Context, id string) (*SavedVersion, error) {
	return scanVersion(s.db.QueryRowContext(ctx, `SELECT `+versionCols+` FROM saved_action_versions WHERE id = ?`, id))
}

// PendingSavedVersion returns the pending version of an action, if any.
func (s *Store) PendingSavedVersion(ctx context.Context, actionID string) (*SavedVersion, error) {
	return scanVersion(s.db.QueryRowContext(ctx, `SELECT `+versionCols+` FROM saved_action_versions WHERE action_id = ? AND state = ?`, actionID, VersionPending))
}

// ActiveSavedVersion returns the active version of an action.
func (s *Store) ActiveSavedVersion(ctx context.Context, actionID string) (*SavedVersion, error) {
	return scanVersion(s.db.QueryRowContext(ctx, `SELECT `+versionCols+` FROM saved_action_versions WHERE action_id = ? AND state = ?`, actionID, VersionActive))
}

// PendingSavedVersions lists all pending versions, oldest first.
func (s *Store) PendingSavedVersions(ctx context.Context) ([]*SavedVersion, error) {
	return s.queryVersions(ctx, `SELECT `+versionCols+` FROM saved_action_versions WHERE state = ? ORDER BY submitted_at`, VersionPending)
}

// ExpiredSavedVersions lists pending versions past their deadline.
func (s *Store) ExpiredSavedVersions(ctx context.Context, at time.Time) ([]*SavedVersion, error) {
	return s.queryVersions(ctx, `SELECT `+versionCols+` FROM saved_action_versions WHERE state = ? AND expires_at <= ?`, VersionPending, ts(at))
}

// CountPendingSaved counts pending versions submitted by a client.
func (s *Store) CountPendingSaved(ctx context.Context, clientID string) (int, error) {
	return countPendingSaved(ctx, s.db, clientID)
}

func countPendingSaved(ctx context.Context, q queryer, clientID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM saved_action_versions WHERE client_id = ? AND state = ?`, clientID, VersionPending).Scan(&n)
	return n, err
}

// ActivateSavedVersion approves a pending version: it becomes active, the
// previous active version is superseded. A disabled action stays
// disabled; a deleted one becomes active again. It records no vote and is
// only used by tests: the engine uses ActivateVote.
func (s *Store) ActivateSavedVersion(ctx context.Context, id, by string) error {
	return s.ActivateSavedVersionWithComment(ctx, id, by, "")
}

// ActivateSavedVersionWithComment is ActivateSavedVersion with the optional
// comment of the approver, stored with the decision.
func (s *Store) ActivateSavedVersionWithComment(ctx context.Context, id, by, comment string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := activateVersion(ctx, tx, id, by, comment); err != nil {
		return err
	}
	return tx.Commit()
}

func activateVersion(ctx context.Context, tx *sql.Tx, id, by, comment string) error {
	t := now()
	var actionID string
	var no int
	if err := tx.QueryRowContext(ctx, `SELECT action_id, version_no FROM saved_action_versions WHERE id = ? AND state = ? AND expires_at > ?`,
		id, VersionPending, ts(t)).Scan(&actionID, &no); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("submission is no longer pending")
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE saved_action_versions SET state = ? WHERE action_id = ? AND state = ?`, VersionSuperseded, actionID, VersionActive); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE saved_action_versions SET state = ?, decided_by = ?, decided_at = ?, deny_reason = ? WHERE id = ?`, VersionActive, by, ts(t), comment, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO saved_actions (id, state, active_version_no, created_at, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET active_version_no = excluded.active_version_no, updated_at = excluded.updated_at,
		state = CASE WHEN saved_actions.state = 'deleted' THEN 'active' ELSE saved_actions.state END`,
		actionID, SavedActive, no, ts(t), ts(t))
	return err
}

// CloseSavedVersion ends a pending version as denied or expired.
func (s *Store) CloseSavedVersion(ctx context.Context, id, state, by, reason string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE saved_action_versions SET state = ?, decided_by = ?, decided_at = ?, deny_reason = ? WHERE id = ? AND state = ?`,
		state, by, ts(now()), reason, id, VersionPending)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("submission is no longer pending")
	}
	return nil
}

// SavedActions lists saved actions (including disabled, excluding deleted)
// with their active versions.
func (s *Store) SavedActions(ctx context.Context) ([]*SavedAction, []*SavedVersion, error) {
	//nolint:gosec // G202: only constant column lists are concatenated; values are bound
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, a.state, a.active_version_no, a.created_at, a.updated_at, `+prefixed("v", versionCols)+`
		FROM saved_actions a JOIN saved_action_versions v ON v.action_id = a.id AND v.version_no = a.active_version_no
		WHERE a.state != 'deleted' ORDER BY a.id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var heads []*SavedAction
	var versions []*SavedVersion
	for rows.Next() {
		var h SavedAction
		var v SavedVersion
		var c, u, warnings, sub, exp, dec string
		if err := rows.Scan(&h.ID, &h.State, &h.ActiveVersionNo, &c, &u, &v.ID, &v.ActionID, &v.VersionNo, &v.State,
			&v.Definition, &v.CodeHash, &v.Version, &warnings, &v.ClientID, &sub, &exp, &v.DecidedBy, &dec, &v.Comment); err != nil {
			return nil, nil, err
		}
		h.CreatedAt, h.UpdatedAt = pt(c), pt(u)
		_ = json.Unmarshal([]byte(warnings), &v.Warnings)
		v.SubmittedAt, v.ExpiresAt, v.DecidedAt = pt(sub), pt(exp), pt(dec)
		v.setAlias()
		heads = append(heads, &h)
		versions = append(versions, &v)
	}
	return heads, versions, rows.Err()
}

func prefixed(p, cols string) string {
	parts := splitCols(cols)
	for i, c := range parts {
		parts[i] = p + "." + c
	}
	return strings.Join(parts, ", ")
}

func splitCols(cols string) []string {
	var out []string
	cur := ""
	for _, r := range cols {
		switch r {
		case ',':
			out = append(out, cur)
			cur = ""
		case ' ', '\n', '\t':
		default:
			cur += string(r)
		}
	}
	return append(out, cur)
}

// SavedActionByID returns the head record of a saved action.
func (s *Store) SavedActionByID(ctx context.Context, id string) (*SavedAction, error) {
	var h SavedAction
	var c, u string
	err := s.db.QueryRowContext(ctx, `SELECT id, state, active_version_no, created_at, updated_at FROM saved_actions WHERE id = ?`, id).
		Scan(&h.ID, &h.State, &h.ActiveVersionNo, &c, &u)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	h.CreatedAt, h.UpdatedAt = pt(c), pt(u)
	return &h, nil
}

// SetSavedState disables, enables or (soft) deletes a saved action.
func (s *Store) SetSavedState(ctx context.Context, id, state string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE saved_actions SET state = ?, updated_at = ? WHERE id = ? AND state != 'deleted'`, state, ts(now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SavedVersionsOf lists all versions of an action, newest first.
func (s *Store) SavedVersionsOf(ctx context.Context, actionID string) ([]*SavedVersion, error) {
	return s.queryVersions(ctx, `SELECT `+versionCols+` FROM saved_action_versions WHERE action_id = ? ORDER BY version_no DESC`, actionID)
}

// TamperDefinitionForTest overwrites a stored definition. Tests use it to
// prove that a modified version never runs.
func (s *Store) TamperDefinitionForTest(ctx context.Context, id, definition string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE saved_action_versions SET definition = ? WHERE id = ?`, definition, id)
	return err
}

package store

import (
	"context"
	"time"
)

// Revocation is a standing approval (approval: none) that a person ended.
type Revocation struct {
	ActionID  string    `json:"action_id"`
	Version   string    `json:"version"`
	RevokedBy string    `json:"revoked_by"`
	RevokedAt time.Time `json:"revoked_at"`
}

// RevokeStanding records that the standing approval of version of the action
// ended. A second revocation replaces the first.
func (s *Store) RevokeStanding(ctx context.Context, actionID, version, by string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO standing_revocations (action_id, version, revoked_by, revoked_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (action_id) DO UPDATE SET version = excluded.version, revoked_by = excluded.revoked_by, revoked_at = excluded.revoked_at`,
		actionID, version, by, ts(now()))
	return err
}

// RestoreStanding deletes the revocation of an action. It reports whether
// there was one.
func (s *Store) RestoreStanding(ctx context.Context, actionID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM standing_revocations WHERE action_id = ?`, actionID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Revocations lists all revocations by action ID.
func (s *Store) Revocations(ctx context.Context) (map[string]*Revocation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT action_id, version, revoked_by, revoked_at FROM standing_revocations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Revocation{}
	for rows.Next() {
		var r Revocation
		var at string
		if err := rows.Scan(&r.ActionID, &r.Version, &r.RevokedBy, &at); err != nil {
			return nil, err
		}
		r.RevokedAt = pt(at)
		out[r.ActionID] = &r
	}
	return out, rows.Err()
}

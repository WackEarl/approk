package store

import (
	"context"
	"sort"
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
// ended. It reports whether it recorded it: a second revocation of the same
// version changes nothing (the first one, its person and time, stays) and
// reports false. The revocations of other versions stay.
func (s *Store) RevokeStanding(ctx context.Context, actionID, version, by string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO standing_revocations (action_id, version, revoked_by, revoked_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (action_id, version) DO NOTHING`,
		actionID, version, by, ts(now()))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RestoreStanding deletes the revocation of one version of an action. It
// reports whether there was one.
func (s *Store) RestoreStanding(ctx context.Context, actionID, version string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM standing_revocations WHERE action_id = ? AND version = ?`, actionID, version)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Revocations lists all revocations by action ID, the newest first.
func (s *Store) Revocations(ctx context.Context) (map[string][]*Revocation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT action_id, version, revoked_by, revoked_at FROM standing_revocations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]*Revocation{}
	for rows.Next() {
		var r Revocation
		var at string
		if err := rows.Scan(&r.ActionID, &r.Version, &r.RevokedBy, &at); err != nil {
			return nil, err
		}
		r.RevokedAt = pt(at)
		out[r.ActionID] = append(out[r.ActionID], &r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, l := range out {
		sort.SliceStable(l, func(i, j int) bool { return l[i].RevokedAt.After(l[j].RevokedAt) })
	}
	return out, nil
}

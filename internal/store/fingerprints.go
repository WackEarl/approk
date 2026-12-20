package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Fingerprint is the SimHash of the code of an ad-hoc run that a person
// approved. It is only used for hints (docs: Ad-hoc scripts as templates).
type Fingerprint struct {
	RunID string `json:"run_id"`
	// Requester is "client:<id>" or "user:<id>": candidates always come from
	// the same requester, so a hint never shows the code of someone else.
	Requester  string    `json:"requester"`
	Executors  string    `json:"executors"`
	Languages  string    `json:"languages"`
	SimHash    string    `json:"simhash"`   // 16 hexadecimal digits; empty: nothing to compare (a marker, never a candidate)
	CodeHash   string    `json:"code_hash"` // exact hash of the run's code
	ApprovedAt time.Time `json:"approved_at"`
}

// SaveFingerprint records the fingerprint of an approved run. A run has at
// most one; a second call changes nothing.
func (s *Store) SaveFingerprint(ctx context.Context, f *Fingerprint) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO run_fingerprints (run_id, requester, executors, languages, simhash, code_hash, approved_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, f.RunID, f.Requester, f.Executors, f.Languages, f.SimHash, f.CodeHash, ts(f.ApprovedAt))
	return err
}

// HasFingerprint reports whether the run has a fingerprint.
func (s *Store) HasFingerprint(ctx context.Context, runID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM run_fingerprints WHERE run_id = ?`, runID).Scan(&n)
	return n > 0, err
}

// FingerprintCandidates lists the fingerprints of one requester with the same
// executors and languages, newest first, at most limit. The run named by
// exclude is left out.
func (s *Store) FingerprintCandidates(ctx context.Context, requester, executors, languages, exclude string, limit int) ([]*Fingerprint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT run_id, requester, executors, languages, simhash, code_hash, approved_at FROM run_fingerprints
		WHERE requester = ? AND executors = ? AND languages = ? AND run_id != ? AND simhash != '' ORDER BY approved_at DESC, run_id DESC LIMIT ?`,
		requester, executors, languages, exclude, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Fingerprint
	for rows.Next() {
		var f Fingerprint
		var at string
		if err := rows.Scan(&f.RunID, &f.Requester, &f.Executors, &f.Languages, &f.SimHash, &f.CodeHash, &at); err != nil {
			return nil, err
		}
		f.ApprovedAt = pt(at)
		out = append(out, &f)
	}
	return out, rows.Err()
}

// PurgeFingerprints deletes the fingerprints of runs approved before cutoff
// and returns how many.
func (s *Store) PurgeFingerprints(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM run_fingerprints WHERE approved_at < ?`, ts(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// UnfingerprintedAdhocRuns lists the ad-hoc runs that a person approved
// after since and that have no fingerprint yet, newest first, at most limit.
func (s *Store) UnfingerprintedAdhocRuns(ctx context.Context, since time.Time, limit int) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id FROM runs r JOIN approvals a ON a.run_id = r.id
		WHERE r.kind = 'adhoc' AND a.state = 'approved' AND a.decided_at >= ?
		AND NOT EXISTS (SELECT 1 FROM run_fingerprints f WHERE f.run_id = r.id)
		ORDER BY a.decided_at DESC LIMIT ?`, ts(since), limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	var out []*Run
	for _, id := range ids {
		r, err := s.GetRun(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// VersionOrigin says that a storage review was created from an approved
// ad-hoc run.
type VersionOrigin struct {
	VersionID string    `json:"submission_id"`
	RunID     string    `json:"run_id"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// OriginOfVersion returns where a storage review came from, or
// ErrNotFound when it was submitted by a client.
func (s *Store) OriginOfVersion(ctx context.Context, versionID string) (*VersionOrigin, error) {
	var o VersionOrigin
	var at string
	err := s.db.QueryRowContext(ctx, `SELECT version_id, run_id, created_by, created_at FROM saved_version_origins WHERE version_id = ?`, versionID).
		Scan(&o.VersionID, &o.RunID, &o.CreatedBy, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	o.CreatedAt = pt(at)
	return &o, nil
}

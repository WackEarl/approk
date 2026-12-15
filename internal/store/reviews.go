package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Review states.
const (
	ReviewRequested = "requested" // asked, no answer yet
	ReviewOK        = "ok"
	ReviewFailed    = "failed"
)

// ReviewableRun reports whether a review can be asked of, and answered for, a
// run in this state: the run waits for a person's decision (a dry run of a
// run that waits for approval counts).
func ReviewableRun(state string) bool {
	return state == StatePendingApproval || state == StateDryRun
}

// ErrReviewExists is returned by CreateReview when the reviewer already has a
// review of the run.
var ErrReviewExists = errors.New("this client already reviews the run")

// Review is the opinion of a second API client about a run that waits for
// approval. It is a hint for the approver and never decides anything.
type Review struct {
	ID               string    `json:"id"`
	RunID            string    `json:"run_id"`
	ReviewerClientID string    `json:"reviewer_client_id"`
	ReviewerName     string    `json:"reviewer"` // name of the reviewer client
	State            string    `json:"state"`
	Comment          string    `json:"comment,omitempty"`
	CodeHash         string    `json:"code_hash"`   // of the run when the review was requested
	ParamsHash       string    `json:"params_hash"` // of the run when the review was requested
	RequestedBy      string    `json:"requested_by"`
	RequestedAt      time.Time `json:"requested_at"`
	DecidedAt        time.Time `json:"decided_at"`
}

// ValidFor reports whether the review still covers exactly the code and the
// parameters of the run. A review of other hashes is not counted.
func (rv *Review) ValidFor(r *Run) bool {
	return r != nil && rv.CodeHash == r.CodeHash && rv.ParamsHash == r.ParamsHash
}

const reviewCols = `v.id, v.run_id, v.reviewer_client_id, COALESCE(c.name, ''), v.state, v.comment, v.code_hash, v.params_hash, v.requested_by, v.requested_at, v.decided_at`
const reviewFrom = ` FROM run_reviews v LEFT JOIN clients c ON c.id = v.reviewer_client_id`

func scanReview(r interface{ Scan(...any) error }) (*Review, error) {
	var v Review
	var requested, decided string
	err := r.Scan(&v.ID, &v.RunID, &v.ReviewerClientID, &v.ReviewerName, &v.State, &v.Comment, &v.CodeHash, &v.ParamsHash, &v.RequestedBy, &requested, &decided)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	v.RequestedAt, v.DecidedAt = pt(requested), pt(decided)
	return &v, nil
}

// CreateReview inserts a review request. It fails with ErrReviewExists when
// the reviewer already has a review of the run.
func (s *Store) CreateReview(ctx context.Context, v *Review) error {
	v.RequestedAt = now()
	v.State = ReviewRequested
	_, err := s.db.ExecContext(ctx, `INSERT INTO run_reviews (id, run_id, reviewer_client_id, state, comment, code_hash, params_hash, requested_by, requested_at)
		VALUES (?, ?, ?, ?, '', ?, ?, ?, ?)`, v.ID, v.RunID, v.ReviewerClientID, v.State, v.CodeHash, v.ParamsHash, v.RequestedBy, ts(v.RequestedAt))
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: run_reviews.run_id") {
		return ErrReviewExists
	}
	return err
}

// ReviewByID returns a review.
func (s *Store) ReviewByID(ctx context.Context, id string) (*Review, error) {
	return scanReview(s.db.QueryRowContext(ctx, `SELECT `+reviewCols+reviewFrom+` WHERE v.id = ?`, id))
}

// ReviewsOfRun lists the reviews of a run, oldest first.
func (s *Store) ReviewsOfRun(ctx context.Context, runID string) ([]*Review, error) {
	return s.queryReviews(ctx, `SELECT `+reviewCols+reviewFrom+` WHERE v.run_id = ? ORDER BY v.requested_at, v.id`, runID)
}

// ReviewsOfClient lists the reviews that are asked from a client, newest
// first. With open set, only reviews without an answer whose run still waits
// for approval are returned. At most limit reviews are returned.
func (s *Store) ReviewsOfClient(ctx context.Context, clientID string, open bool, limit int) ([]*Review, error) {
	q := `SELECT ` + reviewCols + reviewFrom + ` JOIN runs r ON r.id = v.run_id WHERE v.reviewer_client_id = ?`
	args := []any{clientID}
	if open {
		q += ` AND v.state = ? AND r.state IN (?, ?)`
		args = append(args, ReviewRequested, StatePendingApproval, StateDryRun)
	}
	q += ` ORDER BY v.requested_at DESC, v.id DESC LIMIT ?`
	return s.queryReviews(ctx, q, append(args, limit)...)
}

func (s *Store) queryReviews(ctx context.Context, q string, args ...any) ([]*Review, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Review
	for rows.Next() {
		v, err := scanReview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DecideReview records the answer of the reviewer: state ok or failed, with
// its comment. It only applies while the review's run still waits for
// approval (or in its dry run); it reports
// ErrNotFound when the review is gone or the run no longer waits.
func (s *Store) DecideReview(ctx context.Context, id, state, comment string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE run_reviews SET state = ?, comment = ?, decided_at = ?
		WHERE id = ? AND run_id IN (SELECT id FROM runs WHERE state IN (?, ?))`, state, comment, ts(now()), id, StatePendingApproval, StateDryRun)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return nil
}

// ActiveClientByName returns the client with this name whose token is not
// revoked, or ErrNotFound.
func (s *Store) ActiveClientByName(ctx context.Context, name string) (*Client, error) {
	return scanClient(s.db.QueryRowContext(ctx, `SELECT `+clientCols+` FROM clients WHERE name = ? AND revoked_at = '' ORDER BY created_at LIMIT 1`, name))
}

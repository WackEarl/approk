package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"modernc.org/sqlite"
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
	ParamsHash       string    `json:"params_hash"` // ParamsViewHash of the run when the review was requested
	RequestedBy      string    `json:"requested_by"`
	RequestedAt      time.Time `json:"requested_at"`
	DecidedAt        time.Time `json:"decided_at"`
}

// ParamsViewHash is the hash of the parameters as the reviewer sees them:
// the masked ones of Run.Params, with "***" for a secret. It is not
// Run.ParamsHash, the hash of the real values: that one is never given to a
// client, because with it a reviewer could try guesses for a short secret
// offline. The reviewer cannot check a secret anyway, so the review is bound
// to what it can see. json.Marshal sorts the keys, so the hash does not
// depend on the order.
func ParamsViewHash(p map[string]string) string {
	if len(p) == 0 {
		p = map[string]string{} // nil and empty are the same parameters
	}
	b, _ := json.Marshal(p)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// ValidFor reports whether the review still covers exactly the code and the
// (masked) parameters of the run. A review of other hashes is not counted.
func (rv *Review) ValidFor(r *Run) bool {
	return r != nil && rv.CodeHash == r.CodeHash && rv.ParamsHash == ParamsViewHash(r.Params)
}

// sqliteConstraintUnique is the result code SQLITE_CONSTRAINT_UNIQUE. The only
// unique constraint of run_reviews besides its primary key is (run_id,
// reviewer_client_id), and the ID is a new ULID.
const sqliteConstraintUnique = 2067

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
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteConstraintUnique {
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
	return s.ReviewsOfClientState(ctx, clientID, open, "", limit)
}

// ReviewsOfClientState is ReviewsOfClient with a state (requested, ok or
// failed; "" for any). The state is part of the query, so the limit counts
// the reviews in that state, not the newest ones of any state.
func (s *Store) ReviewsOfClientState(ctx context.Context, clientID string, open bool, state string, limit int) ([]*Review, error) {
	q := `SELECT ` + reviewCols + reviewFrom + ` JOIN runs r ON r.id = v.run_id WHERE v.reviewer_client_id = ?`
	args := []any{clientID}
	if state != "" {
		q += ` AND v.state = ?`
		args = append(args, state)
	}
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

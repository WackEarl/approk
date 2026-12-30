package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// Decision states.
const (
	DecisionOpen      = "open"
	DecisionAnswered  = "answered"
	DecisionExpired   = "expired"
	DecisionCancelled = "cancelled" // withdrawn by the client that asked
)

// DecisionOption is one answer a person can pick.
type DecisionOption struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Recommended bool   `json:"recommended,omitempty"`
}

// Decision is a question of a client with options (see migration 0018).
type Decision struct {
	ID         string
	ClientID   string
	Question   string
	Options    []DecisionOption
	DocumentID string
	// TicketURL is the ticket as it was sent (package ticket): a URL, an ID or
	// other text. The column is older than the last two.
	TicketURL    string
	AllowComment bool
	// Multiple says that several options can be picked at once, from
	// MinChoices to MaxChoices of them. Without it both are 1.
	Multiple   bool
	MinChoices int
	MaxChoices int
	// AllowOther says that the person can reject all options and write what
	// should happen instead (see AnsweredOther).
	AllowOther bool
	State      string
	// AnswerKey is the key of the picked option; of several the keys in the
	// order of Options, separated by commas (see AnswerKeys). It is empty
	// when none was picked (see AnsweredOther).
	AnswerKey  string
	AnswerNote string // the comment of the answer
	AnsweredBy string
	AnsweredAt time.Time
	// AnswerFinalAt is until when the answer can be taken back (see
	// Provisional); zero for a decision without such an answer.
	AnswerFinalAt time.Time
	CreatedAt     time.Time
	ExpiresAt     time.Time
}

// Provisional reports whether a person has answered but can still take it
// back: the row is open and has the answer in it. Only that person, and the
// other users, may see it; a client sees an open decision (see
// engine.showDecisions).
func (d *Decision) Provisional() bool {
	return d.State == DecisionOpen && !d.AnswerFinalAt.IsZero()
}

// AnsweredOther reports whether the answer is none of the options:
// AnswerNote is the answer then, not a comment.
func (d *Decision) AnsweredOther() bool {
	return d.State == DecisionAnswered && d.AnswerKey == ""
}

// AnswerKeys lists the keys of the picked options. It is empty, never nil,
// without an answer.
func (d *Decision) AnswerKeys() []string {
	if d.AnswerKey == "" {
		return []string{}
	}
	return strings.Split(d.AnswerKey, ",")
}

// AnswerLabels lists the labels of the picked options, one per key of
// AnswerKeys.
func (d *Decision) AnswerLabels() []string {
	keys := d.AnswerKeys()
	out := make([]string, len(keys))
	for i, k := range keys {
		for _, o := range d.Options {
			if o.Key == k {
				out[i] = o.Label
			}
		}
	}
	return out
}

const decisionCols = `id, client_id, question, options, document_id, ticket_url, allow_comment, multiple, min_choices, max_choices, allow_other, state, answer_key, answer_comment, answered_by, answered_at, answer_final_at, created_at, expires_at`

func scanDecision(r interface{ Scan(...any) error }) (*Decision, error) {
	var d Decision
	var opts, answered, final, created, expires string
	if err := r.Scan(&d.ID, &d.ClientID, &d.Question, &opts, &d.DocumentID, &d.TicketURL, &d.AllowComment,
		&d.Multiple, &d.MinChoices, &d.MaxChoices, &d.AllowOther, &d.State,
		&d.AnswerKey, &d.AnswerNote, &d.AnsweredBy, &answered, &final, &created, &expires); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := json.Unmarshal([]byte(opts), &d.Options); err != nil {
		return nil, err
	}
	d.AnsweredAt, d.AnswerFinalAt, d.CreatedAt, d.ExpiresAt = pt(answered), pt(final), pt(created), pt(expires)
	return &d, nil
}

// Limits of CreateDecision, the Index of its *LimitError.
const (
	DecisionLimitOpen = iota
	DecisionLimitHour
)

// CreateDecision records an open decision. The limits are checked in the same
// transaction as the insert, so of many requests at once the ones after the
// limit see the rows of the first and are refused (see CreateGuard): with
// maxOpen open decisions of the client (not yet expired), or maxHour that it
// asked in the last hour, whatever became of them, it returns a *LimitError
// and records nothing. A limit of 0 or less means no limit.
func (s *Store) CreateDecision(ctx context.Context, d *Decision, maxOpen, maxHour int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := now()
	if maxOpen > 0 {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM decisions WHERE client_id = ? AND state = ? AND expires_at > ?`,
			d.ClientID, DecisionOpen, ts(t)).Scan(&n); err != nil {
			return err
		}
		if n >= maxOpen {
			return &LimitError{Index: DecisionLimitOpen, Count: n}
		}
	}
	if maxHour > 0 {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM decisions WHERE client_id = ? AND created_at > ?`,
			d.ClientID, ts(t.Add(-time.Hour))).Scan(&n); err != nil {
			return err
		}
		if n >= maxHour {
			return &LimitError{Index: DecisionLimitHour, Count: n}
		}
	}
	d.State, d.CreatedAt = DecisionOpen, t
	if d.Options == nil {
		d.Options = []DecisionOption{}
	}
	opts, err := json.Marshal(d.Options)
	if err != nil {
		return err
	}
	if !d.Multiple {
		d.MinChoices, d.MaxChoices = 1, 1
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO decisions (id, client_id, question, options, document_id, ticket_url, allow_comment, multiple, min_choices, max_choices, allow_other, state, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.ClientID, d.Question, string(opts), d.DocumentID, d.TicketURL, d.AllowComment, d.Multiple, d.MinChoices, d.MaxChoices, d.AllowOther, d.State, ts(d.CreatedAt), ts(d.ExpiresAt)); err != nil {
		return err
	}
	return tx.Commit()
}

// DecisionByID returns a decision.
func (s *Store) DecisionByID(ctx context.Context, id string) (*Decision, error) {
	return scanDecision(s.db.QueryRowContext(ctx, `SELECT `+decisionCols+` FROM decisions WHERE id = ?`, id))
}

// decisionStateSQL is the condition for a state at the time t, with its
// arguments: an open decision whose time has passed counts as expired before
// the sweep has recorded it. A provisional answer counts as answered for a
// user, and as open for a client, which must not learn of it. The engine shows
// the same states (engine.showDecisions). An empty state is no condition.
func decisionStateSQL(state string, t time.Time, user bool) (string, []any) {
	switch {
	case state == "":
		return "", nil
	case state == DecisionOpen && user:
		return ` AND state = ? AND answer_final_at = '' AND expires_at > ?`, []any{DecisionOpen, ts(t)}
	case state == DecisionOpen:
		return ` AND state = ? AND (answer_final_at <> '' OR expires_at > ?)`, []any{DecisionOpen, ts(t)}
	case state == DecisionAnswered && user:
		return ` AND (state = ? OR (state = ? AND answer_final_at <> ''))`, []any{DecisionAnswered, DecisionOpen}
	case state == DecisionExpired:
		return ` AND (state = ? OR (state = ? AND answer_final_at = '' AND expires_at <= ?))`, []any{DecisionExpired, DecisionOpen, ts(t)}
	}
	return ` AND state = ?`, []any{state}
}

// Decisions lists decisions, the newest first. An empty clientID lists all
// clients, an empty state all states; a state is the one at this moment (see
// decisionStateSQL). When there are more than limit, the open ones are the
// oldest, so that newer questions never push out one that waits; otherwise
// they are the newest. The state is the one a client sees.
func (s *Store) Decisions(ctx context.Context, clientID, state string, limit int) ([]*Decision, error) {
	return s.decisions(ctx, clientID, state, "", false, limit)
}

// UserDecisions is Decisions of all clients with the state a user sees.
func (s *Store) UserDecisions(ctx context.Context, state string, limit int) ([]*Decision, error) {
	return s.decisions(ctx, "", state, "", true, limit)
}

// UserOpenDecisions is UserDecisions of the open ones whose question contains
// query (see DecisionFilter.Query).
func (s *Store) UserOpenDecisions(ctx context.Context, query string, limit int) ([]*Decision, error) {
	return s.decisions(ctx, "", DecisionOpen, query, true, limit)
}

func (s *Store) decisions(ctx context.Context, clientID, state, query string, user bool, limit int) ([]*Decision, error) {
	q, args := `SELECT `+decisionCols+` FROM decisions WHERE 1 = 1`, []any{}
	if clientID != "" {
		q += ` AND client_id = ?`
		args = append(args, clientID)
	}
	cond, condArgs := decisionStateSQL(state, now(), user)
	args = append(args, condArgs...)
	if query != "" {
		cond += ` AND question LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeLiteral.Replace(query)+"%")
	}
	args = append(args, limit)
	if state != DecisionOpen {
		return s.queryDecisions(ctx, q+cond+` ORDER BY created_at DESC, id DESC LIMIT ?`, args...)
	}
	ds, err := s.queryDecisions(ctx, q+cond+` ORDER BY created_at ASC, id ASC LIMIT ?`, args...)
	slices.Reverse(ds)
	return ds, err
}

// DecisionFilter selects decisions for ListDecisions; an empty field does not
// filter.
type DecisionFilter struct {
	// ClientID is the client that asked; empty lists all clients.
	ClientID string
	// State is the state at this moment (see decisionStateSQL), as a client
	// sees it, or with User as a user does.
	State string
	User  bool
	// Query is a part of the question, taken literally. Only the letters A to
	// Z match in both cases.
	Query string
	// Tickets are the exact values of ticket_url to look for, any of them.
	Tickets []string
	// Closed leaves out the decisions that are open for a user (no answer,
	// not expired).
	Closed bool
	// Before lists only what comes after this decision in the list.
	Before *Decision
	Limit  int
}

var likeLiteral = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ListDecisions lists decisions strictly newest first, also the open ones
// (unlike Decisions), so that Before continues a list without a gap.
func (s *Store) ListDecisions(ctx context.Context, f DecisionFilter) ([]*Decision, error) {
	q, args := `SELECT `+decisionCols+` FROM decisions WHERE 1 = 1`, []any{}
	if f.ClientID != "" {
		q += ` AND client_id = ?`
		args = append(args, f.ClientID)
	}
	cond, condArgs := decisionStateSQL(f.State, now(), f.User)
	q += cond
	args = append(args, condArgs...)
	if f.Closed {
		q += ` AND NOT (state = ? AND answer_final_at = '' AND expires_at > ?)`
		args = append(args, DecisionOpen, ts(now()))
	}
	if f.Query != "" {
		q += ` AND question LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeLiteral.Replace(f.Query)+"%")
	}
	if len(f.Tickets) > 0 {
		q += ` AND ticket_url IN (?` + strings.Repeat(`, ?`, len(f.Tickets)-1) + `)`
		for _, t := range f.Tickets {
			args = append(args, t)
		}
	}
	if f.Before != nil {
		at := ts(f.Before.CreatedAt)
		q += ` AND (created_at < ? OR (created_at = ? AND id < ?))`
		args = append(args, at, at, f.Before.ID)
	}
	return s.queryDecisions(ctx, q+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, f.Limit)...)
}

func (s *Store) queryDecisions(ctx context.Context, q string, args ...any) ([]*Decision, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Decision{}
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// AnswerDecision records the answer of a person; key is the value of
// Decision.AnswerKey, empty for an answer that is none of the options. It is
// one UPDATE that only matches an open decision that has not expired, so of
// two answers at once exactly one wins. It returns false when none matched
// (answered, also provisionally, expired, withdrawn or no such decision).
func (s *Store) AnswerDecision(ctx context.Context, id, key, comment, by string) (bool, error) {
	t := now()
	res, err := s.db.ExecContext(ctx, `UPDATE decisions SET state = ?, answer_key = ?, answer_comment = ?, answered_by = ?, answered_at = ? WHERE id = ? AND state = ? AND answer_final_at = '' AND expires_at > ?`,
		DecisionAnswered, key, comment, by, ts(t), id, DecisionOpen, ts(t))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// HoldAnswer is AnswerDecision with an answer that can be taken back for the
// time window: the decision stays open with the answer in it (see
// Decision.Provisional) until FinishAnswers makes it final. The window ends at
// the latest when the decision expires.
func (s *Store) HoldAnswer(ctx context.Context, id, key, comment, by string, window time.Duration) (bool, error) {
	t := now()
	res, err := s.db.ExecContext(ctx, `UPDATE decisions SET answer_key = ?, answer_comment = ?, answered_by = ?, answered_at = ?, answer_final_at = MIN(?, expires_at) WHERE id = ? AND state = ? AND answer_final_at = '' AND expires_at > ?`,
		key, comment, by, ts(t), ts(t.Add(window)), id, DecisionOpen, ts(t))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// FinishAnswers makes the provisional answers final whose time to take them
// back is over, and returns their decisions. It is one UPDATE, so each answer
// is returned to exactly one caller, and one that was taken back to none.
func (s *Store) FinishAnswers(ctx context.Context) ([]*Decision, error) {
	ds, err := s.queryDecisions(ctx, `UPDATE decisions SET state = ?, answer_final_at = '' WHERE state = ? AND answer_final_at <> '' AND answer_final_at <= ? RETURNING `+decisionCols,
		DecisionAnswered, DecisionOpen, ts(now()))
	slices.SortFunc(ds, func(a, b *Decision) int { return a.AnsweredAt.Compare(b.AnsweredAt) })
	return ds, err
}

// UndoAnswer takes back the provisional answer of the user by and opens the
// decision again. It returns the decision as it was before, with the answer,
// and whether it was opened: not without a provisional answer, when that is of
// another user, or when its time is over.
func (s *Store) UndoAnswer(ctx context.Context, id, by string) (*Decision, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	d, err := scanDecision(tx.QueryRowContext(ctx, `SELECT `+decisionCols+` FROM decisions WHERE id = ?`, id))
	if err != nil {
		return nil, false, err
	}
	if !d.Provisional() || d.AnsweredBy != by || !d.AnswerFinalAt.After(now()) {
		return d, false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE decisions SET answer_key = '', answer_comment = '', answered_by = '', answered_at = '', answer_final_at = '' WHERE id = ?`, id); err != nil {
		return nil, false, err
	}
	return d, true, tx.Commit()
}

// ProvisionalDecisions lists the decisions with a provisional answer, the
// newest answer first; by limits them to the answers of one user.
func (s *Store) ProvisionalDecisions(ctx context.Context, by string) ([]*Decision, error) {
	return s.queryDecisions(ctx, `SELECT `+decisionCols+` FROM decisions WHERE state = ? AND answer_final_at <> '' AND (? = '' OR answered_by = ?) ORDER BY answered_at DESC, id DESC`,
		DecisionOpen, by, by)
}

// CancelDecision withdraws an open decision of the client clientID. Like
// AnswerDecision it is one UPDATE that only matches an open decision without
// an answer that has not expired, so of an answer and a withdrawal at once exactly one wins. It
// returns false when none matched.
func (s *Store) CancelDecision(ctx context.Context, id, clientID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE decisions SET state = ? WHERE id = ? AND client_id = ? AND state = ? AND answer_final_at = '' AND expires_at > ?`,
		DecisionCancelled, id, clientID, DecisionOpen, ts(now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ExpireDecisionsBefore moves the open decisions that expire before t to
// expired and returns them. A decision that an answer takes at the same time
// is not among them, nor one with a provisional answer: that becomes final.
func (s *Store) ExpireDecisionsBefore(ctx context.Context, t time.Time) ([]*Decision, error) {
	ds, err := s.queryOpenBefore(ctx, t)
	if err != nil {
		return nil, err
	}
	out := ds[:0]
	for _, d := range ds {
		res, err := s.db.ExecContext(ctx, `UPDATE decisions SET state = ? WHERE id = ? AND state = ? AND answer_final_at = ''`, DecisionExpired, d.ID, DecisionOpen)
		if err != nil {
			return out, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			d.State = DecisionExpired
			out = append(out, d)
		}
	}
	return out, nil
}

func (s *Store) queryOpenBefore(ctx context.Context, t time.Time) ([]*Decision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+decisionCols+` FROM decisions WHERE state = ? AND answer_final_at = '' AND expires_at < ? ORDER BY expires_at`, DecisionOpen, ts(t))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Decision
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

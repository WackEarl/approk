package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/action"
)

// Run states.
const (
	StatePendingApproval = "pending_approval"
	StateDryRun          = "dry_run"
	StateQueued          = "queued"
	StateRunning         = "running"
	StateReverting       = "reverting"
	// StateRestarting: the run restarts approk itself (a part with
	// restarts_approk) and waits for approk to come back. It keeps its locks
	// and is not final: the next start resumes it.
	StateRestarting = "restarting"
	StateSucceeded  = "succeeded"
	StateReverted   = "reverted"
	StateHalted     = "halted"
	// StateHaltedReverted: a halted run whose remaining revert reverted
	// everything that can be reverted; irreversible parts stay changed, so a
	// human still has to look at it.
	StateHaltedReverted = "halted_reverted"
	StateDenied         = "denied"
	StateExpired        = "expired"
	// StateStale: an open approval was closed because the configured
	// isolation of a part changed before the decision.
	StateStale         = "stale"
	StateQueuedTimeout = "queued_timeout"
	StateInterrupted   = "interrupted"
	StateCancelled     = "cancelled"
)

// ApprovalCancelled is the state of an approval whose run was withdrawn
// (cancelled) before anyone decided. Nobody denied it, so it is not denied.
const ApprovalCancelled = "cancelled"

// PartAwaitingRestart is the state of a part with restarts_approk from the
// moment its code starts: approk may stop at any time, and when it does the
// run waits for the restart instead of ending.
const PartAwaitingRestart = "awaiting_restart"

// Final reports whether a run state is terminal.
func Final(state string) bool {
	switch state {
	case StateSucceeded, StateReverted, StateHalted, StateHaltedReverted, StateDenied, StateExpired, StateStale, StateQueuedTimeout, StateInterrupted, StateCancelled:
		return true
	}
	return false
}

// Run is one execution of an action.
type Run struct {
	ID               string            `json:"id"`
	ActionID         string            `json:"action_id"`
	Kind             string            `json:"kind"`
	ActionVersion    string            `json:"action_version"`
	Title            string            `json:"title"`
	Category         string            `json:"category"`
	ClientID         string            `json:"client_id,omitempty"`
	UserID           string            `json:"user_id,omitempty"`
	Params           map[string]string `json:"params"` // masked
	ParamsSealed     string            `json:"-"`
	ParamsHash       string            `json:"-"`
	Reason           string            `json:"reason,omitempty"`
	Ticket           string            `json:"ticket,omitempty"`
	State            string            `json:"state"`
	Message          string            `json:"message,omitempty"`
	DryRunState      string            `json:"dry_run_state,omitempty"`
	DryRunResult     string            `json:"dry_run_result,omitempty"`
	CodeHash         string            `json:"code_hash"`
	BindingHash      string            `json:"binding_hash,omitempty"`
	BackupEnabled    bool              `json:"backup_enabled"`
	Warnings         []string          `json:"warnings"`
	ArchivePath      string            `json:"-"`
	CreatedAt        time.Time         `json:"created_at"`
	StartedAt        time.Time         `json:"started_at"`
	FinishedAt       time.Time         `json:"finished_at"`
	WorkdirCleanupAt time.Time         `json:"-"`
	// RevertOf is the ID of the finished run that this run reverts. It is set
	// only on revert runs (kind "revert").
	RevertOf string     `json:"revert_of,omitempty"`
	Parts    []*RunPart `json:"parts"`
	// DocumentID names a shared document that the requester attached for the
	// approver. It is a pointer to read, not part of any hash.
	DocumentID string `json:"document_id,omitempty"`
	// Display is what the display block of the action gave when the run was
	// created; nil for an action without one. It is only shown.
	Display *action.RunDisplay `json:"display,omitempty"`
}

// RunPart is the state of one part of a run.
type RunPart struct {
	Idx          int    `json:"idx"`
	PartID       string `json:"id"`
	Category     string `json:"category"`
	Executor     string `json:"executor"`
	State        string `json:"state"`
	ExitCode     *int   `json:"exit_code"`
	TestPassed   *bool  `json:"test_passed"`
	TestAttempts int    `json:"test_attempts"`
	Reverted     bool   `json:"reverted"`
	Message      string `json:"message,omitempty"`
	// Isolation is the configured confinement of the part's executor when
	// the run was created; Sandbox is what was actually enforced.
	Isolation  string    `json:"isolation,omitempty"`
	Sandbox    string    `json:"sandbox,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

// Approval is a human decision about exactly one run.
type Approval struct {
	ID                  string            `json:"id"`
	RunID               string            `json:"run_id"`
	State               string            `json:"state"`
	BindingHash         string            `json:"binding_hash,omitempty"`
	ConfirmedCategories map[string]string `json:"confirmed_categories,omitempty"`
	BackupEnabled       bool              `json:"backup_enabled"`
	DoubleConfirmedAt   time.Time         `json:"double_confirmed_at"`
	DecidedBy           string            `json:"decided_by,omitempty"`
	DecidedAt           time.Time         `json:"decided_at"`
	DenyReason          string            `json:"deny_reason,omitempty"`
	ExpiresAt           time.Time         `json:"expires_at"`
	CreatedAt           time.Time         `json:"created_at"`
	// Comment is the optional text of the person who decided, for an approval
	// as well as for a denial. It is stored in the column deny_reason, which
	// is older than the comment on approvals. DenyReason is its old name, set
	// as before whenever the approval did not end as approved (denied,
	// cancelled, stale).
	Comment string `json:"comment,omitempty"`
	// Given is how many users approved so far; Required is how many the
	// request needs (approvals.min_approvals). The store does not know the
	// setting: the caller that hands the approval out sets Required.
	Given    int `json:"approvals_given"`
	Required int `json:"approvals_required"`
	// HoldUntil is the end of the review hold (review.hold_until_answered):
	// the approval is not announced to the approvers before the asked reviews
	// are answered or this time has passed. It is zero for an approval that
	// was never held, and it is kept after the hold ended (ReleasedAt).
	HoldUntil  time.Time `json:"review_hold_until,omitzero"`
	ReleasedAt time.Time `json:"review_released_at,omitzero"`
	// ReviewsAskedAt is when create had asked all reviews of a held approval.
	// Before that, the review rows do not tell whether every review is
	// answered: some are answered, the others are not asked yet (or never
	// will be, after a crash). It is internal.
	ReviewsAskedAt time.Time `json:"-"`
	// Votes are the decisions of the users, oldest first. They are loaded by
	// GetApproval and ApprovalByRun only.
	Votes []*Vote `json:"votes,omitempty"`
}

const runCols = `id, action_id, kind, action_version, title, category, client_id, user_id, params, params_sealed, params_hash,
reason, ticket, state, message, dry_run_state, dry_run_result, code_hash, binding_hash, backup_enabled, warnings,
archive_path, created_at, started_at, finished_at, workdir_cleanup_at, revert_of, document_id, display`

func scanRun(r interface{ Scan(...any) error }) (*Run, error) {
	var x Run
	var params, warnings, created, started, finished, cleanup, display string
	var backup int
	err := r.Scan(&x.ID, &x.ActionID, &x.Kind, &x.ActionVersion, &x.Title, &x.Category, &x.ClientID, &x.UserID,
		&params, &x.ParamsSealed, &x.ParamsHash, &x.Reason, &x.Ticket, &x.State, &x.Message, &x.DryRunState,
		&x.DryRunResult, &x.CodeHash, &x.BindingHash, &backup, &warnings, &x.ArchivePath, &created, &started,
		&finished, &cleanup, &x.RevertOf, &x.DocumentID, &display)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(params), &x.Params)
	_ = json.Unmarshal([]byte(warnings), &x.Warnings)
	if display != "" {
		_ = json.Unmarshal([]byte(display), &x.Display)
	}
	x.BackupEnabled = backup == 1
	x.CreatedAt, x.StartedAt, x.FinishedAt, x.WorkdirCleanupAt = pt(created), pt(started), pt(finished), pt(cleanup)
	return &x, nil
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// CreateRun inserts a run with its parts and, if a is not nil, its approval.
func (s *Store) CreateRun(ctx context.Context, r *Run, a *Approval) error {
	return s.createRun(ctx, r, a, nil)
}

// createRun is CreateRun with the conditions g (if not nil) checked in the
// transaction first; see CreateGuard.
func (s *Store) createRun(ctx context.Context, r *Run, a *Approval, g *CreateGuard) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkGuard(ctx, tx, g); err != nil {
		return err
	}
	r.CreatedAt = now()
	if r.Warnings == nil {
		r.Warnings = []string{}
	}
	if r.RevertOf != "" {
		// Inside the (immediate) transaction, so two requests never both
		// pass; the unique index is the second line of defence.
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE revert_of = ? AND state IN (?, ?, ?, ?, ?)`,
			r.RevertOf, StatePendingApproval, StateDryRun, StateQueued, StateRunning, StateReverting).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrRevertOpen
		}
	}
	display := ""
	if r.Display != nil {
		display = jsonText(r.Display)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO runs (`+runCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.ActionID, r.Kind, r.ActionVersion, r.Title, r.Category, r.ClientID, r.UserID, jsonText(r.Params),
		r.ParamsSealed, r.ParamsHash, r.Reason, r.Ticket, r.State, r.Message, r.DryRunState, r.DryRunResult,
		r.CodeHash, r.BindingHash, b2i(r.BackupEnabled), jsonText(r.Warnings), r.ArchivePath, ts(r.CreatedAt),
		ts(r.StartedAt), ts(r.FinishedAt), ts(r.WorkdirCleanupAt), r.RevertOf, r.DocumentID, display)
	if err != nil {
		return err
	}
	for _, p := range r.Parts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO run_parts (run_id, idx, part_id, category, executor, state, isolation) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.ID, p.Idx, p.PartID, p.Category, p.Executor, p.State, p.Isolation); err != nil {
			return err
		}
	}
	if a != nil {
		a.CreatedAt = now()
		if _, err := tx.ExecContext(ctx, `INSERT INTO approvals (id, run_id, state, expires_at, created_at, backup_enabled, hold_until) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			a.ID, r.ID, a.State, ts(a.ExpiresAt), ts(a.CreatedAt), b2i(a.BackupEnabled), ts(a.HoldUntil)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetRun returns a run with its parts.
func (s *Store) GetRun(ctx context.Context, id string) (*Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT idx, part_id, category, executor, state, exit_code, test_passed, test_attempts, reverted, message, isolation, sandbox, started_at, finished_at FROM run_parts WHERE run_id = ? ORDER BY idx`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p RunPart
		var exit sql.NullInt64
		var passed sql.NullBool
		var reverted int
		var started, finished string
		if err := rows.Scan(&p.Idx, &p.PartID, &p.Category, &p.Executor, &p.State, &exit, &passed, &p.TestAttempts, &reverted, &p.Message, &p.Isolation, &p.Sandbox, &started, &finished); err != nil {
			return nil, err
		}
		if exit.Valid {
			v := int(exit.Int64)
			p.ExitCode = &v
		}
		if passed.Valid {
			v := passed.Bool
			p.TestPassed = &v
		}
		p.Reverted = reverted == 1
		p.StartedAt, p.FinishedAt = pt(started), pt(finished)
		r.Parts = append(r.Parts, &p)
	}
	return r, rows.Err()
}

// RunFilter narrows ListRuns.
type RunFilter struct {
	ClientID string
	ActionID string
	States   []string
	// Query is a part of the title, taken literally. Only the letters A to Z
	// match in both cases.
	Query string
	Limit int
}

// ListRuns returns runs (without parts), newest first.
func (s *Store) ListRuns(ctx context.Context, f RunFilter) ([]*Run, error) {
	q, args := runListQuery(f)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// runListQuery builds the query of ListRuns.
func runListQuery(f RunFilter) (string, []any) {
	q := `SELECT ` + runCols + ` FROM runs WHERE 1=1`
	var args []any
	if f.ClientID != "" {
		q += ` AND client_id = ?`
		args = append(args, f.ClientID)
	}
	if f.ActionID != "" {
		q += ` AND action_id = ?`
		args = append(args, f.ActionID)
	}
	if len(f.States) > 0 {
		q += ` AND state IN (?` + strings.Repeat(",?", len(f.States)-1) + `)`
		for _, st := range f.States {
			args = append(args, st)
		}
	}
	if f.Query != "" {
		q += ` AND title LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeLiteral.Replace(f.Query)+"%")
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	q += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT %d`, f.Limit)
	return q, args
}

// FindPendingDuplicate returns an open run (pending approval or dry run)
// with the same requester, parameters, code and attached document (empty
// for none), for dedup. An empty actionID matches any ad-hoc run. The
// document is part of the match, not a check afterwards: with another
// document open the oldest run would hide a later one with the same one.
func (s *Store) FindPendingDuplicate(ctx context.Context, actionID, clientID, userID, paramsHash, codeHash, documentID string) (*Run, error) {
	return findPendingDuplicate(ctx, s.db, actionID, clientID, userID, paramsHash, codeHash, documentID)
}

func findPendingDuplicate(ctx context.Context, q queryer, actionID, clientID, userID, paramsHash, codeHash, documentID string) (*Run, error) {
	match, arg := `action_id = ?`, actionID
	if actionID == "" {
		match, arg = `kind = ?`, "adhoc"
	}
	return scanRun(q.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE `+match+` AND client_id = ? AND user_id = ?
		AND params_hash = ? AND code_hash = ? AND document_id = ? AND state IN (?, ?) ORDER BY created_at LIMIT 1`,
		arg, clientID, userID, paramsHash, codeHash, documentID, StatePendingApproval, StateDryRun))
}

// findOpenAdhocByTitle returns the oldest open ad-hoc run (pending approval
// or dry run) of a client with exactly this title, or ErrNotFound. The title
// is compared byte for byte: SQLite's lower() folds ASCII only, and another
// title is another request. It runs on q like the other checks of the guard.
func findOpenAdhocByTitle(ctx context.Context, q queryer, clientID, title string) (*Run, error) {
	return scanRun(q.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE kind = 'adhoc' AND client_id = ? AND title = ?
		AND state IN (?, ?) ORDER BY created_at LIMIT 1`, clientID, title, StatePendingApproval, StateDryRun))
}

// CountRunsSince counts runs of an action created after since. An empty
// clientID counts all clients. Revert runs are not counted: they undo a run
// and must not use up the rate limit or start the cooldown of the action.
func (s *Store) CountRunsSince(ctx context.Context, actionID, clientID string, since time.Time) (int, error) {
	return countRunsSince(ctx, s.db, actionID, clientID, since)
}

func countRunsSince(ctx context.Context, db queryer, actionID, clientID string, since time.Time) (int, error) {
	q := `SELECT COUNT(*) FROM runs WHERE action_id = ? AND created_at > ? AND revert_of = ''`
	args := []any{actionID, ts(since)}
	if clientID != "" {
		q += ` AND client_id = ?`
		args = append(args, clientID)
	}
	var n int
	err := db.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// ErrRevertOpen is returned by CreateRun when the run it reverts already has
// an open revert run.
var ErrRevertOpen = errors.New("the run already has an open revert request")

// OpenRevertOf returns the open revert run of a run (waiting for approval,
// queued, running or reverting), or ErrNotFound.
func (s *Store) OpenRevertOf(ctx context.Context, runID string) (*Run, error) {
	return scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE revert_of = ? AND state IN (?, ?, ?, ?, ?) LIMIT 1`,
		runID, StatePendingApproval, StateDryRun, StateQueued, StateRunning, StateReverting))
}

// RevertsOf returns the revert runs of a run (without parts), newest first.
func (s *Store) RevertsOf(ctx context.Context, runID string) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runCols+` FROM runs WHERE revert_of = ? ORDER BY created_at DESC, id DESC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountPending counts open approvals requested by a client.
func (s *Store) CountPending(ctx context.Context, clientID string) (int, error) {
	return countPending(ctx, s.db, clientID)
}

func countPending(ctx context.Context, q queryer, clientID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE client_id = ? AND state IN (?, ?)`, clientID, StatePendingApproval, StateDryRun).Scan(&n)
	return n, err
}

// SetRunState moves a run to state if it is currently in one of from.
// It returns false when the run was not in an expected state.
func (s *Store) SetRunState(ctx context.Context, id string, from []string, to, message string) (bool, error) {
	return setRunState(ctx, s.db, id, from, to, message)
}

// FinishRun is SetRunState for the end of a run: it stores the final state
// and releases the locks of the run in one transaction, so a run never ends
// with its locks held, nor loses them before its end is stored. Locks that are
// marked as kept (KeepLocks) stay, and those of the targets in keep are marked
// in the same transaction. When the run was not in an expected state, nothing
// changes and it returns false.
func (s *Store) FinishRun(ctx context.Context, id string, from []string, to, message string, keep ...string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if ok, err := setRunState(ctx, tx, id, from, to, message); err != nil || !ok {
		return false, err
	}
	if err := releaseLocks(ctx, tx, id, keep); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// execer is the part of sql.DB and sql.Tx that a write needs.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func setRunState(ctx context.Context, db execer, id string, from []string, to, message string) (bool, error) {
	q := `UPDATE runs SET state = ?, message = ?`
	args := []any{to, message}
	switch {
	case to == StateRunning:
		q += `, started_at = ?`
		args = append(args, ts(now()))
	case Final(to):
		q += `, finished_at = ?`
		args = append(args, ts(now()))
	}
	q += ` WHERE id = ? AND state IN (?` + strings.Repeat(",?", len(from)-1) + `)`
	args = append(args, id)
	for _, f := range from {
		args = append(args, f)
	}
	res, err := db.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// StartRun moves a queued run to running. With a savedID (the run is of a
// saved action) it does so only while that action is still active, in the
// same statement: a check that comes before the update leaves a window in
// which the action can be disabled or deleted and the run starts anyway. It
// returns false when the run was not queued or the saved action is not
// active (the caller looks again to tell the two apart).
func (s *Store) StartRun(ctx context.Context, id, savedID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET state = ?, message = '', started_at = ?
		WHERE id = ? AND state = ?
		AND (? = '' OR EXISTS (SELECT 1 FROM saved_actions WHERE id = ? AND state = ?))`,
		StateRunning, ts(now()), id, StateQueued, savedID, savedID, SavedActive)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// SetDryRun stores the dry-run state and result of a run.
func (s *Store) SetDryRun(ctx context.Context, id, state, result string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET dry_run_state = ?, dry_run_result = ? WHERE id = ?`, state, result, id)
	return err
}

// StartDryRun sets the dry run of a run to running, if the run waits for its
// approval and no dry run is running. The conditions are part of the update:
// of several starts only one succeeds, and none does after the approval (see
// ApproveVote). It returns false when the conditions were not met.
func (s *Store) StartDryRun(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET dry_run_state = 'running', dry_run_result = ''
		WHERE id = ? AND state = ? AND dry_run_state != 'running'`, id, StatePendingApproval)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// FailPendingDryRuns ends the dry runs of all runs that wait for their
// approval as failed, with result, and lets their work directories be removed
// at cleanup. It is for the start of the service, when no dry run can be
// running; the runs keep their state.
func (s *Store) FailPendingDryRuns(ctx context.Context, result string, cleanup time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET dry_run_state = 'failed', dry_run_result = ?, workdir_cleanup_at = ? WHERE state = ? AND dry_run_state = 'running'`,
		result, ts(cleanup), StatePendingApproval)
	return err
}

// SetWorkdirCleanup records when a kept work directory may be removed.
func (s *Store) SetWorkdirCleanup(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET workdir_cleanup_at = ? WHERE id = ?`, ts(at), id)
	return err
}

// RunsWithWorkdirDue returns runs whose kept work directory is due for removal.
// Runs that are working (also a dry run) are left out: they may have an older
// cleanup time, which applies once they are idle.
func (s *Store) RunsWithWorkdirDue(ctx context.Context, at time.Time) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runCols+` FROM runs WHERE workdir_cleanup_at != '' AND workdir_cleanup_at <= ?
		AND state NOT IN (?, ?, ?, ?) AND dry_run_state != 'running'`,
		ts(at), StateDryRun, StateRunning, StateReverting, StateRestarting)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpdatePart writes the mutable fields of a run part.
func (s *Store) UpdatePart(ctx context.Context, runID string, p *RunPart) error {
	var exit, passed any
	if p.ExitCode != nil {
		exit = *p.ExitCode
	}
	if p.TestPassed != nil {
		passed = b2i(*p.TestPassed)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE run_parts SET category = ?, state = ?, exit_code = ?, test_passed = ?, test_attempts = ?,
		reverted = ?, message = ?, sandbox = ?, started_at = ?, finished_at = ? WHERE run_id = ? AND idx = ?`,
		p.Category, p.State, exit, passed, p.TestAttempts, b2i(p.Reverted), p.Message, p.Sandbox, ts(p.StartedAt), ts(p.FinishedAt), runID, p.Idx)
	return err
}

// ---- approvals ----

const approvalCols = `id, run_id, state, binding_hash, confirmed_categories, backup_enabled, double_confirmed_at, decided_by, decided_at, deny_reason, expires_at, created_at, hold_until, released_at, reviews_asked_at,
(SELECT COUNT(*) FROM approval_votes v WHERE v.approval_id = approvals.id AND v.decision = 'approve'
 AND (approvals.state != 'pending' OR ` + voterActive + `))`

func scanApproval(r interface{ Scan(...any) error }) (*Approval, error) {
	var a Approval
	var cats, dbl, decided, expires, created, hold, released, asked string
	var backup int
	err := r.Scan(&a.ID, &a.RunID, &a.State, &a.BindingHash, &cats, &backup, &dbl, &a.DecidedBy, &decided, &a.Comment, &expires, &created, &hold, &released, &asked, &a.Given)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(cats), &a.ConfirmedCategories)
	if a.State != "approved" {
		a.DenyReason = a.Comment
	}
	a.BackupEnabled = backup == 1
	a.DoubleConfirmedAt, a.DecidedAt, a.ExpiresAt, a.CreatedAt = pt(dbl), pt(decided), pt(expires), pt(created)
	a.HoldUntil, a.ReleasedAt, a.ReviewsAskedAt = pt(hold), pt(released), pt(asked)
	return &a, nil
}

// GetApproval returns an approval by ID.
func (s *Store) GetApproval(ctx context.Context, id string) (*Approval, error) {
	a, err := scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	return s.withVotes(ctx, a)
}

// ApprovalByRun returns the approval of a run.
func (s *Store) ApprovalByRun(ctx context.Context, runID string) (*Approval, error) {
	a, err := scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE run_id = ?`, runID))
	if err != nil {
		return nil, err
	}
	return s.withVotes(ctx, a)
}

// PendingApprovals lists open approvals, oldest first.
func (s *Store) PendingApprovals(ctx context.Context) ([]*Approval, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE state = 'pending' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Held reports whether the approval is held back from the approvers: it asked
// for reviews, the hold has not ended and nobody released it. A held approval
// is not in the inbox and sends no notification (SPEC 9.5).
func (a *Approval) Held() bool {
	return a.State == "pending" && a.Unannounced()
}

// Unannounced reports whether the approval was held and never released: the
// approvers were never told about it, whatever state it is in now.
func (a *Approval) Unannounced() bool {
	return !a.HoldUntil.IsZero() && a.ReleasedAt.IsZero()
}

// HeldApprovals lists the open approvals that are held, oldest first.
func (s *Store) HeldApprovals(ctx context.Context) ([]*Approval, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE state = 'pending' AND hold_until != '' AND released_at = '' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// MarkReviewsAsked records that all reviews of a held approval are asked, so
// that "every review is answered" can end its hold from now on. It does
// nothing when it was recorded before.
func (s *Store) MarkReviewsAsked(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE approvals SET reviews_asked_at = ? WHERE id = ? AND reviews_asked_at = ''`, ts(at), id)
	return err
}

// ReleaseHold ends the hold of an open approval. It reports whether this call
// did it: false when the approval was not held, was released before or is no
// longer open, so that of several callers at the same moment only one goes on
// to announce the approval.
func (s *Store) ReleaseHold(ctx context.Context, id string, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE approvals SET released_at = ? WHERE id = ? AND state = 'pending' AND hold_until != '' AND released_at = ''`, ts(at), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Approve records an approval and queues the run atomically. It fails if
// the approval is no longer pending or has expired. It is the decision of a
// single approver, without a vote row, and is only used by tests: the engine
// uses ApproveVote.
func (s *Store) Approve(ctx context.Context, a *Approval) error {
	_, err := s.ApproveVote(ctx, a, nil, 1)
	return err
}

// ErrDryRunRunning is returned by ApproveVote while a dry run of the run is
// running.
var ErrDryRunRunning = errors.New("a dry run is running, approve after it has ended")

// ApproveVote records the approving vote of voter and, when required
// different users have approved with the same binding hash (a.BindingHash),
// approves the approval and queues the run in the same transaction. It
// reports whether that happened; false means the vote was recorded and more
// are needed. A voter that is nil (tests) counts as the only approver and
// leaves no vote row.
//
// It fails with ErrAlreadyVoted when the user voted before, with
// ErrVoteMismatch when an earlier approval was given for a different decision
// (the binding hash differs), and when the approval is no longer pending or
// has expired. ErrDryRunRunning refuses every vote while a dry run of the run
// is running: the run could otherwise start next to it.
func (s *Store) ApproveVote(ctx context.Context, a *Approval, voter *Vote, required int) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	required = max(required, 1)
	t := now()
	var open int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approvals WHERE id = ? AND state = 'pending' AND expires_at > ?`, a.ID, ts(t)).Scan(&open); err != nil {
		return false, err
	}
	if open != 1 {
		return false, errors.New("approval is no longer pending")
	}
	var dryRuns int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE id = ? AND dry_run_state = 'running'`, a.RunID).Scan(&dryRuns); err != nil {
		return false, err
	}
	if dryRuns != 0 {
		return false, ErrDryRunRunning
	}
	decidedBy, given := a.DecidedBy, 1
	mergedComment := a.Comment
	if voter != nil && required > 1 {
		rows, err := tx.QueryContext(ctx, `SELECT user_id, username, binding_hash, comment, `+voterActive+` FROM approval_votes v WHERE approval_id = ? AND decision = 'approve' ORDER BY created_at, user_id`, a.ID)
		if err != nil {
			return false, err
		}
		var names, comments []string
		for rows.Next() {
			var uid, name, hash, comment string
			var counts bool
			if err := rows.Scan(&uid, &name, &hash, &comment, &counts); err != nil {
				rows.Close()
				return false, err
			}
			if uid == voter.UserID {
				rows.Close()
				return false, ErrAlreadyVoted
			}
			if !counts {
				continue // a vote of a user who is no longer an active approver
			}
			if hash != a.BindingHash {
				rows.Close()
				return false, ErrVoteMismatch
			}
			names = append(names, "user:"+name)
			comments = append(comments, comment)
		}
		if err := rows.Close(); err != nil {
			return false, err
		}
		names = append(names, "user:"+voter.Username)
		comments = append(comments, voter.Comment)
		decidedBy = strings.Join(names, ",")
		// The comment of the approval is what the requester reads: with
		// several approvers it holds the comment of every vote, not only the
		// last one.
		mergedComment = MergeVoteComments(names, comments)
	}
	if voter != nil {
		// A user can never vote twice: the primary key is the second line of
		// defence behind the check above (and the only one for required 1).
		_, err := tx.ExecContext(ctx, `INSERT INTO approval_votes (approval_id, user_id, username, decision, binding_hash, confirmed_categories, backup_enabled, comment, created_at)
			VALUES (?, ?, ?, 'approve', ?, ?, ?, ?, ?)`,
			a.ID, voter.UserID, voter.Username, a.BindingHash, jsonText(a.ConfirmedCategories), b2i(a.BackupEnabled), voter.Comment, ts(t))
		if err != nil {
			if isUnique(err) {
				return false, ErrAlreadyVoted
			}
			return false, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_votes v WHERE approval_id = ? AND decision = 'approve' AND `+voterActive, a.ID).Scan(&given); err != nil {
			return false, err
		}
		if given < required {
			a.Given = given
			return false, tx.Commit()
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE approvals SET state = 'approved', binding_hash = ?, confirmed_categories = ?, backup_enabled = ?,
		double_confirmed_at = ?, decided_by = ?, decided_at = ?, deny_reason = ? WHERE id = ? AND state = 'pending' AND expires_at > ?`,
		a.BindingHash, jsonText(a.ConfirmedCategories), b2i(a.BackupEnabled), ts(a.DoubleConfirmedAt), decidedBy, ts(t), mergedComment, a.ID, ts(t))
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, errors.New("approval is no longer pending")
	}
	res, err = tx.ExecContext(ctx, `UPDATE runs SET state = ?, binding_hash = ?, backup_enabled = ? WHERE id = ? AND state = ?`,
		StateQueued, a.BindingHash, b2i(a.BackupEnabled), a.RunID, StatePendingApproval)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, errors.New("run is not waiting for approval")
	}
	for partID, cat := range a.ConfirmedCategories {
		if _, err := tx.ExecContext(ctx, `UPDATE run_parts SET category = ? WHERE run_id = ? AND part_id = ?`, cat, a.RunID, partID); err != nil {
			return false, err
		}
	}
	// The category of the run is the strictest one of its parts as the
	// approver confirmed them, which may differ from the proposed one.
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET category = COALESCE((SELECT CASE MAX(CASE category WHEN 'irreversible' THEN 2 WHEN 'reversible' THEN 1 ELSE 0 END)
		WHEN 2 THEN 'irreversible' WHEN 1 THEN 'reversible' ELSE 'safe' END FROM run_parts WHERE run_id = ?), category) WHERE id = ?`, a.RunID, a.RunID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	a.State, a.DecidedAt, a.DecidedBy, a.Given, a.Comment = "approved", t, decidedBy, given, mergedComment
	return true, nil
}

// CloseApproval ends a pending approval (denied, expired or cancelled) and
// moves the run to runState.
func (s *Store) CloseApproval(ctx context.Context, id, state, by, reason, runState, message string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := now()
	var runID string
	if err := tx.QueryRowContext(ctx, `SELECT run_id FROM approvals WHERE id = ? AND state = 'pending'`, id).Scan(&runID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("approval is no longer pending")
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE approvals SET state = ?, decided_by = ?, decided_at = ?, deny_reason = ? WHERE id = ?`, state, by, ts(t), reason, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET state = ?, message = ?, finished_at = ? WHERE id = ? AND state IN (?, ?)`,
		runState, message, ts(t), runID, StatePendingApproval, StateDryRun); err != nil {
		return err
	}
	return tx.Commit()
}

// ExpiredApprovals returns pending approvals whose deadline has passed.
func (s *Store) ExpiredApprovals(ctx context.Context, at time.Time) ([]*Approval, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE state = 'pending' AND expires_at <= ?`, ts(at))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---- locks ----

// TryLock takes every target for runID in one transaction. If any target
// is held by another run, nothing is taken and the holder is returned.
func (s *Store) TryLock(ctx context.Context, runID string, targets []string) (holder string, err error) {
	ts0 := append([]string(nil), targets...)
	sort.Strings(ts0)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	for _, t := range ts0 {
		var other string
		err := tx.QueryRowContext(ctx, `SELECT run_id FROM locks WHERE target = ?`, t).Scan(&other)
		if err == nil && other != runID {
			return other + " (" + t + ")", nil
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	for _, t := range ts0 {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO locks (target, run_id, acquired_at) VALUES (?, ?, ?)`, t, runID, ts(now())); err != nil {
			return "", err
		}
	}
	return "", tx.Commit()
}

// KeepLocks marks the locks of a run on targets as kept: a command may still
// run there, so only a person releases them (UnlockTargets). The mark stays
// when the same run takes its locks again (TryLock).
func (s *Store) KeepLocks(ctx context.Context, runID string, targets []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := keepLocks(ctx, tx, runID, targets); err != nil {
		return err
	}
	return tx.Commit()
}

func keepLocks(ctx context.Context, db execer, runID string, targets []string) error {
	for _, t := range targets {
		if _, err := db.ExecContext(ctx, `UPDATE locks SET kept = 1 WHERE run_id = ? AND target = ?`, runID, t); err != nil {
			return err
		}
	}
	return nil
}

// releaseLocks marks the locks on the targets in keep as kept and releases
// those of the run that are not marked.
func releaseLocks(ctx context.Context, db execer, runID string, keep []string) error {
	if err := keepLocks(ctx, db, runID, keep); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `DELETE FROM locks WHERE run_id = ? AND kept = 0`, runID)
	return err
}

// Unlock releases the locks of a run, except for those that are marked as kept
// and those of the targets in keep, which it marks.
func (s *Store) Unlock(ctx context.Context, runID string, keep ...string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := releaseLocks(ctx, tx, runID, keep); err != nil {
		return err
	}
	return tx.Commit()
}

// HasKeptLocks reports whether a run holds a lock that is marked as kept.
func (s *Store) HasKeptLocks(ctx context.Context, runID string) (bool, error) {
	var kept bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM locks WHERE run_id = ? AND kept = 1)`, runID).Scan(&kept)
	return kept, err
}

// UnlockTargets releases every lock of a run, also those that are marked as
// kept: it is for a person who has looked at the targets. It returns the
// targets that were locked, sorted. The list is empty when the run held none.
func (s *Store) UnlockTargets(ctx context.Context, runID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `DELETE FROM locks WHERE run_id = ? RETURNING target`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// LocksOf lists the targets locked by a run.
func (s *Store) LocksOf(ctx context.Context, runID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT target FROM locks WHERE run_id = ? ORDER BY target`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// MarkInterrupted marks runs that were running or reverting when the
// service stopped. Their locks are kept until a human releases them, and their
// work directories may be removed at cleanup.
func (s *Store) MarkInterrupted(ctx context.Context, cleanup time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM runs WHERE state IN (?, ?)`, StateRunning, StateReverting)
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
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := s.markInterrupted(ctx, id, cleanup); err != nil {
			return nil, fmt.Errorf("mark run %s interrupted: %w", id, err)
		}
	}
	return ids, nil
}

// markInterrupted stores state, parts and cleanup time of one run together: a
// failure leaves the run as it was, and the next start takes it up again.
func (s *Store) markInterrupted(ctx context.Context, id string, cleanup time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := setRunState(ctx, tx, id, []string{StateRunning, StateReverting}, StateInterrupted, "approk restarted while the run was active"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE run_parts SET message = 'interrupted', finished_at = ? WHERE run_id = ? AND state IN ('backup','running','testing','reverting')`, ts(now()), id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET workdir_cleanup_at = ? WHERE id = ?`, ts(cleanup), id); err != nil {
		return err
	}
	return tx.Commit()
}

// SetRestarting moves a running run to the state "restarting". The run waits
// until deadline for approk to come back.
func (s *Store) SetRestarting(ctx context.Context, id string, deadline time.Time, message string, keep ...string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := keepLocks(ctx, tx, id, keep); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE runs SET state = ?, message = ?, restart_deadline = ? WHERE id = ? AND state = ?`,
		StateRestarting, message, ts(deadline), id, StateRunning)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ResumeRun moves a restarting run back to running. Unlike SetRunState it
// keeps started_at: the run did not start again.
func (s *Store) ResumeRun(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET state = ?, message = '', restart_deadline = '' WHERE id = ? AND state = ?`,
		StateRunning, id, StateRestarting)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// RestartDeadline returns the time until which a restarting run waits.
func (s *Store) RestartDeadline(ctx context.Context, id string) (time.Time, error) {
	var d string
	if err := s.db.QueryRowContext(ctx, `SELECT restart_deadline FROM runs WHERE id = ?`, id).Scan(&d); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, ErrNotFound
		}
		return time.Time{}, err
	}
	return pt(d), nil
}

// MarkRestarting moves the runs that were running when the service stopped
// and whose active part restarts approk (state awaiting_restart) to
// "restarting", with the given deadline. It is for the runs that a graceful
// shutdown did not get to record. It returns their IDs.
func (s *Store) MarkRestarting(ctx context.Context, deadline time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM runs WHERE state = ? AND id IN (SELECT run_id FROM run_parts WHERE state = ?)`,
		StateRunning, PartAwaitingRestart)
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
	rows.Close()
	var marked []string
	for _, id := range ids {
		ok, err := s.SetRestarting(ctx, id, deadline, "approk stopped while the run restarts it; waiting for the restart")
		if err != nil {
			return nil, err
		}
		if ok {
			marked = append(marked, id)
		}
	}
	return marked, nil
}

// CountRunsInStates counts the runs in any of the given states.
func (s *Store) CountRunsInStates(ctx context.Context, states []string) (int, error) {
	if len(states) == 0 {
		return 0, nil
	}
	args := make([]any, len(states))
	for i, st := range states {
		args[i] = st
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE state IN (?`+strings.Repeat(",?", len(states)-1)+`)`, args...).Scan(&n)
	return n, err
}

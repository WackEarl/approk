// Package store persists users, clients, runs, approvals, locks and the
// audit log in SQLite (modernc.org/sqlite, no CGO).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite" // driver
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Store wraps the database.
type Store struct{ db *sql.DB }

var now = func() time.Time { return time.Now().UTC() }

func ts(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	// Fixed width so that string comparison in SQL orders correctly.
	return t.UTC().Format(timeFormat)
}

const timeFormat = "2006-01-02T15:04:05.000000000Z"

func pt(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// Open opens (and migrates) the database at path. Use ":memory:" in tests.
func Open(ctx context.Context, path string) (*Store, error) {
	// _txlock=immediate: a transaction that reads and then writes (DeleteUser
	// counts the admins before it deletes one) takes the write lock at BEGIN,
	// so two of them run one after the other instead of failing with
	// SQLITE_BUSY_SNAPSHOT.
	dsn := "file:" + path + "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
	if path == ":memory:" {
		dsn = "file::memory:?_txlock=immediate&_pragma=foreign_keys(1)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection serializes writes and keeps lock handling simple.
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db, migrationFS); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// OpenReadOnly opens the existing database at path for reading only: nothing
// is migrated and nothing can be written, not even by accident (the driver
// refuses). It is for a command that looks at a database that a running
// service may own; Backup makes a copy of it that can be opened and migrated
// with Open.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	return openRead(ctx, "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
}

// OpenImmutable is OpenReadOnly for a database that nobody has open: it takes
// no locks, ignores a -wal file and creates no -wal and -shm file. What it
// reads is only right when the file did not change meanwhile; the caller has
// to check that.
func OpenImmutable(ctx context.Context, path string) (*Store, error) {
	return openRead(ctx, "file:"+path+"?mode=ro&immutable=1")
}

func openRead(ctx context.Context, dsn string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Ping checks that the database is reachable.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Backup writes a consistent copy of the database to path (VACUUM INTO).
// The copy is created with mode 0600 (it holds password hashes and sealed
// secrets) and never replaces an existing file.
func (s *Store) Backup(ctx context.Context, path string) error {
	// VACUUM INTO accepts an empty file; creating it first fixes the mode
	// independently of the umask.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	f.Close()
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		os.Remove(path)
		return err
	}
	return os.Chmod(path, 0o600)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- users and sessions ----

// User is a human with a web login.
type User struct {
	ID           string    `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	Disabled     bool      `json:"disabled"`
	Deleted      bool      `json:"-"`
	TOTPEnabled  bool      `json:"totp_enabled"`
	CreatedAt    time.Time `json:"created_at"`
}

const userCols = `id, username, password_hash, role, disabled, created_at`

// userSelect adds columns that are not set on insert.
const userSelect = userCols + `, totp_enabled, deleted`

func scanUser(r interface{ Scan(...any) error }) (*User, error) {
	var u User
	var created string
	var disabled, totp, deleted int
	if err := r.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &disabled, &created, &totp, &deleted); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.Disabled, u.CreatedAt, u.TOTPEnabled, u.Deleted = disabled == 1, pt(created), totp == 1, deleted == 1
	return &u, nil
}

// CreateUser inserts a user.
func (s *Store) CreateUser(ctx context.Context, u *User) error {
	u.CreatedAt = now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO users (`+userCols+`) VALUES (?, ?, ?, ?, ?, ?)`,
		u.ID, u.Username, u.PasswordHash, u.Role, b2i(u.Disabled), ts(u.CreatedAt))
	return err
}

// UserByName returns a user by username.
func (s *Store) UserByName(ctx context.Context, name string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userSelect+` FROM users WHERE username = ?`, name))
}

// UserByID returns a user by ID.
func (s *Store) UserByID(ctx context.Context, id string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userSelect+` FROM users WHERE id = ?`, id))
}

// Users lists all users.
func (s *Store) Users(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userSelect+` FROM users WHERE deleted = 0 ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountUsers returns the number of users.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// SetPassword replaces a password hash and ends all sessions of the user.
func (s *Store) SetPassword(ctx context.Context, id, hash string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, id)
	return err
}

// SetUserDisabled enables or disables a user; disabling ends its sessions.
func (s *Store) SetUserDisabled(ctx context.Context, id string, disabled bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET disabled = ? WHERE id = ?`, b2i(disabled), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if disabled {
		_, err = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, id)
	}
	return err
}

// Session is a web login session.
type Session struct {
	TokenHash string
	UserID    string
	CSRF      string
	ExpiresAt time.Time
}

// CreateSession stores a session.
func (s *Store) CreateSession(ctx context.Context, se *Session) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, csrf, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
		se.TokenHash, se.UserID, se.CSRF, ts(now()), ts(se.ExpiresAt))
	return err
}

// StartSession stores a session and keeps at most limit sessions of its user:
// the expired ones go first, then the oldest of the valid ones, so the new
// session always stays. Insert and cleanup are one transaction, so parallel
// logins of one user cannot all see room that is not there. It returns how
// many valid sessions it ended. A limit below 1 keeps no limit.
func (s *Store) StartSession(ctx context.Context, se *Session, limit int) (ended int64, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	t := now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, csrf, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
		se.TokenHash, se.UserID, se.CSRF, ts(t), ts(se.ExpiresAt)); err != nil {
		return 0, err
	}
	if limit > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND expires_at < ?`, se.UserID, ts(t)); err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash NOT IN (
			SELECT token_hash FROM sessions WHERE user_id = ? ORDER BY created_at DESC, rowid DESC LIMIT ?)`,
			se.UserID, se.UserID, limit)
		if err != nil {
			return 0, err
		}
		if ended, err = res.RowsAffected(); err != nil {
			return 0, err
		}
	}
	return ended, tx.Commit()
}

// SessionByHash returns a valid session and its (enabled) user.
func (s *Store) SessionByHash(ctx context.Context, hash string) (*Session, *User, error) {
	var se Session
	var exp string
	err := s.db.QueryRowContext(ctx, `SELECT token_hash, user_id, csrf, expires_at FROM sessions WHERE token_hash = ?`, hash).
		Scan(&se.TokenHash, &se.UserID, &se.CSRF, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	} else if err != nil {
		return nil, nil, err
	}
	se.ExpiresAt = pt(exp)
	if now().After(se.ExpiresAt) {
		return nil, nil, ErrNotFound
	}
	u, err := s.UserByID(ctx, se.UserID)
	if err != nil || u.Disabled {
		return nil, nil, ErrNotFound
	}
	return &se, u, nil
}

// PurgeExpiredSessions deletes the sessions that expired before at. It
// returns the number of deleted sessions.
func (s *Store) PurgeExpiredSessions(ctx context.Context, at time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, ts(at))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteSession removes a session.
func (s *Store) DeleteSession(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hash)
	return err
}

// ---- clients ----

// Permissions are the rights of an API client.
type Permissions struct {
	Actions       []string `json:"actions"`
	SubmitAdhoc   bool     `json:"submit_adhoc"`
	SubmitAction  bool     `json:"submit_action"`
	ShareDocument bool     `json:"share_document"`
	ReadAllRuns   bool     `json:"read_all_runs"`
	ReadAudit     bool     `json:"read_audit"`
	Cancel        bool     `json:"cancel"`
	// RequestRevert lets the client ask for the revert of a finished run of
	// an action it may use. The revert still needs its own approval.
	RequestRevert bool `json:"request_revert"`
	// Review lets the client answer review requests: it sees the code of the
	// runs it is asked about and says ok or failed. A review is only a hint
	// for the approver; the client still cannot approve anything.
	Review bool `json:"review"`
	// AskDecision lets the client ask a person a question with a few options
	// (a decision) and read the answer. It cannot answer one.
	AskDecision bool `json:"ask_decision"`
	// ReadAllDecisions lets the client read the decisions of all clients,
	// with the comment of the answer. It is off unless an admin gives it:
	// questions and comments can be private. It only reads.
	ReadAllDecisions bool `json:"read_all_decisions"`
}

// Client is a bot, script or service with an API token.
type Client struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	TokenPrefix string      `json:"token_prefix"`
	TokenHash   string      `json:"-"`
	Permissions Permissions `json:"permissions"`
	CreatedAt   time.Time   `json:"created_at"`
	LastUsedAt  time.Time   `json:"last_used_at"`
	RevokedAt   time.Time   `json:"revoked_at"`
	CallbackURL string      `json:"callback_url,omitempty"`
}

const clientCols = `id, name, token_prefix, token_hash, permissions, created_at, last_used_at, revoked_at, callback_url`

func scanClient(r interface{ Scan(...any) error }) (*Client, error) {
	var c Client
	var perms, created, used, revoked string
	if err := r.Scan(&c.ID, &c.Name, &c.TokenPrefix, &c.TokenHash, &perms, &created, &used, &revoked, &c.CallbackURL); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := json.Unmarshal([]byte(perms), &c.Permissions); err != nil {
		return nil, err
	}
	c.CreatedAt, c.LastUsedAt, c.RevokedAt = pt(created), pt(used), pt(revoked)
	return &c, nil
}

// CreateClient inserts a client.
func (s *Store) CreateClient(ctx context.Context, c *Client) error {
	c.CreatedAt = now()
	perms, _ := json.Marshal(c.Permissions)
	_, err := s.db.ExecContext(ctx, `INSERT INTO clients (id, name, token_prefix, token_hash, permissions, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		c.ID, c.Name, c.TokenPrefix, c.TokenHash, string(perms), ts(c.CreatedAt))
	return err
}

// ClientByPrefix returns a client by token prefix.
func (s *Store) ClientByPrefix(ctx context.Context, prefix string) (*Client, error) {
	return scanClient(s.db.QueryRowContext(ctx, `SELECT `+clientCols+` FROM clients WHERE token_prefix = ?`, prefix))
}

// ClientByID returns a client by ID.
func (s *Store) ClientByID(ctx context.Context, id string) (*Client, error) {
	return scanClient(s.db.QueryRowContext(ctx, `SELECT `+clientCols+` FROM clients WHERE id = ?`, id))
}

// Clients lists all clients.
func (s *Store) Clients(ctx context.Context) ([]*Client, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+clientCols+` FROM clients ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Client
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateClientToken replaces the token (rotation).
func (s *Store) UpdateClientToken(ctx context.Context, id, prefix, hash string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE clients SET token_prefix = ?, token_hash = ? WHERE id = ? AND revoked_at = ''`, prefix, hash, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ErrClientRevoked is returned when the rights of a revoked client are to
// be changed: a revocation is final.
var ErrClientRevoked = errors.New("client is revoked")

// ChangeClientPermissions changes the rights of a client that is not
// revoked. It reads the rights, lets mutate change them and writes them back
// in one transaction, so two changes of different rights at the same time
// both stay (the database takes the write lock when the transaction starts).
// It returns the rights before and after. Nothing is written when mutate
// fails or changes nothing. ErrNotFound is an unknown client, ErrClientRevoked
// a revoked one. Token, callback, name and dates are not touched.
func (s *Store) ChangeClientPermissions(ctx context.Context, id string, mutate func(*Permissions) error) (before, after Permissions, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return before, after, err
	}
	defer tx.Rollback()
	var raw, revoked string
	if err := tx.QueryRowContext(ctx, `SELECT permissions, revoked_at FROM clients WHERE id = ?`, id).Scan(&raw, &revoked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return before, after, ErrNotFound
		}
		return before, after, err
	}
	if revoked != "" {
		return before, after, ErrClientRevoked
	}
	if err := json.Unmarshal([]byte(raw), &before); err != nil {
		return before, after, err
	}
	after = before
	after.Actions = slices.Clone(before.Actions)
	if err := mutate(&after); err != nil {
		return before, before, err
	}
	if reflect.DeepEqual(normPerms(before), normPerms(after)) {
		return before, after, nil
	}
	b, err := json.Marshal(after)
	if err != nil {
		return before, before, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE clients SET permissions = ? WHERE id = ?`, string(b), id); err != nil {
		return before, before, err
	}
	if err := tx.Commit(); err != nil {
		return before, before, err
	}
	return before, after, nil
}

// normPerms makes a nil and an empty list of actions equal.
func normPerms(p Permissions) Permissions {
	if len(p.Actions) == 0 {
		p.Actions = nil
	}
	return p
}

// RevokeClient revokes a client's token.
func (s *Store) RevokeClient(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE clients SET revoked_at = ? WHERE id = ? AND revoked_at = ''`, ts(now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchClient records the last use of a client.
func (s *Store) TouchClient(ctx context.Context, id string) {
	_, _ = s.db.ExecContext(ctx, `UPDATE clients SET last_used_at = ? WHERE id = ?`, ts(now()), id)
}

// ---- audit ----

// AuditEntry is one audit line.
type AuditEntry struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	Actor    string    `json:"actor"`
	Event    string    `json:"event"`
	RunID    string    `json:"run_id,omitempty"`
	ActionID string    `json:"action_id,omitempty"`
	Details  string    `json:"details,omitempty"`
}

// Audit appends an audit entry. Errors are returned but callers usually
// only log them.
func (s *Store) Audit(ctx context.Context, actor, event, runID, actionID, details string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit (at, actor, event, run_id, action_id, details) VALUES (?, ?, ?, ?, ?, ?)`,
		ts(now()), actor, event, runID, actionID, details)
	return err
}

// AuditFilter narrows an audit search.
type AuditFilter struct {
	Query    string
	Actor    string
	Event    string
	RunID    string
	ActionID string
	From, To time.Time
	Limit    int
}

func like(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// SearchAudit returns matching entries, newest first.
func (s *Store) SearchAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error) {
	q, args := auditQuery(f)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at string
		if err := rows.Scan(&e.ID, &at, &e.Actor, &e.Event, &e.RunID, &e.ActionID, &e.Details); err != nil {
			return nil, err
		}
		e.At = pt(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// LatestAuditOf returns the newest audit entry of an action whose event is one
// of events, or nil when there is none.
func (s *Store) LatestAuditOf(ctx context.Context, actionID string, events ...string) (*AuditEntry, error) {
	if len(events) == 0 {
		return nil, nil
	}
	args := []any{actionID}
	for _, ev := range events {
		args = append(args, ev)
	}
	q := `SELECT id, at, actor, event, run_id, action_id, details FROM audit WHERE action_id = ? AND event IN (?` + strings.Repeat(",?", len(events)-1) + `) ORDER BY id DESC LIMIT 1`
	var e AuditEntry
	var at string
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&e.ID, &at, &e.Actor, &e.Event, &e.RunID, &e.ActionID, &e.Details)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.At = pt(at)
	return &e, nil
}

// PurgeAudit deletes entries older than before (retention).
func (s *Store) PurgeAudit(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM audit WHERE at < ?`, ts(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// auditQuery builds the query of SearchAudit.
func auditQuery(f AuditFilter) (string, []any) {
	q := `SELECT id, at, actor, event, run_id, action_id, details FROM audit WHERE 1=1`
	var args []any
	if f.Query != "" {
		q += ` AND (details LIKE ? ESCAPE '\' OR event LIKE ? ESCAPE '\' OR actor LIKE ? ESCAPE '\' OR action_id LIKE ? ESCAPE '\' OR run_id LIKE ? ESCAPE '\')`
		l := like(f.Query)
		args = append(args, l, l, l, l, l)
	}
	var exact []string
	for _, c := range [...]struct{ col, val string }{{"actor", f.Actor}, {"event", f.Event}, {"run_id", f.RunID}, {"action_id", f.ActionID}} {
		if c.val != "" {
			exact = append(exact, c.col+" = ?")
			args = append(args, c.val)
		}
	}
	if len(exact) > 0 {
		q += ` AND ` + strings.Join(exact, ` AND `)
	}
	if !f.From.IsZero() {
		q += ` AND at >= ?`
		args = append(args, ts(f.From))
	}
	if !f.To.IsZero() {
		q += ` AND at <= ?`
		args = append(args, ts(f.To))
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	q += fmt.Sprintf(` ORDER BY id DESC LIMIT %d`, f.Limit)
	return q, args
}

// Errors of DeleteUser.
var (
	ErrUserSelf  = errors.New("you cannot delete yourself")
	ErrLastAdmin = errors.New("the last active admin cannot be deleted")
)

// DeleteUser marks a user as deleted and ends everything that signs in as the
// user: sessions, TOTP and recovery codes, and the push subscriptions and
// settings. The row itself stays, so runs and approvals the user requested
// still show its name, and the username stays reserved. It refuses to delete
// the acting admin (actorID) and the last admin that can still sign in.
// Deleting an already deleted user is ErrNotFound.
func (s *Store) DeleteUser(ctx context.Context, id, actorID string) (*User, error) {
	if id == actorID {
		return nil, ErrUserSelf
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userSelect+` FROM users WHERE id = ? AND deleted = 0`, id))
	if err != nil {
		return nil, err
	}
	if err := checkLastAdmin(ctx, tx, u); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET deleted = 1, disabled = 1, password_hash = '!', totp_secret = '', totp_enabled = 0, totp_last_step = 0 WHERE id = ?`, id); err != nil {
		return nil, err
	}
	for _, q := range []string{
		`DELETE FROM sessions WHERE user_id = ?`,
		`DELETE FROM recovery_codes WHERE user_id = ?`,
		`DELETE FROM push_subscriptions WHERE user_id = ?`,
		`DELETE FROM push_prefs WHERE user_id = ?`,
		`DELETE FROM document_views WHERE user_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return u, nil
}

// CheckUserDeletable reports why the acting admin (actorID) may not delete
// the user id, without changing anything: for the confirmation page.
func (s *Store) CheckUserDeletable(ctx context.Context, id, actorID string) (*User, error) {
	if id == actorID {
		return nil, ErrUserSelf
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userSelect+` FROM users WHERE id = ? AND deleted = 0`, id))
	if err != nil {
		return nil, err
	}
	return u, checkLastAdmin(ctx, tx, u)
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// checkLastAdmin refuses the last admin that can still sign in.
func checkLastAdmin(ctx context.Context, q queryer, u *User) error {
	if u.Role == "admin" && !u.Disabled {
		var admins int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0 AND deleted = 0`).Scan(&admins); err != nil {
			return err
		}
		if admins <= 1 {
			return ErrLastAdmin
		}
	}
	return nil
}

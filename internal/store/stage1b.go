package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// ---- TOTP ----

// TOTPState is the second-factor state of a user.
type TOTPState struct {
	Sealed   string // sealed secret ("" = none)
	Enabled  bool
	LastStep int64
}

// UserTOTP returns the TOTP state of a user.
func (s *Store) UserTOTP(ctx context.Context, id string) (*TOTPState, error) {
	var t TOTPState
	var en int
	err := s.db.QueryRowContext(ctx, `SELECT totp_secret, totp_enabled, totp_last_step FROM users WHERE id = ?`, id).Scan(&t.Sealed, &en, &t.LastStep)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	t.Enabled = en == 1
	return &t, err
}

// SetTOTPPending stores a new, not yet confirmed secret.
func (s *Store) SetTOTPPending(ctx context.Context, id, sealed string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET totp_secret = ?, totp_enabled = 0, totp_last_step = 0 WHERE id = ? AND totp_enabled = 0`, sealed, id)
	return err
}

// EnableTOTP activates TOTP and replaces the recovery codes.
func (s *Store) EnableTOTP(ctx context.Context, id string, step int64, codeHashes []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET totp_enabled = 1, totp_last_step = ? WHERE id = ? AND totp_secret != '' AND totp_enabled = 0`, step, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, id); err != nil {
		return err
	}
	for _, h := range codeHashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, ?)`, id, h); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DisableTOTP removes the second factor and its recovery codes.
func (s *Store) DisableTOTP(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET totp_secret = '', totp_enabled = 0, totp_last_step = 0 WHERE id = ?`, id); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, id)
	return err
}

// AdvanceTOTPStep records a used time step. It fails when the step (or a
// later one) was used before, which blocks code replay.
func (s *Store) AdvanceTOTPStep(ctx context.Context, id string, step int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?`, step, id, step)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// UseRecoveryCode marks a recovery code as used. It returns false when the
// code is unknown or already used.
func (s *Store) UseRecoveryCode(ctx context.Context, userID, codeHash string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE recovery_codes SET used_at = ? WHERE user_id = ? AND code_hash = ? AND used_at = ''`, ts(now()), userID, codeHash)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// RecoveryCodesLeft counts unused recovery codes.
func (s *Store) RecoveryCodesLeft(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM recovery_codes WHERE user_id = ? AND used_at = ''`, userID).Scan(&n)
	return n, err
}

// ---- callbacks ----

// SetClientCallback sets (or clears with "") the callback URL and its sealed secret.
func (s *Store) SetClientCallback(ctx context.Context, id, url, sealedSecret string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE clients SET callback_url = ?, callback_secret = ? WHERE id = ?`, url, sealedSecret, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ClientCallbackSecret returns the sealed callback secret of a client.
func (s *Store) ClientCallbackSecret(ctx context.Context, id string) (string, error) {
	var sec string
	err := s.db.QueryRowContext(ctx, `SELECT callback_secret FROM clients WHERE id = ?`, id).Scan(&sec)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return sec, err
}

// ---- documents ----

// DocFile is an attachment of a document (an image referenced from Markdown).
type DocFile struct {
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int    `json:"size"`
	// Sha256 is the hex hash of the stored bytes, Alt the alt text sent with
	// the attachment. Both are new in the JSON (no migration); files of older
	// documents have neither.
	Sha256 string `json:"sha256,omitempty"`
	Alt    string `json:"alt,omitempty"`
}

// Document is a read-only document shared by a client.
type Document struct {
	ID        string    `json:"id"`
	ClientID  string    `json:"client_id"`
	Title     string    `json:"title"`
	Format    string    `json:"format"`
	Mime      string    `json:"mime,omitempty"`
	Size      int       `json:"size"`
	Files     []DocFile `json:"files"`
	Path      string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
}

const docCols = `id, client_id, title, format, mime, size, files, path, created_at`

func scanDoc(r interface{ Scan(...any) error }) (*Document, error) {
	var d Document
	var files, created string
	if err := r.Scan(&d.ID, &d.ClientID, &d.Title, &d.Format, &d.Mime, &d.Size, &files, &d.Path, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := json.Unmarshal([]byte(files), &d.Files); err != nil {
		return nil, err
	}
	d.CreatedAt = pt(created)
	return &d, nil
}

// CreateDocument stores document metadata.
func (s *Store) CreateDocument(ctx context.Context, d *Document) error {
	d.CreatedAt = now()
	if d.Files == nil {
		d.Files = []DocFile{}
	}
	files, _ := json.Marshal(d.Files)
	_, err := s.db.ExecContext(ctx, `INSERT INTO documents (`+docCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.ClientID, d.Title, d.Format, d.Mime, d.Size, string(files), d.Path, ts(d.CreatedAt))
	return err
}

// DocumentByID returns a document.
func (s *Store) DocumentByID(ctx context.Context, id string) (*Document, error) {
	return scanDoc(s.db.QueryRowContext(ctx, `SELECT `+docCols+` FROM documents WHERE id = ?`, id))
}

func (s *Store) queryDocs(ctx context.Context, q string, args ...any) ([]*Document, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Document
	for rows.Next() {
		d, err := scanDoc(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Documents lists documents, newest first.
func (s *Store) Documents(ctx context.Context, limit int) ([]*Document, error) {
	return s.queryDocs(ctx, `SELECT `+docCols+` FROM documents ORDER BY created_at DESC LIMIT ?`, limit)
}

// DocumentsBefore lists documents created before t (retention).
func (s *Store) DocumentsBefore(ctx context.Context, t time.Time) ([]*Document, error) {
	return s.queryDocs(ctx, `SELECT `+docCols+` FROM documents WHERE created_at < ?`, ts(t))
}

// RemoveDocument removes the metadata of an expired document and the record
// of who opened it.
func (s *Store) RemoveDocument(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM document_views WHERE document_id = ?`, `DELETE FROM documents WHERE id = ?`} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

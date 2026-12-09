package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/WackEarl/approk/internal/ulid"
)

// MaxPushSubscriptions is how many devices one user can register.
const MaxPushSubscriptions = 10

// ErrTooManyDevices is returned when a user has reached MaxPushSubscriptions.
var ErrTooManyDevices = errors.New("too many devices registered for notifications")

// ErrEndpointInUse is returned when a subscription endpoint already belongs
// to another user.
var ErrEndpointInUse = errors.New("the push endpoint is registered for another account")

// PushSubscription is a browser's Web Push subscription of a user.
type PushSubscription struct {
	ID            string
	UserID        string
	Endpoint      string
	P256dh        string
	Auth          string
	Label         string
	CreatedAt     time.Time
	LastSuccessAt time.Time
}

// PushPrefs says which run events besides new approvals notify a user.
type PushPrefs struct {
	OnHalted bool
	OnFailed bool
}

const pushCols = `id, user_id, endpoint, p256dh, auth, label, created_at, last_success_at`

func scanPush(r interface{ Scan(...any) error }) (*PushSubscription, error) {
	var p PushSubscription
	var created, last string
	if err := r.Scan(&p.ID, &p.UserID, &p.Endpoint, &p.P256dh, &p.Auth, &p.Label, &created, &last); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	p.CreatedAt = pt(created)
	p.LastSuccessAt = pt(last)
	return &p, nil
}

// SavePushSubscription stores a subscription for a user. An endpoint
// identifies one browser profile: when another user subscribed it before,
// it moves to this user (so notifications never go to the previous user),
// and the keys are replaced. It returns the subscription, and whether it
// already belonged to this user.
func (s *Store) SavePushSubscription(ctx context.Context, userID, endpoint, p256dh, auth, label string) (*PushSubscription, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	old, err := scanPush(tx.QueryRowContext(ctx, `SELECT `+pushCols+` FROM push_subscriptions WHERE endpoint = ?`, endpoint))
	switch {
	case err == nil:
		same := old.UserID == userID
		if !same {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions WHERE user_id = ?`, userID).Scan(&n); err != nil {
				return nil, false, err
			}
			if n >= MaxPushSubscriptions {
				return nil, false, ErrTooManyDevices
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE push_subscriptions SET user_id = ?, p256dh = ?, auth = ?, label = ? WHERE id = ?`,
			userID, p256dh, auth, label, old.ID); err != nil {
			return nil, false, err
		}
		old.UserID, old.P256dh, old.Auth, old.Label = userID, p256dh, auth, label
		return old, same, tx.Commit()
	case !errors.Is(err, ErrNotFound):
		return nil, false, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions WHERE user_id = ?`, userID).Scan(&n); err != nil {
		return nil, false, err
	}
	if n >= MaxPushSubscriptions {
		return nil, false, ErrTooManyDevices
	}
	p := &PushSubscription{ID: ulid.New(), UserID: userID, Endpoint: endpoint, P256dh: p256dh, Auth: auth, Label: label, CreatedAt: now()}
	if _, err := tx.ExecContext(ctx, `INSERT INTO push_subscriptions (`+pushCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, '')`,
		p.ID, userID, endpoint, p256dh, auth, label, ts(p.CreatedAt)); err != nil {
		return nil, false, err
	}
	return p, false, tx.Commit()
}

// PushSubscriptions lists the devices of a user, oldest first.
func (s *Store) PushSubscriptions(ctx context.Context, userID string) ([]*PushSubscription, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pushCols+` FROM push_subscriptions WHERE user_id = ? ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*PushSubscription
	for rows.Next() {
		p, err := scanPush(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PushSubscriptionByEndpoint returns the subscription of a user for an
// endpoint, or ErrNotFound.
func (s *Store) PushSubscriptionByEndpoint(ctx context.Context, userID, endpoint string) (*PushSubscription, error) {
	return scanPush(s.db.QueryRowContext(ctx, `SELECT `+pushCols+` FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`, userID, endpoint))
}

// PushSubscriptionByID returns a subscription of a user, or ErrNotFound.
func (s *Store) PushSubscriptionByID(ctx context.Context, userID, id string) (*PushSubscription, error) {
	return scanPush(s.db.QueryRowContext(ctx, `SELECT `+pushCols+` FROM push_subscriptions WHERE user_id = ? AND id = ?`, userID, id))
}

// DeletePushSubscription removes a subscription by ID and reports whether
// it existed. userID "" matches every user (used for dead endpoints).
func (s *Store) DeletePushSubscription(ctx context.Context, userID, id string) (bool, error) {
	q, args := `DELETE FROM push_subscriptions WHERE id = ?`, []any{id}
	if userID != "" {
		q, args = q+` AND user_id = ?`, append(args, userID)
	}
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DeleteGonePushSubscription removes a device because the push service said
// that its endpoint is gone. It matches the endpoint that was asked as well
// as the ID: when the browser has replaced the subscription since (the
// entry now holds a new endpoint), the entry stays. It reports whether a
// device was removed.
func (s *Store) DeleteGonePushSubscription(ctx context.Context, id, endpoint string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE id = ? AND endpoint = ?`, id, endpoint)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// TouchPushSubscription records a successful delivery.
func (s *Store) TouchPushSubscription(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE push_subscriptions SET last_success_at = ? WHERE id = ?`, ts(now()), id)
	return err
}

// PushPrefsOf returns the notification choices of a user (all off by default).
func (s *Store) PushPrefsOf(ctx context.Context, userID string) (PushPrefs, error) {
	var p PushPrefs
	var h, f int
	err := s.db.QueryRowContext(ctx, `SELECT on_halted, on_failed FROM push_prefs WHERE user_id = ?`, userID).Scan(&h, &f)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	return PushPrefs{OnHalted: h == 1, OnFailed: f == 1}, err
}

// SetPushPrefs stores the notification choices of a user.
func (s *Store) SetPushPrefs(ctx context.Context, userID string, p PushPrefs) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO push_prefs (user_id, on_halted, on_failed) VALUES (?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET on_halted = excluded.on_halted, on_failed = excluded.on_failed`,
		userID, b2i(p.OnHalted), b2i(p.OnFailed))
	return err
}

// PushTarget is a device that should get a notification, with the choices
// of its user.
type PushTarget struct {
	Sub   *PushSubscription
	Prefs PushPrefs
}

// PushTargets lists the devices of all enabled users who may approve
// (admins and approvers).
func (s *Store) PushTargets(ctx context.Context) ([]PushTarget, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, p.user_id, p.endpoint, p.p256dh, p.auth, p.label, p.created_at, p.last_success_at,
			COALESCE(f.on_halted, 0), COALESCE(f.on_failed, 0)
		FROM push_subscriptions p
		JOIN users u ON u.id = p.user_id AND u.disabled = 0 AND u.role IN ('admin', 'approver')
		LEFT JOIN push_prefs f ON f.user_id = p.user_id
		ORDER BY p.created_at, p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushTarget
	for rows.Next() {
		var p PushSubscription
		var created, last string
		var h, f int
		if err := rows.Scan(&p.ID, &p.UserID, &p.Endpoint, &p.P256dh, &p.Auth, &p.Label, &created, &last, &h, &f); err != nil {
			return nil, err
		}
		p.CreatedAt, p.LastSuccessAt = pt(created), pt(last)
		out = append(out, PushTarget{Sub: &p, Prefs: PushPrefs{OnHalted: h == 1, OnFailed: f == 1}})
	}
	return out, rows.Err()
}

// ReplacePushEndpoint swaps the endpoint and keys of one device of a user
// for the ones of a new subscription of the same browser (the browser
// replaced its subscription). The device keeps its ID, label and age. A
// device that already has the new endpoint (a second registration of it)
// is merged into this one. It returns ErrNotFound when the user has no
// device with the old endpoint, for example because the user removed it, and
// ErrEndpointInUse when the new endpoint belongs to another user: unlike
// SavePushSubscription, which a person triggers on purpose, this runs in the
// background and must never take over or delete the device of someone else.
func (s *Store) ReplacePushEndpoint(ctx context.Context, userID, oldEndpoint, endpoint, p256dh, auth string) (*PushSubscription, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	cur, err := scanPush(tx.QueryRowContext(ctx, `SELECT `+pushCols+` FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`, userID, oldEndpoint))
	if err != nil {
		return nil, err
	}
	if endpoint != oldEndpoint {
		var owner string
		switch err := tx.QueryRowContext(ctx, `SELECT user_id FROM push_subscriptions WHERE endpoint = ? AND id <> ?`, endpoint, cur.ID).Scan(&owner); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return nil, err
		case owner != userID:
			return nil, ErrEndpointInUse
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ? AND id <> ? AND user_id = ?`, endpoint, cur.ID, userID); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE push_subscriptions SET endpoint = ?, p256dh = ?, auth = ?, last_success_at = '' WHERE id = ?`,
		endpoint, p256dh, auth, cur.ID); err != nil {
		return nil, err
	}
	cur.Endpoint, cur.P256dh, cur.Auth, cur.LastSuccessAt = endpoint, p256dh, auth, time.Time{}
	return cur, tx.Commit()
}

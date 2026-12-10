package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func addUser(t *testing.T, s *Store, name, role string) *User {
	t.Helper()
	u := &User{ID: "id-" + name, Username: name, PasswordHash: "hash-" + name, Role: role}
	if err := s.CreateUser(t.Context(), u); err != nil {
		t.Fatal(err)
	}
	return u
}

func count(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestDeleteUser: a deleted user disappears from the user list, cannot sign
// in any more, loses sessions, recovery codes and push subscriptions, but
// its row stays so that history can still show its name.
func TestDeleteUser(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	addUser(t, s, "root", "admin")
	bob := addUser(t, s, "bob", "viewer")
	if err := s.CreateSession(ctx, &Session{TokenHash: "bob-session", UserID: bob.ID, CSRF: "c", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, 'r1')`,
		`INSERT INTO push_subscriptions (id, user_id, endpoint, p256dh, auth, created_at) VALUES ('p1', ?, 'https://push.example/1', 'k', 'a', '2026-01-01T00:00:00Z')`,
		`INSERT INTO push_prefs (user_id) VALUES (?)`,
	} {
		if _, err := s.db.ExecContext(ctx, q, bob.ID); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.DeleteUser(ctx, bob.ID, "id-root")
	if err != nil {
		t.Fatalf("DeleteUser(bob) = %v", err)
	}
	if got.Username != "bob" {
		t.Errorf("DeleteUser(bob) returned %q, want bob", got.Username)
	}
	users, err := s.Users(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		if u.ID == bob.ID {
			t.Errorf("Users() still lists the deleted user %q", u.Username)
		}
	}
	kept, err := s.UserByID(ctx, bob.ID)
	if err != nil {
		t.Fatalf("UserByID(deleted bob) = %v, want the kept row", err)
	}
	if !kept.Deleted || !kept.Disabled || kept.Username != "bob" {
		t.Errorf("kept row: deleted=%t disabled=%t username=%q, want true, true, bob", kept.Deleted, kept.Disabled, kept.Username)
	}
	if kept.PasswordHash != "!" {
		t.Errorf("kept row password hash = %q, want the locked hash", kept.PasswordHash)
	}
	for _, table := range []string{"sessions", "recovery_codes", "push_subscriptions", "push_prefs"} {
		if n := count(t, s, `SELECT COUNT(*) FROM `+table+` WHERE user_id = ?`, bob.ID); n != 0 {
			t.Errorf("%s of deleted bob: %d rows, want 0", table, n)
		}
	}
	if _, err := s.DeleteUser(ctx, bob.ID, "id-root"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteUser(already deleted) = %v, want ErrNotFound", err)
	}
}

// TestDeleteUserRules: nobody deletes their own account, the last admin that
// can still sign in stays, and the reserved test mode account stays.
func TestDeleteUserRules(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	root := addUser(t, s, "root", "admin")
	second := addUser(t, s, "second", "admin")
	tm := &User{ID: "id-tm", Username: "test-mode", PasswordHash: "!", Role: "admin", Disabled: true}
	if err := s.CreateUser(ctx, tm); err != nil {
		t.Fatal(err)
	}

	if _, err := s.DeleteUser(ctx, root.ID, root.ID); !errors.Is(err, ErrUserSelf) {
		t.Errorf("DeleteUser(self) = %v, want ErrUserSelf", err)
	}
	if _, err := s.CheckUserDeletable(ctx, root.ID, root.ID); !errors.Is(err, ErrUserSelf) {
		t.Errorf("CheckUserDeletable(self) = %v, want ErrUserSelf", err)
	}
	if _, err := s.DeleteUser(ctx, tm.ID, root.ID); !errors.Is(err, ErrTestModeUser) {
		t.Errorf("DeleteUser(test-mode) = %v, want ErrTestModeUser", err)
	}
	// root and second are active admins: second may go.
	if _, err := s.DeleteUser(ctx, second.ID, root.ID); err != nil {
		t.Errorf("DeleteUser(second admin) = %v, want nil", err)
	}
	// Now root is the last active admin (test-mode is disabled).
	other := addUser(t, s, "other", "approver")
	if _, err := s.DeleteUser(ctx, root.ID, other.ID); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("DeleteUser(last active admin) = %v, want ErrLastAdmin", err)
	}
	if _, err := s.CheckUserDeletable(ctx, root.ID, other.ID); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("CheckUserDeletable(last active admin) = %v, want ErrLastAdmin", err)
	}
	if u, err := s.UserByID(ctx, root.ID); err != nil || u.Deleted {
		t.Errorf("last admin after refused delete: %+v, %v; want kept", u, err)
	}
}

// TestDeleteUserConcurrentAdmins: two admins deleting each other at the same
// time leave one admin.
func TestDeleteUserConcurrentAdmins(t *testing.T) {
	s := open(t)
	a := addUser(t, s, "alice", "admin")
	b := addUser(t, s, "bob", "admin")
	start := make(chan struct{})
	errs := make(chan error, 2)
	go func() { <-start; _, err := s.DeleteUser(context.Background(), b.ID, a.ID); errs <- err }()
	go func() { <-start; _, err := s.DeleteUser(context.Background(), a.ID, b.ID); errs <- err }()
	close(start)
	ok := 0
	for range 2 {
		if err := <-errs; err == nil {
			ok++
		} else if !errors.Is(err, ErrLastAdmin) {
			t.Errorf("concurrent DeleteUser = %v, want nil or ErrLastAdmin", err)
		}
	}
	if ok != 1 {
		t.Errorf("%d of 2 concurrent deletes succeeded, want 1", ok)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0 AND deleted = 0`); n != 1 {
		t.Errorf("active admins left = %d, want 1", n)
	}
}

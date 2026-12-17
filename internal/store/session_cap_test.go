package store

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// sessionExists reports whether a valid session with that hash is stored.
func sessionExists(t *testing.T, s *Store, hash string) bool {
	t.Helper()
	_, _, err := s.SessionByHash(t.Context(), hash)
	return err == nil
}

// StartSession keeps at most limit sessions of one user: the oldest valid ones
// end, the new one stays, and the sessions of other users are not touched.
func TestStartSessionKeepsTheNewestSessionsOfAUser(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedUser(t, s, "u1", "alice", "approver")
	seedUser(t, s, "u2", "bob", "approver")
	base := time.Now().UTC()
	step := 0
	prev := now
	t.Cleanup(func() { now = prev })
	now = func() time.Time { step++; return base.Add(time.Duration(step) * time.Second) }
	start := func(user, hash string, limit int) int64 {
		t.Helper()
		ended, err := s.StartSession(ctx, &Session{TokenHash: hash, UserID: user, CSRF: "c", ExpiresAt: time.Now().Add(time.Hour)}, limit)
		if err != nil {
			t.Fatalf("StartSession(%s): %v", hash, err)
		}
		return ended
	}
	start("u2", "bob-1", 3)
	for i := 1; i <= 3; i++ {
		if n := start("u1", fmt.Sprintf("a%d", i), 3); n != 0 {
			t.Fatalf("session %d of 3 ended %d sessions, want 0", i, n)
		}
	}
	if n := start("u1", "a4", 3); n != 1 {
		t.Fatalf("the 4th session ended %d sessions, want 1", n)
	}
	for hash, want := range map[string]bool{"a1": false, "a2": true, "a3": true, "a4": true, "bob-1": true} {
		if got := sessionExists(t, s, hash); got != want {
			t.Errorf("session %s exists = %v, want %v", hash, got, want)
		}
	}
	// A lower limit ends several at once; the newest stays.
	if n := start("u1", "a5", 2); n != 2 {
		t.Errorf("limit 2 ended %d sessions, want 2", n)
	}
	if !sessionExists(t, s, "a5") || !sessionExists(t, s, "a4") || sessionExists(t, s, "a3") {
		t.Error("limit 2 did not keep the two newest sessions")
	}
	// No limit: nothing ends.
	if n := start("u1", "a6", 0); n != 0 || !sessionExists(t, s, "a4") {
		t.Errorf("limit 0 ended %d sessions, want none", n)
	}
}

// Expired sessions go before valid ones: a user whose old sessions ran out
// does not lose a valid one for them, and they are not counted as ended.
func TestStartSessionRemovesExpiredBeforeValidOnes(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedUser(t, s, "u1", "alice", "approver")
	seedUser(t, s, "u2", "bob", "approver")
	for hash, exp := range map[string]time.Duration{"old": -time.Hour, "older": -2 * time.Hour} {
		if err := s.CreateSession(ctx, &Session{TokenHash: hash, UserID: "u1", CSRF: "c", ExpiresAt: time.Now().Add(exp)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateSession(ctx, &Session{TokenHash: "valid", UserID: "u1", CSRF: "c", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, &Session{TokenHash: "bob-old", UserID: "u2", CSRF: "c", ExpiresAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	ended, err := s.StartSession(ctx, &Session{TokenHash: "new", UserID: "u1", CSRF: "c", ExpiresAt: time.Now().Add(time.Hour)}, 2)
	if err != nil || ended != 0 {
		t.Fatalf("StartSession = %d, %v; want no valid session ended", ended, err)
	}
	if !sessionExists(t, s, "valid") || !sessionExists(t, s, "new") {
		t.Error("a valid session was ended for expired ones")
	}
	// The expired sessions of u1 are gone, the one of u2 is not touched.
	if n, err := s.PurgeExpiredSessions(ctx, time.Now()); err != nil || n != 1 {
		t.Errorf("PurgeExpiredSessions = %d, %v; want only the expired session of the other user", n, err)
	}
}

// A failing insert (the hash exists) ends no session and leaves the store
// usable.
func TestStartSessionEndsNothingWhenTheInsertFails(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedUser(t, s, "u1", "alice", "approver")
	for _, h := range []string{"a1", "a2"} {
		if err := s.CreateSession(ctx, &Session{TokenHash: h, UserID: "u1", CSRF: "c", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.StartSession(ctx, &Session{TokenHash: "a1", UserID: "u1", CSRF: "c", ExpiresAt: time.Now().Add(time.Hour)}, 1)
	if err == nil {
		t.Fatal("StartSession with a used hash succeeded")
	}
	if !sessionExists(t, s, "a1") || !sessionExists(t, s, "a2") {
		t.Error("a failed StartSession ended a session")
	}
	if _, _, err := s.SessionByHash(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SessionByHash(missing) = %v, want ErrNotFound", err)
	}
}

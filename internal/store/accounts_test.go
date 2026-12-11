package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func seedUser(t *testing.T, s *Store, id, name, role string) {
	t.Helper()
	if err := s.CreateUser(t.Context(), &User{ID: id, Username: name, PasswordHash: "h-" + id, Role: role}); err != nil {
		t.Fatalf("CreateUser(%s): %v", name, err)
	}
}

func seedClient(t *testing.T, s *Store, id, name string) {
	t.Helper()
	c := &Client{ID: id, Name: name, TokenPrefix: "pre" + id, TokenHash: "hash", Permissions: Permissions{Actions: []string{"a"}}}
	if err := s.CreateClient(t.Context(), c); err != nil {
		t.Fatalf("CreateClient(%s): %v", name, err)
	}
}

func TestPing(t *testing.T) {
	s := open(t)
	if err := s.Ping(t.Context()); err != nil {
		t.Fatalf("Ping() = %v", err)
	}
	s.Close()
	if err := s.Ping(t.Context()); err == nil {
		t.Error("Ping() after Close() = nil, want an error")
	}
}

// A backup is a private, complete copy and never overwrites a file.
func TestBackupIsPrivateAndNeverOverwrites(t *testing.T) {
	s := open(t)
	seedUser(t, s, "u1", "alice", "admin")
	path := filepath.Join(t.TempDir(), "copy.db")
	if err := s.Backup(t.Context(), path); err != nil {
		t.Fatalf("Backup() = %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("backup mode = %v, want 0600", fi.Mode().Perm())
	}
	copyDB, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("Open(backup) = %v", err)
	}
	defer copyDB.Close()
	if _, err := copyDB.UserByName(t.Context(), "alice"); err != nil {
		t.Errorf("the backup lacks the user: %v", err)
	}
	if err := s.Backup(t.Context(), path); err == nil {
		t.Error("Backup() over an existing file = nil, want an error")
	}
	if b, _ := os.ReadFile(path); len(b) == 0 {
		t.Error("the failed second backup emptied the first one")
	}
	if err := s.Backup(t.Context(), filepath.Join(t.TempDir(), "no", "such", "dir.db")); err == nil {
		t.Error("Backup() into a missing directory = nil, want an error")
	}
}

func TestSetPasswordEndsSessions(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedUser(t, s, "u1", "alice", "admin")
	if err := s.CreateSession(ctx, &Session{TokenHash: "t1", UserID: "u1", CSRF: "c", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionByHash(ctx, "t1"); err != nil {
		t.Fatalf("SessionByHash() before the change = %v", err)
	}
	if err := s.SetPassword(ctx, "u1", "new-hash"); err != nil {
		t.Fatalf("SetPassword() = %v", err)
	}
	if u, _ := s.UserByID(ctx, "u1"); u.PasswordHash != "new-hash" {
		t.Errorf("password hash = %q, want new-hash", u.PasswordHash)
	}
	if _, _, err := s.SessionByHash(ctx, "t1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SessionByHash() after the password change = %v, want ErrNotFound", err)
	}
	if err := s.SetPassword(ctx, "nobody", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetPassword(unknown user) = %v, want ErrNotFound", err)
	}
}

func TestSessionsExpireAndAreRemoved(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedUser(t, s, "u1", "alice", "admin")
	for hash, exp := range map[string]time.Duration{"old": -2 * time.Hour, "recent": -time.Minute, "valid": time.Hour} {
		if err := s.CreateSession(ctx, &Session{TokenHash: hash, UserID: "u1", CSRF: "c", ExpiresAt: time.Now().Add(exp)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.SessionByHash(ctx, "old"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SessionByHash(expired) = %v, want ErrNotFound", err)
	}
	n, err := s.PurgeExpiredSessions(ctx, time.Now().Add(-30*time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("PurgeExpiredSessions(30 minutes ago) = %d, %v; want 1 (only the session older than that)", n, err)
	}
	if err := s.DeleteSession(ctx, "valid"); err != nil {
		t.Fatalf("DeleteSession() = %v", err)
	}
	if _, _, err := s.SessionByHash(ctx, "valid"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SessionByHash(deleted) = %v, want ErrNotFound", err)
	}
	// The remaining expired session goes with a later cut-off.
	if n, err := s.PurgeExpiredSessions(ctx, time.Now()); err != nil || n != 1 {
		t.Errorf("PurgeExpiredSessions(now) = %d, %v; want the other expired session", n, err)
	}
}

func TestDisablingAUserEndsSessionsAndBlocksNewOnes(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedUser(t, s, "u1", "alice", "approver")
	if err := s.CreateSession(ctx, &Session{TokenHash: "t1", UserID: "u1", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserDisabled(ctx, "u1", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionByHash(ctx, "t1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SessionByHash(disabled user) = %v, want ErrNotFound", err)
	}
	if err := s.SetUserDisabled(ctx, "u1", false); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.UserByID(ctx, "u1"); u.Disabled {
		t.Error("user is still disabled after enabling it")
	}
	if err := s.SetUserDisabled(ctx, "nobody", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetUserDisabled(unknown) = %v, want ErrNotFound", err)
	}
}

func TestClientLifecycle(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedClient(t, s, "c2", "zeta")
	seedClient(t, s, "c1", "alpha")
	list, err := s.Clients(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "alpha" || list[1].Name != "zeta" {
		t.Fatalf("Clients() = %v, %v; want alpha then zeta", list, err)
	}
	if err := s.UpdateClientPermissions(ctx, "c1", Permissions{Actions: []string{"x", "y"}, Cancel: true, RequestRevert: true}); err != nil {
		t.Fatalf("UpdateClientPermissions() = %v", err)
	}
	c, err := s.ClientByID(ctx, "c1")
	if err != nil || !c.Permissions.Cancel || !c.Permissions.RequestRevert || len(c.Permissions.Actions) != 2 {
		t.Fatalf("ClientByID() after the update = %+v, %v", c, err)
	}
	if err := s.UpdateClientPermissions(ctx, "nobody", Permissions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateClientPermissions(unknown) = %v, want ErrNotFound", err)
	}
	if !c.LastUsedAt.IsZero() {
		t.Fatalf("a new client has LastUsedAt %v", c.LastUsedAt)
	}
	s.TouchClient(ctx, "c1")
	if c, _ = s.ClientByID(ctx, "c1"); c.LastUsedAt.IsZero() {
		t.Error("TouchClient() did not record the use")
	}
	// Rotation keeps working until the client is revoked, then it is refused.
	if err := s.UpdateClientToken(ctx, "c1", "newpre", "newhash"); err != nil {
		t.Fatalf("UpdateClientToken() = %v", err)
	}
	if c, err = s.ClientByPrefix(ctx, "newpre"); err != nil || c.TokenHash != "newhash" {
		t.Fatalf("ClientByPrefix(new prefix) = %+v, %v", c, err)
	}
	if err := s.RevokeClient(ctx, "c1"); err != nil {
		t.Fatalf("RevokeClient() = %v", err)
	}
	if err := s.RevokeClient(ctx, "c1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("RevokeClient(twice) = %v, want ErrNotFound", err)
	}
	if err := s.UpdateClientToken(ctx, "c1", "again", "h"); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateClientToken(revoked) = %v, want ErrNotFound", err)
	}
	if c, _ = s.ClientByID(ctx, "c1"); c.RevokedAt.IsZero() {
		t.Error("revoked client has no RevokedAt")
	}
}

func TestClientCallback(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedClient(t, s, "c1", "bot")
	if err := s.SetClientCallback(ctx, "c1", "https://hook.example/cb", "sealed-secret"); err != nil {
		t.Fatalf("SetClientCallback() = %v", err)
	}
	if c, _ := s.ClientByID(ctx, "c1"); c.CallbackURL != "https://hook.example/cb" {
		t.Errorf("CallbackURL = %q", c.CallbackURL)
	}
	if sec, err := s.ClientCallbackSecret(ctx, "c1"); err != nil || sec != "sealed-secret" {
		t.Errorf("ClientCallbackSecret() = %q, %v", sec, err)
	}
	if err := s.SetClientCallback(ctx, "c1", "", ""); err != nil {
		t.Fatalf("clearing the callback: %v", err)
	}
	if sec, _ := s.ClientCallbackSecret(ctx, "c1"); sec != "" {
		t.Errorf("the secret survived clearing the callback: %q", sec)
	}
	if err := s.SetClientCallback(ctx, "nobody", "u", "s"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetClientCallback(unknown) = %v, want ErrNotFound", err)
	}
	if _, err := s.ClientCallbackSecret(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ClientCallbackSecret(unknown) = %v, want ErrNotFound", err)
	}
}

func TestTOTPLifecycle(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedUser(t, s, "u1", "alice", "admin")
	if st, err := s.UserTOTP(ctx, "u1"); err != nil || st.Enabled || st.Sealed != "" {
		t.Fatalf("UserTOTP(new user) = %+v, %v", st, err)
	}
	if _, err := s.UserTOTP(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
		t.Errorf("UserTOTP(unknown) = %v, want ErrNotFound", err)
	}
	// Enabling needs a pending secret first.
	if err := s.EnableTOTP(ctx, "u1", 5, []string{"h1"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("EnableTOTP(no pending secret) = %v, want ErrNotFound", err)
	}
	if err := s.SetTOTPPending(ctx, "u1", "sealed"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableTOTP(ctx, "u1", 5, []string{"h1", "h2", "h3"}); err != nil {
		t.Fatalf("EnableTOTP() = %v", err)
	}
	if st, _ := s.UserTOTP(ctx, "u1"); !st.Enabled || st.LastStep != 5 || st.Sealed != "sealed" {
		t.Errorf("UserTOTP() after enabling = %+v", st)
	}
	if u, _ := s.UserByID(ctx, "u1"); !u.TOTPEnabled {
		t.Error("User.TOTPEnabled is false after enabling")
	}
	// An active secret is not replaced by a new pending one.
	if err := s.SetTOTPPending(ctx, "u1", "other"); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.UserTOTP(ctx, "u1"); st.Sealed != "sealed" {
		t.Errorf("a pending secret replaced the active one: %q", st.Sealed)
	}

	// A time step is accepted once; the same or an older one is a replay.
	for _, tc := range []struct {
		step int64
		want bool
	}{{6, true}, {6, false}, {5, false}, {7, true}} {
		if got, err := s.AdvanceTOTPStep(ctx, "u1", tc.step); err != nil || got != tc.want {
			t.Errorf("AdvanceTOTPStep(%d) = %v, %v; want %v", tc.step, got, err, tc.want)
		}
	}

	// A recovery code works once.
	if n, _ := s.RecoveryCodesLeft(ctx, "u1"); n != 3 {
		t.Fatalf("RecoveryCodesLeft() = %d, want 3", n)
	}
	if ok, err := s.UseRecoveryCode(ctx, "u1", "h2"); err != nil || !ok {
		t.Fatalf("UseRecoveryCode(h2) = %v, %v", ok, err)
	}
	if ok, _ := s.UseRecoveryCode(ctx, "u1", "h2"); ok {
		t.Error("a recovery code worked twice")
	}
	if ok, _ := s.UseRecoveryCode(ctx, "u1", "unknown"); ok {
		t.Error("an unknown recovery code worked")
	}
	if n, _ := s.RecoveryCodesLeft(ctx, "u1"); n != 2 {
		t.Errorf("RecoveryCodesLeft() = %d, want 2", n)
	}

	if err := s.DisableTOTP(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.UserTOTP(ctx, "u1"); st.Enabled || st.Sealed != "" || st.LastStep != 0 {
		t.Errorf("UserTOTP() after disabling = %+v", st)
	}
	if n, _ := s.RecoveryCodesLeft(ctx, "u1"); n != 0 {
		t.Errorf("RecoveryCodesLeft() after disabling = %d, want 0", n)
	}
}

func TestDocuments(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedClient(t, s, "c1", "bot")
	if err := s.CreateDocument(ctx, &Document{ID: "d1", ClientID: "c1", Title: "first", Format: "markdown", Size: 10, Path: "/p/d1",
		Files: []DocFile{{Name: "a.png", Mime: "image/png", Size: 3}}}); err != nil {
		t.Fatalf("CreateDocument() = %v", err)
	}
	time.Sleep(2 * time.Millisecond) // created_at has nanosecond resolution; keep the order unambiguous
	if err := s.CreateDocument(ctx, &Document{ID: "d2", ClientID: "c1", Title: "second", Format: "text", Size: 1, Path: "/p/d2"}); err != nil {
		t.Fatal(err)
	}
	d, err := s.DocumentByID(ctx, "d1")
	if err != nil || d.Title != "first" || len(d.Files) != 1 || d.Files[0].Name != "a.png" || d.Path != "/p/d1" {
		t.Fatalf("DocumentByID(d1) = %+v, %v", d, err)
	}
	if d2, _ := s.DocumentByID(ctx, "d2"); d2.Files == nil || len(d2.Files) != 0 {
		t.Errorf("a document without files has Files = %#v, want an empty list", d2.Files)
	}
	if _, err := s.DocumentByID(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DocumentByID(unknown) = %v, want ErrNotFound", err)
	}
	list, err := s.Documents(ctx, 10)
	if err != nil || len(list) != 2 || list[0].ID != "d2" {
		t.Fatalf("Documents() = %v, %v; want the newest first", list, err)
	}
	if one, _ := s.Documents(ctx, 1); len(one) != 1 {
		t.Errorf("Documents(limit 1) returned %d", len(one))
	}
	old, err := s.DocumentsBefore(ctx, time.Now().Add(time.Hour))
	if err != nil || len(old) != 2 {
		t.Fatalf("DocumentsBefore(future) = %d, %v; want both", len(old), err)
	}
	if none, _ := s.DocumentsBefore(ctx, time.Now().Add(-time.Hour)); len(none) != 0 {
		t.Errorf("DocumentsBefore(past) = %d, want none", len(none))
	}
	if err := s.RemoveDocument(ctx, "d1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DocumentByID(ctx, "d1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DocumentByID(removed) = %v, want ErrNotFound", err)
	}
}

func TestCountRealUsersAndRuns(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	seedUser(t, s, "u1", "test-mode", "admin")
	seedUser(t, s, "u2", "alice", "admin")
	if err := s.CreateRun(ctx, newRun("r1", "c1", StateSucceeded), nil); err != nil {
		t.Fatal(err)
	}
	users, runs, err := s.CountRealUsersAndRuns(ctx, "test-mode")
	if err != nil || users != 1 || runs != 1 {
		t.Errorf("CountRealUsersAndRuns(test-mode) = %d users, %d runs, %v; want 1 user and 1 run", users, runs, err)
	}
	if users, _, _ = s.CountRealUsersAndRuns(ctx, ""); users != 2 {
		t.Errorf("CountRealUsersAndRuns() counts %d users, want 2", users)
	}
}

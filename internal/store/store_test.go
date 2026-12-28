package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMigrationsApplyOnceAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateUser(t.Context(), &User{ID: "u1", Username: "alice", PasswordHash: "h", Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(t.Context(), path) // re-open: no migration runs twice, data survives
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n)
	all, _ := loadMigrations(migrationFS)
	if n != len(all) || n < 2 {
		t.Fatalf("schema_migrations rows %d", n)
	}
	if _, err := s.UserByName(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
	if err := s.Backup(t.Context(), filepath.Join(t.TempDir(), "copy.db")); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationRules(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	gap := fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte("CREATE TABLE a (x);")},
		"migrations/0003_c.sql": {Data: []byte("CREATE TABLE c (x);")},
	}
	if err := migrate(t.Context(), db, gap); err == nil || !strings.Contains(err.Error(), "without gaps") {
		t.Fatalf("gap: %v", err)
	}
	bad := fstest.MapFS{"migrations/init.sql": {Data: []byte("")}}
	if err := migrate(t.Context(), db, bad); err == nil {
		t.Fatal("bad name accepted")
	}
	broken := fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte("CREATE TABLE a (x);")},
		"migrations/0002_b.sql": {Data: []byte("CREATE TABLE a (x);")}, // fails
	}
	if err := migrate(t.Context(), db, broken); err == nil {
		t.Fatal("broken migration accepted")
	}
	var v int
	db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	if v != 1 {
		t.Fatalf("version after failed migration %d, want 1 (rolled back)", v)
	}
	ok := fstest.MapFS{"migrations/0001_a.sql": {Data: []byte("CREATE TABLE a (x);")}}
	db.Exec(`INSERT INTO schema_migrations VALUES (2, 'x', '')`)
	if err := migrate(t.Context(), db, ok); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("newer schema: %v", err)
	}
}

func newRun(id, client, state string) *Run {
	return &Run{ID: id, ActionID: "act", Kind: "fixed", ActionVersion: "v", Title: "t", Category: "safe",
		ClientID: client, Params: map[string]string{"a": "1"}, ParamsHash: "ph", State: state, CodeHash: "ch",
		ArchivePath: "/a", Parts: []*RunPart{{Idx: 0, PartID: "p1", Category: "reversible", Executor: "x", State: "pending"}}}
}

func TestRunsApprovalsAndDedup(t *testing.T) {
	s := open(t)
	r := newRun("r1", "c1", StatePendingApproval)
	ap := &Approval{ID: "a1", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.CreateRun(t.Context(), r, ap); err != nil {
		t.Fatal(err)
	}
	dup, err := s.FindPendingDuplicate(t.Context(), "act", "c1", "", "ph", "ch", "")
	if err != nil || dup.ID != "r1" {
		t.Fatalf("dedup: %v %v", dup, err)
	}
	if _, err := s.FindPendingDuplicate(t.Context(), "act", "c2", "", "ph", "ch", ""); !errors.Is(err, ErrNotFound) {
		t.Fatal("other client matched")
	}
	if n, _ := s.CountPending(t.Context(), "c1"); n != 1 {
		t.Fatalf("pending %d", n)
	}
	ap.RunID, ap.BindingHash = "r1", "bh"
	ap.ConfirmedCategories = map[string]string{"p1": "safe"}
	if err := s.Approve(t.Context(), ap); err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(t.Context(), ap); err == nil {
		t.Fatal("approved twice")
	}
	got, _ := s.GetRun(t.Context(), "r1")
	if got.State != StateQueued || got.BindingHash != "bh" || got.Parts[0].Category != "safe" {
		t.Fatalf("after approve: %+v %+v", got, got.Parts[0])
	}
	if _, err := s.FindPendingDuplicate(t.Context(), "act", "c1", "", "ph", "ch", ""); !errors.Is(err, ErrNotFound) {
		t.Fatal("queued run must not dedup")
	}

	// Expiry and deny.
	s.CreateRun(t.Context(), newRun("r2", "c1", StatePendingApproval), &Approval{ID: "a2", State: "pending", ExpiresAt: time.Now().Add(-time.Second)})
	exp, _ := s.ExpiredApprovals(t.Context(), time.Now())
	if len(exp) != 1 || exp[0].ID != "a2" {
		t.Fatalf("expired %v", exp)
	}
	if err := s.Approve(t.Context(), &Approval{ID: "a2", RunID: "r2"}); err == nil {
		t.Fatal("expired approval accepted")
	}
	if err := s.CloseApproval(t.Context(), "a2", "expired", "system", "", StateExpired, "deadline passed"); err != nil {
		t.Fatal(err)
	}
	r2, _ := s.GetRun(t.Context(), "r2")
	if r2.State != StateExpired || r2.FinishedAt.IsZero() {
		t.Fatalf("r2 %+v", r2)
	}
	if err := s.CloseApproval(t.Context(), "a2", "denied", "u", "", StateDenied, ""); err == nil {
		t.Fatal("closed twice")
	}

	// Conditional state change.
	ok, _ := s.SetRunState(t.Context(), "r1", []string{StateQueued}, StateRunning, "")
	if !ok {
		t.Fatal("queued -> running")
	}
	ok, _ = s.SetRunState(t.Context(), "r1", []string{StateQueued}, StateRunning, "")
	if ok {
		t.Fatal("state guard ignored")
	}
	ids, _ := s.MarkInterrupted(t.Context(), time.Now())
	if len(ids) != 1 || ids[0] != "r1" {
		t.Fatalf("interrupted %v", ids)
	}
	runs, _ := s.ListRuns(t.Context(), RunFilter{ClientID: "c1", States: []string{StateInterrupted, StateExpired}})
	if len(runs) != 2 {
		t.Fatalf("list %d", len(runs))
	}
	if n, _ := s.CountRunsSince(t.Context(), "act", "c1", time.Now().Add(-time.Minute)); n != 2 {
		t.Fatalf("count %d", n)
	}
}

func TestLocks(t *testing.T) {
	s := open(t)
	if h, err := s.TryLock(t.Context(), "r1", []string{"b", "a"}); h != "" || err != nil {
		t.Fatal(h, err)
	}
	if h, _ := s.TryLock(t.Context(), "r2", []string{"c", "a"}); !strings.HasPrefix(h, "r1") {
		t.Fatalf("holder %q", h)
	}
	if l, _ := s.LocksOf(t.Context(), "r2"); len(l) != 0 {
		t.Fatal("partial lock taken")
	}
	if h, _ := s.TryLock(t.Context(), "r1", []string{"a"}); h != "" {
		t.Fatal("re-entrant lock failed")
	}
	s.Unlock(t.Context(), "r1")
	if h, _ := s.TryLock(t.Context(), "r2", []string{"c", "a"}); h != "" {
		t.Fatal("lock not released")
	}
}

func TestAuditSearch(t *testing.T) {
	s := open(t)
	s.Audit(t.Context(), "user:alice", "approved", "r1", "act", "categories confirmed")
	s.Audit(t.Context(), "client:bot", "requested", "r2", "other", "100% sure_thing")
	got, _ := s.SearchAudit(t.Context(), AuditFilter{Query: "100%"})
	if len(got) != 1 || got[0].RunID != "r2" {
		t.Fatalf("%v", got)
	}
	got, _ = s.SearchAudit(t.Context(), AuditFilter{Query: "_"})
	if len(got) != 1 {
		t.Fatalf("underscore must be literal: %v", got)
	}
	got, _ = s.SearchAudit(t.Context(), AuditFilter{Actor: "user:alice"})
	if len(got) != 1 || got[0].Event != "approved" {
		t.Fatalf("%v", got)
	}
	// Exact filters combine with AND, whatever their number.
	got, _ = s.SearchAudit(t.Context(), AuditFilter{Actor: "user:alice", Event: "approved", RunID: "r1", ActionID: "act"})
	if len(got) != 1 || got[0].RunID != "r1" {
		t.Fatalf("all filters: %v", got)
	}
	got, _ = s.SearchAudit(t.Context(), AuditFilter{Actor: "user:alice", Event: "requested"})
	if len(got) != 0 {
		t.Fatalf("filters must combine with AND: %v", got)
	}
	if n, _ := s.PurgeAudit(t.Context(), time.Now().Add(time.Hour)); n != 2 {
		t.Fatalf("purged %d", n)
	}
}

func TestUsersSessionsClients(t *testing.T) {
	s := open(t)
	s.CreateUser(t.Context(), &User{ID: "u1", Username: "alice", PasswordHash: "h", Role: "approver"})
	if err := s.CreateUser(t.Context(), &User{ID: "u2", Username: "bob", PasswordHash: "h", Role: "root"}); err == nil {
		t.Fatal("invalid role accepted")
	}
	s.CreateSession(t.Context(), &Session{TokenHash: "th", UserID: "u1", CSRF: "c", ExpiresAt: time.Now().Add(time.Hour)})
	if _, u, err := s.SessionByHash(t.Context(), "th"); err != nil || u.Username != "alice" {
		t.Fatal(err)
	}
	s.SetUserDisabled(t.Context(), "u1", true)
	if _, _, err := s.SessionByHash(t.Context(), "th"); !errors.Is(err, ErrNotFound) {
		t.Fatal("disabled user session still valid")
	}
	s.CreateSession(t.Context(), &Session{TokenHash: "old", UserID: "u1", CSRF: "c", ExpiresAt: time.Now().Add(-time.Hour)})
	s.SetUserDisabled(t.Context(), "u1", false)
	if _, _, err := s.SessionByHash(t.Context(), "old"); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired session valid")
	}
	c := &Client{ID: "c1", Name: "bot", TokenPrefix: "p1", TokenHash: "h1", Permissions: Permissions{Actions: []string{"*"}, Cancel: true}}
	if err := s.CreateClient(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	got, _ := s.ClientByPrefix(t.Context(), "p1")
	if !got.Permissions.Cancel || got.Permissions.Actions[0] != "*" {
		t.Fatalf("%+v", got)
	}
	s.UpdateClientToken(t.Context(), "c1", "p2", "h2")
	if _, err := s.ClientByPrefix(t.Context(), "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatal("old prefix still valid")
	}
	s.RevokeClient(t.Context(), "c1")
	got, _ = s.ClientByID(t.Context(), "c1")
	if got.RevokedAt.IsZero() {
		t.Fatal("not revoked")
	}
	if err := s.UpdateClientToken(t.Context(), "c1", "p3", "h3"); err == nil {
		t.Fatal("revoked client rotated")
	}
}

func TestTimestampsCompareAsStrings(t *testing.T) {
	a := time.Date(2026, 1, 1, 0, 0, 5, 100_000_000, time.UTC)
	b := time.Date(2026, 1, 1, 0, 0, 5, 120_000_000, time.UTC)
	if ts(a) >= ts(b) {
		t.Fatalf("%s !< %s", ts(a), ts(b))
	}
	if !pt(ts(b)).Equal(b) {
		t.Fatal("round trip")
	}
}

// TestUpgradeFromFirstMigration opens a database created by the first
// schema version and upgrades it with the saved-actions migration.
func TestUpgradeFromFirstMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	first := fstest.MapFS{}
	b, _ := migrationFS.ReadFile("migrations/0001_init.sql")
	first["migrations/0001_init.sql"] = &fstest.MapFile{Data: b}
	if err := migrate(t.Context(), db, first); err != nil {
		t.Fatal(err)
	}
	db.Exec(`INSERT INTO users (id, username, password_hash, role, disabled, created_at) VALUES ('u1', 'old', 'h', 'admin', 0, '2026-01-01T00:00:00.000000000Z')`)
	db.Close()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.UserByName(t.Context(), "old"); err != nil {
		t.Fatal("data lost in upgrade")
	}
	v := &SavedVersion{ID: "v1", ActionID: "a", Definition: "{}", CodeHash: "c", Version: "v", ClientID: "c1", ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.CreateSavedVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if got, err := s.PendingSavedVersion(t.Context(), "a"); err != nil || got.ID != "v1" || got.VersionNo != 1 {
		t.Fatal(err, got)
	}
	if err := s.ActivateSavedVersion(t.Context(), "v1", "user:x"); err != nil {
		t.Fatal(err)
	}
	if sa, err := s.SavedActionByID(t.Context(), "a"); err != nil || sa.State != SavedActive || sa.ActiveVersionNo != 1 {
		t.Fatal(err, sa)
	}
	if n, _ := s.CountPendingSaved(t.Context(), "c1"); n != 0 {
		t.Fatal(n)
	}
}

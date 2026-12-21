package store

import (
	"database/sql"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func holdRun(t *testing.T, s *Store, id string, hold time.Duration) {
	t.Helper()
	ap := &Approval{ID: "ap-" + id, State: "pending", ExpiresAt: time.Now().Add(time.Hour)}
	if hold > 0 {
		ap.HoldUntil = time.Now().Add(hold)
	}
	if err := s.CreateRun(t.Context(), twoPartRun(id, StatePendingApproval), ap); err != nil {
		t.Fatal(err)
	}
}

// The end of the hold is stored with the approval; an approval without a hold
// (every one that exists before the migration) is not held and was announced.
func TestApprovalHoldIsStored(t *testing.T) {
	s := open(t)
	holdRun(t, s, "held", 10*time.Minute)
	holdRun(t, s, "plain", 0)

	ap, err := s.GetApproval(t.Context(), "ap-held")
	if err != nil {
		t.Fatal(err)
	}
	if !ap.Held() || !ap.Unannounced() || ap.HoldUntil.IsZero() || !ap.ReleasedAt.IsZero() {
		t.Fatalf("held approval: %+v", ap)
	}
	plain, err := s.ApprovalByRun(t.Context(), "plain")
	if err != nil {
		t.Fatal(err)
	}
	if plain.Held() || plain.Unannounced() || !plain.HoldUntil.IsZero() {
		t.Fatalf("approval without a hold: %+v", plain)
	}

	list, err := s.HeldApprovals(t.Context())
	if err != nil || len(list) != 1 || list[0].ID != "ap-held" {
		t.Fatalf("HeldApprovals = %v, %v", list, err)
	}
	// Both are open approvals, the held one too: the staleness check of the
	// engine and the metrics need them.
	if all, err := s.PendingApprovals(t.Context()); err != nil || len(all) != 2 {
		t.Fatalf("PendingApprovals = %d, %v", len(all), err)
	}
}

// Releasing works once; the time of the hold stays; a decided approval is not
// "held" any more but stays unannounced.
func TestReleaseHold(t *testing.T) {
	s := open(t)
	holdRun(t, s, "r1", 10*time.Minute)
	holdRun(t, s, "plain", 0)

	if ok, err := s.ReleaseHold(t.Context(), "ap-plain", time.Now()); err != nil || ok {
		t.Fatalf("released an approval that was never held: %v %v", ok, err)
	}
	if ok, err := s.ReleaseHold(t.Context(), "ap-r1", time.Now()); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	if ok, err := s.ReleaseHold(t.Context(), "ap-r1", time.Now()); err != nil || ok {
		t.Fatalf("released twice: %v %v", ok, err)
	}
	ap, _ := s.GetApproval(t.Context(), "ap-r1")
	if ap.Held() || ap.Unannounced() || ap.HoldUntil.IsZero() || ap.ReleasedAt.IsZero() {
		t.Fatalf("after the release: %+v", ap)
	}
	if list, _ := s.HeldApprovals(t.Context()); len(list) != 0 {
		t.Fatalf("HeldApprovals after the release: %v", list)
	}

	// A decided approval cannot be released: nobody announces it.
	holdRun(t, s, "r2", 10*time.Minute)
	if err := s.CloseApproval(t.Context(), "ap-r2", "denied", "user:alice", "no", StateDenied, "no"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ReleaseHold(t.Context(), "ap-r2", time.Now()); err != nil || ok {
		t.Fatalf("released a decided approval: %v %v", ok, err)
	}
	ap, _ = s.GetApproval(t.Context(), "ap-r2")
	if ap.Held() || !ap.Unannounced() {
		t.Fatalf("decided while held: %+v", ap)
	}
	if list, _ := s.HeldApprovals(t.Context()); len(list) != 0 {
		t.Fatalf("HeldApprovals lists a decided approval: %v", list)
	}
}

// Of many callers at the same moment exactly one releases.
func TestReleaseHoldHasOneWinner(t *testing.T) {
	s := open(t)
	holdRun(t, s, "r1", 10*time.Minute)
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if ok, err := s.ReleaseHold(t.Context(), "ap-r1", time.Now()); err == nil && ok {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d callers released the hold, want 1", won.Load())
	}
}

// create records when it has asked all reviews of a held approval, once.
func TestMarkReviewsAsked(t *testing.T) {
	s := open(t)
	holdRun(t, s, "r1", 10*time.Minute)
	ap, _ := s.GetApproval(t.Context(), "ap-r1")
	if !ap.ReviewsAskedAt.IsZero() {
		t.Fatalf("a new hold has its reviews asked: %v", ap.ReviewsAskedAt)
	}
	first := time.Now().Add(-time.Minute).Truncate(time.Second)
	if err := s.MarkReviewsAsked(t.Context(), "ap-r1", first); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkReviewsAsked(t.Context(), "ap-r1", time.Now()); err != nil {
		t.Fatal(err)
	}
	ap, _ = s.GetApproval(t.Context(), "ap-r1")
	if !ap.ReviewsAskedAt.Equal(first) {
		t.Errorf("reviews asked at %v, want the first record %v", ap.ReviewsAskedAt, first)
	}
}

// A hold that exists before migration 17 counts its reviews as asked, so
// upgrading does not change when it ends; an approval without a hold has no
// time.
func TestMigration0017ReviewsOfAnOldHoldCountAsAsked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 16)); err != nil {
		t.Fatal(err)
	}
	const at = "2026-01-01T00:00:00.000000000Z"
	for _, q := range []string{
		`INSERT INTO runs (id, action_id, kind, action_version, title, category, params, params_hash, state, code_hash, archive_path, created_at)
			VALUES ('r1', 'a', 'action', '1', 'T', 'safe', '{}', 'h', 'pending_approval', 'h', '/a/r1', '` + at + `'),
			       ('r2', 'a', 'action', '1', 'T', 'safe', '{}', 'h', 'pending_approval', 'h', '/a/r2', '` + at + `')`,
		`INSERT INTO approvals (id, run_id, state, expires_at, created_at, hold_until) VALUES
			('ap-held', 'r1', 'pending', '2999-01-01T00:00:00Z', '` + at + `', '2999-01-01T00:00:00Z'),
			('ap-plain', 'r2', 'pending', '2999-01-01T00:00:00Z', '` + at + `', '')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	held, _ := s.GetApproval(t.Context(), "ap-held")
	plain, _ := s.GetApproval(t.Context(), "ap-plain")
	if held.ReviewsAskedAt.IsZero() || !plain.ReviewsAskedAt.IsZero() {
		t.Fatalf("reviews asked at: held %v, plain %v", held.ReviewsAskedAt, plain.ReviewsAskedAt)
	}
}

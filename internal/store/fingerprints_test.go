package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func fp(run, requester, ex, lang string, at time.Time) *Fingerprint {
	return &Fingerprint{RunID: run, Requester: requester, Executors: ex, Languages: lang, SimHash: "00000000000000ff", CodeHash: "c" + run, ApprovedAt: at}
}

// makeRuns creates runs so that fingerprints can point to them.
func makeRuns(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		r := &Run{ID: id, ActionID: "adhoc-" + id, Kind: "adhoc", Title: id, Category: "safe", Params: map[string]string{}, CodeHash: "c" + id,
			State: StatePendingApproval, ArchivePath: "/nowhere/" + id}
		if err := s.CreateRun(context.Background(), r, &Approval{ID: "ap-" + id, State: "pending", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFingerprintsCandidatesAndPurge(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	makeRuns(t, s, "r1", "r2", "r3", "r4", "r5")
	base := time.Now().UTC()
	for _, f := range []*Fingerprint{
		fp("r1", "client:a", "local", "bash", base.Add(-3*time.Hour)),
		fp("r2", "client:a", "local", "bash", base.Add(-1*time.Hour)),
		fp("r3", "client:b", "local", "bash", base),
		fp("r4", "client:a", "ssh", "bash", base),
		fp("r5", "client:a", "local", "python", base),
	} {
		if err := s.SaveFingerprint(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	// A second save of the same run changes nothing.
	again := fp("r1", "client:a", "local", "bash", base)
	again.SimHash = "ffffffffffffffff"
	if err := s.SaveFingerprint(ctx, again); err != nil {
		t.Fatal(err)
	}
	got, err := s.FingerprintCandidates(ctx, "client:a", "local", "bash", "none", 10)
	if err != nil || len(got) != 2 || got[0].RunID != "r2" || got[1].RunID != "r1" || got[1].SimHash != "00000000000000ff" {
		t.Fatalf("candidates %+v %v", got, err)
	}
	if got, _ := s.FingerprintCandidates(ctx, "client:a", "local", "bash", "r2", 10); len(got) != 1 || got[0].RunID != "r1" {
		t.Fatalf("the excluded run came back: %+v", got)
	}
	if got, _ := s.FingerprintCandidates(ctx, "client:a", "local", "bash", "none", 1); len(got) != 1 || got[0].RunID != "r2" {
		t.Fatalf("limit: %+v", got)
	}
	if got, _ := s.FingerprintCandidates(ctx, "client:c", "local", "bash", "none", 10); len(got) != 0 {
		t.Fatalf("another requester: %+v", got)
	}
	if n, err := s.PurgeFingerprints(ctx, base.Add(-2*time.Hour)); err != nil || n != 1 {
		t.Fatalf("purge %d %v", n, err)
	}
	if has, _ := s.HasFingerprint(ctx, "r1"); has {
		t.Fatal("r1 should be purged")
	}
}

func TestVersionOriginIsStoredWithTheVersion(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	makeRuns(t, s, "r1")
	v := &SavedVersion{ID: "v1", ActionID: "tpl", Definition: "{}", CodeHash: "c", Version: "v", ExpiresAt: time.Now().Add(time.Hour),
		Origin: &VersionOrigin{RunID: "r1", CreatedBy: "user:alice"}}
	if err := s.CreateSavedVersion(ctx, v); err != nil {
		t.Fatal(err)
	}
	o, err := s.OriginOfVersion(ctx, "v1")
	if err != nil || o.RunID != "r1" || o.CreatedBy != "user:alice" || o.CreatedAt.IsZero() {
		t.Fatalf("%+v %v", o, err)
	}
	plain := &SavedVersion{ID: "v2", ActionID: "other", Definition: "{}", CodeHash: "c", Version: "v", ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.CreateSavedVersion(ctx, plain); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OriginOfVersion(ctx, "v2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a submission of a client has an origin: %v", err)
	}
	// An origin that cannot be stored (unknown run) leaves no version behind.
	bad := &SavedVersion{ID: "v3", ActionID: "third", Definition: "{}", CodeHash: "c", Version: "v", ExpiresAt: time.Now().Add(time.Hour),
		Origin: &VersionOrigin{RunID: "missing", CreatedBy: "user:alice"}}
	if err := s.CreateSavedVersion(ctx, bad); err == nil {
		t.Fatal("an origin without a run was stored")
	}
	if _, err := s.SavedVersionByID(ctx, "v3"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the version stayed: %v", err)
	}
}

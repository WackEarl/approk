package store

import (
	"errors"
	"strconv"
	"testing"
	"time"
)

// A version of a saved action by client c for action id.
func newVersion(id, actionID, client string) *SavedVersion {
	return &SavedVersion{ID: id, ActionID: actionID, Definition: "id: " + actionID, CodeHash: "h-" + id, Version: "v-" + id,
		ClientID: client, ExpiresAt: time.Now().Add(time.Hour)}
}

// openReviews is the limit of a submission: the open approvals and the open
// storage reviews of the client together.
func openReviews(client string, limit int) *CreateGuard {
	return &CreateGuard{Limits: []Limit{{Kind: LimitOpenWithReviews, ClientID: client, Max: limit}}}
}

func TestCreateSavedVersionGuardedLimit(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	// One open run and one open review of c1 use up two of three.
	if err := s.CreateRun(ctx, newRun("r1", "c1", StatePendingApproval), pendingApproval("r1")); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSavedVersionGuarded(ctx, newVersion("s1", "a1", "c1"), openReviews("c1", 3)); err != nil {
		t.Fatalf("the second open approval: %v", err)
	}
	// CheckGuard counts the same and records nothing.
	if err := s.CheckGuard(ctx, openReviews("c1", 3)); err != nil {
		t.Fatalf("CheckGuard below the limit: %v", err)
	}
	if err := s.CreateSavedVersionGuarded(ctx, newVersion("s2", "a2", "c1"), openReviews("c1", 3)); err != nil {
		t.Fatalf("the third open approval: %v", err)
	}

	// The limit is reached: nothing is recorded, and the error says what was counted.
	next := newVersion("s3", "a3", "c1")
	err := s.CreateSavedVersionGuarded(ctx, next, openReviews("c1", 3))
	var le *LimitError
	if !errors.As(err, &le) || le.Index != 0 || le.Count != 3 {
		t.Fatalf("at the limit: %v, want limit 0 with count 3", err)
	}
	if err := s.CheckGuard(ctx, openReviews("c1", 3)); !errors.As(err, &le) {
		t.Fatalf("CheckGuard at the limit: %v", err)
	}
	if _, err := s.SavedVersionByID(ctx, "s3"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("version after a refusal: %v", err)
	}
	if vs, _ := s.SavedVersionsOf(ctx, "a3"); len(vs) != 0 {
		t.Fatalf("%d versions of the refused action", len(vs))
	}

	// Another client has its own count; a closed review does not count.
	if err := s.CreateSavedVersionGuarded(ctx, newVersion("s4", "a4", "c2"), openReviews("c2", 3)); err != nil {
		t.Fatalf("other client: %v", err)
	}
	if err := s.CloseSavedVersion(ctx, "s2", VersionDenied, "user:x", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSavedVersionGuarded(ctx, next, openReviews("c1", 3)); err != nil {
		t.Fatalf("after a review was closed: %v", err)
	}

	// An origin is recorded in the same step, and goes with a refusal.
	with := newVersion("s5", "a5", "c1")
	with.Origin = &VersionOrigin{RunID: "r1", CreatedBy: "user:x"}
	if err := s.CreateSavedVersionGuarded(ctx, with, openReviews("c1", 3)); !errors.As(err, &le) {
		t.Fatalf("with origin at the limit: %v", err)
	}
	if _, err := s.OriginOfVersion(ctx, "s5"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("origin of a refused version: %v", err)
	}

	// No guard: the call is CreateSavedVersion.
	if err := s.CreateSavedVersionGuarded(ctx, newVersion("s6", "a6", "c1"), nil); err != nil {
		t.Fatalf("nil guard: %v", err)
	}
}

// The check for an open version of the same action comes first, and says which
// version it is.
func TestCreateSavedVersionGuardedPending(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	first := newVersion("s1", "a1", "c1")
	if err := s.CreateSavedVersion(ctx, first); err != nil {
		t.Fatal(err)
	}
	// The limit is reached as well; the open version is the answer.
	err := s.CreateSavedVersionGuarded(ctx, newVersion("s2", "a1", "c1"), openReviews("c1", 1))
	var pe *PendingVersionError
	if !errors.As(err, &pe) || pe.Pending.ID != "s1" || pe.Pending.VersionNo != 1 {
		t.Fatalf("err %v, want the open version s1", err)
	}
	if err.Error() != "another version of this action is waiting for review" {
		t.Fatalf("text %q", err)
	}
}

// The limit holds between processes: the submissions come from two stores (two
// connections, no common memory), so a mutex in the caller could not
// serialize them.
func TestCreateSavedVersionGuardedAcrossStores(t *testing.T) {
	const n, limit = 16, 3
	a, b := openTwice(t)
	errs := race(n, func(i int) error {
		s := a
		if i%2 == 1 {
			s = b
		}
		return s.CreateSavedVersionGuarded(t.Context(), newVersion("s"+strconv.Itoa(i), "a"+strconv.Itoa(i), "c1"), openReviews("c1", limit))
	})
	passed := 0
	for i, err := range errs {
		var le *LimitError
		switch {
		case err == nil:
			passed++
		case !errors.As(err, &le):
			t.Errorf("submission %d: %v", i, err)
		}
	}
	if rows, _ := a.CountPendingSaved(t.Context(), "c1"); passed != limit || rows != limit {
		t.Fatalf("%d submissions passed, %d open storage reviews; want %d and %d", passed, rows, limit, limit)
	}
}

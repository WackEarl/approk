package store

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

func pendingApproval(id string) *Approval {
	return &Approval{ID: "ap-" + id, State: "pending", ExpiresAt: time.Now().Add(time.Hour)}
}

// cooldown is a limit that one run of act within the hour reaches.
var cooldown = Limit{Kind: LimitRuns, ActionID: "act", Within: time.Hour, Max: 1}

func dedupOf(r *Run) *DedupMatch {
	return &DedupMatch{ActionID: r.ActionID, ClientID: r.ClientID, UserID: r.UserID, ParamsHash: r.ParamsHash, CodeHash: r.CodeHash, DocumentID: r.DocumentID}
}

func TestCreateRunGuardedRefusals(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	first := newRun("r1", "c1", StatePendingApproval)
	if err := s.CreateRunGuarded(ctx, first, pendingApproval("r1"), &CreateGuard{Dedup: dedupOf(first), Limits: []Limit{cooldown}}); err != nil {
		t.Fatalf("first run: %v", err)
	}

	// The same request: a duplicate, which is answered before any limit.
	dup := newRun("r2", "c1", StatePendingApproval)
	err := s.CreateRunGuarded(ctx, dup, pendingApproval("r2"), &CreateGuard{Dedup: dedupOf(dup), Limits: []Limit{cooldown}})
	var de *DuplicateError
	if !errors.As(err, &de) || de.RunID != "r1" {
		t.Fatalf("same request: %v, want a duplicate of r1", err)
	}

	// Another request: the second limit (index 1) is the one that is reached.
	other := newRun("r3", "c1", StatePendingApproval)
	other.ParamsHash = "other"
	openLimit := Limit{Kind: LimitOpen, ClientID: "c1", Max: 1}
	err = s.CreateRunGuarded(ctx, other, pendingApproval("r3"), &CreateGuard{Dedup: dedupOf(other), Limits: []Limit{{Kind: LimitRuns, ActionID: "act", Within: time.Hour, Max: 5}, openLimit, cooldown}})
	var le *LimitError
	if !errors.As(err, &le) || le.Index != 1 || le.Count != 1 {
		t.Fatalf("other request: %v, want limit 1 with count 1", err)
	}

	// A refused call records nothing: no run, no part, no approval.
	for _, id := range []string{"r2", "r3"} {
		if _, err := s.GetRun(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("run %s after a refusal: %v", id, err)
		}
		if _, err := s.ApprovalByRun(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("approval of %s after a refusal: %v", id, err)
		}
	}
	if n, _ := s.CountRunsSince(ctx, "act", "", time.Now().Add(-time.Hour)); n != 1 {
		t.Fatalf("%d runs, want 1", n)
	}

	// The cooldown is over (the window is only a nanosecond wide): the run
	// is recorded, and CheckGuard alone records nothing.
	later := newRun("r4", "c1", StatePendingApproval)
	later.ParamsHash = "later"
	short := Limit{Kind: LimitRuns, ActionID: "act", Within: time.Nanosecond, Max: 1}
	g := &CreateGuard{Dedup: dedupOf(later), Limits: []Limit{short}}
	if err := s.CheckGuard(ctx, g); err != nil {
		t.Fatalf("CheckGuard: %v", err)
	}
	if _, err := s.GetRun(ctx, "r4"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("CheckGuard recorded a run: %v", err)
	}
	if err := s.CreateRunGuarded(ctx, later, pendingApproval("r4"), g); err != nil {
		t.Fatalf("after the cooldown: %v", err)
	}

	// No guard: the call is CreateRun.
	if err := s.CreateRunGuarded(ctx, newRun("r5", "c1", StateSucceeded), nil, nil); err != nil {
		t.Fatalf("no guard: %v", err)
	}
}

// A run that was reverted away or revert runs do not count (see
// CountRunsSince): the guard counts what CountRunsSince counts.
func TestCreateRunGuardedCountsLikeCountRunsSince(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.CreateRun(ctx, newRun("orig", "c1", StateSucceeded), nil); err != nil {
		t.Fatal(err)
	}
	rev := revertRun("rev1", "orig", StatePendingApproval)
	if err := s.CreateRun(ctx, rev, pendingApproval("rev1")); err != nil {
		t.Fatal(err)
	}
	max2 := Limit{Kind: LimitRuns, ActionID: "act", Within: time.Hour, Max: 2}
	if err := s.CheckGuard(ctx, &CreateGuard{Limits: []Limit{max2}}); err != nil {
		t.Fatalf("one run and one revert run against a limit of 2: %v", err)
	}
}

func TestCreateRunGuardedCanceled(t *testing.T) {
	s := open(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := newRun("r1", "c1", StatePendingApproval)
	if err := s.CreateRunGuarded(ctx, r, pendingApproval("r1"), &CreateGuard{Limits: []Limit{cooldown}}); err == nil {
		t.Fatal("a canceled context was accepted")
	}
	if _, err := s.GetRun(t.Context(), "r1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("run after a canceled call: %v", err)
	}
}

// openTwice opens the database file once more, as a second process would:
// its own connection and nothing shared in memory with the first store.
func openTwice(t *testing.T) (*Store, *Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "approk.db")
	a, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

// race calls f from n goroutines at once and returns their errors.
func race(n int, f func(i int) error) []error {
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			errs[i] = f(i)
		})
	}
	close(start)
	wg.Wait()
	return errs
}

// The guard holds between processes, not only between the goroutines of one:
// the requests come from two stores (two connections, no common memory), so
// a mutex in the caller could not serialize them. One run passes the
// cooldown, one is recorded for a request that 16 clients make.
func TestCreateRunGuardedAcrossStores(t *testing.T) {
	const n = 16
	t.Run("limit", func(t *testing.T) {
		a, b := openTwice(t)
		errs := race(n, func(i int) error {
			s := a
			if i%2 == 1 {
				s = b
			}
			r := newRun("r"+strconv.Itoa(i), "c1", StatePendingApproval)
			r.ParamsHash = "p" + strconv.Itoa(i)
			return s.CreateRunGuarded(t.Context(), r, pendingApproval(r.ID), &CreateGuard{Dedup: dedupOf(r), Limits: []Limit{cooldown}})
		})
		passed := 0
		for i, err := range errs {
			var le *LimitError
			switch {
			case err == nil:
				passed++
			case !errors.As(err, &le):
				t.Errorf("request %d: %v", i, err)
			}
		}
		if rows, _ := a.CountRunsSince(t.Context(), "act", "", time.Now().Add(-time.Hour)); passed != 1 || rows != 1 {
			t.Fatalf("%d requests passed the cooldown, %d runs recorded; want 1 and 1", passed, rows)
		}
	})
	t.Run("dedup", func(t *testing.T) {
		a, b := openTwice(t)
		errs := race(n, func(i int) error {
			s := a
			if i%2 == 1 {
				s = b
			}
			r := newRun("r"+strconv.Itoa(i), "c1", StatePendingApproval)
			return s.CreateRunGuarded(t.Context(), r, pendingApproval(r.ID), &CreateGuard{Dedup: dedupOf(r)})
		})
		recorded, dups := 0, 0
		for i, err := range errs {
			var de *DuplicateError
			switch {
			case err == nil:
				recorded++
			case errors.As(err, &de):
				dups++
			default:
				t.Errorf("request %d: %v", i, err)
			}
		}
		if rows, _ := a.CountRunsSince(t.Context(), "act", "", time.Now().Add(-time.Hour)); recorded != 1 || dups != n-1 || rows != 1 {
			t.Fatalf("%d runs recorded, %d duplicates, %d runs in the database; want 1, %d and 1", recorded, dups, rows, n-1)
		}
	})
	t.Run("open approvals", func(t *testing.T) {
		a, b := openTwice(t)
		const limit = 3
		openLimit := Limit{Kind: LimitOpen, ClientID: "c1", Max: limit}
		errs := race(n, func(i int) error {
			s := a
			if i%2 == 1 {
				s = b
			}
			r := newRun("r"+strconv.Itoa(i), "c1", StatePendingApproval)
			r.ParamsHash = "p" + strconv.Itoa(i)
			return s.CreateRunGuarded(t.Context(), r, pendingApproval(r.ID), &CreateGuard{Dedup: dedupOf(r), Limits: []Limit{openLimit}})
		})
		passed := 0
		for i, err := range errs {
			var le *LimitError
			switch {
			case err == nil:
				passed++
			case !errors.As(err, &le):
				t.Errorf("request %d: %v", i, err)
			}
		}
		if rows, _ := a.CountPending(t.Context(), "c1"); passed != limit || rows != limit {
			t.Fatalf("%d requests passed, %d open approvals; want %d and %d", passed, rows, limit, limit)
		}
	})
}

// adhocRun is an ad-hoc run of client with title and code hash; the code hash
// makes two runs different requests.
func adhocRun(id, client, title, code, state string) *Run {
	r := newRun(id, client, state)
	r.ActionID, r.Kind, r.Title, r.CodeHash = "adhoc-"+id, "adhoc", title, code
	return r
}

func titleGuard(r *Run) *CreateGuard {
	return &CreateGuard{Dedup: dedupOf(r), SameTitle: &TitleMatch{ClientID: r.ClientID, Title: r.Title}}
}

func TestGuardSameTitle(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		s := open(t)
		ctx := t.Context()
		first := adhocRun("r1", "A", "T", "c1", StatePendingApproval)
		if err := s.CreateRunGuarded(ctx, first, pendingApproval("r1"), titleGuard(first)); err != nil {
			t.Fatalf("first run: %v", err)
		}
		second := adhocRun("r2", "A", "T", "c2", StatePendingApproval)
		for name, call := range map[string]func() error{
			"CreateRunGuarded": func() error { return s.CreateRunGuarded(ctx, second, pendingApproval("r2"), titleGuard(second)) },
			"CheckGuard":       func() error { return s.CheckGuard(ctx, titleGuard(second)) },
		} {
			var te *TitleConflictError
			if err := call(); !errors.As(err, &te) || te.RunID != "r1" || te.State != StatePendingApproval || te.Title != "T" {
				t.Fatalf("%s: %v, want a title conflict with r1", name, err)
			}
		}
		if _, err := s.GetRun(ctx, "r2"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("run r2 after the refusal: %v", err)
		}
		if n, _ := s.CountPending(ctx, "A"); n != 1 {
			t.Fatalf("%d open runs, want 1", n)
		}
		// A dry run holds the title as well.
		if ok, err := s.SetRunState(ctx, "r1", []string{StatePendingApproval}, StateDryRun, ""); err != nil || !ok {
			t.Fatalf("dry run: %v %v", ok, err)
		}
		var te *TitleConflictError
		if err := s.CheckGuard(ctx, titleGuard(second)); !errors.As(err, &te) || te.State != StateDryRun {
			t.Fatalf("dry run: %v, want a title conflict in state dry_run", err)
		}
	})

	t.Run("not refused", func(t *testing.T) {
		s := open(t)
		ctx := t.Context()
		first := adhocRun("r1", "A", "T", "c1", StatePendingApproval)
		if err := s.CreateRunGuarded(ctx, first, pendingApproval("r1"), titleGuard(first)); err != nil {
			t.Fatalf("first run: %v", err)
		}
		for i, c := range []struct {
			name, client, title string
		}{
			{"other client", "B", "T"},
			{"other title", "A", "T2"},
			{"trailing space", "A", "T "},
			{"other case", "A", "t"},
		} {
			r := adhocRun("n"+strconv.Itoa(i), c.client, c.title, "cn"+strconv.Itoa(i), StatePendingApproval)
			if err := s.CreateRunGuarded(ctx, r, pendingApproval(r.ID), titleGuard(r)); err != nil {
				t.Errorf("%s: %v, want the run recorded", c.name, err)
			}
		}
		// A user request has no client: the rule is not set.
		user := adhocRun("u1", "", "T", "cu", StatePendingApproval)
		if err := s.CreateRunGuarded(ctx, user, pendingApproval("u1"), &CreateGuard{Dedup: dedupOf(user)}); err != nil {
			t.Errorf("user request: %v", err)
		}
	})

	t.Run("settled runs", func(t *testing.T) {
		for _, st := range []string{StateSucceeded, StateDenied, StateExpired, StateCancelled, StateQueued, StateRunning} {
			t.Run(st, func(t *testing.T) {
				s := open(t)
				ctx := t.Context()
				first := adhocRun("r1", "A", "T", "c1", st)
				if err := s.CreateRunGuarded(ctx, first, nil, nil); err != nil {
					t.Fatalf("first run: %v", err)
				}
				second := adhocRun("r2", "A", "T", "c2", StatePendingApproval)
				if err := s.CreateRunGuarded(ctx, second, pendingApproval("r2"), titleGuard(second)); err != nil {
					t.Fatalf("after a run in state %s: %v, want the run recorded", st, err)
				}
			})
		}
	})

	t.Run("fixed action and revert are not matched", func(t *testing.T) {
		s := open(t)
		ctx := t.Context()
		first := newRun("r1", "A", StatePendingApproval) // kind fixed, title "t"
		if err := s.CreateRunGuarded(ctx, first, pendingApproval("r1"), nil); err != nil {
			t.Fatal(err)
		}
		second := adhocRun("r2", "A", "t", "c2", StatePendingApproval)
		if err := s.CreateRunGuarded(ctx, second, pendingApproval("r2"), titleGuard(second)); err != nil {
			t.Fatalf("title of a fixed action: %v, want the run recorded", err)
		}
	})

	t.Run("identical request is a duplicate", func(t *testing.T) {
		s := open(t)
		ctx := t.Context()
		first := adhocRun("r1", "A", "T", "c1", StatePendingApproval)
		first.ActionID = "" // dedup matches any ad-hoc run
		if err := s.CreateRunGuarded(ctx, first, pendingApproval("r1"), titleGuard(first)); err != nil {
			t.Fatal(err)
		}
		same := adhocRun("r2", "A", "T", "c1", StatePendingApproval)
		g := titleGuard(same)
		g.Dedup.ActionID = ""
		var de *DuplicateError
		if err := s.CreateRunGuarded(ctx, same, pendingApproval("r2"), g); !errors.As(err, &de) || de.RunID != "r1" {
			t.Fatalf("same request: %v, want a duplicate of r1", err)
		}
	})

	t.Run("before the limits", func(t *testing.T) {
		s := open(t)
		ctx := t.Context()
		first := adhocRun("r1", "A", "T", "c1", StatePendingApproval)
		if err := s.CreateRunGuarded(ctx, first, pendingApproval("r1"), titleGuard(first)); err != nil {
			t.Fatal(err)
		}
		second := adhocRun("r2", "A", "T", "c2", StatePendingApproval)
		g := titleGuard(second)
		g.Limits = []Limit{{Kind: LimitOpen, ClientID: "A", Max: 1}}
		var te *TitleConflictError
		if err := s.CheckGuard(ctx, g); !errors.As(err, &te) {
			t.Fatalf("%v, want the title conflict before the limit", err)
		}
	})
}

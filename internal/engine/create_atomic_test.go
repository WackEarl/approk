package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
)

// The limits of create (dedup, cooldown, rate limit, max pending) are checked
// and the run is inserted in one step: parallel requests never get past a
// limit together. Every test sends the requests from many goroutines at
// once (released by one channel) and counts how many got through.

// burst is the number of parallel requests per round.
const burst = 16

// fire runs n requests in parallel. params(i) gives the parameters of request
// i, who(i) the requester. It returns the results and errors in request order.
func (en *env) fire(n int, actionID string, who func(i int) Requester, params func(i int) map[string]any) ([]*Created, []error) {
	en.t.Helper()
	out := make([]*Created, n)
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			out[i], errs[i] = en.e.RequestFixed(en.t.Context(), who(i), actionID, params(i), "", "", false)
		})
	}
	close(start)
	wg.Wait()
	return out, errs
}

func sameBot(int) Requester { return bot }

func distinct(i int) map[string]any { return map[string]any{"n": strconv.Itoa(i)} }

// countRuns counts the runs of an action in the database.
func (en *env) countRuns(actionID string) int {
	en.t.Helper()
	n, err := en.st.CountRunsSince(en.t.Context(), actionID, "", time.Now().Add(-time.Hour))
	if err != nil {
		en.t.Fatal(err)
	}
	return n
}

// archiveDirs counts the run archives below dir (one directory per run, in a
// directory per year).
func archiveDirs(t *testing.T, dir string) int {
	t.Helper()
	years, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, y := range years {
		runs, err := os.ReadDir(filepath.Join(dir, y.Name()))
		if err != nil {
			t.Fatal(err)
		}
		n += len(runs)
	}
	return n
}

// outcome counts the requests that created a run and the deduplicated ones,
// and reports every other failure that is not the wanted error.
func outcome(t *testing.T, out []*Created, errs []error, want error) (created, deduped int) {
	t.Helper()
	for i := range errs {
		switch {
		case errs[i] == nil && out[i].Deduped:
			deduped++
		case errs[i] == nil:
			created++
		case !errors.Is(errs[i], want):
			t.Errorf("request %d: %v, want %v", i, errs[i], want)
		}
	}
	return created, deduped
}

func TestConcurrentRequestsRespectCooldown(t *testing.T) {
	for round := range 5 {
		t.Run(strconv.Itoa(round), func(t *testing.T) {
			en := newEnv(t, nil)
			en.addAction(action.Action{ID: "cool", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
				Cooldown: action.Duration(time.Hour), Parts: []action.Part{part("a", action.Safe, "exit 0")}})
			out, errs := en.fire(burst, "cool", sameBot, distinct)
			if created, deduped := outcome(t, out, errs, ErrRateLimited); created != 1 || deduped != 0 {
				t.Fatalf("%d requests created a run (%d deduplicated), want exactly 1", created, deduped)
			}
			if n := en.countRuns("cool"); n != 1 {
				t.Fatalf("%d runs in the database, want 1", n)
			}
		})
	}
}

func TestConcurrentRequestsRespectRateLimit(t *testing.T) {
	const limit = 3
	for round := range 5 {
		t.Run(strconv.Itoa(round), func(t *testing.T) {
			en := newEnv(t, func(c *config.Config) { c.Limits.MaxPendingPerClient = 1000 })
			en.addAction(action.Action{ID: "rl", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
				RateLimit: &action.RateLimit{Max: limit, Per: action.Duration(time.Hour)}, Parts: []action.Part{part("a", action.Safe, "exit 0")}})
			out, errs := en.fire(burst, "rl", sameBot, distinct)
			if created, _ := outcome(t, out, errs, ErrRateLimited); created != limit {
				t.Fatalf("%d requests created a run, want exactly %d", created, limit)
			}
			if n := en.countRuns("rl"); n != limit {
				t.Fatalf("%d runs in the database, want %d", n, limit)
			}
		})
	}
}

// The limit counts all clients together as well (the second count of
// checkRate, with an empty client).
func TestConcurrentRequestsRespectGlobalRateLimit(t *testing.T) {
	const limit = 4
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "rl", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
		RateLimit: &action.RateLimit{Max: limit, Per: action.Duration(time.Hour)}, Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	who := func(i int) Requester {
		return Requester{ClientID: "c" + strconv.Itoa(i), Actor: "client:c" + strconv.Itoa(i)}
	}
	out, errs := en.fire(burst, "rl", who, distinct)
	if created, _ := outcome(t, out, errs, ErrRateLimited); created != limit {
		t.Fatalf("%d requests created a run, want exactly %d", created, limit)
	}
}

func TestConcurrentIdenticalRequestsAreDeduplicated(t *testing.T) {
	for round := range 5 {
		t.Run(strconv.Itoa(round), func(t *testing.T) {
			en := newEnv(t, nil)
			en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
				Parts: []action.Part{part("a", action.Safe, "exit 0")}})
			out, errs := en.fire(burst, "act", sameBot, func(int) map[string]any { return map[string]any{"n": "same"} })
			created, deduped := outcome(t, out, errs, nil)
			if created != 1 || deduped != burst-1 {
				t.Fatalf("%d runs created, %d deduplicated; want 1 and %d", created, deduped, burst-1)
			}
			if n := en.countRuns("act"); n != 1 {
				t.Fatalf("%d runs in the database, want 1", n)
			}
			// All answers name the one run.
			for _, c := range out {
				if c == nil {
					continue
				}
				if c.Run.ID != out[0].Run.ID {
					t.Fatalf("answers name different runs: %s and %s", out[0].Run.ID, c.Run.ID)
				}
			}
		})
	}
}

func TestConcurrentRequestsRespectMaxPending(t *testing.T) {
	const limit = 3
	for round := range 5 {
		t.Run(strconv.Itoa(round), func(t *testing.T) {
			en := newEnv(t, func(c *config.Config) { c.Limits.MaxPendingPerClient = limit })
			en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
				Parts: []action.Part{part("a", action.Safe, "exit 0")}})
			out, errs := en.fire(burst, "act", sameBot, distinct)
			if created, _ := outcome(t, out, errs, ErrRateLimited); created != limit {
				t.Fatalf("%d requests created a run, want exactly %d", created, limit)
			}
			if n, err := en.st.CountPending(t.Context(), bot.ClientID); err != nil || n != limit {
				t.Fatalf("%d open approvals (%v), want %d", n, err, limit)
			}
		})
	}
}

// The cooldown also holds for an action that needs no approval, where a
// second run is not a harmless open approval but a second execution.
func TestConcurrentRequestsRespectCooldownWithoutApproval(t *testing.T) {
	for round := range 5 {
		t.Run(strconv.Itoa(round), func(t *testing.T) {
			en := newEnv(t, nil)
			a := standingAction(time.Time{})
			a.Cooldown = action.Duration(time.Hour)
			a.Params = []action.Param{{Name: "n", Type: "string", Pattern: "^[0-9]+$"}}
			en.addAction(a)
			out, errs := en.fire(burst, "auto", sameBot, distinct)
			if created, deduped := outcome(t, out, errs, ErrRateLimited); created != 1 || deduped != 0 {
				t.Fatalf("%d requests ran (%d deduplicated), want exactly 1", created, deduped)
			}
			if n := en.countRuns("auto"); n != 1 {
				t.Fatalf("%d runs in the database, want 1", n)
			}
		})
	}
}

// A refused request leaves nothing behind: no run, no archive directory.
func TestRefusedConcurrentRequestsLeaveNoArchive(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "cool", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
		Cooldown: action.Duration(time.Hour), Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	out, errs := en.fire(burst, "cool", sameBot, distinct)
	if created, _ := outcome(t, out, errs, ErrRateLimited); created != 1 {
		t.Fatalf("%d runs created, want 1", created)
	}
	if n := archiveDirs(t, en.cfg.Paths.Archive); n != 1 {
		t.Fatalf("%d archive directories, want 1", n)
	}
}

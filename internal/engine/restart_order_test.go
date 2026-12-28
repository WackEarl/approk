package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// restartWithQueue stops approk while n runs restart it (one slot each) and
// three runs of the part "q" wait for a slot. The next start has one slot.
func restartWithQueue(t *testing.T, n int, tweak func(*config.Config)) (en *env, resuming, queued []*store.Run) {
	t.Helper()
	en = newEnv(t, func(c *config.Config) {
		c.Limits.MaxParallelRuns = n
		if tweak != nil {
			tweak(c)
		}
	})
	en.addAction(restartingAction())
	en.addAction(action.Action{ID: "queued", Title: "t", Parts: []action.Part{part("q", action.Safe, "exit 0")}})
	for range n {
		resuming = append(resuming, en.started("selfrestart"))
	}
	for _, r := range resuming {
		en.waitPart(r.ID, "r", PartAwaitingRestart)
	}
	for range 3 {
		queued = append(queued, en.started("queued"))
	}
	en.e.Shutdown(5 * time.Second)
	for _, r := range resuming {
		if s := en.state(r.ID); s != store.StateRestarting {
			t.Fatalf("run after the stop is %q, want restarting", s)
		}
	}
	for _, r := range queued {
		if s := en.state(r.ID); s != store.StateQueued {
			t.Fatalf("waiting run after the stop is %q, want queued", s)
		}
	}
	en.cfg.Limits.MaxParallelRuns = 1
	return en, resuming, queued
}

func (en *env) wantAll(state string, runs []*store.Run) {
	en.t.Helper()
	for _, r := range runs {
		if got := en.waitFinal(r.ID); got.State != state {
			en.t.Errorf("run ended %q (%s), want %s", got.State, got.Message, state)
		}
	}
}

// A run that continues after a restart holds locks and has a deadline: it
// gets its slot before the runs that were queued.
func TestRestartingBeforeQueued(t *testing.T) {
	for _, c := range []struct {
		name string
		n    int
	}{{"one", 1}, {"more than slots", 2}} {
		t.Run(c.name, func(t *testing.T) {
			en, resuming, queued := restartWithQueue(t, c.n, nil)
			en.reopen()
			en.wantAll(store.StateSucceeded, resuming)
			en.wantAll(store.StateSucceeded, queued)
			calls := en.fake.Calls()
			first := slices.Index(calls, "q.run")
			if first < 0 || countCalls(calls[:first], "c.test") != c.n {
				t.Errorf("a queued run started before the %d resumed ones had ended: %v", c.n, calls)
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		en, resuming, queued := restartWithQueue(t, 1, nil)
		free := en.reopenFull()
		// A queued run can be cancelled while it waits for the resumed one.
		en.waitActive(queued[0].ID)
		if err := en.e.Cancel(t.Context(), queued[0].ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the queued run is cancelled", func() bool { return en.state(queued[0].ID) == store.StateCancelled })
		en.waitActive(resuming[0].ID)
		if err := en.e.Cancel(t.Context(), resuming[0].ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		free()
		en.wantAll(store.StateInterrupted, resuming)
		en.wantAll(store.StateSucceeded, queued[1:])
	})
	t.Run("too late", func(t *testing.T) {
		en, resuming, queued := restartWithQueue(t, 1, func(c *config.Config) {
			c.Limits.RestartWait = action.Duration(time.Millisecond)
		})
		time.Sleep(5 * time.Millisecond)
		en.reopen()
		en.wantAll(store.StateInterrupted, resuming)
		en.wantAll(store.StateSucceeded, queued)
	})
}

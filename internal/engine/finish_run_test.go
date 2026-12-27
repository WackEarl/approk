package engine

import (
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// The final state of a run is not lost when the store fails to write it: the
// write is repeated, and a write that never succeeds is logged and keeps the
// locks until the next start marks the run as interrupted.
func TestFinishRunStoreError(t *testing.T) {
	// prepare sets the run up, begin lets it go on to its end.
	kinds := []struct {
		name, end string
		prepare   func(t *testing.T, en *env) (id string, begin func())
	}{
		{"run", store.StateSucceeded, func(t *testing.T, en *env) (string, func()) {
			t.Helper()
			lockedAction(en)
			r := en.request("act", nil)
			return r.ID, func() {
				if err := en.approve(r.ID, ApprovalInput{}); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"resumed run", store.StateSucceeded, func(t *testing.T, en *env) (string, func()) {
			t.Helper()
			en.addAction(lockedRestartingAction())
			r := en.startedRestarting("selfrestart")
			return r.ID, en.reopen
		}},
		{"remaining revert", store.StateHaltedReverted, func(t *testing.T, en *env) (string, func()) {
			t.Helper()
			en.lockedHaltingAction("exit 0")
			r := en.finishedRun("halts")
			return r.ID, func() {
				if err := en.startPlannedRevert(r.ID); err != nil {
					t.Fatal(err)
				}
			}
		}},
	}
	for _, k := range kinds {
		trigger := "BEFORE UPDATE OF state ON runs WHEN NEW.state = '" + k.end + "'"
		t.Run(k.name+", once", func(t *testing.T) {
			en, log := newLoggedEnv(t)
			id, begin := k.prepare(t, en)
			finished := countCalls(en.auditEvents(id), "run_finished")
			drop := injectFailure(t, en, "fail_state", trigger)
			var once sync.Once
			log.setHook(func(level slog.Level, msg string) {
				if level == slog.LevelWarn && strings.Contains(msg, "store final state") {
					once.Do(drop)
				}
			})
			begin()
			en.e.Wait()
			if s := en.state(id); s != k.end {
				t.Errorf("run is %q, want %q", s, k.end)
			}
			if s := en.archivedState(id); s != k.end {
				t.Errorf("run.json says %q, want %q", s, k.end)
			}
			if l := en.locks(id); len(l) != 0 {
				t.Errorf("locks = %v, want none", l)
			}
			if n := countCalls(en.auditEvents(id), "run_finished"); n != finished+1 {
				t.Errorf("%d new run_finished audit entries, want 1", n-finished)
			}
			if len(log.find("WARN store final state and release locks failed, retrying", "run="+id, "injected")) != 1 {
				t.Errorf("the failed attempt is not in the log: %q", log.find(id))
			}
		})
		t.Run(k.name+", always", func(t *testing.T) {
			en, log := newLoggedEnv(t)
			id, begin := k.prepare(t, en)
			finished := countCalls(en.auditEvents(id), "run_finished")
			injectFailure(t, en, "fail_state", trigger)
			begin()
			en.e.Wait()
			if s := en.state(id); store.Final(s) {
				t.Errorf("run is %q although the write failed", s)
			}
			if len(log.find("ERROR", "store final state", "run="+id, "injected")) != 1 {
				t.Errorf("the lost final state is not in the log: %q", log.find(id))
			}
			if l := en.locks(id); len(l) != 1 {
				t.Errorf("locks = %v, want them kept", l)
			}
			if n := countCalls(en.auditEvents(id), "run_finished"); n != finished {
				t.Errorf("%d run_finished audit entries for a run that has not finished", n-finished)
			}
			en.e.Shutdown(5 * time.Second)
			en.reopen()
			if s := en.state(id); s != store.StateInterrupted {
				t.Errorf("after the next start the run is %q, want interrupted", s)
			}
			if l := en.locks(id); len(l) != 1 {
				t.Errorf("locks after the next start = %v, want them kept", l)
			}
		})
	}
	// The state can be stored, the locks cannot be released.
	t.Run("locks only", func(t *testing.T) {
		en, log := newLoggedEnv(t)
		id, begin := kinds[0].prepare(t, en)
		injectFailure(t, en, "fail_unlock", "BEFORE DELETE ON locks")
		begin()
		en.e.Wait()
		ev := en.auditEvents(id)
		if s := en.state(id); s != store.StateSucceeded || !slices.Contains(ev, "locks_release_failed") || !slices.Contains(ev, "run_finished") {
			t.Errorf("run is %q, audit %v", s, ev)
		}
		if len(log.find("ERROR", "locks still held", "run="+id)) != 1 {
			t.Errorf("the held locks are not in the log: %q", log.find(id))
		}
	})
	// The pauses between the attempts do not hold up a shutdown.
	t.Run("shutdown", func(t *testing.T) {
		en, log := newLoggedEnv(t)
		en.e.UnlockPauses = []time.Duration{5 * time.Second, 5 * time.Second}
		id, begin := kinds[0].prepare(t, en)
		injectFailure(t, en, "fail_state", "BEFORE UPDATE OF state ON runs WHEN NEW.state = 'succeeded'")
		begin()
		eventually(t, "the first attempt has failed", func() bool { return len(log.find("WARN store final state", id)) == 1 })
		start := time.Now()
		en.e.Shutdown(8 * time.Second)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("Shutdown took %v", d)
		}
		if len(log.find("ERROR", "store final state", id)) != 1 {
			t.Errorf("the lost final state is not in the log: %q", log.find(id))
		}
	})
}

// A revert run that continued after a restart of approk is recorded at the run
// it reverts, like one that never stopped.
func TestFinishRunOfResumedRevertRun(t *testing.T) {
	en := newEnv(t, nil)
	lockedAction(en)
	original := en.finishedRun("act")
	en.addAction(restartingAction())
	r := en.startedRestarting("selfrestart")
	if _, err := openSide(t, en).Exec(`UPDATE runs SET revert_of = ? WHERE id = ?`, original.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	en.reopen()
	if got := en.waitFinal(r.ID); got.State != store.StateSucceeded {
		t.Fatalf("run is %q (%s)", got.State, got.Message)
	}
	if ev := en.auditEvents(original.ID); countCalls(ev, "revert_finished") != 1 {
		t.Errorf("audit of the original run %v, want one revert_finished", ev)
	}
}

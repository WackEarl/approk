package engine

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// A run that waits for a slot holds no locks, and a run that waits for locks
// holds no slot (Vikunja 564).

const otherTarget = "container:db"

// addTargetAction adds an action with one part that locks target.
func (en *env) addTargetAction(id, target, code string) {
	en.t.Helper()
	p := part(id, action.Safe, code)
	p.Targets = []string{target}
	en.addAction(action.Action{ID: id, Title: "t", Parts: []action.Part{p}})
}

// started requests and approves an action.
func (en *env) started(id string) *store.Run {
	en.t.Helper()
	r := en.request(id, nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		en.t.Fatal(err)
	}
	return r
}

// waitPrepared waits until a run had its first slot: it opens its log then.
func (en *env) waitPrepared(r *store.Run) {
	en.t.Helper()
	eventually(en.t, "run "+r.ID+" had a slot", func() bool { return exists(filepath.Join(r.ArchivePath, "run.log")) })
}

func (en *env) waitSucceeded(what string, r *store.Run) {
	en.t.Helper()
	eventually(en.t, what+" has succeeded", func() bool { return en.state(r.ID) == store.StateSucceeded })
}

func TestLockWaitDoesNotHoldSlot(t *testing.T) {
	twoSlots := func(c *config.Config) {
		longLockWait(c)
		c.Limits.MaxParallelRuns = 2
	}
	t.Run("runs", func(t *testing.T) {
		en := newEnv(t, twoSlots)
		en.addTargetAction("on-a", testTarget, "exit 0")
		en.addTargetAction("on-b", otherTarget, "exit 0")
		release := en.holdTarget()
		r1, r2 := en.started("on-a"), en.started("on-a")
		en.waitPrepared(r1)
		en.waitPrepared(r2)
		en.waitSucceeded("the run on the other target", en.started("on-b"))
		for _, r := range []*store.Run{r1, r2} {
			if s := en.state(r.ID); s != store.StateQueued {
				t.Errorf("a run on the locked target is %q, want it queued", s)
			}
		}
		release()
		en.waitSucceeded("the first run on the target", r1)
		en.waitSucceeded("the second run on the target", r2)
	})
	t.Run("remaining revert", func(t *testing.T) {
		en := newEnv(t, twoSlots)
		en.lockedHaltingAction("exit 0")
		en.addTargetAction("on-a", testTarget, "exit 0")
		en.addTargetAction("on-b", otherTarget, "exit 0")
		halted := en.finishedRun("halts")
		release := en.holdTarget()
		if err := en.startPlannedRevert(halted.ID); err != nil {
			t.Fatal(err)
		}
		r := en.started("on-a")
		en.waitPrepared(r)
		time.Sleep(100 * time.Millisecond) // the revert is at the lock too
		en.waitSucceeded("the run on the other target", en.started("on-b"))
		if s := en.state(halted.ID); s != store.StateReverting {
			t.Errorf("the remaining revert is %q, want it waiting", s)
		}
		release()
		en.waitSucceeded("the run on the target", r)
		if got := en.waitFinal(halted.ID); got.State != store.StateHaltedReverted {
			t.Errorf("the remaining revert ended %q (%s)", got.State, got.Message)
		}
	})
}

func TestSlotWaitDoesNotHoldLocks(t *testing.T) {
	const lockWait = time.Second
	setup := func(t *testing.T) *env {
		t.Helper()
		en := newEnv(t, func(c *config.Config) { c.Locks.WaitTimeout = action.Duration(lockWait) })
		// The second run finds the target locked by the first one.
		en.addTargetAction("on-a", testTarget, "sleep 200ms")
		return en
	}
	// waitWithoutLocks looks at the runs for longer than locks.wait_timeout.
	waitWithoutLocks := func(t *testing.T, en *env, runs ...*store.Run) {
		t.Helper()
		for end := time.Now().Add(lockWait + 300*time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			for _, r := range runs {
				if l := en.locks(r.ID); len(l) != 0 {
					t.Fatalf("a run that waits for a slot holds the locks %v", l)
				}
				if s := en.state(r.ID); s != store.StateQueued {
					t.Fatalf("a run that waits for a slot is %q", s)
				}
			}
		}
	}
	t.Run("first wait", func(t *testing.T) {
		en := setup(t)
		free := fillSlots(en.e)
		r1, r2 := en.started("on-a"), en.started("on-a")
		en.waitActive(r1.ID)
		en.waitActive(r2.ID)
		waitWithoutLocks(t, en, r1, r2)
		free()
		for _, r := range []*store.Run{r1, r2} {
			if got := en.waitFinal(r.ID); got.State != store.StateSucceeded {
				t.Errorf("run ended %q (%s), want succeeded", got.State, got.Message)
			}
		}
	})
	t.Run("after a wait for the lock", func(t *testing.T) {
		en := setup(t)
		release := en.holdTarget()
		r := en.started("on-a")
		en.waitPrepared(r)
		free := fillSlots(en.e)
		release()
		waitWithoutLocks(t, en, r)
		free()
		if got := en.waitFinal(r.ID); got.State != store.StateSucceeded {
			t.Errorf("run ended %q (%s), want succeeded", got.State, got.Message)
		}
	})
}

// limits.queued_max_age counts for every wait for a slot, also for those
// between two attempts to take the locks.
func TestQueuedAgeWhileWaitingForLocks(t *testing.T) {
	for name, full := range map[string]bool{"no slot": true, "free slot": false} {
		t.Run(name, func(t *testing.T) {
			en := newEnv(t, func(c *config.Config) {
				longLockWait(c)
				c.Limits.QueuedMaxAge = action.Duration(time.Second)
			})
			en.addTargetAction("on-a", testTarget, "exit 0")
			defer en.holdTarget()()
			r := en.started("on-a")
			en.waitPrepared(r)
			if full {
				defer fillSlots(en.e)()
			}
			got := en.waitFinal(r.ID)
			if got.State != store.StateQueuedTimeout || !strings.Contains(got.Message, queuedAgeMessage) {
				t.Errorf("run ended %q (%s), want queued_timeout: %s", got.State, got.Message, queuedAgeMessage)
			}
		})
	}
}

// The wait for a slot between two attempts to take the locks does not count for
// locks.wait_timeout, although the target is still locked afterwards.
func TestSlotWaitBetweenLockAttempts(t *testing.T) {
	const lockWait = time.Second
	en := newEnv(t, func(c *config.Config) { c.Locks.WaitTimeout = action.Duration(lockWait) })
	en.addTargetAction("on-a", testTarget, "exit 0")
	release := en.holdTarget()
	r := en.started("on-a")
	en.waitPrepared(r)
	free := fillSlots(en.e)
	time.Sleep(lockWait + 300*time.Millisecond)
	free()
	time.Sleep(100 * time.Millisecond) // several attempts find the target locked
	if s := en.state(r.ID); s != store.StateQueued {
		t.Errorf("the run is %q while the target is locked, want queued", s)
	}
	release()
	if got := en.waitFinal(r.ID); got.State != store.StateSucceeded {
		t.Errorf("run ended %q (%s), want succeeded", got.State, got.Message)
	}
}

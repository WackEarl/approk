package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// Shutdown stops a run that is executing: the run is recorded as interrupted
// (not cancelled and not reverted), keeps its lock for a person to release,
// and a run that waits for that lock stays queued so that the next start
// continues it.
func TestShutdownInterruptsActiveRunAndKeepsLocks(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Locks.WaitTimeout = action.Duration(time.Minute) })
	slow := part("a", action.Reversible, "sleep 60s")
	slow.Targets = []string{"container:web"}
	slow.Timeout = action.Duration(2 * time.Minute)
	en.addAction(action.Action{ID: "slow", Title: "t", Parts: []action.Part{slow}})
	fast := part("b", action.Safe, "exit 0")
	fast.Targets = []string{"container:web"}
	en.addAction(action.Action{ID: "fast", Title: "t", Parts: []action.Part{fast}})

	r1 := en.request("slow", nil)
	if err := en.approve(r1.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.waitState(r1.ID, store.StateRunning)
	r2 := en.request("fast", nil)
	if err := en.approve(r2.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // r2 now waits for the lock of r1

	start := time.Now()
	en.e.Shutdown(5 * time.Second)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Shutdown with an active run took %v, want a prompt stop", d)
	}

	got, err := en.st.GetRun(t.Context(), r1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.StateInterrupted {
		t.Errorf("active run after Shutdown is %q (%s), want %q", got.State, got.Message, store.StateInterrupted)
	}
	locks, err := en.st.LocksOf(t.Context(), r1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(locks, []string{"container:web"}) {
		t.Errorf("locks after Shutdown = %v, want the target kept", locks)
	}
	if calls := en.fake.Calls(); slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "revert") }) {
		t.Errorf("a revert ran during the shutdown: %v", calls)
	}
	if got, _ := en.st.GetRun(t.Context(), r2.ID); got == nil || got.State != store.StateQueued {
		t.Errorf("waiting run after Shutdown is %v, want it still queued", got)
	}
	log, err := os.ReadFile(filepath.Join(got.ArchivePath, "run.log"))
	if err != nil || !strings.Contains(string(log), "shut down") {
		t.Errorf("run log does not say that approk shut down: %q, %v", log, err)
	}
	if !slices.Contains(en.auditEvents(r1.ID), "run_finished") {
		t.Errorf("no run_finished audit entry: %v", en.auditEvents(r1.ID))
	}
}

// A dry run that a shutdown stops must be told why (the cancellation cause is
// ErrShutdown): the executors then kill within the shutdown budget instead
// of after kill_grace.
func TestShutdownStopsDryRunWithShutdownCause(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Reversible, "sleep 60s")}})
	if _, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "", "", true); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(en.fake.Calls(), "a.dryrun") {
		if time.Now().After(deadline) {
			t.Fatal("the dry run did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	en.e.Shutdown(5 * time.Second)
	causes := en.fake.Causes()
	if len(causes) != 1 || !errors.Is(causes[0], ErrShutdown) {
		t.Errorf("cancellation cause of the dry run after Shutdown = %v, want [%v]", causes, ErrShutdown)
	}
}

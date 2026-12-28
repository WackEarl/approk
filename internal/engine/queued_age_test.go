package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// A run that is queued for longer than limits.queued_max_age does not start
// (#518, A8 of #398): it ends as queued_timeout, while it waits for a slot and
// when approk starts again. The age counts from the decision.

const queuedAgeMessage = "queued for longer than limits.queued_max_age"

// runBehindTheSlot makes the single slot busy with a run that sleeps and
// returns the run that then waits for the slot (its part "b" never runs).
func (en *env) runBehindTheSlot(t *testing.T) *store.Run {
	t.Helper()
	slow := part("a", action.Reversible, "sleep 60s")
	slow.Timeout = action.Duration(2 * time.Minute)
	en.addAction(action.Action{ID: "slow", Title: "t", Parts: []action.Part{slow}})
	en.addAction(action.Action{ID: "fast", Title: "t", Parts: []action.Part{part("b", action.Safe, "exit 0")}})
	r1 := en.request("slow", nil)
	if err := en.approve(r1.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.waitState(r1.ID, store.StateRunning)
	r2 := en.request("fast", nil)
	if err := en.approve(r2.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	return r2
}

// neverStarted checks that no part of the run ran and none left pending.
func (en *env) neverStarted(t *testing.T, r *store.Run) {
	t.Helper()
	for _, c := range en.fake.Calls() {
		if strings.HasPrefix(c, "b.") {
			t.Errorf("part b ran: %v", en.fake.Calls())
		}
	}
	got, err := en.st.GetRun(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ps := partStates(got); !slices.Equal(ps, []string{"b=pending"}) {
		t.Errorf("parts %v, want [b=pending]", ps)
	}
	if !got.StartedAt.IsZero() {
		t.Errorf("the run has a start time %v", got.StartedAt)
	}
	if slices.Contains(en.auditEvents(r.ID), "run_started") {
		t.Errorf("audit has run_started: %v", en.auditEvents(r.ID))
	}
}

// ageRun sets created_at and decided_at of a run in the database.
func (en *env) ageRun(t *testing.T, runID string, created, decided time.Duration) {
	t.Helper()
	const layout = "2006-01-02T15:04:05.000000000Z"
	db := openSide(t, en)
	now := time.Now()
	if _, err := db.Exec(`UPDATE runs SET created_at = ? WHERE id = ?`, now.Add(-created).UTC().Format(layout), runID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE approvals SET decided_at = ? WHERE run_id = ?`, now.Add(-decided).UTC().Format(layout), runID); err != nil {
		t.Fatal(err)
	}
}

func TestQueuedRunWaitingForSlotTimesOut(t *testing.T) {
	en := newEnv(t, func(c *config.Config) {
		c.Limits.MaxParallelRuns = 1
		c.Limits.QueuedMaxAge = action.Duration(300 * time.Millisecond)
	})
	r2 := en.runBehindTheSlot(t)
	start := time.Now()
	// Not en.wait: it also waits for the run that holds the slot (60s).
	for got, _ := en.st.GetRun(t.Context(), r2.ID); !store.Final(got.State); got, _ = en.st.GetRun(t.Context(), r2.ID) {
		if time.Since(start) > 3*time.Second {
			t.Fatalf("run %s is still %s after 3s", r2.ID, got.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, _ := en.st.GetRun(t.Context(), r2.ID)
	if got.State != store.StateQueuedTimeout || !strings.Contains(got.Message, queuedAgeMessage) {
		t.Fatalf("run %s %q, want queued_timeout: %s", got.State, got.Message, queuedAgeMessage)
	}
	en.neverStarted(t, got)
	if ev := en.auditEvents(r2.ID); !slices.Contains(ev, "run_finished") {
		t.Errorf("audit %v has no run_finished", ev)
	}
}

func TestQueuedRunTooOldAfterRestartDoesNotStart(t *testing.T) {
	// Many too old runs, not one: without the check right after GetRun, the
	// wait for a slot against the (already fired) age timer is a coin flip per
	// run, so one run would catch a missing check only half of the time. With 16
	// runs a missing check lets one start with a chance of 1 - 2^-16.
	const n = 16
	en := newEnv(t, func(c *config.Config) { c.Limits.MaxParallelRuns = 1 }) // default age: 3h
	runs := []*store.Run{en.runBehindTheSlot(t)}
	for len(runs) < n {
		r := en.request("fast", nil)
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, r)
	}
	en.e.Shutdown(5 * time.Second)
	for _, r := range runs {
		if got, _ := en.st.GetRun(t.Context(), r.ID); got == nil || got.State != store.StateQueued {
			t.Fatalf("waiting run after Shutdown is %v, want it still queued", got)
		}
		en.ageRun(t, r.ID, 4*time.Hour, 4*time.Hour)
	}
	en.reopen()
	for _, r := range runs {
		got := en.wait(r.ID)
		if got.State != store.StateQueuedTimeout || !strings.Contains(got.Message, queuedAgeMessage) {
			t.Fatalf("run %s %q, want queued_timeout: %s", got.State, got.Message, queuedAgeMessage)
		}
		en.neverStarted(t, got)
	}
}

func TestQueuedAgeCountsFromTheDecision(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Limits.MaxParallelRuns = 1 })
	r2 := en.runBehindTheSlot(t)
	en.e.Shutdown(5 * time.Second)
	en.ageRun(t, r2.ID, 4*time.Hour, time.Minute) // requested long ago, decided a minute ago
	en.reopen()
	if got := en.wait(r2.ID); got.State != store.StateSucceeded {
		t.Fatalf("run %s %q, want succeeded", got.State, got.Message)
	}
}

// A run that is too old does not start, also when a slot is free: select would
// pick the slot half of the time.
func TestQueuedAgeWinsOverFreeSlot(t *testing.T) {
	en := newEnv(t, nil)
	for range 50 {
		sl := &slot{e: en.e, notAfter: time.Now().Add(-time.Second)}
		if err := sl.take(t.Context()); !errors.Is(err, errWaitedTooLong) || sl.held {
			t.Fatalf("take() = slot %v, %v; want %v", sl.held, err, errWaitedTooLong)
		}
	}
	if n := len(en.e.sem); n != 0 {
		t.Errorf("%d slots are still taken", n)
	}
}

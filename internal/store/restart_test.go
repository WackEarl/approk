package store

import (
	"slices"
	"testing"
	"time"
)

// A running run moves to "restarting" with a deadline, keeps its start time
// and its locks, and moves back to "running" without a new start time.
func TestRestartingRunKeepsStartAndLocks(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.CreateRun(ctx, twoPartRun("r1", StateQueued), nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.SetRunState(ctx, "r1", []string{StateQueued}, StateRunning, ""); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if holder, err := s.TryLock(ctx, "r1", []string{"container:web"}); holder != "" || err != nil {
		t.Fatal(holder, err)
	}
	before, _ := s.GetRun(ctx, "r1")

	deadline := time.Now().Add(5 * time.Minute).Truncate(time.Second)
	if ok, err := s.SetRestarting(ctx, "r1", deadline, "waiting"); !ok || err != nil {
		t.Fatalf("SetRestarting() = %v, %v", ok, err)
	}
	if ok, _ := s.SetRestarting(ctx, "r1", deadline, "again"); ok {
		t.Error("SetRestarting() on a run that is not running = true")
	}
	r, _ := s.GetRun(ctx, "r1")
	if r.State != StateRestarting || r.Message != "waiting" || Final(r.State) {
		t.Errorf("run = %q (%q), final %v; want restarting, not final", r.State, r.Message, Final(r.State))
	}
	if d, err := s.RestartDeadline(ctx, "r1"); err != nil || !d.Equal(deadline) {
		t.Errorf("RestartDeadline() = %v, %v; want %v", d, err, deadline)
	}
	if locks, _ := s.LocksOf(ctx, "r1"); !slices.Equal(locks, []string{"container:web"}) {
		t.Errorf("locks = %v", locks)
	}
	if n, _ := s.CountRunsInStates(ctx, []string{StateRestarting}); n != 1 {
		t.Errorf("CountRunsInStates(restarting) = %d", n)
	}
	// MarkInterrupted leaves a waiting run alone.
	if ids, err := s.MarkInterrupted(ctx, time.Now()); err != nil || len(ids) != 0 {
		t.Errorf("MarkInterrupted() = %v, %v; want nothing", ids, err)
	}

	if ok, err := s.ResumeRun(ctx, "r1"); !ok || err != nil {
		t.Fatalf("ResumeRun() = %v, %v", ok, err)
	}
	if ok, _ := s.ResumeRun(ctx, "r1"); ok {
		t.Error("ResumeRun() on a run that is not restarting = true")
	}
	after, _ := s.GetRun(ctx, "r1")
	if after.State != StateRunning || after.Message != "" || !after.StartedAt.Equal(before.StartedAt) {
		t.Errorf("run after the resume = %q (%q), started %v (was %v)", after.State, after.Message, after.StartedAt, before.StartedAt)
	}
	if d, _ := s.RestartDeadline(ctx, "r1"); !d.IsZero() {
		t.Errorf("deadline after the resume = %v, want none", d)
	}
}

// MarkRestarting takes the runs that were running when approk was killed and
// whose part had started to restart it; other running runs are left to
// MarkInterrupted.
func TestMarkRestartingOnlyTakesRunsWithARestartingPart(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	for _, id := range []string{"restarts", "plain"} {
		if err := s.CreateRun(ctx, twoPartRun(id, StateRunning), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.UpdatePart(ctx, "restarts", &RunPart{Idx: 1, Category: "safe", State: PartAwaitingRestart}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdatePart(ctx, "plain", &RunPart{Idx: 1, Category: "safe", State: "running"}); err != nil {
		t.Fatal(err)
	}
	ids, err := s.MarkRestarting(ctx, time.Now().Add(time.Minute))
	if err != nil || !slices.Equal(ids, []string{"restarts"}) {
		t.Fatalf("MarkRestarting() = %v, %v; want [restarts]", ids, err)
	}
	if r, _ := s.GetRun(ctx, "restarts"); r.State != StateRestarting {
		t.Errorf("restarts is %q", r.State)
	}
	if r, _ := s.GetRun(ctx, "plain"); r.State != StateRunning {
		t.Errorf("plain is %q, want it untouched", r.State)
	}
	if ids, _ := s.MarkInterrupted(ctx, time.Now()); !slices.Equal(ids, []string{"plain"}) {
		t.Errorf("MarkInterrupted() = %v, want [plain]", ids)
	}
}

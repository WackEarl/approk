package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func twoPartRun(id, state string) *Run {
	r := newRun(id, "c1", state)
	r.Parts = []*RunPart{
		{Idx: 0, PartID: "p1", Category: "reversible", Executor: "x", State: "pending"},
		{Idx: 1, PartID: "p2", Category: "safe", Executor: "x", State: "pending"},
	}
	return r
}

// Approving queues the run and applies the categories the approver
// confirmed; the run takes the strictest one.
func TestApproveQueuesTheRunWithConfirmedCategories(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.CreateRun(ctx, twoPartRun("r1", StatePendingApproval), &Approval{ID: "a1", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.PendingApprovals(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != "a1" {
		t.Fatalf("PendingApprovals() = %v, %v; want a1", pending, err)
	}
	a := &Approval{ID: "a1", RunID: "r1", BindingHash: "bind", BackupEnabled: true, DecidedBy: "alice",
		ConfirmedCategories: map[string]string{"p1": "irreversible", "p2": "safe"}}
	if err := s.Approve(ctx, a); err != nil {
		t.Fatalf("Approve() = %v", err)
	}
	r, err := s.GetRun(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if r.State != StateQueued || r.BindingHash != "bind" || !r.BackupEnabled || r.Category != "irreversible" {
		t.Errorf("run after approval = state %q, binding %q, backup %v, category %q; want queued, bind, true, irreversible", r.State, r.BindingHash, r.BackupEnabled, r.Category)
	}
	if r.Parts[0].Category != "irreversible" {
		t.Errorf("part p1 category = %q, want the confirmed irreversible", r.Parts[0].Category)
	}
	got, err := s.GetApproval(ctx, "a1")
	if err != nil || got.State != "approved" || got.DecidedBy != "alice" || got.ConfirmedCategories["p1"] != "irreversible" {
		t.Errorf("GetApproval() = %+v, %v", got, err)
	}
	if byRun, err := s.ApprovalByRun(ctx, "r1"); err != nil || byRun.ID != "a1" {
		t.Errorf("ApprovalByRun() = %+v, %v", byRun, err)
	}
	if pending, _ := s.PendingApprovals(ctx); len(pending) != 0 {
		t.Errorf("PendingApprovals() after approval = %d, want none", len(pending))
	}
	// A decision is final.
	if err := s.Approve(ctx, a); err == nil {
		t.Error("Approve() twice = nil, want an error")
	}
	if _, err := s.GetApproval(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetApproval(unknown) = %v, want ErrNotFound", err)
	}
	if _, err := s.ApprovalByRun(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ApprovalByRun(unknown) = %v, want ErrNotFound", err)
	}
}

func TestApproveRefusesAnExpiredApproval(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.CreateRun(ctx, newRun("r1", "c1", StatePendingApproval), &Approval{ID: "a1", State: "pending", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(ctx, &Approval{ID: "a1", RunID: "r1"}); err == nil {
		t.Fatal("Approve(expired) = nil, want an error")
	}
	if r, _ := s.GetRun(ctx, "r1"); r.State != StatePendingApproval {
		t.Errorf("run state after a refused approval = %q, want it unchanged", r.State)
	}
	exp, err := s.ExpiredApprovals(ctx, time.Now())
	if err != nil || len(exp) != 1 || exp[0].ID != "a1" {
		t.Fatalf("ExpiredApprovals(now) = %v, %v; want a1", exp, err)
	}
	if none, _ := s.ExpiredApprovals(ctx, time.Now().Add(-time.Hour)); len(none) != 0 {
		t.Errorf("ExpiredApprovals(an hour ago) = %d, want none", len(none))
	}
}

func TestCloseApproval(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.CreateRun(ctx, newRun("r1", "c1", StatePendingApproval), &Approval{ID: "a1", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseApproval(ctx, "a1", "denied", "alice", "too risky", StateDenied, "denied by alice"); err != nil {
		t.Fatalf("CloseApproval() = %v", err)
	}
	a, _ := s.GetApproval(ctx, "a1")
	if a.State != "denied" || a.DecidedBy != "alice" || a.DenyReason != "too risky" || a.DecidedAt.IsZero() {
		t.Errorf("approval after closing = %+v", a)
	}
	r, _ := s.GetRun(ctx, "r1")
	if r.State != StateDenied || r.Message != "denied by alice" || r.FinishedAt.IsZero() {
		t.Errorf("run after closing = state %q, message %q, finished %v", r.State, r.Message, r.FinishedAt)
	}
	if err := s.CloseApproval(ctx, "a1", "denied", "bob", "", StateDenied, ""); err == nil {
		t.Error("CloseApproval(twice) = nil, want an error")
	}
}

func TestRunStateAndBookkeeping(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.CreateRun(ctx, twoPartRun("r1", StateQueued), nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.SetRunState(ctx, "r1", []string{StatePendingApproval}, StateRunning, ""); err != nil || ok {
		t.Fatalf("SetRunState(from the wrong state) = %v, %v; want false", ok, err)
	}
	if ok, err := s.SetRunState(ctx, "r1", []string{StateQueued}, StateRunning, "go"); err != nil || !ok {
		t.Fatalf("SetRunState(queued to running) = %v, %v", ok, err)
	}
	if r, _ := s.GetRun(ctx, "r1"); r.StartedAt.IsZero() || !r.FinishedAt.IsZero() {
		t.Errorf("running run has started %v, finished %v; want a start and no end", r.StartedAt, r.FinishedAt)
	}
	if err := s.SetDryRun(ctx, "r1", "ok", "would change 2 files"); err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(time.Hour)
	if err := s.SetWorkdirCleanup(ctx, "r1", due); err != nil {
		t.Fatal(err)
	}
	if none, _ := s.RunsWithWorkdirDue(ctx, time.Now()); len(none) != 0 {
		t.Errorf("RunsWithWorkdirDue(now) = %d, want none before the time", len(none))
	}
	if busy, _ := s.RunsWithWorkdirDue(ctx, due.Add(time.Minute)); len(busy) != 0 {
		t.Errorf("RunsWithWorkdirDue(running) = %d, want none while the run works", len(busy))
	}
	if ok, err := s.SetRunState(ctx, "r1", []string{StateRunning}, StateHalted, ""); err != nil || !ok {
		t.Fatalf("SetRunState(running to halted) = %v, %v", ok, err)
	}
	dueRuns, err := s.RunsWithWorkdirDue(ctx, due.Add(time.Minute))
	if err != nil || len(dueRuns) != 1 || dueRuns[0].ID != "r1" {
		t.Fatalf("RunsWithWorkdirDue(after) = %v, %v; want r1", dueRuns, err)
	}
	if ok, err := s.SetRunState(ctx, "r1", []string{StateHalted}, StateRunning, "go"); err != nil || !ok {
		t.Fatalf("SetRunState(halted to running) = %v, %v", ok, err)
	}

	code, passed := 3, true
	p := &RunPart{Idx: 1, Category: "safe", State: "done", ExitCode: &code, TestPassed: &passed, TestAttempts: 2, Reverted: true,
		Message: "fine", Sandbox: "landlock", StartedAt: time.Now().Add(-time.Second), FinishedAt: time.Now()}
	if err := s.UpdatePart(ctx, "r1", p); err != nil {
		t.Fatal(err)
	}
	r, _ := s.GetRun(ctx, "r1")
	if r.DryRunState != "ok" || r.DryRunResult != "would change 2 files" {
		t.Errorf("dry run = %q %q", r.DryRunState, r.DryRunResult)
	}
	got := r.Parts[1]
	if got.State != "done" || got.ExitCode == nil || *got.ExitCode != 3 || got.TestPassed == nil || !*got.TestPassed ||
		got.TestAttempts != 2 || !got.Reverted || got.Sandbox != "landlock" || got.StartedAt.IsZero() {
		t.Errorf("part after UpdatePart = %+v", got)
	}
	if r.Parts[0].ExitCode != nil || r.Parts[0].TestPassed != nil {
		t.Errorf("the other part got an exit code or test result: %+v", r.Parts[0])
	}

	if ok, _ := s.SetRunState(ctx, "r1", []string{StateRunning}, StateSucceeded, "done"); !ok {
		t.Fatal("SetRunState(running to succeeded) = false")
	}
	if r, _ = s.GetRun(ctx, "r1"); r.FinishedAt.IsZero() {
		t.Error("a finished run has no finish time")
	}
}

func TestListRunsFilters(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	for _, tc := range []struct{ id, client, action, state string }{
		{"r1", "c1", "a", StateSucceeded}, {"r2", "c2", "a", StateDenied}, {"r3", "c1", "b", StateSucceeded}, {"r4", "c1", "a", StateDenied},
	} {
		r := newRun(tc.id, tc.client, tc.state)
		r.ActionID = tc.action
		if err := s.CreateRun(ctx, r, nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	ids := func(f RunFilter) []string {
		t.Helper()
		rs, err := s.ListRuns(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rs {
			out = append(out, r.ID)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		f    RunFilter
		want []string
	}{
		{"all, newest first", RunFilter{}, []string{"r4", "r3", "r2", "r1"}},
		{"by client", RunFilter{ClientID: "c1"}, []string{"r4", "r3", "r1"}},
		{"by action", RunFilter{ActionID: "b"}, []string{"r3"}},
		{"by states", RunFilter{States: []string{StateDenied}}, []string{"r4", "r2"}},
		{"combined", RunFilter{ClientID: "c1", ActionID: "a", States: []string{StateDenied, StateSucceeded}}, []string{"r4", "r1"}},
		{"limit", RunFilter{Limit: 2}, []string{"r4", "r3"}},
	} {
		if got := ids(tc.f); !slices.Equal(got, tc.want) {
			t.Errorf("ListRuns(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLockTargetsAreReleasedAndListed(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if holder, err := s.TryLock(ctx, "r1", []string{"db", "host"}); err != nil || holder != "" {
		t.Fatalf("TryLock(r1) = %q, %v", holder, err)
	}
	if holder, _ := s.TryLock(ctx, "r2", []string{"cache", "host"}); holder == "" {
		t.Fatal("TryLock(r2) took a target that r1 holds")
	}
	if got, _ := s.LocksOf(ctx, "r2"); len(got) != 0 {
		t.Errorf("a refused TryLock left locks behind: %v", got)
	}
	released, err := s.UnlockTargets(ctx, "r1")
	if err != nil || !slices.Equal(released, []string{"db", "host"}) {
		t.Fatalf("UnlockTargets(r1) = %v, %v; want db and host, sorted", released, err)
	}
	if got, _ := s.LocksOf(ctx, "r1"); len(got) != 0 {
		t.Errorf("LocksOf(r1) after releasing = %v", got)
	}
	if again, err := s.UnlockTargets(ctx, "r1"); err != nil || len(again) != 0 {
		t.Errorf("UnlockTargets(r1) twice = %v, %v; want none", again, err)
	}
}

// A restart marks the runs that were active as interrupted and keeps their locks.
func TestMarkInterruptedKeepsTheLocks(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	r := twoPartRun("r1", StateRunning)
	r.Parts[0].State = "running"
	if err := s.CreateRun(ctx, r, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, newRun("r2", "c1", StateSucceeded), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TryLock(ctx, "r1", []string{"host"}); err != nil {
		t.Fatal(err)
	}
	ids, err := s.MarkInterrupted(ctx, time.Now())
	if err != nil || !slices.Equal(ids, []string{"r1"}) {
		t.Fatalf("MarkInterrupted() = %v, %v; want only r1", ids, err)
	}
	got, _ := s.GetRun(ctx, "r1")
	if got.State != StateInterrupted || got.FinishedAt.IsZero() {
		t.Errorf("run after the restart = state %q, finished %v", got.State, got.FinishedAt)
	}
	if got.Parts[0].Message != "interrupted" {
		t.Errorf("active part message = %q, want interrupted", got.Parts[0].Message)
	}
	if locks, _ := s.LocksOf(ctx, "r1"); !slices.Equal(locks, []string{"host"}) {
		t.Errorf("LocksOf(r1) = %v, want the lock kept until a human releases it", locks)
	}
	if r2, _ := s.GetRun(ctx, "r2"); r2.State != StateSucceeded {
		t.Errorf("a finished run was touched: %q", r2.State)
	}
}

// A failure while the parts are written leaves the run as it was, and the
// caller learns of it. So does one while the cleanup time is written.
func TestMarkInterruptedAtomic(t *testing.T) {
	for name, trigger := range map[string]string{
		"parts":        "BEFORE UPDATE ON run_parts",
		"cleanup time": "BEFORE UPDATE OF workdir_cleanup_at ON runs",
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			ctx := t.Context()
			r := twoPartRun("r1", StateRunning)
			r.Parts[0].State = "running"
			if err := s.CreateRun(ctx, r, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail `+trigger+` BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
				t.Fatal(err)
			}
			if _, err := s.MarkInterrupted(ctx, time.Now()); err == nil || !strings.Contains(err.Error(), "injected") {
				t.Fatalf("MarkInterrupted() = %v, want the injected error", err)
			}
			got, err := s.GetRun(ctx, "r1")
			if err != nil {
				t.Fatal(err)
			}
			if got.State != StateRunning || !got.FinishedAt.IsZero() || !got.WorkdirCleanupAt.IsZero() || got.Parts[0].Message != "" {
				t.Errorf("run changed: state %q, finished %v, cleanup %v, part %q", got.State, got.FinishedAt, got.WorkdirCleanupAt, got.Parts[0].Message)
			}
		})
	}
}

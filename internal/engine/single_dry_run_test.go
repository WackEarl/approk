package engine

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// raceFake is a fake executor for tests of what happens between two steps of
// the engine. Approve and StartDryRun ask for the isolation after they have
// read the run and before they write.
type raceFake struct {
	*fakeExec
	mu          sync.Mutex
	onIsolation func()        // called outside mu for every question
	dryRunGate  chan struct{} // a dry run waits here before its first script
}

func (f *raceFake) Isolation() string {
	f.mu.Lock()
	hook := f.onIsolation
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return ""
}

// meet makes the next n questions wait for each other.
func (f *raceFake) meet(n int) {
	arrived, all := 0, make(chan struct{})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onIsolation = func() {
		f.mu.Lock()
		arrived++
		if arrived == n {
			close(all)
		}
		f.mu.Unlock()
		<-all
	}
}

// interpose runs do in the middle of the next Approve or StartDryRun.
func (f *raceFake) interpose(do func()) {
	var once sync.Once
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onIsolation = func() {
		first := false
		once.Do(func() { first = true })
		if first { // do asks for the isolation too
			do()
		}
	}
}

func (f *raceFake) Prepare(ctx context.Context, runID string) (executor.Session, error) {
	if f.dryRunGate != nil && strings.HasSuffix(runID, dryRunWorkdirSuffix) {
		select {
		case <-f.dryRunGate:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
	return f.fakeExec.Prepare(ctx, runID)
}

// newRaceEnv has a pending run of an action with one part.
func newRaceEnv(t *testing.T, code string, tweak func(*config.Config)) (*env, *raceFake, *store.Run) {
	t.Helper()
	en := newEnv(t, tweak)
	f := &raceFake{fakeExec: en.fake}
	en.e.execs["fake"] = f
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Reversible, code)}})
	return en, f, en.request("act", nil)
}

func (en *env) dryRunState(runID string) string {
	en.t.Helper()
	r, err := en.st.GetRun(context.Background(), runID)
	if err != nil {
		en.t.Fatal(err)
	}
	return r.DryRunState
}

// Of many starts at the same moment, all of which have read the run before
// the first one writes, exactly one starts a dry run.
func TestStartDryRunOnce(t *testing.T) {
	const starts = 20
	en, f, r := newRaceEnv(t, "exit 0", nil)
	f.dryRunGate = make(chan struct{})
	f.meet(starts)
	errs := make([]error, starts)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = en.e.StartDryRun(t.Context(), r.ID, approver) })
	}
	wg.Wait()
	started, refused := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			started++
		case errors.Is(err, ErrConflict):
			refused++
		default:
			t.Errorf("StartDryRun() = %v", err)
		}
	}
	if started != 1 || refused != starts-1 {
		t.Errorf("%d started, %d refused; want 1 and %d", started, refused, starts-1)
	}
	close(f.dryRunGate)
	en.e.Wait()
	if n := countCalls(en.fake.Calls(), "a.dryrun"); n != 1 {
		t.Errorf("the script ran %d times, want once", n)
	}
	if n := countCalls(en.auditEvents(r.ID), "dry_run_started"); n != 1 {
		t.Errorf("%d audit entries dry_run_started, want 1", n)
	}

	if err := en.e.StartDryRun(t.Context(), r.ID, approver); err != nil {
		t.Fatalf("a new start after the end: %v", err)
	}
	en.e.Wait()
	if n := countCalls(en.fake.Calls(), "a.dryrun"); n != 2 {
		t.Errorf("the script ran %d times after the second start, want 2", n)
	}
}

// A dry run and the run itself never overlap: an approval is refused while a
// dry run is running, and the other way round, also when one of them comes
// between the check and the write of the other.
func TestApproveDuringDryRun(t *testing.T) {
	t.Run("at the same moment", func(t *testing.T) {
		en, f, r := newRaceEnv(t, "sleep 60s", nil)
		f.meet(2)
		var startErr, approveErr error
		var wg sync.WaitGroup
		wg.Go(func() { startErr = en.e.StartDryRun(t.Context(), r.ID, approver) })
		wg.Go(func() { approveErr = en.approve(r.ID, ApprovalInput{}) })
		wg.Wait()
		if (startErr == nil) == (approveErr == nil) {
			t.Errorf("StartDryRun() = %v, Approve() = %v; want exactly one to win", startErr, approveErr)
		}
		for _, err := range []error{startErr, approveErr} {
			if err != nil && !errors.Is(err, ErrConflict) {
				t.Errorf("the loser got %v, want a conflict", err)
			}
		}
		eventually(t, "a script runs", func() bool { return len(en.fake.Calls()) > 0 })
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		en.e.Wait()
		calls := en.fake.Calls()
		if slices.Contains(calls, "a.dryrun") == slices.Contains(calls, "a.run") {
			t.Errorf("calls %v, want either the dry run or the run", calls)
		}
	})
	t.Run("dry run starts within the approval", func(t *testing.T) {
		en, f, r := newRaceEnv(t, "exit 0", nil)
		f.dryRunGate = make(chan struct{})
		f.interpose(func() {
			if err := en.e.StartDryRun(t.Context(), r.ID, approver); err != nil {
				t.Errorf("StartDryRun() = %v", err)
			}
		})
		if err := en.approve(r.ID, ApprovalInput{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "dry run") {
			t.Errorf("Approve() = %v, want a conflict that names the dry run", err)
		}
		close(f.dryRunGate)
		en.e.Wait()
		if calls := en.fake.Calls(); !slices.Equal(calls, []string{"a.dryrun"}) {
			t.Errorf("calls %v, want only the dry run", calls)
		}
	})
	t.Run("approval comes within the start of the dry run", func(t *testing.T) {
		en, f, r := newRaceEnv(t, "exit 0", nil)
		f.interpose(func() {
			if err := en.approve(r.ID, ApprovalInput{}); err != nil {
				t.Errorf("Approve() = %v", err)
			}
		})
		if err := en.e.StartDryRun(t.Context(), r.ID, approver); !errors.Is(err, ErrConflict) {
			t.Errorf("StartDryRun() = %v, want a conflict", err)
		}
		if got := en.wait(r.ID); got.State != store.StateSucceeded || got.DryRunState != "" {
			t.Errorf("run %s, dry run %q", got.State, got.DryRunState)
		}
		if calls := en.fake.Calls(); slices.Contains(calls, "a.dryrun") {
			t.Errorf("calls %v, want no dry run", calls)
		}
	})
	for _, required := range []int{1, 2} {
		t.Run(map[int]string{1: "vote in the store, one needed", 2: "vote in the store, two needed"}[required], func(t *testing.T) {
			en, f, r := newRaceEnv(t, "exit 0", func(c *config.Config) { c.Approvals.MinApprovals = required })
			f.dryRunGate = make(chan struct{})
			if err := en.e.StartDryRun(t.Context(), r.ID, approver); err != nil {
				t.Fatal(err)
			}
			ap, err := en.st.ApprovalByRun(t.Context(), r.ID)
			if err != nil {
				t.Fatal(err)
			}
			vote := &store.Approval{ID: ap.ID, RunID: r.ID, BindingHash: "h"}
			if done, err := en.st.ApproveVote(t.Context(), vote, voteOf(approver), required); err == nil || done || !strings.Contains(err.Error(), "dry run") {
				t.Errorf("ApproveVote() = %v, %v; want an error that names the dry run", done, err)
			}
			if ap, err = en.st.GetApproval(t.Context(), ap.ID); err != nil || ap.State != "pending" || len(ap.Votes) != 0 {
				t.Errorf("approval %+v (%v), want it pending without a vote", ap, err)
			}
			close(f.dryRunGate)
			en.e.Wait()
			for _, u := range []*store.User{approver, carol}[:required] {
				if err := en.e.Approve(t.Context(), ap.ID, u, ApprovalInput{}); err != nil {
					t.Fatalf("Approve() by %s after the dry run: %v", u.Username, err)
				}
			}
			if got := en.wait(r.ID); got.State != store.StateSucceeded {
				t.Errorf("run %s (%s)", got.State, got.Message)
			}
		})
	}
}

// An approval that is closed as stale stops its dry run like a denial does.
func TestStaleStopsDryRun(t *testing.T) {
	check := func(t *testing.T, en *env, stale func()) {
		t.Helper()
		rec := &recorder{}
		r := en.request("act", nil)
		ap, err := en.st.ApprovalByRun(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		en.e.OnEvent(rec.add)
		if err := en.e.StartDryRun(t.Context(), r.ID, approver); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the dry run is under way", func() bool { return slices.Contains(en.fake.Calls(), "a.dryrun") })
		stale()
		_ = en.e.CheckApproval(t.Context(), ap.ID) // reports the conflict unless stale closed it already
		waitDryRunKilled(t, en)
		if causes := en.fake.Causes(); len(causes) != 1 || !errors.Is(causes[0], errRunEnded) {
			t.Errorf("causes %v, want [%v]", causes, errRunEnded)
		}
		got, err := en.st.GetRun(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != store.StateStale || got.DryRunState != "failed" || got.DryRunResult != "" {
			t.Errorf("run %s, dry run %s %q; want stale, failed and no plan", got.State, got.DryRunState, got.DryRunResult)
		}
		if evs := rec.take(); evs != EventRunFinished+"@"+r.ID {
			t.Errorf("events %q, want one %s", evs, EventRunFinished)
		}
	}
	t.Run("isolation changed", func(t *testing.T) {
		en, iso := newIsoEnv(t)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Reversible, "sleep 60s")}})
		check(t, en, func() { iso.set("profile none") })
	})
	for _, tc := range blockCases() {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, nil)
			check(t, en, tc.setup(en, dryPart("a", action.Reversible, "sleep 60s")))
		})
	}
}

// A dry run that a person started is lost when approk dies. The next start
// records that, and the request can be decided again.
func TestDryRunRestart(t *testing.T) {
	const interrupted = "dry run interrupted by a restart"
	leaveRunning := func(t *testing.T, en *env, runID string) {
		t.Helper()
		if err := en.st.SetDryRun(t.Context(), runID, "running", ""); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("decide again", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Reversible, "exit 0")}})
		r := en.request("act", nil)
		leaveRunning(t, en, r.ID)
		en.reopen()
		en.e.Wait()
		got, err := en.st.GetRun(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != store.StatePendingApproval || got.DryRunState != "failed" || got.DryRunResult != interrupted {
			t.Errorf("run %s, dry run %s %q; want pending_approval, failed %q", got.State, got.DryRunState, got.DryRunResult, interrupted)
		}
		if calls := en.fake.Calls(); len(calls) != 0 {
			t.Errorf("calls %v: the start ran something by itself", calls)
		}
		if err := en.e.StartDryRun(t.Context(), r.ID, approver); err != nil {
			t.Fatalf("StartDryRun() after the restart: %v", err)
		}
		en.e.Wait()
		if s := en.dryRunState(r.ID); s != "done" {
			t.Errorf("the new dry run is %q, want done", s)
		}
		leaveRunning(t, en, r.ID)
		en.reopen()
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatalf("Approve() after the restart: %v", err)
		}
		if got := en.wait(r.ID); got.State != store.StateSucceeded {
			t.Errorf("run %s (%s)", got.State, got.Message)
		}
	})
	t.Run("stale at the start", func(t *testing.T) {
		en, iso := newIsoEnv(t)
		en.addAction(action2("act"))
		r := en.request("act", nil)
		leaveRunning(t, en, r.ID)
		iso.set("profile none")
		en.reopen()
		if state, dry := en.state(r.ID), en.dryRunState(r.ID); state != store.StateStale || dry != "failed" {
			t.Errorf("run %s, dry run %s; want stale and failed", state, dry)
		}
	})
}

// A request that is closed after "running" was stored and before the dry run
// has registered itself runs no script: whoever closed it found nothing to
// stop.
func TestDryRunClosedBeforeStart(t *testing.T) {
	check := func(t *testing.T, en *env, runID string) {
		t.Helper()
		en.e.Wait()
		got, err := en.st.GetRun(t.Context(), runID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != store.StateDenied || got.DryRunState != "failed" || got.DryRunResult != "" {
			t.Errorf("run %s, dry run %s %q; want denied, failed and no plan", got.State, got.DryRunState, got.DryRunResult)
		}
		en.fake.mu.Lock()
		defer en.fake.mu.Unlock()
		if len(en.fake.calls) != 0 || en.fake.prepared != 0 {
			t.Errorf("calls %v, %d sessions; want none", en.fake.calls, en.fake.prepared)
		}
	}
	deny := func(t *testing.T, en *env, runID string) {
		t.Helper()
		ap, err := en.st.ApprovalByRun(t.Context(), runID)
		if err == nil {
			err = en.e.Deny(t.Context(), ap.ID, approver, "no")
		}
		if err != nil {
			t.Errorf("Deny() = %v", err)
		}
	}
	act := action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Reversible, "exit 0")}}
	t.Run("started by hand", func(t *testing.T) {
		en, log := newLoggedEnv(t)
		en.addAction(act)
		r := en.request("act", nil)
		// The audit entry is written between the two steps.
		injectFailure(t, en, "fail_audit", "BEFORE INSERT ON audit WHEN NEW.event = 'dry_run_started'")
		var once sync.Once
		log.setHook(func(_ slog.Level, msg string) {
			if strings.Contains(msg, "audit write failed") {
				once.Do(func() { deny(t, en, r.ID) })
			}
		})
		if err := en.e.StartDryRun(t.Context(), r.ID, approver); err != nil {
			t.Fatal(err)
		}
		check(t, en, r.ID)
	})
	t.Run("automatic", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addAction(act)
		en.e.OnEvent(func(ev Event) {
			if ev.Name == EventApprovalRequested {
				deny(t, en, ev.RunID)
			}
		})
		c, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "", "", true)
		if err != nil {
			t.Fatal(err)
		}
		check(t, en, c.Run.ID)
	})
}

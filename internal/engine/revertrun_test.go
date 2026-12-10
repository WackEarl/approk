package engine

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// revertParts is the action of most tests: a and b are reversible with a
// recognisable revert and revert test, c is safe, d is irreversible.
func revertParts() []action.Part {
	rev := func(id string) action.Part {
		p := part(id, action.Reversible, "echo do-"+id+"\nexit 0")
		p.Revert = &action.Step{Run: "echo undo-" + id + "\nexit 0", Test: script("echo undo-test-" + id + "\nexit 0")}
		p.Targets = []string{"host-${host}"}
		return p
	}
	return []action.Part{rev("a"), rev("b"), part("c", action.Safe, "exit 0"), part("d", action.Irreversible, "exit 0")}
}

func (en *env) addRevertableAction() {
	en.t.Helper()
	en.addAction(action.Action{ID: "act", Title: "Deploy", Params: []action.Param{
		{Name: "host", Type: "string", Default: "h1"}, {Name: "token", Type: "string", Secret: true, Default: "s3cret-value"},
	}, Parts: revertParts()})
}

// succeededRun runs the action act to a clean end and returns the run.
func (en *env) succeededRun() *store.Run {
	en.t.Helper()
	r := en.finishedRun("act")
	if r.State != store.StateSucceeded {
		en.t.Fatalf("setup: run is %s: %s", r.State, r.Message)
	}
	return r
}

func (en *env) requestRevert(runID string) (*Created, error) {
	return en.e.RequestRevert(en.t.Context(), RevertCaller{User: approver}, runID, "", "")
}

func TestRevertRequestBuildsAnApprovalFromTheStoredRevertParts(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	orig := en.succeededRun()
	callsBefore := len(en.fake.Calls())

	c, err := en.requestRevert(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	rr := c.Run
	if rr.Kind != action.KindRevert || rr.RevertOf != orig.ID || rr.State != store.StatePendingApproval || rr.ActionID != "act" {
		t.Fatalf("revert run: kind=%s revert_of=%s state=%s action=%s", rr.Kind, rr.RevertOf, rr.State, rr.ActionID)
	}
	if got := partIDs(rr); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("revert parts = %v, want the reversible parts, last first [b a]", got)
	}
	// It needs its own approval, and it never starts on its own.
	ap, err := en.st.ApprovalByRun(t.Context(), rr.ID)
	if err != nil || ap.State != "pending" {
		t.Fatalf("approval: %+v %v", ap, err)
	}
	if want := time.Now().Add(en.cfg.Approvals.TTL.D()); ap.ExpiresAt.Before(want.Add(-time.Minute)) || ap.ExpiresAt.After(want.Add(time.Minute)) {
		t.Errorf("approval expires at %v, want about %v (approvals.ttl)", ap.ExpiresAt, want)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(en.fake.Calls()); n != callsBefore {
		t.Fatalf("%d call(s) ran before the approval: %v", n-callsBefore, en.fake.Calls()[callsBefore:])
	}
	// The approver is asked for the double confirmation, like for any irreversible part.
	if err := en.approve(rr.ID, ApprovalInput{}); err == nil {
		t.Fatal("approved without the double confirmation")
	}
	if err := en.approve(rr.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	done := en.wait(rr.ID)
	if done.State != store.StateSucceeded || !slices.Equal(partStates(done), []string{"b=ok", "a=ok"}) {
		t.Fatalf("revert run: %s %v: %s", done.State, partStates(done), done.Message)
	}
	// It ran the revert steps with their tests, backwards, and nothing else.
	if got := en.fake.Calls()[callsBefore:]; !slices.Equal(got, []string{"b.run", "b.test", "a.run", "a.test"}) {
		t.Fatalf("calls %v", got)
	}
	for key, want := range map[string]string{"b.run": "echo undo-b\nexit 0", "a.run": "echo undo-a\nexit 0"} {
		if got := en.fake.Codes(key); !strings.Contains(got[len(got)-1], want) {
			t.Errorf("last code of %s = %q, want the revert %q", key, got[len(got)-1], want)
		}
	}
	for key, want := range map[string]string{"b.test": "undo-test-b", "a.test": "undo-test-a"} {
		if got := en.fake.Codes(key); !strings.Contains(got[len(got)-1], want) {
			t.Errorf("last code of %s = %q, want the revert test %q", key, got[len(got)-1], want)
		}
	}
	// The original run is untouched.
	after, _ := en.st.GetRun(t.Context(), orig.ID)
	if after.State != store.StateSucceeded || !slices.Equal(partStates(after), partStates(orig)) {
		t.Fatalf("original run changed: %s %v", after.State, partStates(after))
	}
	// Both runs name each other in the audit log.
	for _, id := range []string{orig.ID, rr.ID} {
		es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{RunID: id, Event: "revert_requested", Limit: 10})
		other := map[string]string{orig.ID: rr.ID, rr.ID: orig.ID}[id]
		if len(es) != 1 || es[0].Actor != "user:alice" || !strings.Contains(es[0].Details, other) {
			t.Errorf("audit of %s: %+v, want one revert_requested entry that names %s", id, es, other)
		}
	}
	if ev := en.auditEvents(orig.ID); !slices.Contains(ev, "revert_finished") {
		t.Errorf("audit of the original run lacks revert_finished: %v", ev)
	}
}

func partIDs(r *store.Run) []string {
	var out []string
	for _, p := range r.Parts {
		out = append(out, p.PartID)
	}
	return out
}

// The revert gets the parameters of the original run, secrets included, but
// the stored copy keeps them masked.
func TestRevertRunUsesTheParametersOfTheOriginalRun(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	r := en.request("act", map[string]any{"host": "web7", "token": "tok-123-xyz"})
	if err := en.approve(r.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	orig := en.wait(r.ID)
	c, err := en.requestRevert(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.Params["token"] == "tok-123-xyz" || c.Run.Params["host"] != "web7" {
		t.Fatalf("stored params of the revert run: %v (secret must be masked, host kept)", c.Run.Params)
	}
	if err := en.approve(c.Run.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	en.wait(c.Run.ID)
	env := en.fake.Env("b.run")
	if env["APPROK_PARAM_HOST"] != "web7" || env["APPROK_PARAM_TOKEN"] != "tok-123-xyz" {
		t.Fatalf("env of the revert: host=%q token set=%v", env["APPROK_PARAM_HOST"], env["APPROK_PARAM_TOKEN"] != "")
	}
}

// Asking twice gives the same open request; after it was denied a new one is
// possible; after a revert succeeded there is nothing left to revert.
func TestRevertRequestIsIdempotent(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	orig := en.succeededRun()
	first, err := en.requestRevert(orig.ID)
	if err != nil || first.Deduped {
		t.Fatalf("first request: %v deduped=%v", err, first != nil && first.Deduped)
	}
	again, err := en.requestRevert(orig.ID)
	if err != nil || !again.Deduped || again.Run.ID != first.Run.ID {
		t.Fatalf("second request: %+v %v, want the open request %s back", again, err, first.Run.ID)
	}
	if plan := en.e.PlanRevertRun(t.Context(), orig); plan.OpenRevert != first.Run.ID || plan.Available() {
		t.Fatalf("plan while open: %+v", plan)
	}
	// A different person asking is the same request, too.
	other := &store.User{ID: "u9", Username: "carol", Role: "admin"}
	if c, err := en.e.RequestRevert(t.Context(), RevertCaller{User: other}, orig.ID, "", ""); err != nil || c.Run.ID != first.Run.ID {
		t.Fatalf("request by another user: %v", err)
	}
	ap, _ := en.st.ApprovalByRun(t.Context(), first.Run.ID)
	if err := en.e.Deny(t.Context(), ap.ID, approver, "not now"); err != nil {
		t.Fatal(err)
	}
	second, err := en.requestRevert(orig.ID)
	if err != nil || second.Deduped || second.Run.ID == first.Run.ID {
		t.Fatalf("request after a denial: %v", err)
	}
	if err := en.approve(second.Run.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	if done := en.wait(second.Run.ID); done.State != store.StateSucceeded {
		t.Fatalf("revert run: %s %s", done.State, done.Message)
	}
	if _, err := en.requestRevert(orig.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "already reverted") {
		t.Fatalf("request after a successful revert: %v, want a conflict (already reverted)", err)
	}
}

// Two requests at the same moment give one open request.
func TestRevertRequestsInParallelGiveOneRun(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	orig := en.succeededRun()
	const n = 8
	ids := make(chan string, n)
	errs := make(chan error, n)
	for range n {
		go func() {
			c, err := en.requestRevert(orig.ID)
			if err != nil {
				errs <- err
				return
			}
			ids <- c.Run.ID
		}()
	}
	seen := map[string]bool{}
	for range n {
		select {
		case id := <-ids:
			seen[id] = true
		case err := <-errs:
			t.Fatal(err)
		case <-time.After(10 * time.Second):
			t.Fatal("timeout")
		}
	}
	if len(seen) != 1 {
		t.Fatalf("%d different revert runs for %d parallel requests, want 1: %v", len(seen), n, seen)
	}
}

func TestRevertRequestPermissions(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	orig := en.succeededRun() // requested by client c1
	ask := func(c RevertCaller) error {
		_, err := en.e.RequestRevert(t.Context(), c, orig.ID, "", "")
		return err
	}
	client := func(p store.Permissions) RevertCaller {
		return RevertCaller{Client: &store.Client{ID: "c1", Name: "bot", Permissions: p}}
	}
	cases := []struct {
		name string
		who  RevertCaller
		want error // nil: allowed
	}{
		{"viewer", RevertCaller{User: viewer}, ErrForbidden},
		{"disabled approver", RevertCaller{User: &store.User{ID: "u3", Username: "dan", Role: "approver", Disabled: true}}, ErrForbidden},
		{"nobody", RevertCaller{}, ErrForbidden},
		{"client without the permission", client(store.Permissions{Actions: []string{"act"}}), ErrForbidden},
		{"client with the permission but not for this action", client(store.Permissions{Actions: []string{"other"}, RequestRevert: true}), ErrForbidden},
		{"client with the permission, another client's run", RevertCaller{Client: &store.Client{ID: "c9", Name: "other", Permissions: store.Permissions{Actions: []string{"act"}, RequestRevert: true}}}, ErrNotFound},
		{"client with the permission, own run, action allowed", client(store.Permissions{Actions: []string{"act"}, RequestRevert: true}), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ask(c.who)
			if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("RequestRevert: %v, want %v", err, c.want)
			}
			// A refused request leaves nothing behind.
			if c.want != nil {
				if rs, _ := en.st.RevertsOf(t.Context(), orig.ID); len(rs) != 0 {
					t.Fatalf("a refused request created %d run(s)", len(rs))
				}
			}
		})
	}
	// With read_all_runs a client sees runs of others, and the action list still applies.
	en2 := newEnv(t, nil)
	en2.addRevertableAction()
	o2 := en2.succeededRun()
	reader := RevertCaller{Client: &store.Client{ID: "c9", Name: "reader", Permissions: store.Permissions{Actions: []string{"act"}, ReadAllRuns: true, RequestRevert: true}}}
	if _, err := en2.e.RequestRevert(t.Context(), reader, o2.ID, "", ""); err != nil {
		t.Fatalf("client with read_all_runs: %v", err)
	}
}

func TestRevertRequestOfAnAdhocRunNeedsSubmitAdhoc(t *testing.T) {
	en := newEnv(t, nil)
	sub := &action.Submission{Title: "adhoc", Reason: "r", Parts: []action.Part{func() action.Part {
		p := part("a", action.Reversible, "exit 0")
		p.Revert = &action.Step{Run: "echo undo\nexit 0", Test: script("exit 0")}
		return p
	}()}}
	c, err := en.e.SubmitAdhoc(t.Context(), bot, sub)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.approve(c.Run.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	orig := en.wait(c.Run.ID)
	if orig.State != store.StateSucceeded {
		t.Fatalf("setup: %s %s", orig.State, orig.Message)
	}
	without := RevertCaller{Client: &store.Client{ID: "c1", Name: "bot", Permissions: store.Permissions{RequestRevert: true}}}
	if _, err := en.e.RequestRevert(t.Context(), without, orig.ID, "", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("without submit_adhoc: %v", err)
	}
	with := RevertCaller{Client: &store.Client{ID: "c1", Name: "bot", Permissions: store.Permissions{RequestRevert: true, SubmitAdhoc: true}}}
	rr, err := en.e.RequestRevert(t.Context(), with, orig.ID, "", "")
	if err != nil || rr.Run.Kind != action.KindRevert || rr.Run.ClientID != "c1" {
		t.Fatalf("with submit_adhoc: %+v %v", rr, err)
	}
}

// Only a run that finished cleanly, and only one that changed something with a
// revert, can be reverted this way. A halted run has its own remaining revert.
func TestRevertRequestOnlyForCleanlyFinishedRuns(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	en.addHaltingAction()
	en.addAction(action.Action{ID: "safeonly", Title: "s", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	pending := en.request("act", nil)
	halted := en.finishedRun("halts")
	safe := en.finishedRun("safeonly")
	if halted.State != store.StateHalted || safe.State != store.StateSucceeded {
		t.Fatalf("setup: halted=%s safe=%s", halted.State, safe.State)
	}
	for name, id := range map[string]string{"pending approval": pending.ID, "halted": halted.ID, "succeeded without a reversible part": safe.ID} {
		if _, err := en.requestRevert(id); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: RequestRevert error = %v, want ErrConflict", name, err)
		}
	}
	if _, err := en.requestRevert("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
	// A revert run cannot be reverted, and cannot be requested again.
	if err := en.approve(pending.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	orig := en.wait(pending.ID)
	c, err := en.requestRevert(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.approve(c.Run.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	rr := en.wait(c.Run.ID)
	if _, err := en.requestRevert(rr.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("revert of a revert run: %v", err)
	}
	if _, err := en.e.RequestAgain(t.Context(), rr.ID, approver); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), orig.ID) {
		t.Errorf("RequestAgain of a revert run: %v, want a conflict that names the original run", err)
	}
}

// A revert is not a way around the rate limit or the cooldown of the action,
// and does not use them up either.
func TestRevertRequestIgnoresCooldownAndRateLimit(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "Deploy", Cooldown: action.Duration(time.Hour),
		Params:    []action.Param{{Name: "host", Type: "string", Default: "h1"}},
		RateLimit: &action.RateLimit{Max: 1, Per: action.Duration(time.Hour)}, Parts: revertParts()[:2]})
	orig := en.succeededRun()
	c, err := en.requestRevert(orig.ID)
	if err != nil {
		t.Fatalf("revert request under cooldown and rate limit: %v", err)
	}
	if err := en.approve(c.Run.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	if done := en.wait(c.Run.ID); done.State != store.StateSucceeded {
		t.Fatalf("revert run: %s %s", done.State, done.Message)
	}
	// Only the original run counts: the action is still limited by it.
	if _, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "again", "", false); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("second run of the action: %v, want the cooldown", err)
	}
}

// The revert run takes the locks of its targets like any run: while another
// run holds one, it waits and gives up after locks.wait_timeout, without
// running anything.
func TestRevertRunRespectsLocks(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	orig := en.succeededRun()
	c, err := en.requestRevert(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if holder, err := en.st.TryLock(t.Context(), "other-run", []string{"host-h1"}); err != nil || holder != "" {
		t.Fatalf("setup lock: %q %v", holder, err)
	}
	before := len(en.fake.Calls())
	if err := en.approve(c.Run.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	done := en.wait(c.Run.ID)
	if done.State != store.StateQueuedTimeout || !strings.Contains(done.Message, "other-run") {
		t.Fatalf("revert run under a held lock: %s %q, want queued_timeout naming the holder", done.State, done.Message)
	}
	if n := len(en.fake.Calls()); n != before {
		t.Fatalf("%d call(s) ran without the lock", n-before)
	}
	// A refused revert does not count as reverted: a new request is possible.
	if plan := en.e.PlanRevertRun(t.Context(), orig); !plan.Available() {
		t.Fatalf("plan after a revert that never ran: %+v", plan)
	}
}

// A failing revert halts the revert run; the parts after it do not run, and
// nothing is walked forward again.
func TestFailingRevertHaltsTheRevertRun(t *testing.T) {
	en := newEnv(t, nil)
	parts := revertParts()
	parts[1].Revert.Test = script("exit 1") // b: its revert test fails
	en.addAction(action.Action{ID: "act", Title: "Deploy", Params: []action.Param{{Name: "host", Type: "string", Default: "h1"}}, Parts: parts[:2]})
	orig := en.succeededRun()
	c, err := en.requestRevert(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := len(en.fake.Calls())
	if err := en.approve(c.Run.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	done := en.wait(c.Run.ID)
	if done.State != store.StateHalted {
		t.Fatalf("revert run with a failing revert test: %s %s", done.State, done.Message)
	}
	if got := en.fake.Calls()[before:]; !slices.Equal(got, []string{"b.run", "b.test"}) {
		t.Fatalf("calls %v, want only the revert of b", got)
	}
	if after, _ := en.st.GetRun(t.Context(), orig.ID); after.State != store.StateSucceeded {
		t.Fatalf("original run: %s", after.State)
	}
}

func TestRevertPlanWarnsAboutOutputsOfTheGoneWorkDirectory(t *testing.T) {
	en := newEnv(t, nil)
	a := part("a", action.Reversible, "out path /x\nexit 0")
	a.Outputs = []string{"path"}
	a.Targets = []string{"host-1"}
	en.addAction(action.Action{ID: "act", Title: "Deploy", Parts: []action.Part{a}})
	orig := en.succeededRun()
	plan := en.e.PlanRevertRun(t.Context(), orig)
	if !plan.Available() || len(plan.Warnings) != 1 || !strings.Contains(plan.Warnings[0], "outputs (path)") {
		t.Fatalf("plan: %+v, want a warning about the outputs", plan)
	}
	c, err := en.requestRevert(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(c.Run.Warnings, func(w string) bool { return strings.Contains(w, "outputs (path)") }) {
		t.Fatalf("warnings of the revert run: %v", c.Run.Warnings)
	}
}

// A revert request is refused when the archive of the original run is gone.
func TestRevertRequestNeedsTheArchive(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	orig := en.succeededRun()
	if err := removeArchive(orig); err != nil {
		t.Fatal(err)
	}
	if _, err := en.requestRevert(orig.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "archived action cannot be read") {
		t.Fatalf("request without an archive: %v", err)
	}
}

func removeArchive(r *store.Run) error { return os.RemoveAll(r.ArchivePath) }

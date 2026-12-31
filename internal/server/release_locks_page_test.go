package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// A finished run whose locks could not be released offers "Release locks"
// on its page, not only an interrupted one.
func TestRunPageOffersReleaseOfHeldLocks(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"hello"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"params": map[string]any{"who": "moon"}, "reason": "test"}, &rr); st != 201 {
		t.Fatal(st)
	}
	if ok, err := en.st.SetRunState(t.Context(), rr.RunID, []string{store.StatePendingApproval}, store.StateSucceeded, ""); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if holder, err := en.st.TryLock(t.Context(), rr.RunID, []string{"file:/x"}); holder != "" || err != nil {
		t.Fatal(holder, err)
	}
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/runs/" + rr.RunID)
	if !strings.Contains(page, `action="/runs/`+rr.RunID+`/release-locks"`) {
		t.Fatal("no Release locks button for a finished run with held locks")
	}
	if st, _, _ := alice.form("/runs/"+rr.RunID+"/release-locks", nil); st >= 400 {
		t.Fatalf("release: %d", st)
	}
	if l, _ := en.st.LocksOf(t.Context(), rr.RunID); len(l) != 0 {
		t.Fatalf("locks left: %v", l)
	}
}

// Releasing the locks of a run that holds none says so and records nothing;
// with locks it names what was released. The answer used to be "locks
// released" in both cases.
func TestReleaseLocksSaysWhenThereAreNone(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"hello"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"params": map[string]any{"who": "moon"}, "reason": "test"}, &rr); st != 201 {
		t.Fatal(st)
	}
	if ok, err := en.st.SetRunState(t.Context(), rr.RunID, []string{store.StatePendingApproval}, store.StateInterrupted, ""); !ok || err != nil {
		t.Fatal(ok, err)
	}
	released := func(t *testing.T) int {
		t.Helper()
		es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "locks_released", RunID: rr.RunID, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(es)
	}
	type answer struct {
		Status   string   `json:"status"`
		Released []string `json:"released"`
	}
	alice := en.session("alice")

	var none answer
	if st := alice.do("POST", "/api/v1/runs/"+rr.RunID+"/release-locks", nil, &none); st != 200 {
		t.Fatalf("release without locks: %d, want 200", st)
	}
	if none.Status != "no locks to release" || len(none.Released) != 0 {
		t.Errorf("release without locks answered %+v, want status \"no locks to release\" and nothing released", none)
	}
	if n := released(t); n != 0 {
		t.Errorf("%d locks_released audit entries for a run without locks, want none", n)
	}

	if holder, err := en.st.TryLock(t.Context(), rr.RunID, []string{"file:/b", "file:/a"}); holder != "" || err != nil {
		t.Fatal(holder, err)
	}
	var some answer
	if st := alice.do("POST", "/api/v1/runs/"+rr.RunID+"/release-locks", nil, &some); st != 200 {
		t.Fatalf("release with locks: %d, want 200", st)
	}
	if some.Status != "locks released" || strings.Join(some.Released, ",") != "file:/a,file:/b" {
		t.Errorf("release with locks answered %+v, want status \"locks released\" and the two targets", some)
	}
	if n := released(t); n != 1 {
		t.Errorf("%d locks_released audit entries after releasing, want 1", n)
	}

	// The web form says the same.
	web := webLogin(t, en, "alice")
	if st, loc, _ := web.form("/runs/"+rr.RunID+"/release-locks", nil); st >= 400 || !strings.Contains(loc, "No+locks+to+release") {
		t.Errorf("web release without locks: status %d, redirect %q, want a message that there were none", st, loc)
	}
}

// The page of an interrupted run explains what interrupted means (approk
// stopped, it did not revert the run as a whole, a revert in progress may be
// partly done, the locks are kept) and what to do next. The part about
// releasing the locks is shown only while the run holds locks.
func TestRunPageExplainsInterruptedRun(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"hello"}}))
	alice := webLogin(t, en, "alice")
	page := func(who, state string, locks ...string) string {
		t.Helper()
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"params": map[string]any{"who": who}, "reason": "test " + state}, &rr); st != 201 {
			t.Fatal(st)
		}
		if ok, err := en.st.SetRunState(t.Context(), rr.RunID, []string{store.StatePendingApproval}, state, ""); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if len(locks) > 0 {
			if holder, err := en.st.TryLock(t.Context(), rr.RunID, locks); holder != "" || err != nil {
				t.Fatal(holder, err)
			}
		}
		_, p := alice.page("/runs/" + rr.RunID)
		return p
	}
	p := page("moon", store.StateInterrupted, "file:/moon")
	if !strings.Contains(p, "interrupted-hint") || !strings.Contains(p, "release the locks") {
		t.Error("the page of an interrupted run that holds locks does not explain what happened and what to do")
	}
	if strings.Contains(p, "nothing was reverted") || !strings.Contains(p, "approk did not revert it as a whole; if it was reverting, part of the revert may already be done.") {
		t.Error("the interrupted hint does not say that a revert in progress may be partly done")
	}
	if p := page("world", store.StateInterrupted); !strings.Contains(p, "interrupted-hint") || strings.Contains(p, "release the locks") || !strings.Contains(p, "part of the revert may already be done") {
		t.Error("the interrupted hint of a run without locks offers to release locks or lost its text")
	}
	if p := page("world", store.StateSucceeded); strings.Contains(p, "interrupted-hint") {
		t.Error("the interrupted hint is shown for a run that succeeded")
	}
}

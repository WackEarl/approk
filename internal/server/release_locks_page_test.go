package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// A finished run whose locks could not be released offers "Release locks"
// on its page, not only an interrupted one.
func TestRunPageOffersReleaseOfHeldLocks(t *testing.T) {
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

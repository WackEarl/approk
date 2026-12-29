package push

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// displayRun creates a run of an action with a display block and its open
// approval.
func (en *env) displayRun(t *testing.T, state, title, requester string, display bool) {
	t.Helper()
	r := &store.Run{ID: "r1", ActionID: "unlock", Kind: "fixed", Title: title, Category: "safe", State: state, Reason: "the-reason",
		CodeHash: "x", ArchivePath: t.TempDir(), Params: map[string]string{"tool": "edit_monitor", "code": "K7M2QX", "arguments": `{"id":"the-argument"}`, "request": "req-8841"},
		Parts: []*store.RunPart{{Idx: 0, PartID: "p", Category: "safe", Executor: "local", State: "pending"}}}
	if display {
		r.Display = &action.RunDisplay{Requester: requester, Highlight: []action.Highlighted{{Param: "tool", Label: "Tool", Value: "edit_monitor"}, {Param: "code", Label: "Code", Value: "K7M2QX"}}, Details: []string{"request"}}
	}
	if err := en.st.CreateRun(t.Context(), r, &store.Approval{ID: "ap-r1", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
}

// Every notification about a run with a display names its title and who asked,
// and nothing else of it.
func TestDisplayNamesTheRunInEveryNotification(t *testing.T) {
	const bot, client = "homey (via mcportal)", "client:mcportal"
	for _, c := range []struct {
		name, state, requester string
		display                bool
		body                   string
	}{
		{"bot", "", bot, true, "Unlock uptime-kuma \u00b7 homey (via mcportal)"},
		{"no valid bot", "", client, true, "Unlock uptime-kuma \u00b7 client:mcportal"},
		{"no display", "", "", false, "unlock"},
	} {
		for kind, want := range map[string]struct{ state, title string }{
			"needed": {store.StatePendingApproval, "Approval needed"}, "voted": {store.StatePendingApproval, "Another approval needed"},
			"closed": {store.StatePendingApproval, "Approval closed"},
			"halted": {store.StateHalted, "Run halted"}, "failed": {store.StateReverted, "Run failed"},
		} {
			t.Run(c.name+", "+kind, func(t *testing.T) {
				en := newEnv(t)
				en.subscribe(t, "ua", "/push/alice")
				if err := en.st.SetPushPrefs(t.Context(), "ua", store.PushPrefs{OnHalted: true, OnFailed: true}); err != nil {
					t.Fatal(err)
				}
				en.displayRun(t, want.state, "Unlock uptime-kuma", c.requester, c.display)
				ev := engine.Event{Name: engine.EventRunFinished, RunID: "r1"}
				switch kind {
				case "needed":
					ev.Name = engine.EventApprovalRequested
				case "voted":
					ev.Name = engine.EventApprovalVoted
				case "closed":
					ev = en.decide(t, "denied")
				}
				en.svc.Notify(ev)
				got := wait(t, en.fake)
				if got.msg.Title != want.title || got.msg.Body != c.body {
					t.Errorf("notification %q, %q; want %q, %q", got.msg.Title, got.msg.Body, want.title, c.body)
				}
				raw, err := json.Marshal(got.msg)
				if err != nil {
					t.Fatal(err)
				}
				for _, not := range []string{"edit_monitor", "K7M2QX", "the-reason", "the-argument", "req-8841"} {
					if strings.Contains(string(raw), not) {
						t.Errorf("the payload has %q: %s", not, raw)
					}
				}
			})
		}
	}
}

// The name is cut at 100 characters; the result of the reviews keeps its line.
func TestDisplayNameIsCutBeforeTheReviewResult(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/alice")
	en.displayRun(t, store.StatePendingApproval, strings.Repeat("t", 90), "homey (via mcportal)", true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1", Review: engine.HoldFailed})
	if got, want := wait(t, en.fake).msg.Body, strings.Repeat("t", 90)+" \u00b7 homey \u2026\nReview failed"; got != want {
		t.Errorf("body %q, want %q", got, want)
	}
}

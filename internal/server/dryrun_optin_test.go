package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// optInActions are two actions that differ only in the opt-in of their part.
func optInActions() []action.Action {
	return []action.Action{
		{ID: "plain", Title: "Plain", Parts: []action.Part{part("p", action.Safe, "echo p")}},
		{ID: "dry", Title: "Dry", Parts: []action.Part{dryPart("p", action.Safe, "echo p")}},
	}
}

// The pages offer a dry run only when a part has dry_run: true, and the
// details of a part always say whether it takes part.
func TestDryRunIsOfferedOnlyWithOptIn(t *testing.T) {
	t.Parallel()
	en := newEnv(t, optInActions()...)
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	alice := webLogin(t, en, "alice")
	for id, want := range map[string]bool{"plain": false, "dry": true} {
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/"+id+"/runs", map[string]any{"reason": "x"}, &rr); st != 201 {
			t.Fatal(st)
		}
		_, approval := alice.page("/approvals/" + approvalID(t, rr.ApprovalURL))
		if !strings.Contains(approval, `form="approve"`) {
			t.Fatalf("%s: setup: the approval cannot be decided on", id)
		}
		if got := strings.Contains(approval, ">Start dry run</button>"); got != want {
			t.Errorf("%s: button on the approval page: %v, want %v", id, got, want)
		}
		_, form := alice.page("/actions/" + id)
		if got := strings.Contains(form, "Dry run first"); got != want {
			t.Errorf("%s: choice on the action page: %v, want %v", id, got, want)
		}
		detail := map[bool]string{false: "<dt>Dry run</dt><dd>false</dd>", true: "<dt>Dry run</dt><dd>true</dd>"}[want]
		for name, page := range map[string]string{"approval": approval, "action": form} {
			if !strings.Contains(page, detail) {
				t.Errorf("%s: the %s page lacks %q", id, name, detail)
			}
		}
	}
}

// Without an opt-in the API and the form answer 409 and name the reason. A
// requested dry run is answered with a warning.
func TestDryRunWithoutOptInIsRefused(t *testing.T) {
	t.Parallel()
	en := newEnv(t, optInActions()...)
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/plain/runs", map[string]any{"reason": "x", "dry_run": true}, &rr); st != 201 {
		t.Fatal(st)
	}
	if rr.State != store.StatePendingApproval || !strings.Contains(strings.Join(rr.Warnings, "\n"), action.WarnNoDryRun) {
		t.Errorf("state %s, warnings %q", rr.State, rr.Warnings)
	}
	const why = "no part of this run has dry_run: true"
	var body struct {
		Error string `json:"error"`
	}
	if st := en.session("alice").do("POST", "/api/v1/runs/"+rr.RunID+"/dry-run", nil, &body); st != 409 || !strings.Contains(body.Error, why) {
		t.Errorf("API: %d %q, want 409 with %q", st, body.Error, why)
	}
	if st, _, page := webLogin(t, en, "alice").form("/runs/"+rr.RunID+"/dry-run", nil); st != 409 || !strings.Contains(page, why) {
		t.Errorf("form: %d, want 409 with %q", st, why)
	}
	en.e.Wait()
	if r, err := en.st.GetRun(t.Context(), rr.RunID); err != nil || r.State != store.StatePendingApproval || r.DryRunState != "" {
		t.Errorf("run %+v (%v), want it unchanged", r, err)
	}
}

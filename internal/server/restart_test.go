package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/dockerfake"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// A part that restarts approk is announced in the approval view, in the part
// card and in the warnings, so the approver knows that the run continues
// after approk restarted itself.
func TestApprovalShowsThatAPartRestartsApprok(t *testing.T) {
	f := dockerfake.New(t)
	f.Add("approk", dockerfake.Container{Image: "approk:1", Running: true, Health: "healthy"})
	extraExecutors = func(t *testing.T, cfg *config.Config) map[string]executor.Executor {
		t.Helper()
		c := config.Executor{Type: "docker", Endpoint: "tcp://" + strings.TrimPrefix(f.URL, "http://"),
			Containers: map[string][]string{"approk": {"restart", "status"}}}
		cfg.Executors["dock"] = c
		ex, err := executor.New("dock", c, executor.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]executor.Executor{"dock": ex}
	}
	t.Cleanup(func() { extraExecutors = nil })
	p := action.Part{ID: "self", Title: "Restart approk", Purpose: "load the new configuration", Category: action.Safe, Executor: "dock",
		Language: "docker", Targets: []string{"container:approk"}, Code: "restart approk\n", Test: script("healthy approk"), RestartsApprok: true}
	en := newEnv(t, action.Action{ID: "self", Title: "Restart approk", Parts: []action.Part{p}})
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/self/runs", map[string]any{"reason": "new config"}, &rr); st != 201 && st != 202 {
		t.Fatalf("request: %d", st)
	}
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/approvals/" + approvalID(t, rr.ApprovalURL))
	for _, want := range []string{
		`Restarts approk itself.`,
		`only the test decides whether the restart worked`,
		`<dt>Restarts approk</dt><dd>yes</dd>`,
		`this part restarts approk itself; the run continues after the restart with the test of this part`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	if len(f.Requests()) != 0 {
		t.Fatalf("showing the approval talked to Docker: %q", f.Requests())
	}
	_, runs := alice.page("/runs")
	if !strings.Contains(runs, "<option>restarting</option>") {
		t.Errorf("the runs filter has no restarting state")
	}
}

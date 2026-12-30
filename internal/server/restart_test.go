package server

import (
	"strings"
	"testing"
	"time"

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
	t.Parallel()
	f := dockerfake.New(t)
	f.Add("approk", dockerfake.Container{Image: "approk:1", Running: true, Health: "healthy"})
	var opts envOptions
	opts.extraExecutors = func(t *testing.T, cfg *config.Config) map[string]executor.Executor {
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
	p := action.Part{ID: "self", Title: "Restart approk", Purpose: "load the new configuration", Category: action.Safe, Executor: "dock",
		Language: "docker", Targets: []string{"container:approk"}, Code: "restart approk\n", Test: script("healthy approk"), RestartsApprok: true}
	en := newEnvWith(t, opts, action.Action{ID: "self", Title: "Restart approk", Parts: []action.Part{p}})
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
		`1 warning: restarts approk`,
		`The run goes on after the restart; only its test decides whether it worked.`,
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

const restartNote = "The run waits for approk to restart. Cancel ends it as interrupted and keeps its locks until a person releases them."

// A run that waits for approk to restart can be cancelled like a running one;
// its page says what that does.
func TestRunPageCancelWhileRestarting(t *testing.T) {
	t.Parallel()
	en := newEnv(t, action.Action{ID: "plain", Title: "t", Parts: []action.Part{{ID: "p", Title: "p", Purpose: "p", Category: action.Safe, Executor: "local",
		Language: "bash", Code: "true", Timeout: action.Duration(time.Minute)}}})
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/plain/runs", map[string]any{"reason": "x"}, &rr); st != 201 && st != 202 {
		t.Fatalf("request: %d", st)
	}
	ctx := t.Context()
	if ok, err := en.st.SetRunState(ctx, rr.RunID, []string{store.StatePendingApproval}, store.StateRunning, ""); !ok || err != nil {
		t.Fatal(ok, err)
	}
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/runs/" + rr.RunID)
	if !strings.Contains(page, "/cancel") {
		t.Fatalf("a running run has no Cancel button")
	}
	if ok, err := en.st.SetRestarting(ctx, rr.RunID, time.Now().Add(time.Minute), "waiting"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	_, page = alice.page("/runs/" + rr.RunID)
	if !strings.Contains(page, `action="/runs/`+rr.RunID+`/cancel"`) {
		t.Errorf("a restarting run has no Cancel button")
	}
	if !strings.Contains(page, restartNote) {
		t.Errorf("the page does not say what Cancel does to a restarting run")
	}
	_, page = webLogin(t, en, "victor").page("/runs/" + rr.RunID)
	if strings.Contains(page, "/cancel") || strings.Contains(page, restartNote) {
		t.Errorf("a viewer is offered Cancel")
	}
	if ok, err := en.st.ResumeRun(ctx, rr.RunID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, page = alice.page("/runs/" + rr.RunID); !strings.Contains(page, "/cancel") {
		t.Errorf("a resumed run has no Cancel button")
	}
}

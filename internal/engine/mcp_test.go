package engine

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/mcpfake"
	"github.com/WackEarl/approk/internal/store"
)

const backupToken = "backup-mcp-token"

// backupMCPConfig is the backup-mcp alias of examples/config.yaml, pointed
// at url.
func backupMCPConfig(t *testing.T, url string) config.Executor {
	t.Helper()
	ex, err := config.Load("../../examples/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := ex.Executors["backup-mcp"]
	c.URL = url
	return c
}

func newMCPEnvAt(t *testing.T, url string) *env {
	t.Helper()
	t.Setenv("BACKUP_MCP_TOKEN", backupToken)
	c := backupMCPConfig(t, url)
	en := newEnv(t, func(cfg *config.Config) { cfg.Executors["backup-mcp"] = c })
	en.close()
	ex, err := executor.New("backup-mcp", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.execs = map[string]executor.Executor{"fake": en.fake, "noadhoc": en.fake, "backup-mcp": ex}
	en.open()
	return en
}

func newMCPEnv(t *testing.T) (*env, *mcpfake.Server) {
	t.Helper()
	s := mcpfake.New(backupToken, mcpfake.Options{})
	t.Cleanup(s.Close)
	return newMCPEnvAt(t, s.URL+"/mcp"), s
}

func calledTools(s *mcpfake.Server) []string {
	var out []string
	for _, c := range s.Calls() {
		out = append(out, c.Tool)
	}
	return out
}

// fastExample installs the example action with a single try for each test.
func fastExample(t *testing.T, en *env) {
	t.Helper()
	data, err := os.ReadFile("../../examples/templates/pause-backups.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.ReplaceAll(string(data), "retries: 3\n      interval: 2s", "retries: 1\n      interval: 1s"))
	data = []byte(strings.ReplaceAll(string(data), "retries: 3\n        interval: 2s", "retries: 1\n        interval: 1s"))
	os.MkdirAll(en.cfg.Paths.Actions, 0o700)
	if err := os.WriteFile(filepath.Join(en.cfg.Paths.Actions, "pause-backups.yaml"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := en.e.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range c.Loaded {
		if l.Err != nil {
			t.Fatalf("%+v: %v", l, l.Err)
		}
	}
}

func TestMCPExampleActionRuns(t *testing.T) {
	en, s := newMCPEnv(t)
	addExampleAction(t, en, "pause-backups.yaml")
	r := en.request("pause-backups", map[string]any{"reason": "Storage swap"})
	if r.State != store.StatePendingApproval {
		t.Fatalf("state %s: %s", r.State, r.Message)
	}
	act := en.e.Catalog().Actions["pause-backups"]
	plan := en.e.Plan("backup-mcp", act.Parts[0].Code)
	want := `call tool pause_backups on ` + s.URL + `/mcp with arguments {"hours":"${hours}","reason":"${reason}"}, headers Authorization: <secret from env BACKUP_MCP_TOKEN>; expect no tool error, text contains "paused"`
	if len(plan) != 1 || plan[0] != want {
		t.Fatalf("plan %q\nwant %q", plan, want)
	}
	// The request checked the tool schemas, but called nothing.
	if got := calledTools(s); len(got) != 0 {
		t.Fatalf("tools called before the approval: %q", got)
	}
	if len(s.Requests()) == 0 {
		t.Fatal("the request did not check the tool schemas")
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State != store.StateSucceeded {
		t.Fatalf("state %s: %s", r.State, r.Message)
	}
	if got, want := calledTools(s), []string{"backup_status", "pause_backups", "backup_status"}; !slices.Equal(got, want) {
		t.Fatalf("calls %q, want %q", got, want)
	}
	if args := s.Calls()[1].Args; args["reason"] != "Storage swap" || args["hours"] != float64(2) {
		t.Fatalf("arguments %#v", args)
	}
	if paused, reason := s.State(); !paused || reason != "Storage swap" {
		t.Fatalf("state %v %q", paused, reason)
	}
	b, _ := os.ReadFile(filepath.Join(r.ArchivePath, "run.log"))
	if !strings.Contains(string(b), "result: backups paused") || !strings.Contains(string(b), "ok: paused == true") || strings.Contains(string(b), backupToken) {
		t.Fatalf("run log: %s", b)
	}
	if _, err := os.Stat(filepath.Join(r.ArchivePath, "parts/01-pause/code.mcp")); err != nil {
		t.Errorf("archived code: %v", err)
	}
}

// When the test call finds that nothing changed, the part fails and its
// revert call runs.
func TestMCPFailedTestRunsRevert(t *testing.T) {
	en, s := newMCPEnv(t)
	s.SetIgnorePause(true)
	fastExample(t, en)
	r := en.request("pause-backups", map[string]any{"reason": "Upgrade", "hours": 3})
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State == store.StateSucceeded {
		t.Fatalf("state %s", r.State)
	}
	want := []string{"backup_status", "pause_backups", "backup_status", "resume_backups", "backup_status"}
	if got := calledTools(s); !slices.Equal(got, want) {
		t.Fatalf("calls %q, want %q (state %s: %s)", got, want, r.State, r.Message)
	}
}

// A change of the mcp alias configuration between request and approval
// closes the approval as stale.
func TestMCPConfigChangeMakesApprovalStale(t *testing.T) {
	en, s := newMCPEnv(t)
	addExampleAction(t, en, "pause-backups.yaml")
	r := en.request("pause-backups", map[string]any{"reason": "Upgrade"})
	c := backupMCPConfig(t, s.URL+"/mcp")
	call := c.Calls["pause-backups"]
	call.Arguments = map[string]any{"reason": "${reason}", "hours": "24"}
	c.Calls["pause-backups"] = call
	changed, err := executor.New("backup-mcp", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.e.execs["backup-mcp"] = changed
	if err := en.approve(r.ID, ApprovalInput{}); err == nil {
		t.Fatal("approval accepted after the mcp configuration changed")
	}
	en.e.Wait()
	if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StateStale {
		t.Fatalf("state %s, want stale", got.State)
	}
	if got := calledTools(s); len(got) != 0 {
		t.Fatalf("tools called: %q", got)
	}
}

// The tool schemas are checked when a run is requested: arguments the
// tool would refuse never reach an approval.
func TestMCPRequestChecksTheToolSchema(t *testing.T) {
	en, s := newMCPEnv(t)
	addExampleAction(t, en, "pause-backups.yaml")
	_, err := en.e.RequestFixed(t.Context(), bot, "pause-backups", map[string]any{"reason": "Upgrade", "hours": 30}, "because", "", false)
	var ve *action.ValidationError
	if !errors.As(err, &ve) || !strings.Contains(err.Error(), "part pause: executor backup-mcp: call pause-backups: the arguments do not match the input schema of tool pause_backups") {
		t.Fatalf("err %v", err)
	}
	runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{})
	if len(runs) != 0 {
		t.Fatalf("runs created: %d", len(runs))
	}
	if got := calledTools(s); len(got) != 0 {
		t.Fatalf("tools called: %q", got)
	}
	// A tool that the server no longer offers is refused as well.
	c := backupMCPConfig(t, s.URL+"/mcp")
	c.Calls["resume-backups"] = config.MCPCall{Tool: "resume_everything"}
	ex, err := executor.New("backup-mcp", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.e.execs["backup-mcp"] = ex
	if _, err := en.e.RequestFixed(t.Context(), bot, "pause-backups", map[string]any{"reason": "Upgrade"}, "because", "", false); err == nil || !strings.Contains(err.Error(), "the server does not offer tool resume_everything") {
		t.Fatalf("missing tool: %v", err)
	}
}

// An unreachable server does not block a request; it is a warning, and
// the check runs again before each call.
func TestMCPRequestWarnsWhenTheServerIsUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	en := newMCPEnvAt(t, "http://"+addr+"/mcp")
	addExampleAction(t, en, "pause-backups.yaml")
	c, err := en.e.RequestFixed(t.Context(), bot, "pause-backups", map[string]any{"reason": "Upgrade"}, "because", "", false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range c.Warnings {
		found = found || strings.Contains(w, "executor backup-mcp: tool schemas not checked")
	}
	if !found || c.Run.State != store.StatePendingApproval {
		t.Fatalf("warnings %q state %s", c.Warnings, c.Run.State)
	}
	if got, _ := en.st.GetRun(t.Context(), c.Run.ID); !slices.Equal(got.Warnings, c.Warnings) {
		t.Fatalf("stored warnings %q", got.Warnings)
	}
}

// Secret parameter values do not show up in a refused request.
func TestMCPRequestCheckMasksSecretParameters(t *testing.T) {
	en, _ := newMCPEnv(t)
	secret := strings.Repeat("S3cr3t", 25) // longer than the tool allows
	a := &action.Action{ID: "x", Params: []action.Param{{Name: "reason", Type: "string", Secret: true}, {Name: "hours", Type: "int"}},
		Parts: []action.Part{{ID: "p", Executor: "backup-mcp", Language: "mcp", Code: "call pause-backups"}}}
	_, err := en.e.checkCalls(t.Context(), a, map[string]string{"reason": secret, "hours": "2"})
	if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "S3cr3tS3cr3t") {
		t.Fatalf("err %v", err)
	}
}

// When the tool schema changes after the request, the call is refused
// before it is made, and a secret parameter value in the schema error is
// masked in the part message and the log.
func TestMCPRunChecksTheSchemaAgainAndMasksSecrets(t *testing.T) {
	en, s := newMCPEnv(t)
	secret := "Very secret maintenance reason"
	en.addAction(action.Action{ID: "pause-secret", Title: "t", Description: "d",
		Params: []action.Param{{Name: "reason", Type: "string", Secret: true, Required: true}, {Name: "hours", Type: "int", Default: 2}},
		Parts: []action.Part{{ID: "pause", Title: "p", Purpose: "x", Category: action.Safe, Executor: "backup-mcp", Language: "mcp",
			Code: "call pause-backups", Timeout: action.Duration(10 * time.Second)}}})
	r := en.request("pause-secret", map[string]any{"reason": secret})
	s.SetReasonMax(10)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State == store.StateSucceeded || len(r.Parts) != 1 {
		t.Fatalf("state %s", r.State)
	}
	msg := r.Parts[0].Message
	if !strings.Contains(msg, "do not match the input schema of tool pause_backups") || !strings.Contains(msg, "nothing called") || strings.Contains(msg, secret) {
		t.Fatalf("part message %q", msg)
	}
	b, _ := os.ReadFile(filepath.Join(r.ArchivePath, "run.log"))
	if strings.Contains(string(b), secret) || !strings.Contains(string(b), "input schema") {
		t.Fatalf("run log: %s", b)
	}
	if got := calledTools(s); len(got) != 0 {
		t.Fatalf("tools called: %q", got)
	}
}

func TestMCPProbe(t *testing.T) {
	en, s := newMCPEnv(t)
	useClock(en)
	r, err := en.e.Probe(context.Background(), "backup-mcp/backups", false)
	if err != nil || r.State != ProbeOK || r.Title != "Backups" || r.Detail != `result: status · structured result: {"paused":false,"reason":""} · ok: paused exists` {
		t.Fatalf("probe %+v %v", r, err)
	}
	if got := calledTools(s); !slices.Equal(got, []string{"backup_status"}) {
		t.Fatalf("calls %q", got)
	}
}

func TestMCPPartValidation(t *testing.T) {
	en, _ := newMCPEnv(t)
	base := func() action.Action {
		p := action.Part{ID: "p", Title: "p", Purpose: "x", Category: action.Safe, Executor: "backup-mcp", Language: "mcp", Code: "call backup-status"}
		return action.Action{ID: "act", Title: "t", Kind: action.KindFixed, Parts: []action.Part{p}}
	}
	ok := base()
	if _, err := action.Validate(&ok, en.e.opts); err != nil {
		t.Fatalf("valid mcp part refused: %v", err)
	}
	tests := map[string]struct {
		edit func(p *action.Part)
		want string
	}{
		"script language": {func(p *action.Part) { p.Language = "bash" }, `executor "backup-mcp" needs language mcp`},
		"not configured":  {func(p *action.Part) { p.Code = "call delete-all" }, `call "delete-all" is not configured`},
		"raw tool":        {func(p *action.Part) { p.Code = "tools/call delete_all" }, `expected "call <name>"`},
		"bad test":        {func(p *action.Part) { p.Test = script("call nope") }, `test: line 1: call "nope" is not configured`},
		"outputs":         {func(p *action.Part) { p.Outputs = []string{"x"} }, "cannot pass inputs or outputs"},
		"undefined param": {func(p *action.Part) { p.Code = "call pause-backups" }, "uses parameter ${hours}, which the action does not define"},
		"mcp on script":   {func(p *action.Part) { p.Executor = "fake" }, "language must be bash, sh or python"},
	}
	for name, tc := range tests {
		a := base()
		tc.edit(&a.Parts[0])
		_, err := action.Validate(&a, en.e.opts)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

package engine

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// appAPI is a fake of the app API of examples/config.yaml (alias app-api).
type appAPI struct {
	*httptest.Server
	mu      sync.Mutex
	enabled bool
	reason  string
	// ignorePut makes the API answer 204 to a PUT without changing state.
	ignorePut bool
	log       []string
}

func newAppAPI(t *testing.T) *appAPI {
	t.Helper()
	a := &appAPI{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.log = append(a.log, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer app-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/health":
			io.WriteString(w, `{"status":"ok"}`)
		case r.URL.Path == "/api/settings/maintenance" && r.Method == http.MethodGet:
			json.NewEncoder(w).Encode(map[string]any{"enabled": a.enabled, "reason": a.reason})
		case r.URL.Path == "/api/settings/maintenance" && r.Method == http.MethodPut:
			var body struct {
				Enabled bool   `json:"enabled"`
				Reason  string `json:"reason"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			if !a.ignorePut {
				a.enabled, a.reason = body.Enabled, body.Reason
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *appAPI) requests() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.log)
}

func appAPIConfig(t *testing.T, a *appAPI) config.Executor {
	t.Helper()
	ex, err := config.Load("../../examples/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := ex.Executors["app-api"]
	c.BaseURL = a.URL + "/api"
	return c
}

func newHTTPEnv(t *testing.T) (*env, *appAPI) {
	t.Helper()
	t.Setenv("APP_API_TOKEN", "app-token")
	a := newAppAPI(t)
	c := appAPIConfig(t, a)
	en := newEnv(t, func(cfg *config.Config) { cfg.Executors["app-api"] = c })
	en.close()
	ex, err := executor.New("app-api", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.execs = map[string]executor.Executor{"fake": en.fake, "noadhoc": en.fake, "app-api": ex}
	en.open()
	return en, a
}

func TestHTTPExampleActionRuns(t *testing.T) {
	en, a := newHTTPEnv(t)
	addExampleAction(t, en, "enable-maintenance.yaml")
	r := en.request("enable-maintenance", map[string]any{"reason": "Database upgrade"})
	if r.State != store.StatePendingApproval {
		t.Fatalf("state %s: %s", r.State, r.Message)
	}
	act := en.e.Catalog().Actions["enable-maintenance"]
	plan := en.e.Plan("app-api", act.Parts[1].Code)
	if len(plan) != 1 || !strings.HasPrefix(plan[0], "send PUT "+a.URL+`/api/settings/maintenance with JSON body {"enabled":true,"reason":"${reason}"}, headers Authorization: <secret from env APP_API_TOKEN>`) {
		t.Fatalf("plan %q", plan)
	}
	if strings.Contains(strings.Join(plan, ""), "app-token") {
		t.Fatal("plan shows the secret")
	}
	if n := len(a.requests()); n != 0 {
		t.Fatalf("requests before the approval: %q", a.requests())
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State != store.StateSucceeded {
		t.Fatalf("state %s: %s", r.State, r.Message)
	}
	want := []string{"GET /api/health", "GET /api/settings/maintenance", "PUT /api/settings/maintenance", "GET /api/settings/maintenance"}
	if got := a.requests(); !slices.Equal(got, want) {
		t.Fatalf("requests %q, want %q", got, want)
	}
	if !a.enabled || a.reason != "Database upgrade" {
		t.Fatalf("state enabled=%v reason=%q", a.enabled, a.reason)
	}
	b, _ := os.ReadFile(filepath.Join(r.ArchivePath, "run.log"))
	if !strings.Contains(string(b), "ok: enabled == true") || strings.Contains(string(b), "app-token") {
		t.Fatalf("run log: %s", b)
	}
	if _, err := os.Stat(filepath.Join(r.ArchivePath, "parts/02-maintenance-on/code.http")); err != nil {
		t.Errorf("archived code: %v", err)
	}
}

// When the test request finds that nothing changed, the part fails and its
// revert request runs.
func TestHTTPFailedTestRunsRevert(t *testing.T) {
	en, a := newHTTPEnv(t)
	a.ignorePut = true
	// The example with a single try for the test, so the test is fast.
	data, err := os.ReadFile("../../examples/templates/enable-maintenance.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "retries: 3\n      interval: 2s", "retries: 1\n      interval: 1s", 1))
	os.MkdirAll(en.cfg.Paths.Actions, 0o700)
	if err := os.WriteFile(filepath.Join(en.cfg.Paths.Actions, "enable-maintenance.yaml"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := en.e.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := en.request("enable-maintenance", map[string]any{"reason": "Upgrade"})
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State == store.StateSucceeded {
		t.Fatalf("state %s", r.State)
	}
	// health, precheck, the PUT, the failed test, the revert PUT and the
	// revert test (which passes, because nothing was turned on).
	want := []string{"GET /api/health", "GET /api/settings/maintenance", "PUT /api/settings/maintenance", "GET /api/settings/maintenance", "PUT /api/settings/maintenance", "GET /api/settings/maintenance"}
	if got := a.requests(); !slices.Equal(got, want) {
		t.Fatalf("requests %q, want %q (state %s: %s)", got, want, r.State, r.Message)
	}
}

// A change of the http alias configuration between request and approval
// closes the approval as stale, like a docker allowlist change.
func TestHTTPConfigChangeMakesApprovalStale(t *testing.T) {
	en, a := newHTTPEnv(t)
	addExampleAction(t, en, "enable-maintenance.yaml")
	r := en.request("enable-maintenance", map[string]any{"reason": "Upgrade"})
	c := appAPIConfig(t, a)
	rq := c.Requests["maintenance-on"]
	rq.Method = "POST"
	c.Requests["maintenance-on"] = rq
	changed, err := executor.New("app-api", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.e.execs["app-api"] = changed
	if err := en.approve(r.ID, ApprovalInput{}); err == nil {
		t.Fatal("approval accepted after the http configuration changed")
	}
	en.e.Wait()
	if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StateStale {
		t.Fatalf("state %s, want stale", got.State)
	}
	if n := len(a.requests()); n != 0 {
		t.Fatalf("requests sent: %q", a.requests())
	}
}

func TestHTTPPartValidation(t *testing.T) {
	en, _ := newHTTPEnv(t)
	base := func() action.Action {
		p := action.Part{ID: "p", Title: "p", Purpose: "x", Category: action.Safe, Executor: "app-api", Language: "http", Code: "call health"}
		return action.Action{ID: "act", Title: "t", Kind: action.KindFixed, Parts: []action.Part{p}}
	}
	ok := base()
	if _, err := action.Validate(&ok, en.e.opts); err != nil {
		t.Fatalf("valid http part refused: %v", err)
	}
	tests := map[string]struct {
		edit func(p *action.Part)
		want string
	}{
		"script language":   {func(p *action.Part) { p.Language = "bash" }, `executor "app-api" needs language http`},
		"not configured":    {func(p *action.Part) { p.Code = "call reboot" }, `request "reboot" is not configured`},
		"raw url":           {func(p *action.Part) { p.Code = "GET https://evil.example/" }, `expected "call <request>"`},
		"bad test":          {func(p *action.Part) { p.Test = script("call nope") }, `test: line 1: request "nope" is not configured`},
		"inputs":            {func(p *action.Part) { p.Outputs = []string{"x"} }, "cannot pass inputs or outputs"},
		"undefined param":   {func(p *action.Part) { p.Code = "call maintenance-on" }, "uses parameter ${reason}, which the action does not define"},
		"undefined in test": {func(p *action.Part) { p.Category = action.Safe; p.Test = script("call maintenance-on") }, "test: uses parameter ${reason}"},
		"http on script":    {func(p *action.Part) { p.Executor = "fake" }, "language must be bash, sh or python"},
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

// A parameter that a request uses must be defined by the action: a typo is
// found when the action is loaded, not in the run.
func TestHTTPUndefinedParameterIsFoundOnLoad(t *testing.T) {
	en, _ := newHTTPEnv(t)
	mk := func(params []action.Param) action.Action {
		p := action.Part{ID: "p", Title: "p", Purpose: "x", Category: action.Safe, Executor: "app-api", Language: "http", Code: "call maintenance-on"}
		return action.Action{ID: "act", Title: "t", Kind: action.KindFixed, Params: params, Parts: []action.Part{p}}
	}
	a := mk([]action.Param{{Name: "reason", Type: "string", Required: true}})
	if res, err := action.Validate(&a, en.e.opts); err != nil || len(res.Warnings) != 0 {
		t.Fatalf("defined and required: %v %v", res, err)
	}
	a = mk([]action.Param{{Name: "reason", Type: "string", Default: "maintenance"}})
	if res, err := action.Validate(&a, en.e.opts); err != nil || len(res.Warnings) != 0 {
		t.Fatalf("defined with a default: %v %v", res, err)
	}
	a = mk([]action.Param{{Name: "reason", Type: "string"}})
	res, err := action.Validate(&a, en.e.opts)
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], `parameter "reason" is optional without a default`) {
		t.Fatalf("optional without default: %v %v", res, err)
	}
	a = mk([]action.Param{{Name: "resaon", Type: "string", Required: true}})
	if _, err := action.Validate(&a, en.e.opts); err == nil || !strings.Contains(err.Error(), "${reason}") {
		t.Fatalf("typo: %v", err)
	}
}

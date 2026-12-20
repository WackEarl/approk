package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/dockerfake"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// webDockerConfig is the web-docker alias of examples/config.yaml, pointed
// at a fake Docker API.
func webDockerConfig(t *testing.T, f *dockerfake.Server) config.Executor {
	t.Helper()
	ex, err := config.Load("../../examples/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := ex.Executors["web-docker"]
	c.Endpoint = "tcp://" + strings.TrimPrefix(f.URL, "http://")
	return c
}

func newDockerEnv(t *testing.T) (*env, *dockerfake.Server) {
	t.Helper()
	f := dockerfake.New(t)
	f.Add("web", dockerfake.Container{Image: "nginx:1", Running: true, Health: "healthy"})
	f.Exec = func([]string) dockerfake.Result {
		return dockerfake.Result{Stderr: "configuration file test is successful\n"}
	}
	c := webDockerConfig(t, f)
	en := newEnv(t, func(cfg *config.Config) { cfg.Executors["web-docker"] = c })
	en.close()
	dock, err := executor.New("web-docker", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.execs = map[string]executor.Executor{"fake": en.fake, "noadhoc": en.fake, "web-docker": dock}
	en.open()
	return en, f
}

func addExampleAction(t *testing.T, en *env, name string) {
	t.Helper()
	data, err := os.ReadFile("../../examples/templates/" + name)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(en.cfg.Paths.Actions, 0o700)
	if err := os.WriteFile(filepath.Join(en.cfg.Paths.Actions, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := en.e.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range c.Loaded {
		if l.Err != nil {
			t.Fatalf("%s invalid: %v", name, l.Err)
		}
	}
}

func TestDockerExampleActionRuns(t *testing.T) {
	en, f := newDockerEnv(t)
	addExampleAction(t, en, "restart-web.yaml")
	r := en.request("restart-web", nil)
	if r.State != store.StatePendingApproval {
		t.Fatalf("state %s", r.State)
	}
	a := en.e.Catalog().Actions["restart-web"]
	if got := en.e.Plan("web-docker", a.Parts[0].Code); !slices.Equal(got, []string{"run command nginx-test in container web: nginx -t"}) {
		t.Fatalf("plan %q", got)
	}
	if got := en.e.Plan("fake", a.Parts[0].Code); got != nil {
		t.Fatalf("script executor got a plan: %q", got)
	}
	if len(posts(f)) != 0 {
		t.Fatalf("something ran before the approval: %q", posts(f))
	}
	// The restart part is irreversible, so the approval needs the double
	// confirmation.
	if err := en.approve(r.ID, ApprovalInput{}); err == nil || !strings.Contains(err.Error(), "double confirmation") {
		t.Fatalf("approval without double confirmation: %v", err)
	}
	if err := en.approve(r.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State != store.StateSucceeded {
		t.Fatalf("state %s: %s", r.State, r.Message)
	}
	web := "/containers/" + f.Get("web").ID
	want := []string{"POST " + web + "/exec", "POST /exec/", "POST " + web + "/restart?t=30"}
	got := posts(f)
	if len(got) != 3 || got[0] != want[0] || !strings.HasPrefix(got[1], want[1]) || got[2] != want[2] {
		t.Fatalf("requests %q, want %q", got, want)
	}
	b, _ := os.ReadFile(filepath.Join(r.ArchivePath, "run.log"))
	if !strings.Contains(string(b), "configuration file test is successful") || !strings.Contains(string(b), "ok: container web is running") {
		t.Fatalf("run log: %s", b)
	}
	if _, err := os.Stat(filepath.Join(r.ArchivePath, "parts/02-restart/code.docker")); err != nil {
		t.Errorf("archived code: %v", err)
	}
}

func posts(f *dockerfake.Server) []string {
	var out []string
	for _, r := range f.Requests() {
		if strings.HasPrefix(r, "POST ") {
			out = append(out, r)
		}
	}
	return out
}

// A change of the docker alias configuration (here: one more allowed
// operation) between request and approval closes the approval as stale,
// the same way a weaker sandbox does.
func TestDockerConfigChangeMakesApprovalStale(t *testing.T) {
	en, f := newDockerEnv(t)
	addExampleAction(t, en, "restart-web.yaml")
	r := en.request("restart-web", nil)
	c := webDockerConfig(t, f)
	c.Containers = map[string][]string{"web": {"status", "restart", "stop"}}
	changed, err := executor.New("web-docker", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.e.execs["web-docker"] = changed
	if err := en.approve(r.ID, ApprovalInput{DoubleConfirm: true}); err == nil {
		t.Fatal("approval accepted after the docker configuration changed")
	}
	en.e.Wait()
	if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StateStale {
		t.Fatalf("state %s, want stale", got.State)
	}
	if len(posts(f)) != 0 {
		t.Fatalf("docker operations ran: %q", posts(f))
	}
}

func TestDockerPartValidation(t *testing.T) {
	en, _ := newDockerEnv(t)
	base := func() action.Action {
		p := action.Part{ID: "p", Title: "p", Purpose: "x", Category: action.Safe, Executor: "web-docker", Language: "docker", Targets: []string{"container:web"}, Code: "restart web"}
		return action.Action{ID: "act", Title: "t", Kind: action.KindFixed, Parts: []action.Part{p}}
	}
	ok := base()
	if _, err := action.Validate(&ok, en.e.opts); err != nil {
		t.Fatalf("valid docker part refused: %v", err)
	}
	tests := map[string]struct {
		edit func(p *action.Part)
		want string
	}{
		"script language":  {func(p *action.Part) { p.Language = "bash" }, `executor "web-docker" needs language docker`},
		"not allowlisted":  {func(p *action.Part) { p.Code = "restart db" }, `container "db" is not allowlisted`},
		"op not allowed":   {func(p *action.Part) { p.Code = "stop web" }, "does not allow stop"},
		"bad test":         {func(p *action.Part) { p.Test = script("exec shell") }, `test: line 1: command "shell" is not configured`},
		"outputs":          {func(p *action.Part) { p.Outputs = []string{"x"} }, "cannot pass inputs or outputs"},
		"docker on script": {func(p *action.Part) { p.Executor = "fake" }, "language must be bash, sh or python"},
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

// D8: the restart part of the docker example action is irreversible: a
// restart briefly interrupts the service and cannot be undone, so it has no
// revert.
func TestDockerExampleRestartIsIrreversible(t *testing.T) {
	en, _ := newDockerEnv(t)
	addExampleAction(t, en, "restart-web.yaml")
	a, ok := en.e.Catalog().Actions["restart-web"]
	if !ok {
		t.Fatal("example action not loaded")
	}
	for _, p := range a.Parts {
		if p.ID != "restart" {
			continue
		}
		if p.Category != action.Irreversible {
			t.Errorf("part restart: category %s, want irreversible", p.Category)
		}
		if p.Revert != nil {
			t.Error("part restart: irreversible part with a revert")
		}
		return
	}
	t.Fatal("part restart not found")
}

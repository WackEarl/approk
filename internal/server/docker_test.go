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

// The approval view spells out what docker code does with the configured
// details (container, operation, argv, user), not only the short code.
func TestApprovalShowsDockerPlan(t *testing.T) {
	t.Parallel()
	f := dockerfake.New(t)
	var opts envOptions
	opts.extraExecutors = func(t *testing.T, cfg *config.Config) map[string]executor.Executor {
		t.Helper()
		c := config.Executor{Type: "docker", Endpoint: "tcp://" + strings.TrimPrefix(f.URL, "http://"),
			Containers: map[string][]string{"web": {"restart", "status"}},
			Commands:   map[string]config.DockerCommand{"reload": {Container: "web", Command: []string{"sh", "-c", "nginx -s reload"}, User: "www"}}}
		cfg.Executors["dock"] = c
		ex, err := executor.New("dock", c, executor.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]executor.Executor{"dock": ex}
	}
	p := action.Part{ID: "bounce", Title: "Bounce web", Purpose: "reload and restart", Category: action.Safe, Executor: "dock",
		Language: "docker", Targets: []string{"container:web"}, Code: "exec reload\nrestart web\n", Test: script("healthy web")}
	en := newEnvWith(t, opts, action.Action{ID: "bounce", Title: "Bounce", Parts: []action.Part{p}})
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/bounce/runs", map[string]any{"reason": "new config"}, &rr); st != 201 && st != 202 {
		t.Fatalf("request: %d", st)
	}
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/approvals/" + approvalID(t, rr.ApprovalURL))
	for _, want := range []string{
		`Code will:`,
		`<li>run command reload in container web as user www: sh -c &#34;nginx -s reload&#34;</li>`,
		`<li>restart container web (killed after 10s if it does not stop)</li>`,
		`Test will:`, `<li>check that container web is healthy</li>`,
		`docker API at tcp://`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	// Docker cannot tell in advance what it enforces: the line keeps the
	// configured isolation, and the details do not repeat it.
	if m := sandboxLineRe.FindStringSubmatch(page); m == nil || !strings.HasPrefix(m[1], "configured docker API at tcp://") {
		t.Errorf("sandbox line %q, want the configured docker isolation", m)
	}
	if strings.Contains(page, "Configured sandbox") {
		t.Error("approval page repeats the configured isolation in the details")
	}
	if len(f.Requests()) != 0 {
		t.Fatalf("showing the approval talked to Docker: %q", f.Requests())
	}
}

package engine

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
)

// D4: the targets of a docker part (its lock keys) are checked against the
// containers the code touches when the action is validated.
func TestDockerTargetsMustMatchTheCode(t *testing.T) {
	opts := twoContainerEnv(t)

	part := func(code string, targets ...string) action.Part {
		return action.Part{ID: "p", Title: "p", Purpose: "x", Category: action.Safe, Executor: "web-docker", Language: "docker", Code: code, Targets: targets}
	}
	check := func(t *testing.T, p action.Part) error {
		t.Helper()
		a := action.Action{ID: "act", Title: "t", Kind: action.KindFixed, Parts: []action.Part{p}}
		_, err := action.Validate(&a, opts)
		return err
	}

	accepted := map[string]action.Part{
		"same container":          part("restart web", "container:web"),
		"exec uses its container": part("exec nginx-test", "container:web"),
		"two containers":          part("restart web\nrestart worker", "container:web", "container:worker"),
		"other lock keys ignored": part("restart web", "container:web", "file:/etc/nginx"),
	}
	for name, p := range accepted {
		if err := check(t, p); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}

	refused := map[string]struct {
		p    action.Part
		want []string
	}{
		"wrong container": {part("restart worker", "container:web"), []string{
			`code touches container "worker", but targets does not list "container:worker"`,
			`target "container:web" names a container that the code does not touch (code touches: worker)`,
		}},
		"no targets": {part("restart web"), []string{`code touches container "web", but targets does not list "container:web"`}},
		"one of two missing": {part("restart web\nrestart worker", "container:web"), []string{
			`code touches container "worker", but targets does not list "container:worker"`,
		}},
		"extra container target": {part("restart web", "container:web", "container:worker"), []string{
			`target "container:worker" names a container that the code does not touch (code touches: web)`,
		}},
		"exec in another container": {part("exec worker-test", "container:web"), []string{
			`code touches container "worker", but targets does not list "container:worker"`,
		}},
	}
	for name, tc := range refused {
		err := check(t, tc.p)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %v, want %q", name, err, w)
			}
		}
	}
}

// The test, precheck, revert and backup of a docker part touch containers
// too, so they count.
func TestDockerTargetsCoverEveryScriptOfThePart(t *testing.T) {
	opts := twoContainerEnv(t)

	base := action.Part{ID: "p", Title: "p", Purpose: "x", Category: action.Reversible, Executor: "web-docker", Language: "docker",
		Code: "restart web", Targets: []string{"container:web"},
		Test:   &action.Script{Run: "status worker"},
		Revert: &action.Step{Run: "restart web", Test: &action.Script{Run: "status web"}},
	}
	a := action.Action{ID: "act", Title: "t", Kind: action.KindFixed, Parts: []action.Part{base}}
	_, err := action.Validate(&a, opts)
	if err == nil || !strings.Contains(err.Error(), `code touches container "worker", but targets does not list "container:worker"`) {
		t.Fatalf("test of another container: %v", err)
	}
	base.Targets = []string{"container:web", "container:worker"}
	a = action.Action{ID: "act", Title: "t", Kind: action.KindFixed, Parts: []action.Part{base}}
	if _, err := action.Validate(&a, opts); err != nil {
		t.Fatalf("both targets listed: %v", err)
	}
}

// twoContainerEnv returns the validation options of an engine whose
// web-docker alias allows web and worker, with commands in each.
func twoContainerEnv(t *testing.T) action.Options {
	t.Helper()
	en, _ := newDockerEnv(t)
	c := en.cfg.Executors["web-docker"]
	c.Containers = map[string][]string{"web": {"status", "restart"}, "worker": {"status", "restart"}}
	c.Commands = map[string]config.DockerCommand{
		"nginx-test":  {Container: "web", Command: []string{"nginx", "-t"}},
		"worker-test": {Container: "worker", Command: []string{"true"}},
	}
	dock, err := executor.New("web-docker", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.close()
	en.execs = map[string]executor.Executor{"fake": en.fake, "noadhoc": en.fake, "web-docker": dock}
	en.open()
	return en.e.opts
}

// A target that takes its container from a parameter cannot be checked
// against the code when the action loads, so it is refused instead of
// silently accepted.
func TestDockerTargetsWithAParameterAreRefused(t *testing.T) {
	opts := twoContainerEnv(t)
	p := action.Part{ID: "p", Title: "p", Purpose: "x", Category: action.Safe, Executor: "web-docker", Language: "docker",
		Code: "restart web", Targets: []string{"container:${c}"}}
	a := action.Action{ID: "act", Title: "t", Kind: action.KindFixed, Params: []action.Param{{Name: "c", Type: "string"}}, Parts: []action.Part{p}}
	_, err := action.Validate(&a, opts)
	if err == nil || !strings.Contains(err.Error(), `code touches container "web"`) {
		t.Fatalf("parameterized container target: %v", err)
	}
}

// Only the docker executor reports the containers its code touches; the
// interface says so in its name (review nit: TargetUser.Containers).
func TestOnlyDockerReportsTouchedContainers(t *testing.T) {
	var _ executor.ContainerUser = (*executor.Docker)(nil)
	for name, ex := range map[string]any{"http": (*executor.HTTP)(nil), "mcp": (*executor.MCP)(nil)} {
		if _, ok := ex.(executor.ContainerUser); ok {
			t.Errorf("%s executor must not implement ContainerUser", name)
		}
	}
	opts := twoContainerEnv(t)
	if opts.Executors["web-docker"].TouchedContainers == nil {
		t.Fatal("the engine does not hand the docker executor's touched containers to validation")
	}
	got := opts.Executors["web-docker"].TouchedContainers("exec nginx-test\nrestart worker")
	if len(got) != 2 || got[0] != "web" || got[1] != "worker" {
		t.Fatalf("TouchedContainers = %v, want [web worker]", got)
	}
}

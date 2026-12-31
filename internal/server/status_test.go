package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/dockerfake"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// statusEnv has a docker alias "dock" with two probes against a fake
// engine, an alias "dead" whose engine is not reachable, and a probe
// "hidden" that no action shows.
func statusEnv(t *testing.T, opts envOptions) (*env, *dockerfake.Server) {
	t.Helper()
	f := dockerfake.New(t)
	f.Add("web", dockerfake.Container{Image: "nginx:1", Running: true, Health: "healthy"})
	opts.extraExecutors = func(t *testing.T, cfg *config.Config) map[string]executor.Executor {
		t.Helper()
		out := map[string]executor.Executor{}
		for alias, c := range map[string]config.Executor{
			"dock": {Type: "docker", Endpoint: "tcp://" + strings.TrimPrefix(f.URL, "http://"),
				Containers: map[string][]string{"web": {"status", "restart"}},
				Probes: map[string]config.Probe{
					"web-healthy": {Title: "Web container", Code: "healthy web"},
					"web-running": {Code: "running web"},
					"hidden":      {Code: "status web"},
				}},
			"dead": {Type: "docker", Endpoint: "tcp://127.0.0.1:1", ConnectTimeout: config.Duration(500e6),
				Containers: map[string][]string{"web": {"status"}},
				Probes:     map[string]config.Probe{"web": {Title: "Dead engine", Code: "status web"}}},
		} {
			cfg.Executors[alias] = c
			ex, err := executor.New(alias, c, executor.Options{})
			if err != nil {
				t.Fatal(err)
			}
			out[alias] = ex
		}
		return out
	}
	p := action.Part{ID: "restart", Title: "Restart web", Purpose: "restart", Category: action.Irreversible, Executor: "dock",
		Language: "docker", Targets: []string{"container:web"}, Code: "restart web", Test: script("healthy web")}
	show := action.Action{ID: "show-web", Title: "Restart web", Status: []string{"dock/web-healthy", "dock/web-running", "dead/web"}, Parts: []action.Part{p}}
	plain := action.Action{ID: "plain", Title: "Plain action", Parts: []action.Part{part("p", action.Safe, "echo hi")}}
	return newEnvWith(t, opts, show, plain), f
}

func gets(f *dockerfake.Server) int {
	n := 0
	for _, r := range f.Requests() {
		if strings.HasPrefix(r, "GET /containers/") {
			n++
		}
	}
	return n
}

func TestActionPagesListTheStatusWithoutProbing(t *testing.T) {
	t.Parallel()
	en, f := statusEnv(t, envOptions{})
	alice := webLogin(t, en, "alice")
	_, list := alice.page("/actions")
	for _, want := range []string{
		`data-probe="dock/web-healthy"`, `data-state="pending"`, `Web container`,
		`data-probe="dock/web-running"`, `web-running`, `data-probe="dead/web"`, `Dead engine`, `checking…`,
	} {
		if !strings.Contains(list, want) {
			t.Errorf("action list lacks %q", want)
		}
	}
	if strings.Contains(list, `data-probe="dock/hidden"`) {
		t.Error("a probe that no action lists is shown")
	}
	// The action without status has no probe markup.
	_, plainCard, found := strings.Cut(list, `href="/actions/plain"`)
	if !found {
		t.Fatal("the plain action is not listed")
	}
	plainCard, _, found = strings.Cut(plainCard, "</a>")
	if !found {
		t.Fatal("the plain action card is not closed")
	}
	if strings.Contains(plainCard, "data-probe") {
		t.Error("an action without status shows probes")
	}
	_, page := alice.page("/actions/show-web")
	for _, want := range []string{`<h2 id="status-h">Status</h2>`, `aria-live="polite"`, `data-probe-row="dock/web-healthy"`, `class="probe-refresh" hidden>Check again</button>`} {
		if !strings.Contains(page, want) {
			t.Errorf("action page lacks %q", want)
		}
	}
	if n := len(f.Requests()); n != 0 {
		t.Fatalf("loading the pages talked to the target: %q", f.Requests())
	}
}

type probeJSON struct {
	Key, Title, State, Detail string
	Cached                    bool
}

func probe(t *testing.T, c *caller, path string) (int, probeJSON) {
	t.Helper()
	resp := c.req("GET", path, nil, "")
	var out probeJSON
	if resp.StatusCode == http.StatusOK {
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("content type %q", ct)
		}
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("cache-control %q", resp.Header.Get("Cache-Control"))
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, out
}

func TestProbeEndpointStates(t *testing.T) {
	t.Parallel()
	en, f := statusEnv(t, envOptions{})
	alice := webLogin(t, en, "alice")
	st, r := probe(t, alice, "/probes/dock/web-healthy")
	if st != 200 || r.State != "ok" || r.Title != "Web container" || r.Cached || !strings.Contains(r.Detail, "web") {
		t.Fatalf("healthy: %d %+v", st, r)
	}
	// The page now shows the cached result without probing again.
	before := gets(f)
	_, list := alice.page("/actions")
	if !strings.Contains(list, `data-probe="dock/web-healthy" data-state="ok"`) || gets(f) != before {
		t.Errorf("list does not show the cached state (requests %d -> %d)", before, gets(f))
	}
	// A container that is not running: the check says no.
	f.Add("web", dockerfake.Container{Image: "nginx:1", Running: false})
	st, r = probe(t, alice, "/probes/dock/web-running")
	if st != 200 || r.State != "failed" || !strings.Contains(r.Detail, "not running") {
		t.Fatalf("stopped: %d %+v", st, r)
	}
	// An engine that cannot be reached: unknown, with the reason.
	st, r = probe(t, alice, "/probes/dead/web")
	if st != 200 || r.State != "unknown" || r.Detail == "" || r.Title != "Dead engine" {
		t.Fatalf("dead: %d %+v", st, r)
	}
	_, page := alice.page("/actions/show-web")
	if !strings.Contains(page, `data-state="unknown"`) || !strings.Contains(page, `data-state="failed"`) || !strings.Contains(page, `>not ok<`) {
		t.Error("action page does not show the cached states in words")
	}
}

func TestProbeEndpointOnlyServesListedProbes(t *testing.T) {
	t.Parallel()
	en, f := statusEnv(t, envOptions{})
	alice := webLogin(t, en, "alice")
	for _, path := range []string{"/probes/dock/hidden", "/probes/dock/nope", "/probes/nope/web", "/probes/dock/..%2Fweb-healthy", "/probes/dock/web-healthy/extra"} {
		if st, _ := probe(t, alice, path); st == http.StatusOK {
			t.Errorf("%s answered 200", path)
		}
	}
	if len(f.Requests()) != 0 {
		t.Fatalf("a refused probe talked to the target: %q", f.Requests())
	}
	anon := &caller{en: en, hc: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if resp := anon.req("GET", "/probes/dock/web-healthy", nil, ""); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("anonymous: %d", resp.StatusCode)
	}
	// A client token (not a signed-in user) cannot use the web route either.
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	bot.hc = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp := bot.req("GET", "/probes/dock/web-healthy", nil, ""); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("a client token: %d, want a redirect to the login", resp.StatusCode)
	}
	if len(f.Requests()) != 0 {
		t.Fatalf("refused callers probed the target: %q", f.Requests())
	}
}

// Many page loads and refresh requests reach the target once.
func TestProbeEndpointIsCached(t *testing.T) {
	t.Parallel()
	en, f := statusEnv(t, envOptions{})
	alice := webLogin(t, en, "alice")
	probe(t, alice, "/probes/dock/web-healthy")
	first := len(f.Requests())
	if first == 0 {
		t.Fatal("the first request did not probe")
	}
	for range 10 {
		if _, r := probe(t, alice, "/probes/dock/web-healthy"); !r.Cached {
			t.Fatal("answer not cached")
		}
	}
	// refresh=1 does not bypass the 5 s minimum interval.
	for range 5 {
		if _, r := probe(t, alice, "/probes/dock/web-healthy?refresh=1"); !r.Cached {
			t.Fatal("refresh probed again within the minimum interval")
		}
	}
	if got := len(f.Requests()); got != first {
		t.Fatalf("requests grew from %d to %d", first, got)
	}
}

func TestStatusAssetsAreAccessible(t *testing.T) {
	t.Parallel()
	css, js := readFile(t, "static/style.css"), readFile(t, "static/app.js")
	body, ok := cssRule(css, ".probe-refresh")
	if !ok || !strings.Contains(body, "min-height: 2.75rem") || !strings.Contains(body, "min-width: 2.75rem") {
		t.Errorf(".probe-refresh must be a 44 px touch target: %q", body)
	}
	for _, state := range []string{"ok", "failed", "unknown"} {
		if b, ok := cssRule(css, ".probe-state."+state+" .probe-mark::before"); !ok || !strings.Contains(b, "content:") {
			t.Errorf("state %s has no mark besides its colour", state)
		}
	}
	for _, want := range []string{`"/probes/"`, "textContent", `"not ok"`, "unknown"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if strings.Contains(js, "innerHTML") {
		t.Error("app.js must not build markup from the status text")
	}
}

type probeListJSON struct {
	Alias  string
	Probes []probeJSON
}

func probeList(t *testing.T, c *caller, path string) (int, probeListJSON) {
	t.Helper()
	resp := c.req("GET", path, nil, "")
	var out probeListJSON
	if resp.StatusCode == http.StatusOK {
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("content type %q", ct)
		}
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("cache-control %q", resp.Header.Get("Cache-Control"))
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, out
}

// A page used to ask for every probe in a request of its own. One
// request per executor alias answers all of that alias's probes that an
// action lists, with the same fields and the same caching as the single one.
func TestProbeCollectionEndpoint(t *testing.T) {
	t.Parallel()
	en, f := statusEnv(t, envOptions{})
	alice := webLogin(t, en, "alice")
	st, list := probeList(t, alice, "/probes/dock")
	if st != 200 || list.Alias != "dock" || len(list.Probes) != 2 {
		t.Fatalf("collection: %d %+v", st, list)
	}
	// Sorted by key; "hidden" is not listed by any action, so it is not served.
	healthy, running := list.Probes[0], list.Probes[1]
	if healthy.Key != "dock/web-healthy" || healthy.State != "ok" || healthy.Title != "Web container" || healthy.Cached {
		t.Fatalf("first: %+v", healthy)
	}
	if running.Key != "dock/web-running" || running.State != "ok" || running.Title != "web-running" {
		t.Fatalf("second: %+v", running)
	}
	first := len(f.Requests())
	if first == 0 {
		t.Fatal("the collection did not probe")
	}

	// The single endpoint stays and shares the cache with the collection.
	if st, r := probe(t, alice, "/probes/dock/web-healthy"); st != 200 || !r.Cached || r.State != "ok" {
		t.Fatalf("single after collection: %d %+v", st, r)
	}
	for range 5 {
		if _, l := probeList(t, alice, "/probes/dock?refresh=1"); len(l.Probes) != 2 || !l.Probes[0].Cached || !l.Probes[1].Cached {
			t.Fatalf("refresh probed again within the minimum interval: %+v", l)
		}
	}
	if got := len(f.Requests()); got != first {
		t.Fatalf("requests grew from %d to %d", first, got)
	}

	// A failing target is an unknown entry, not a failed request.
	st, dead := probeList(t, alice, "/probes/dead")
	if st != 200 || len(dead.Probes) != 1 || dead.Probes[0].State != "unknown" || dead.Probes[0].Detail == "" || dead.Probes[0].Title != "Dead engine" {
		t.Fatalf("dead: %d %+v", st, dead)
	}

	// Aliases without a listed probe, unknown aliases and odd paths are refused without touching a target.
	n := len(f.Requests())
	for _, path := range []string{"/probes/nope", "/probes/..%2Fdock", "/probes/", "/probes/dock%2Fweb-healthy"} {
		if st, _ := probeList(t, alice, path); st == http.StatusOK {
			t.Errorf("%s answered 200", path)
		}
	}
	if len(f.Requests()) != n {
		t.Fatalf("a refused request talked to the target: %q", f.Requests()[n:])
	}
	anon := &caller{en: en, hc: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if resp := anon.req("GET", "/probes/dock", nil, ""); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("anonymous: %d", resp.StatusCode)
	}
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	bot.hc = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp := bot.req("GET", "/probes/dock", nil, ""); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("a client token: %d, want a redirect to the login", resp.StatusCode)
	}
}

// The page script asks once per executor alias (not once per probe) and shows
// what it gets, also when an answer is missing or fails.
func TestProbeScriptAsksOncePerAlias(t *testing.T) {
	t.Parallel()
	node(t, "probes_test.js", "app.js")
}

// A link to a closed <details> (#template on the run page) opens it, on load
// and when the address changes, and leaves everything else alone.
func TestOpenDetailsByHash(t *testing.T) {
	t.Parallel()
	node(t, "hash_test.js", "app.js")
}

package engine

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/dockerfake"
	"github.com/WackEarl/approk/internal/executor"
)

// fakeClock is a clock the tests move by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func useClock(en *env) *fakeClock {
	c := &fakeClock{t: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	en.e.probes.now = c.now
	return c
}

func TestProbeDockerStates(t *testing.T) {
	en, f := newDockerEnv(t)
	useClock(en)
	r, err := en.e.Probe(context.Background(), "web-docker/web-healthy", false)
	if err != nil || r.State != ProbeOK || r.Title != "Web container" || r.Cached || !strings.Contains(r.Detail, "web") {
		t.Fatalf("running and healthy: %+v %v", r, err)
	}
	if got, ok := en.e.ProbeCached("web-docker/web-healthy"); !ok || !got.Cached || got.State != ProbeOK {
		t.Fatalf("cached: %+v %v", got, ok)
	}
	if _, ok := en.e.ProbeCached("web-docker/nope"); ok {
		t.Fatal("a probe that does not exist has a cached result")
	}
	// An unhealthy container: the check says no, the probe itself ran fine.
	f.Add("web", dockerfake.Container{Image: "nginx:1", Running: true, Health: "unhealthy"})
	en.e.probes.entries["web-docker/web-healthy"].res.Store(nil)
	r, _ = en.e.Probe(context.Background(), "web-docker/web-healthy", false)
	if r.State != ProbeFailed || !strings.Contains(r.Detail, "not healthy") {
		t.Fatalf("unhealthy: %+v", r)
	}
	if len(posts(f)) != 0 {
		t.Fatalf("a probe changed something: %q", posts(f))
	}
}

func TestProbeUnknownKey(t *testing.T) {
	en, _ := newDockerEnv(t)
	for _, k := range []string{"", "web-docker", "web-docker/nope", "nope/web-healthy", "fake/x"} {
		if _, err := en.e.Probe(context.Background(), k, false); !errors.Is(err, ErrNoProbe) {
			t.Errorf("%q: %v", k, err)
		}
	}
}

func TestProbeCacheAndRateLimit(t *testing.T) {
	en, f := newDockerEnv(t)
	clock := useClock(en)
	ctx := context.Background()
	run := func(refresh bool) ProbeResult {
		r, err := en.e.Probe(ctx, "web-docker/web-healthy", refresh)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := run(false); r.Cached {
		t.Fatal("first result cached")
	}
	n := len(f.Requests())
	for range 20 {
		clock.advance(500 * time.Millisecond) // 10 s in total, below the 15 s cache time
		if r := run(false); !r.Cached {
			t.Fatal("result not reused within the cache time")
		}
	}
	if len(f.Requests()) != n {
		t.Fatalf("target probed %d times within the cache time", len(f.Requests())-n)
	}
	// Asking for a fresh result is limited to once per 5 s.
	if r := run(true); r.Cached {
		// 10 s old: refresh is allowed
		t.Fatal("refresh after 10 s did not probe")
	}
	n = len(f.Requests())
	for range 4 {
		clock.advance(time.Second)
		if r := run(true); !r.Cached {
			t.Fatal("refresh within 5 s probed again")
		}
	}
	if len(f.Requests()) != n {
		t.Fatal("refresh within 5 s reached the target")
	}
	clock.advance(2 * time.Second) // 6 s since the last run
	if r := run(true); r.Cached {
		t.Fatal("refresh after 5 s did not probe")
	}
	// A normal read waits for the cache time (15 s).
	clock.advance(14 * time.Second)
	if r := run(false); !r.Cached {
		t.Fatal("reused result expected at 14 s")
	}
	clock.advance(2 * time.Second)
	if r := run(false); r.Cached {
		t.Fatal("expired result reused")
	}
}

// slowAPI answers after delay; it counts the requests it got.
func slowAPI(t *testing.T, delay time.Duration, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, strings.ReplaceAll(body, "AUTH", r.Header.Get("Authorization")))
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func httpProbeEnv(t *testing.T, srv *httptest.Server, mod func(c *config.Executor)) *env {
	t.Helper()
	t.Setenv("APP_API_TOKEN", "app-token")
	en, _ := newHTTPEnv(t)
	c := appAPIConfig(t, &appAPI{Server: srv})
	mod(&c)
	ex, err := executor.New("app-api", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.e.cfg.Executors["app-api"] = c
	en.e.execs["app-api"] = ex
	return en
}

func TestProbeTimeoutIsUnknown(t *testing.T) {
	srv, _ := slowAPI(t, 5*time.Second, `{"status":"ok"}`)
	en := httpProbeEnv(t, srv, func(c *config.Executor) {
		c.Probes = map[string]config.Probe{"health": {Code: "call health", Timeout: config.Duration(300 * time.Millisecond)}}
	})
	start := time.Now()
	r, err := en.e.Probe(context.Background(), "app-api/health", false)
	if err != nil || r.State != ProbeUnknown || !strings.Contains(r.Detail, "timed out after 300ms") {
		t.Fatalf("%+v %v", r, err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("probe took %s", time.Since(start))
	}
}

func TestProbeConcurrentCallsShareOneRun(t *testing.T) {
	srv, n := slowAPI(t, 300*time.Millisecond, `{"status":"ok"}`)
	en := httpProbeEnv(t, srv, func(*config.Executor) {})
	var wg sync.WaitGroup
	results := make([]ProbeResult, 12)
	for i := range results {
		wg.Go(func() {
			r, err := en.e.Probe(context.Background(), "app-api/health", i%2 == 0)
			if err != nil {
				t.Error(err)
			}
			results[i] = r
		})
	}
	wg.Wait()
	if got := n.Load(); got != 1 {
		t.Fatalf("%d requests for 12 concurrent calls, want 1", got)
	}
	for _, r := range results {
		if r.State != ProbeOK {
			t.Fatalf("%+v", r)
		}
	}
}

func TestProbeWaitHonorsTheCallersContext(t *testing.T) {
	srv, _ := slowAPI(t, 700*time.Millisecond, `{"status":"ok"}`)
	en := httpProbeEnv(t, srv, func(*config.Executor) {})
	go en.e.Probe(context.Background(), "app-api/health", false)
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := en.e.Probe(ctx, "app-api/health", false); err == nil {
		t.Fatal("waiting caller did not give up")
	}
}

// The detail of a probe never shows a secret header, even if the target
// echoes it in the response that the check complains about.
func TestProbeDetailHasNoSecrets(t *testing.T) {
	srv, _ := slowAPI(t, 0, `{"auth":"AUTH"}`)
	en := httpProbeEnv(t, srv, func(c *config.Executor) {
		c.Requests["echo"] = config.HTTPRequest{Method: http.MethodGet, Path: "/echo", ReadOnly: true,
			Expect: config.HTTPExpect{JSON: []config.HTTPJSONCheck{{Path: "auth", Equals: "nothing"}}}}
		c.Probes = map[string]config.Probe{"echo": {Code: "call echo"}}
	})
	r, err := en.e.Probe(context.Background(), "app-api/echo", false)
	if err != nil || r.State != ProbeFailed {
		t.Fatalf("%+v %v", r, err)
	}
	if strings.Contains(r.Detail, "app-token") || !strings.Contains(r.Detail, "[secret]") {
		t.Fatalf("detail %q", r.Detail)
	}
}

// A probe is read-only by construction: the executor refuses anything else
// at start, and the engine checks again before it runs the code.
func TestProbeRefusesCodeThatIsNotReadOnly(t *testing.T) {
	srv, n := slowAPI(t, 0, `{}`)
	en := httpProbeEnv(t, srv, func(c *config.Executor) {
		c.Probes = map[string]config.Probe{"health": {Code: "call health"}}
	})
	// The configuration says the probe is harmless; a mutating request is
	// swapped in behind it (a stand-in for a bug elsewhere).
	c := en.e.cfg.Executors["app-api"]
	c.Probes = map[string]config.Probe{"health": {Code: "call maintenance-off"}}
	en.e.cfg.Executors["app-api"] = c
	delete(en.e.probes.entries, "app-api/health")
	r, err := en.e.Probe(context.Background(), "app-api/health", false)
	if err != nil || r.State != ProbeUnknown || !strings.Contains(r.Detail, "not read-only") {
		t.Fatalf("%+v %v", r, err)
	}
	if n.Load() != 0 {
		t.Fatalf("the target got %d requests", n.Load())
	}
}

func TestActionProbesOnlyForYAMLActions(t *testing.T) {
	a := &action.Action{ID: "a", Kind: action.KindFixed, Source: action.SourceYAML, Status: []string{"x/y"}}
	if got := ActionProbes(a); len(got) != 1 {
		t.Fatalf("yaml: %v", got)
	}
	a.Source = action.SourceSaved
	if got := ActionProbes(a); got != nil {
		t.Fatalf("saved: %v", got)
	}
	a.Source, a.Kind = action.SourceYAML, action.KindAdhoc
	if got := ActionProbes(a); got != nil {
		t.Fatalf("adhoc: %v", got)
	}
}

func TestProbeKeysComeFromLoadedActions(t *testing.T) {
	en, _ := newDockerEnv(t)
	if k := en.e.ProbeKeys(); len(k) != 0 {
		t.Fatalf("keys without actions: %v", k)
	}
	addExampleAction(t, en, "restart-web.yaml")
	if k := en.e.ProbeKeys(); len(k) != 1 || k[0] != "web-docker/web-healthy" {
		t.Fatalf("keys %v", k)
	}
}

func TestCleanDetail(t *testing.T) {
	if got := cleanDetail("a\x00b\n\tc  \x1b[31md"); got != "a b c [31md" {
		t.Errorf("control characters: %q", got)
	}
	long := strings.Repeat("x", 1000)
	if got := cleanDetail(long); len([]rune(got)) != probeDetail+1 || !strings.HasSuffix(got, "…") {
		t.Errorf("long text: %d runes", len([]rune(got)))
	}
	if got := probeSummary("sending GET http://x/y (request z)\nresponse: 200 OK\nok: status == ok\n"); got != "response: 200 OK · ok: status == ok" {
		t.Errorf("summary %q", got)
	}
}

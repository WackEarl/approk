package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
)

const testCommit = "0123456789abcdef0123456789abcdef01234567"

// withBuild makes the servers of the test report the given build, and an
// update check against the given release server when upd is not empty.
func withBuild(t *testing.T, b Build, upd string) envOptions {
	t.Helper()
	var opts envOptions
	opts.afterNew = func(s *Server) {
		s.SetBuild(b)
		if upd != "" {
			s.update = &updateChecker{url: upd, client: http.DefaultClient, now: time.Now}
			s.update.refresh() // fill the cache now, not in the background
		}
	}
	return opts
}

// releaseServer answers like the GitHub API for the latest release.
func releaseServer(t *testing.T, body string, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestStatusPageShowsBuildAndChecks(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withBuild(t, Build{Version: "v1.2.3", Commit: testCommit, Date: "2026-12-13T10:20:30Z"}, ""), hello())
	alice := webLogin(t, en, "alice")
	st, body := alice.page("/status")
	if st != http.StatusOK {
		t.Fatalf("/status: %d", st)
	}
	for _, want := range []string{"<h1>Status</h1>", "v1.2.3", "<code>0123456789ab</code>", "2026-12-13 10:20 UTC", "Running for", "since "} {
		if !strings.Contains(body, want) {
			t.Errorf("status page lacks %q", want)
		}
	}
	if strings.Contains(body, testCommit) {
		t.Error("the status page shows the whole commit hash, not the short one")
	}
	if !strings.Contains(body, `light ok"><span class="probe-mark" aria-hidden="true"></span>ok`) {
		t.Errorf("the database light is not ok:\n%s", body)
	}
	if !strings.Contains(body, `light off"><span class="probe-mark" aria-hidden="true"></span>off`) {
		t.Error("Web Push should show as off without a push service")
	}
	if strings.Contains(body, "Updates") {
		t.Error("the update hint is off by default, yet the page has an Updates section")
	}
	// Nothing internal: no paths of the instance, no secrets.
	for _, bad := range []string{en.cfg.Paths.Data, en.cfg.Paths.Archive, en.cfg.Paths.Actions, "mcp_path", "password", "secret"} {
		if bad != "" && strings.Contains(strings.ToLower(body), strings.ToLower(bad)) {
			t.Errorf("the status page leaks %q", bad)
		}
	}
}

func TestStatusPageNeedsSignIn(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	anon := &caller{en: en, hc: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	resp := anon.req("GET", "/status", nil, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login?next=") {
		t.Fatalf("/status signed out: %d %q, want a redirect to the sign-in", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// The version is shown on the status page only: no page has a footer with it.
func TestVersionOnlyOnTheStatusPage(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withBuild(t, Build{Version: "v7.6.5"}, ""), hello())
	alice := webLogin(t, en, "alice")
	anon := &caller{en: en, hc: &http.Client{}}
	for _, path := range []string{"/", "/actions", "/runs", "/documents", "/audit", "/account", "/runs/no-such-run"} {
		_, body := alice.page(path)
		if strings.Contains(body, "v7.6.5") || strings.Contains(body, "site-footer") || strings.Contains(body, "<footer") {
			t.Errorf("%s shows the version or has a footer", path)
		}
	}
	_, login := anon.page("/login")
	if strings.Contains(login, "v7.6.5") || strings.Contains(login, "site-footer") || strings.Contains(login, "<footer") {
		t.Error("the sign-in page shows the version or has a footer")
	}
	if _, body := alice.page("/status"); !strings.Contains(body, "<dd>v7.6.5</dd>") || strings.Contains(body, "<footer") {
		t.Error("the status page shows the version in its build section, and has no footer")
	}
}

// Every page of a signed-in user links to the status page in the navigation;
// the sign-in page has no navigation and no link. The status page marks its
// own link with aria-current, other pages do not.
func TestStatusLinkInTheNavigation(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	alice := webLogin(t, en, "alice")
	anon := &caller{en: en, hc: &http.Client{}}
	const link = `<a href="/status">Status</a>`
	const current = `<a href="/status" aria-current="page">Status</a>`
	for _, path := range []string{"/", "/actions", "/runs", "/documents", "/audit", "/account", "/runs/no-such-run"} {
		_, body := alice.page(path)
		if !strings.Contains(body, link) || strings.Contains(body, current) {
			t.Errorf("%s: want the status link in the navigation without aria-current", path)
		}
		if !strings.Contains(between(body, `<nav aria-label="Main">`, `</nav>`), link) {
			t.Errorf("%s: the status link is not inside the main navigation", path)
		}
	}
	if _, body := alice.page("/status"); !strings.Contains(body, current) || strings.Count(body, `aria-current="page"`) != 1 {
		t.Error("/status: the status link must be the one link with aria-current")
	}
	// The link leads to the status page.
	_, body := alice.page("/")
	m := regexp.MustCompile(`<a href="([^"]+)">Status</a>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no status link on the inbox")
	}
	if st, page := alice.page(m[1]); st != http.StatusOK || !strings.Contains(page, "<h1>Status</h1>") {
		t.Errorf("the status link %q opens %d, not the status page", m[1], st)
	}
	_, login := anon.page("/login")
	if strings.Contains(login, `href="/status"`) {
		t.Error("the sign-in page links to the status page")
	}
}

// between returns the text after the first start, up to the next end.
func between(s, start, end string) string {
	_, rest, ok := strings.Cut(s, start)
	if !ok {
		return ""
	}
	body, _, _ := strings.Cut(rest, end)
	return body
}

func TestStatusVersionIsEscaped(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withBuild(t, Build{Version: "<script>alert(1)</script>", Commit: "<b>x</b>", Date: "<i>"}, ""), hello())
	_, body := webLogin(t, en, "alice").page("/status")
	if strings.Contains(body, "<script>alert(1)</script>") || strings.Contains(body, "<b>x</b>") || strings.Contains(body, "<i>") {
		t.Error("build values are not escaped")
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("the version is not shown as text")
	}
	if !strings.Contains(body, "<code>unknown</code>") {
		t.Error("something that is not a commit hash must show as unknown")
	}
}

func TestStatusPageWithoutBuildInfo(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	_, body := webLogin(t, en, "alice").page("/status")
	if !strings.Contains(body, "<code>unknown</code>") || !strings.Contains(body, "<dd>unknown</dd>") {
		t.Errorf("a build without commit and date shows unknown:\n%s", body)
	}
}

func TestStatusPageLights(t *testing.T) {
	t.Parallel()
	t.Run("push on", func(t *testing.T) {
		en := newEnvWith(t, withPusher(t, &fakePusher{key: "k"}), hello())
		_, body := webLogin(t, en, "alice").page("/status")
		if !strings.Contains(body, `light ok"><span class="probe-mark" aria-hidden="true"></span>on`) {
			t.Error("Web Push should show as on")
		}
	})
	t.Run("database not ready", func(t *testing.T) {
		en := newEnv(t, hello())
		alice := webLogin(t, en, "alice")
		en.e.Shutdown(5 * time.Second)
		if st, _ := getProbe(t, en.srv.URL+"/readyz"); st != http.StatusServiceUnavailable {
			t.Fatalf("/readyz after shutdown: %d", st)
		}
		_, body := alice.page("/status")
		if !strings.Contains(body, `light failed"><span class="probe-mark" aria-hidden="true"></span>not ready`) {
			t.Errorf("the database light follows /readyz, which is 503:\n%s", body)
		}
	})
}

func TestStatusPageUpdateHint(t *testing.T) {
	t.Parallel()
	newer := releaseServer(t, `{"tag_name":"v1.3.0","draft":false,"prerelease":false}`, 200)
	same := releaseServer(t, `{"tag_name":"v1.2.3"}`, 200)
	broken := releaseServer(t, `not json`, 200)
	for _, tc := range []struct {
		name, url, want string
	}{
		{"newer", newer.URL, `A newer version is available:</strong> <a href="https://github.com/WackEarl/approk/releases/tag/v1.3.0" rel="noopener noreferrer">v1.3.0</a>`},
		{"current", same.URL, "This is the latest release (v1.2.3)."},
		{"unreachable", broken.URL, "The latest release is not known yet."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnvWith(t, withBuild(t, Build{Version: "v1.2.3"}, tc.url), hello())
			st, body := webLogin(t, en, "alice").page("/status")
			if st != http.StatusOK || !strings.Contains(body, tc.want) {
				t.Errorf("%d, want %q in\n%s", st, tc.want, body)
			}
		})
	}
}

func parseUI(t *testing.T, ui string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte("server: { base_url: \"https://approk.example\" }\nexecutors:\n  local: { type: script, work_dir: /tmp/w }\n" + ui))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// The update check is on unless ui.update_check is set to false.
func TestUpdateCheckDefaultAndParsing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ui string
		want     bool
	}{
		{"unset", "", true},
		{"ui without the key", "ui:\n  warn_paths: [\"/etc/\"]\n", true},
		{"explicit true", "ui:\n  update_check: true\n", true},
		{"explicit false", "ui:\n  update_check: false\n", false},
		{"quoted false", "ui:\n  update_check: \"false\"\n", false},
		{"quoted False", "ui:\n  update_check: 'False'\n", false},
		{"zero", "ui:\n  update_check: 0\n", false},
		{"quoted zero", "ui:\n  update_check: \"0\"\n", false},
		{"off", "ui:\n  update_check: off\n", false},
		{"no", "ui:\n  update_check: no\n", false},
		{"FALSE", "ui:\n  update_check: FALSE\n", false},
		{"yes", "ui:\n  update_check: yes\n", true},
		{"on", "ui:\n  update_check: on\n", true},
		{"one", "ui:\n  update_check: 1\n", true},
		{"quoted true", "ui:\n  update_check: \"true\"\n", true},
		{"null", "ui:\n  update_check:\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseUI(t, tc.ui).UpdateCheckEnabled(); got != tc.want {
				t.Errorf("UpdateCheckEnabled() with %q = %v, want %v", tc.ui, got, tc.want)
			}
		})
	}
	for _, bad := range []string{"maybe", "2"} {
		_, err := config.Parse([]byte("server: { base_url: \"https://approk.example\" }\nui:\n  update_check: " + bad + "\n"))
		if err == nil || !strings.Contains(err.Error(), "ui.update_check must be true or false") {
			t.Errorf("ui.update_check: %s: error = %v, want one that says what is allowed", bad, err)
		}
	}
}

func TestUpdateCheckSwitch(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	if en.s.update != nil {
		t.Error("a server without SetUpdateCheck must not check for updates")
	}
	en.s.SetUpdateCheck(true)
	if en.s.update == nil || en.s.update.url != releasesURL {
		t.Error("SetUpdateCheck(true) should ask the GitHub releases API")
	}
	en.s.SetUpdateCheck(false)
	if en.s.update != nil {
		t.Error("SetUpdateCheck(false) should turn the check off")
	}
}

func TestUpdateCheckNeverBlocksAndCaches(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		<-release
		fmt.Fprint(w, `{"tag_name":"v2.0.0"}`)
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	done := make(chan struct{}, 4)
	u := &updateChecker{url: srv.URL, client: http.DefaultClient, now: func() time.Time { return now }, done: func() { done <- struct{}{} }}

	// The lookup hangs; the page still gets an answer at once.
	st := u.status("v1.0.0")
	if st.State != "unknown" || st.Latest != "" {
		t.Fatalf("before the lookup finished: %+v", st)
	}
	u.status("v1.0.0") // a second page view must not start a second lookup
	close(release)
	<-done
	if st := u.status("v1.0.0"); st.State != "newer" || st.Latest != "v2.0.0" {
		t.Fatalf("after the lookup: %+v", st)
	}
	// Cached: no new lookup within the TTL, a new one after it.
	u.mu.Lock()
	now = now.Add(updateTTL - time.Minute)
	u.mu.Unlock()
	u.status("v1.0.0")
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d lookups within the TTL, want 1", n)
	}
	u.mu.Lock()
	now = now.Add(2 * time.Minute)
	u.mu.Unlock()
	u.status("v1.0.0")
	<-done
	if n := calls.Load(); n != 2 {
		t.Fatalf("%d lookups after the TTL, want 2", n)
	}
}

func TestUpdateCheckFailureKeepsLastValue(t *testing.T) {
	t.Parallel()
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			http.Error(w, "rate limited", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"tag_name":"v1.5.0"}`)
	}))
	t.Cleanup(srv.Close)
	now := time.Now()
	done := make(chan struct{}, 4)
	u := &updateChecker{url: srv.URL, client: http.DefaultClient, now: func() time.Time { return now }, done: func() { done <- struct{}{} }}
	u.status("v1.0.0")
	<-done
	fail.Store(true)
	u.mu.Lock()
	now = now.Add(updateTTL + time.Minute)
	u.mu.Unlock()
	u.status("v1.0.0")
	<-done
	if st := u.status("v1.0.0"); st.Latest != "v1.5.0" || st.State != "newer" {
		t.Fatalf("a failed lookup dropped the cached release: %+v", st)
	}
	u.mu.Lock()
	next := u.next
	u.mu.Unlock()
	if !next.After(now) || next.After(now.Add(updateRetry+time.Second)) {
		t.Errorf("after a failure the next try is at %v, want within %v", next.Sub(now), updateRetry)
	}
}

func TestUpdateCheckIgnoresWhatIsNotAStableRelease(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"tag_name":"v9.0.0","draft":true}`,
		`{"tag_name":"v9.0.0","prerelease":true}`,
		`{"tag_name":"v9.0.0-rc1"}`,
		`{"tag_name":"latest"}`,
		`{}`,
	} {
		srv := releaseServer(t, body, 200)
		u := &updateChecker{url: srv.URL, client: http.DefaultClient, now: time.Now}
		if tag, ok := u.fetch(); ok {
			t.Errorf("%s: accepted %q", body, tag)
		}
	}
	srv := releaseServer(t, `{"tag_name":"v9.0.0"}`, 500)
	u := &updateChecker{url: srv.URL, client: http.DefaultClient, now: time.Now}
	if _, ok := u.fetch(); ok {
		t.Error("accepted an error response")
	}
}

func TestNewerThan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		latest, running string
		want            bool
	}{
		{"v1.0.5", "v1.0.4", true},
		{"v1.1.0", "v1.0.9", true},
		{"v2.0.0", "v1.9.9", true},
		{"v1.0.10", "v1.0.9", true},
		{"v1.0.4", "v1.0.4", false},
		{"v1.0.4", "v1.0.5", false},
		{"v1.0.4", "dev", false},
		{"v1.0.4", "v1.0.0-rc4", false},
		{"v1.0.4", "", false},
		{"nonsense", "v1.0.0", false},
	} {
		if got := newerThan(tc.latest, tc.running); got != tc.want {
			t.Errorf("newerThan(%q, %q) = %v, want %v", tc.latest, tc.running, got, tc.want)
		}
	}
}

func TestBuildHelpers(t *testing.T) {
	t.Parallel()
	if got := NewBuild("v1", "abc", "2026-01-01T00:00:00Z"); got != (Build{"v1", "abc", "2026-01-01T00:00:00Z"}) {
		t.Errorf("NewBuild overwrote the linker values: %+v", got)
	}
	for in, want := range map[string]string{testCommit: "0123456789ab", "abcdef1": "abcdef1", "": "unknown", "xyz": "unknown", "ABCDEF1": "unknown"} {
		if got := shortCommit(in); got != want {
			t.Errorf("shortCommit(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"2026-12-13T11:20:30+01:00": "2026-12-13 10:20 UTC", "2026-12-13T10:20:30Z": "2026-12-13 10:20 UTC", "": "unknown", "yesterday": "unknown"} {
		if got := buildDate(in); got != want {
			t.Errorf("buildDate(%q) = %q, want %q", in, got, want)
		}
	}
	for d, want := range map[time.Duration]string{
		4 * time.Second: "4 s", 5*time.Minute + 3*time.Second: "5 min 3 s", 3*time.Hour + 12*time.Minute + 40*time.Second: "3 h 12 min",
		47 * time.Hour: "47 h 0 min", 52*time.Hour + 10*time.Minute: "2 d 4 h",
	} {
		if got := uptime(d); got != want {
			t.Errorf("uptime(%v) = %q, want %q", d, got, want)
		}
	}
}

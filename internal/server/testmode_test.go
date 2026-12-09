package server

import (
	"database/sql"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/testmode"
)

// testModeEnv is an environment with test mode on and a caller without any
// credentials, the way a UI test reaches the instance.
func testModeEnv(t *testing.T, mode bool) (*env, *caller) {
	t.Helper()
	en := newEnv(t, mixedAction(), hello())
	if mode {
		if err := en.srv.Config.Handler.(*Server).EnableTestMode(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return en, en.bearer("")
}

// testCaller adds the CSRF token that /api/v1/me hands out.
func testCaller(t *testing.T, c *caller) *caller {
	t.Helper()
	var me struct {
		User struct {
			Username string `json:"username"`
			Role     string `json:"role"`
		} `json:"user"`
		CSRF string `json:"csrf_token"`
	}
	if st := c.do("GET", "/api/v1/me", nil, &me); st != 200 {
		t.Fatalf("/api/v1/me without credentials in test mode: %d", st)
	}
	if me.User.Username != testmode.Username || me.User.Role != auth.RoleAdmin {
		t.Fatalf("test user is %+v, want %s with role admin", me.User, testmode.Username)
	}
	c.csrf = me.CSRF
	return c
}

func requestMixed(t *testing.T, en *env) (runID, apID string) {
	t.Helper()
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr); st != 202 && st != 200 && st != 201 {
		t.Fatalf("request run: %d", st)
	}
	return rr.RunID, approvalID(t, rr.ApprovalURL)
}

// Guardrail 1 and 6: without the switch nothing changes. A request without
// credentials is refused, the UI redirects to the sign-in page, and no page
// or probe mentions test mode.
func TestTestModeIsOffByDefault(t *testing.T) {
	en, anon := testModeEnv(t, false)
	if st := anon.do("GET", "/api/v1/me", nil, nil); st != 401 {
		t.Errorf("/api/v1/me without credentials: %d, want 401", st)
	}
	if st := anon.do("GET", "/api/v1/approvals", nil, nil); st != 401 {
		t.Errorf("/api/v1/approvals without credentials: %d, want 401", st)
	}
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(en.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Errorf("/ without credentials: %d %q, want redirect to /login", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, page := anon.page("/login"); strings.Contains(page, "testmode-banner") || strings.Contains(strings.ToLower(page), "test mode") {
		t.Error("sign-in page mentions test mode while it is off")
	}
	for _, path := range []string{"/healthz", "/livez", "/readyz", "/version"} {
		var body map[string]any
		if st := anon.do("GET", path, nil, &body); st != 200 {
			t.Fatalf("%s: %d", path, st)
		}
		if _, ok := body["test_mode"]; ok {
			t.Errorf("%s reports test_mode while it is off: %v", path, body)
		}
	}
	if _, err := en.st.UserByName(t.Context(), testmode.Username); err == nil {
		t.Error("the test user was created while test mode is off")
	}
}

// Test mode off, a signed-in user still works as before and a bad token is refused.
func TestTestModeOnlyAnonymousRequestsChange(t *testing.T) {
	en, anon := testModeEnv(t, true)
	if st := en.bearer("apk_00000000_"+strings.Repeat("0", 48)).do("GET", "/api/v1/me", nil, nil); st != 401 {
		t.Errorf("invalid bearer token in test mode: %d, want 401", st)
	}
	if st := anon.do("POST", "/mcp", map[string]any{}, nil); st != 401 {
		t.Errorf("MCP without a client token in test mode: %d, want 401", st)
	}
	var me struct {
		User struct{ Username string } `json:"user"`
	}
	if st := en.session("alice").do("GET", "/api/v1/me", nil, &me); st != 200 || me.User.Username != "alice" {
		t.Errorf("signed-in user in test mode: %d %+v, want alice", st, me)
	}
}

// Guardrail 3: banner and probe fields while the mode is on; health stays healthy.
func TestTestModeAnnouncesItself(t *testing.T) {
	_, anon := testModeEnv(t, true)
	for _, path := range []string{"/healthz", "/livez", "/readyz", "/version"} {
		var body map[string]any
		if st := anon.do("GET", path, nil, &body); st != 200 {
			t.Errorf("%s in test mode: %d, want 200 (health must stay healthy)", path, st)
		}
		if body["test_mode"] != true || body["warning"] != testmode.Warning {
			t.Errorf("%s: %v, want test_mode true and the warning", path, body)
		}
	}
	for _, path := range []string{"/", "/login", "/actions", "/audit", "/account"} {
		st, page := anon.page(path)
		if st != 200 || !strings.Contains(page, `<div class="testmode-banner" role="alert">`) {
			t.Errorf("%s: %d, banner missing", path, st)
		}
		if strings.Contains(page, "action=\"/logout\"") {
			t.Errorf("%s offers Sign out, which does nothing in test mode", path)
		}
	}
}

// Guardrail 3: the banner cannot be dismissed. It is plain markup with no
// control inside and no script refers to it.
func TestTestModeBannerHasNoDismiss(t *testing.T) {
	_, anon := testModeEnv(t, true)
	_, page := anon.page("/")
	m := regexp.MustCompile(`(?s)<div class="testmode-banner".*?</div>`).FindString(page)
	if m == "" {
		t.Fatal("no banner")
	}
	for _, bad := range []string{"<button", "<a ", "<input", "onclick", "hidden", "<details"} {
		if strings.Contains(m, bad) {
			t.Errorf("banner contains %q", bad)
		}
	}
	for _, f := range []string{"static/app.js", "static/theme.js", "static/sw.js"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "testmode") {
			t.Errorf("%s refers to the banner", f)
		}
	}
}

// Guardrail 3: contrast of at least 4.5:1, the same colours in light and dark
// mode (fixed literals, no variables, no theme override) and wrapping text for
// narrow screens.
func TestTestModeBannerContrastAndLayout(t *testing.T) {
	b, err := os.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, blk := range cssBlocks(string(b)) {
		if !strings.Contains(blk[0], "testmode-banner") {
			continue
		}
		found++
		if strings.Contains(blk[0], "@media") || strings.Contains(blk[0], "data-theme") {
			t.Errorf("banner rule %q depends on media query or theme: colours must not change with the theme", blk[0])
		}
		d := cssDecls(blk[1])
		bg, fg := d["background"], d["color"]
		if !regexp.MustCompile(`^#[0-9a-fA-F]{3,6}$`).MatchString(bg) || !regexp.MustCompile(`^#[0-9a-fA-F]{3,6}$`).MatchString(fg) {
			t.Fatalf("banner colours must be literal hex values, got background %q color %q", bg, fg)
		}
		if r := contrastRatio(normHex(fg), normHex(bg)); r < 4.5 {
			t.Errorf("banner contrast %.2f:1, want at least 4.5:1", r)
		}
		if d["position"] != "sticky" || d["top"] != "0" {
			t.Errorf("banner is not pinned to the top: position %q top %q", d["position"], d["top"])
		}
		if d["overflow-wrap"] != "anywhere" || strings.Contains(d["white-space"], "nowrap") || d["width"] != "" || d["min-width"] != "" {
			t.Errorf("banner text must wrap at 390 px: %v", d)
		}
	}
	if found != 1 {
		t.Fatalf("found %d banner rules, want exactly 1", found)
	}
}

// The test user is stored disabled with a hash that matches nothing: nobody
// can sign in as it, with any password or through the login endpoints.
func TestTestModeUserCannotSignIn(t *testing.T) {
	en, anon := testModeEnv(t, true)
	u, err := en.st.UserByName(t.Context(), testmode.Username)
	if err != nil {
		t.Fatal(err)
	}
	if !u.Disabled || u.PasswordHash != testmode.LockedHash {
		t.Errorf("stored test user: disabled %v, hash %q; want disabled with the locked hash", u.Disabled, u.PasswordHash)
	}
	for _, pw := range []string{"", "!", testmode.LockedHash + testmode.LockedHash, password, "test-mode-password"} {
		if st := anon.do("POST", "/api/v1/auth/login", map[string]string{"username": testmode.Username, "password": pw}, nil); st == 200 {
			t.Errorf("signed in as %s with password %q", testmode.Username, pw)
		}
	}
	if _, err := admin.CreateUser(t.Context(), en.st, "test", testmode.Username, password, auth.RoleAdmin); err == nil {
		t.Error("admin.CreateUser accepted the reserved name")
	}
}

// A real user that already has the reserved name is never taken over.
func TestTestModeRefusesForeignUserWithReservedName(t *testing.T) {
	en, _ := testModeEnv(t, false)
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.st.CreateUser(t.Context(), &store.User{ID: "u-foreign", Username: testmode.Username, PasswordHash: hash, Role: auth.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	if err := en.srv.Config.Handler.(*Server).EnableTestMode(t.Context()); err == nil {
		t.Error("test mode took over a real user")
	}
}

// Guardrail 4: the second confirmation for irreversible parts still applies.
func TestTestModeKeepsSecondConfirmation(t *testing.T) {
	en, anon := testModeEnv(t, true)
	tc := testCaller(t, anon)
	runID, apID := requestMixed(t, en)
	if st := tc.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st != 400 {
		t.Fatalf("approve without double confirmation: %d, want 400", st)
	}
	ap, _ := en.st.GetApproval(t.Context(), apID)
	if ap.State != "pending" {
		t.Fatalf("approval is %s after a refused approve, want pending", ap.State)
	}
	// The web form asks for the second confirmation first.
	st, _, body := tc.form("/approvals/"+apID+"/approve", url.Values{"cat_wipe": {"irreversible"}})
	if st != 200 || !strings.Contains(body, "Confirm irreversible changes") {
		t.Errorf("web approve of an irreversible part: %d, want the confirmation page", st)
	}
	if st := tc.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"double_confirm": true}, nil); st != 200 {
		t.Fatalf("approve with double confirmation: %d", st)
	}
	if r := en.waitRun(runID); r.State != store.StateSucceeded {
		t.Errorf("run is %s, want succeeded", r.State)
	}
	ap, _ = en.st.GetApproval(t.Context(), apID)
	if len(ap.BindingHash) != 64 {
		t.Errorf("binding hash %q is not a SHA-256", ap.BindingHash)
	}
	if ap.DecidedBy != "user:"+testmode.Username || ap.DoubleConfirmedAt.IsZero() {
		t.Errorf("approval decided by %q, double confirmed at %v", ap.DecidedBy, ap.DoubleConfirmedAt)
	}
}

// Guardrail 4: CSRF protection still applies to the test user.
func TestTestModeKeepsCSRF(t *testing.T) {
	en, anon := testModeEnv(t, true)
	_, apID := requestMixed(t, en)
	if st := anon.do("POST", "/api/v1/approvals/"+apID+"/deny", map[string]any{"reason": "x"}, nil); st != 403 {
		t.Errorf("deny without CSRF token: %d, want 403", st)
	}
	if st, _, _ := anon.form("/approvals/"+apID+"/deny", url.Values{"reason": {"x"}}); st != http.StatusForbidden {
		t.Errorf("web deny without CSRF token: %d, want 403", st)
	}
	tc := testCaller(t, anon)
	if st := tc.do("POST", "/api/v1/approvals/"+apID+"/deny", map[string]any{"reason": "x"}, nil); st != 200 {
		t.Errorf("deny with CSRF token: %d, want 200", st)
	}
}

// Guardrail 4: an expired approval cannot be approved.
func TestTestModeKeepsExpiry(t *testing.T) {
	en, anon := testModeEnv(t, true)
	en.cfg.Approvals.TTL = action.Duration(time.Millisecond)
	tc := testCaller(t, anon)
	runID, apID := requestMixed(t, en)
	time.Sleep(20 * time.Millisecond)
	en.e.ExpireApprovals(t.Context())
	if st := tc.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"double_confirm": true}, nil); st != 409 {
		t.Errorf("approve of an expired approval: %d, want 409", st)
	}
	if r, _ := en.st.GetRun(t.Context(), runID); r.State != store.StateExpired {
		t.Errorf("run is %s, want expired", r.State)
	}
}

// Guardrail 4: an approval whose sandbox configuration changed is stale and
// cannot be approved.
func TestTestModeKeepsStale(t *testing.T) {
	en, anon := testModeEnv(t, true)
	tc := testCaller(t, anon)
	runID, apID := requestMixed(t, en)
	markIsolationChanged(t, en, runID)
	if st := tc.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"double_confirm": true}, nil); st != 409 {
		t.Errorf("approve of a stale approval: %d, want 409", st)
	}
	en.e.Wait()
	if r, _ := en.st.GetRun(t.Context(), runID); r.State != store.StateStale {
		t.Errorf("run is %s, want stale", r.State)
	}
}

// Guardrail 4: the approval is bound to the code. Code changed after the
// request is not approved by the test user either.
func TestTestModeKeepsCodeBinding(t *testing.T) {
	en, anon := testModeEnv(t, true)
	tc := testCaller(t, anon)
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr)
	run, err := en.st.GetRun(t.Context(), rr.RunID)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(run.ArchivePath, "action.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(p, 0o600)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "echo", "echo evil;echo", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	apID := approvalID(t, rr.ApprovalURL)
	if st := tc.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st == 200 {
		t.Fatal("approved a run whose archived code changed")
	}
	en.e.Wait()
	if ap, _ := en.st.GetApproval(t.Context(), apID); ap.State != "pending" {
		t.Errorf("approval is %s, want pending", ap.State)
	}
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval {
		t.Errorf("run is %s, want pending_approval", r.State)
	}
}

// markIsolationChanged makes the stored isolation of a run differ from the
// current one, as if the sandbox configuration had changed after the request.
func markIsolationChanged(t *testing.T, en *env, runID string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE run_parts SET isolation = isolation || ', write paths /srv/wp' WHERE run_id = ?`, runID); err != nil {
		t.Fatal(err)
	}
}

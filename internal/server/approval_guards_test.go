package server

import (
	"database/sql"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

func requestMixed(t *testing.T, en *env) (runID, apID string) {
	t.Helper()
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr); st != 202 && st != 200 && st != 201 {
		t.Fatalf("request run: %d", st)
	}
	return rr.RunID, approvalID(t, rr.ApprovalURL)
}

// Without a session nothing is open: the API refuses the request, the UI
// redirects to the sign-in page, and the probes carry the status and
// nothing else.
func TestAnonymousRequestsAreRefused(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	anon := en.bearer("")
	if st := anon.do("GET", "/api/v1/me", nil, nil); st != 401 {
		t.Errorf("/api/v1/me without credentials: %d, want 401", st)
	}
	if st := anon.do("GET", "/api/v1/approvals", nil, nil); st != 401 {
		t.Errorf("/api/v1/approvals without credentials: %d, want 401", st)
	}
	if st := anon.do("POST", "/mcp", map[string]any{}, nil); st != 401 {
		t.Errorf("MCP without a client token: %d, want 401", st)
	}
	if st := en.bearer("apk_00000000_"+strings.Repeat("0", 48)).do("GET", "/api/v1/me", nil, nil); st != 401 {
		t.Errorf("invalid bearer token: %d, want 401", st)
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
	for _, path := range []string{"/healthz", "/livez", "/readyz", "/version"} {
		var body map[string]any
		if st := anon.do("GET", path, nil, &body); st != 200 {
			t.Fatalf("%s: %d", path, st)
		}
		if len(body) != 1 {
			t.Errorf("%s = %v, want exactly one field (status or version)", path, body)
		}
	}
	alice := en.session("alice")
	for _, path := range []string{"/", "/login", "/actions", "/account"} {
		if _, page := anon.page(path); strings.Contains(strings.ToLower(page), "test mode") || strings.Contains(page, "testmode-banner") {
			t.Errorf("%s mentions test mode", path)
		}
		if _, page := alice.page(path); strings.Contains(strings.ToLower(page), "test mode") || strings.Contains(page, "testmode-banner") {
			t.Errorf("%s mentions test mode for a signed-in user", path)
		}
	}
}

// Signed-in pages offer Sign out.
func TestSignedInPagesOfferSignOut(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	if _, page := en.session("alice").page("/"); !strings.Contains(page, `action="/logout"`) {
		t.Error("the page has no Sign out form")
	}
}

// The second confirmation for irreversible parts still applies.
func TestApprovalNeedsSecondConfirmation(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, mixedAction(), hello())
	tc := en.session("alice")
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
	if ap.DecidedBy != "user:alice" || ap.DoubleConfirmedAt.IsZero() {
		t.Errorf("approval decided by %q, double confirmed at %v", ap.DecidedBy, ap.DoubleConfirmedAt)
	}
}

// CSRF protection applies to a signed-in approver.
func TestApprovalNeedsCSRFToken(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	alice := en.session("alice")
	token := alice.csrf
	alice.csrf = "" // a session cookie without the CSRF token
	_, apID := requestMixed(t, en)
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/deny", map[string]any{"reason": "x"}, nil); st != 403 {
		t.Errorf("deny without CSRF token: %d, want 403", st)
	}
	if st, _, _ := alice.form("/approvals/"+apID+"/deny", url.Values{"reason": {"x"}}); st != http.StatusForbidden {
		t.Errorf("web deny without CSRF token: %d, want 403", st)
	}
	alice.csrf = token
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/deny", map[string]any{"reason": "x"}, nil); st != 200 {
		t.Errorf("deny with CSRF token: %d, want 200", st)
	}
}

// An expired approval cannot be approved.
func TestExpiredApprovalCannotBeApproved(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	en.cfg.Approvals.TTL = action.Duration(time.Millisecond)
	tc := en.session("alice")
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

// An approval whose sandbox configuration changed is stale and
// cannot be approved.
func TestStaleApprovalCannotBeApproved(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	tc := en.session("alice")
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

// The approval is bound to the code: code changed after the request is not
// approved.
func TestApprovalIsBoundToTheCode(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	tc := en.session("alice")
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

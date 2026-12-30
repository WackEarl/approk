package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// noRedirect is a client without a cookie jar that returns redirects as they are.
func noRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// sessionCookieOf returns the approk_session cookie of a response, or nil.
func sessionCookieOf(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	return nil
}

func sameSiteName(s http.SameSite) string {
	switch s {
	case http.SameSiteLaxMode:
		return "Lax"
	case http.SameSiteStrictMode:
		return "Strict"
	case http.SameSiteNoneMode:
		return "None"
	}
	return "default"
}

// checkSessionCookie fails unless the cookie keeps HttpOnly and Secure (the
// test base URL is https) and is SameSite=Lax.
func checkSessionCookie(t *testing.T, what string, ck *http.Cookie) {
	t.Helper()
	if ck == nil {
		t.Fatalf("%s: no session cookie", what)
	}
	if ck.SameSite != http.SameSiteLaxMode {
		t.Errorf("%s: session cookie has SameSite %s, want Lax", what, sameSiteName(ck.SameSite))
	}
	if !ck.HttpOnly || !ck.Secure {
		t.Errorf("%s: session cookie HttpOnly %v, Secure %v, want both true", what, ck.HttpOnly, ck.Secure)
	}
}

// The session cookie is SameSite=Lax, so a browser sends it when the owner
// opens an approval link from another site, and the owner stays signed in.
// Sign-in and sign-out set the same attributes; HttpOnly and Secure stay.
// A state-changing POST with the session cookie but without the CSRF token
// is still refused.
func TestSessionCookieIsSameSiteLax(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())

	// Web sign-in.
	web, err := noRedirect().PostForm(en.srv.URL+"/login", url.Values{"username": {"alice"}, "password": {password}})
	if err != nil {
		t.Fatal(err)
	}
	web.Body.Close()
	if web.StatusCode != http.StatusSeeOther {
		t.Fatalf("web login: %d, want 303", web.StatusCode)
	}
	checkSessionCookie(t, "web sign-in", sessionCookieOf(web))

	// API sign-in.
	api, err := noRedirect().Post(en.srv.URL+"/api/v1/auth/login", "application/json",
		strings.NewReader(`{"username": "alice", "password": "`+password+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	var login struct {
		CSRF string `json:"csrf_token"`
	}
	decodeBody(t, api, &login)
	ck := sessionCookieOf(api)
	if api.StatusCode != http.StatusOK {
		t.Fatalf("api login: %d, want 200", api.StatusCode)
	}
	checkSessionCookie(t, "API sign-in", ck)

	_, apID := requestMixed(t, en)
	page := crossSiteGet(t, en, "/approvals/"+apID, ck.Value)
	body, _ := io.ReadAll(page.Body)
	if page.StatusCode != http.StatusOK {
		t.Errorf("cross-site GET /approvals/%s with the session cookie: %d %q, want 200", apID, page.StatusCode, page.Header.Get("Location"))
	}
	if !strings.Contains(string(body), "/approvals/"+apID+"/approve") {
		t.Errorf("cross-site GET /approvals/%s does not show the approval form", apID)
	}

	deny := func() int {
		form := url.Values{"reason": {"x"}}
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, en.srv.URL+"/approvals/"+apID+"/deny", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: ck.Value})
		resp, err := noRedirect().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if st := deny(); st != http.StatusForbidden {
		t.Errorf("POST /approvals/%s/deny with the session cookie and no CSRF token: %d, want 403", apID, st)
	}
	if ap, _ := en.st.GetApproval(t.Context(), apID); ap.State != "pending" {
		t.Errorf("approval is %s after a deny without CSRF token, want pending", ap.State)
	}

	// Sign-out clears the cookie with the same attributes.
	out, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, en.srv.URL+"/logout", strings.NewReader(url.Values{"csrf": {login.CSRF}}.Encode()))
	out.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	out.AddCookie(&http.Cookie{Name: sessionCookie, Value: ck.Value})
	logoutResp, err := noRedirect().Do(out)
	if err != nil {
		t.Fatal(err)
	}
	logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout: %d, want 303", logoutResp.StatusCode)
	}
	cleared := sessionCookieOf(logoutResp)
	checkSessionCookie(t, "sign-out", cleared)
	if cleared != nil && cleared.MaxAge >= 0 {
		t.Errorf("sign-out: session cookie MaxAge %d, want negative (deleted)", cleared.MaxAge)
	}
}

// crossSiteGet sends a top-level navigation that a browser starts from
// another site (for example an approval link opened from a chat app), with
// the session cookie when one is given.
func crossSiteGet(t *testing.T, en *env, path, cookie string) *http.Response {
	t.Helper()
	r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, en.srv.URL+path, nil)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	r.Header.Set("Sec-Fetch-User", "?1")
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	}
	resp, err := noRedirect().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func decodeBody(t *testing.T, resp *http.Response, out any) {
	t.Helper()
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("decode %s: %v: %s", resp.Request.URL.Path, err, b)
	}
}

// With SameSite=Lax a browser also sends the session cookie on a top-level
// GET that another site starts, so no GET may decide an approval. Every
// web and API route that decides or changes a run refuses GET, and opening
// the approval page leaves the approval pending.
func TestGetNeverDecidesAnApproval(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	alice := webLogin(t, en, "alice")
	runID, apID := requestMixed(t, en)
	for _, path := range []string{
		"/approvals/" + apID + "/approve", "/approvals/" + apID + "/deny",
		"/api/v1/approvals/" + apID + "/approve", "/api/v1/approvals/" + apID + "/deny",
		"/runs/" + runID + "/cancel",
	} {
		if st, _ := alice.page(path); st != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %d, want 405", path, st)
		}
	}
	if st, _ := alice.page("/approvals/" + apID); st != http.StatusOK {
		t.Fatalf("GET /approvals/%s: %d, want 200", apID, st)
	}
	if st := alice.do("GET", "/api/v1/approvals/"+apID, nil, nil); st != http.StatusOK {
		t.Fatalf("GET /api/v1/approvals/%s: %d, want 200", apID, st)
	}
	if ap, _ := en.st.GetApproval(t.Context(), apID); ap.State != "pending" {
		t.Errorf("approval is %s after GET, want pending", ap.State)
	}
	if r, _ := en.st.GetRun(t.Context(), runID); r.State != store.StatePendingApproval {
		t.Errorf("run is %s after GET, want %s", r.State, store.StatePendingApproval)
	}
}

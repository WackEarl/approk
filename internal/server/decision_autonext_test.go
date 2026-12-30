package server

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// The option "After answering, go to the next open decision" (decisions_web.go):
// off by default, a checkbox of the answer form, remembered in the cookie
// approk_next. The checkbox of the request decides, never the cookie.

var autoNextBoxRe = regexp.MustCompile(`<input type="checkbox" name="auto_next" value="1"( checked)?>`)

// answerRaw posts an answer like caller.form but returns the response, so the
// test can read the headers; tweak may add headers and cookies.
func answerRaw(t *testing.T, c *caller, id string, v url.Values, tweak func(*http.Request)) *http.Response {
	t.Helper()
	if !v.Has("csrf") {
		v.Set("csrf", c.csrf)
	}
	if !v.Has("key") {
		v.Set("key", "a")
	}
	r, err := http.NewRequest(http.MethodPost, c.en.srv.URL+"/decisions/"+id+"/answer", strings.NewReader(v.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if tweak != nil {
		tweak(r)
	}
	resp, err := c.hc.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func nextCookie(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == "approk_next" {
			return c
		}
	}
	return nil
}

// autoNextBox is the state of the checkbox on a page: found, checked.
func autoNextBox(page string) (found, checked bool) {
	m := autoNextBoxRe.FindStringSubmatch(page)
	return m != nil, m != nil && m[1] != ""
}

func TestDecisionAutoNextOffByDefault(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	ids := askDecisions(t, bot)

	resp := answerRaw(t, alice, ids[0], url.Values{}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/decisions/"+ids[0] {
		t.Fatalf("answer without auto_next: %d %q, want 303 to the answered page", resp.StatusCode, resp.Header.Get("Location"))
	}
	if c := nextCookie(resp); c != nil && c.Value == "1" {
		t.Errorf("cookie %+v set without the option", c)
	}
	_, page := alice.page(resp.Header.Get("Location"))
	if next, primary, ok := nextOf(page); !ok || next != ids[1] || !primary {
		t.Errorf("the answered page: next=%q primary=%v ok=%v, want the primary button to %s", next, primary, ok, ids[1])
	}
	_, page = alice.page("/decisions/" + ids[1])
	if found, checked := autoNextBox(page); !found || checked {
		t.Errorf("checkbox found=%v checked=%v, want found and not checked", found, checked)
	}
	contains(t, page, "After answering, go to the next open decision")
	// The checkbox is before the answer buttons, after the comment hint.
	if h, b, c := strings.Index(page, "Write the comment first"), strings.Index(page, `name="auto_next"`), strings.Index(page, `class="choices"`); h >= b || b >= c {
		t.Errorf("order hint %d, checkbox %d, answers %d", h, b, c)
	}
}

func TestDecisionAutoNextOn(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	ids := askDecisions(t, bot) // A, B, C with the deadlines 24 h, 5 h, 1 h

	resp := answerRaw(t, alice, ids[0], url.Values{"auto_next": {"1"}}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status %d, want 303", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/decisions/"+ids[1]) {
		t.Fatalf("Location %q, want the oldest open decision %s", loc, ids[1])
	}
	c := nextCookie(resp)
	if c == nil || c.Value != "1" || c.MaxAge <= 0 || c.SameSite != http.SameSiteLaxMode || !c.HttpOnly || c.Path != "/" {
		t.Errorf("cookie = %+v, want approk_next=1 with Max-Age > 0, SameSite=Lax, HttpOnly, Path=/", c)
	}
	st, page := alice.page(loc)
	if st != 200 {
		t.Fatalf("target page: %d", st)
	}
	contains(t, page, `<p class="flash" role="status"><span class="mrib">`, `</span>Answered.</p>`, "Your answer")
	if d := storedDecision(t, en, ids[1]); d.State != store.DecisionOpen {
		t.Errorf("the target is %s, want still open", d.State)
	}
	// With the cookie the box is checked, without it not.
	if found, checked := autoNextBox(page); !found || !checked {
		t.Errorf("with the cookie: found=%v checked=%v, want checked", found, checked)
	}
	other := webLogin(t, en, "alice")
	_, page = other.page("/decisions/" + ids[1])
	if found, checked := autoNextBox(page); !found || checked {
		t.Errorf("without the cookie: found=%v checked=%v, want not checked", found, checked)
	}
}

func TestDecisionAutoNextOutOfOrder(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	ids := askDecisions(t, bot)
	// B before A: the target is A, the oldest open one, not the one after B.
	resp := answerRaw(t, alice, ids[1], url.Values{"auto_next": {"1"}}, nil)
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/decisions/"+ids[0]) {
		t.Errorf("Location %q, want %s (the oldest open)", loc, ids[0])
	}
}

func TestDecisionAutoNextClearsCookie(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	ids := askDecisions(t, bot)
	answerRaw(t, alice, ids[0], url.Values{"auto_next": {"1"}}, nil) // the cookie is set
	_, page := alice.page("/decisions/" + ids[1])
	if _, checked := autoNextBox(page); !checked {
		t.Fatal("the box is not checked with the cookie")
	}
	resp := answerRaw(t, alice, ids[1], url.Values{}, nil) // the box is off now
	c := nextCookie(resp)
	if c == nil || c.Value != "" || c.MaxAge >= 0 {
		t.Errorf("cookie = %+v, want approk_next= deleted (Max-Age < 0)", c)
	}
	if loc := resp.Header.Get("Location"); loc != "/decisions/"+ids[1] {
		t.Errorf("Location %q, want the answered page %s", loc, ids[1])
	}
	_, page = alice.page("/decisions/" + ids[2])
	if found, checked := autoNextBox(page); !found || checked {
		t.Errorf("after clearing: found=%v checked=%v, want not checked", found, checked)
	}
}

func TestDecisionAutoNextLastShowsEmptyState(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	id := webDecision(t, bot, nil)
	resp := answerRaw(t, alice, id, url.Values{"auto_next": {"1"}}, nil)
	if loc := resp.Header.Get("Location"); loc != "/decisions/"+id {
		t.Fatalf("Location %q, want the answered page /decisions/%s", loc, id)
	}
	_, page := alice.page(resp.Header.Get("Location"))
	contains(t, page, `<p class="muted" role="status">No more open decisions. <a href="/">Inbox</a></p>`)
	if _, _, ok := nextOf(page); ok {
		t.Error("a Next button with no other open decision")
	}
}

// An expired decision is never the target.
func TestDecisionAutoNextSkipsExpired(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	gone := storeDecision(t, en, "bot", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) }) // the oldest
	a := webDecision(t, bot, nil)
	b := webDecision(t, bot, nil)
	resp := answerRaw(t, alice, a, url.Values{"auto_next": {"1"}}, nil)
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/decisions/"+b) {
		t.Errorf("Location %q, want %s (not the expired %s)", loc, b, gone)
	}
	resp = answerRaw(t, alice, b, url.Values{"auto_next": {"1"}}, nil)
	if loc := resp.Header.Get("Location"); loc != "/decisions/"+b {
		t.Errorf("Location %q, want the answered page (only an expired one is left)", loc)
	}
}

// A second answer is refused with the page: no jump, the cookie stays as it is.
func TestDecisionAutoNextConflictNoJump(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	ids := askDecisions(t, bot)
	if resp := answerRaw(t, alice, ids[0], url.Values{}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatal(resp.StatusCode)
	}
	resp := answerRaw(t, alice, ids[0], url.Values{"auto_next": {"1"}}, nil)
	if resp.StatusCode != http.StatusConflict || resp.Header.Get("Location") != "" {
		t.Errorf("second answer: %d Location %q, want 409 and no redirect", resp.StatusCode, resp.Header.Get("Location"))
	}
	if c := nextCookie(resp); c != nil {
		t.Errorf("the refused answer touched the cookie: %+v", c)
	}
}

// No target comes from the request: not from a field, a query parameter, a
// header or the cookie.
func TestDecisionAutoNextNoOpenRedirect(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	ids := askDecisions(t, bot)
	evil := url.Values{"auto_next": {"1"}, "next": {"https://evil.example/"}, "redirect": {"//evil.example"}, "return": {"/documents"}}
	resp := answerRaw(t, alice, ids[0], evil, func(r *http.Request) {
		r.URL.RawQuery = "next=https://evil.example/&redirect=//evil.example&return=/documents"
		r.Header.Set("Referer", "https://evil.example/")
		r.Header.Set("X-Forwarded-Host", "evil.example")
		r.AddCookie(&http.Cookie{Name: "approk_next", Value: "https://evil.example"})
	})
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/decisions/") || strings.Contains(loc, "://") || strings.Contains(loc, "//") || strings.Contains(loc, "evil") {
		t.Fatalf("%d Location %q", resp.StatusCode, loc)
	}
	target := strings.TrimPrefix(loc, "/decisions/")
	target, _, _ = strings.Cut(target, "?")
	if d := storedDecision(t, en, target); d.State != store.DecisionOpen || target != ids[1] {
		t.Errorf("the target %s is %s, want the open decision %s", target, d.State, ids[1])
	}

	// A manipulated cookie fills no checkbox and decides nothing.
	other := webLogin(t, en, "alice")
	for _, val := range []string{"https://evil.example", "true", "11", ""} {
		r, _ := http.NewRequest(http.MethodGet, en.srv.URL+"/decisions/"+ids[2], nil)
		r.AddCookie(&http.Cookie{Name: "approk_next", Value: val})
		resp, err := other.hc.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if found, checked := autoNextBox(string(body)); !found || checked {
			t.Errorf("cookie %q: found=%v checked=%v, want not checked", val, found, checked)
		}
	}
	// The cookie does not make an answer jump; the field is missing.
	r := answerRaw(t, other, ids[1], url.Values{}, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "approk_next", Value: "1"})
	})
	if loc := r.Header.Get("Location"); loc != "/decisions/"+ids[1] {
		t.Errorf("cookie 1 without the field: Location %q, want the answered page", loc)
	}

	// A viewer cannot answer: 403 and no cookie.
	victor := webLogin(t, en, "victor")
	vr := answerRaw(t, victor, ids[2], url.Values{"auto_next": {"1"}}, nil)
	if vr.StatusCode != http.StatusForbidden || nextCookie(vr) != nil {
		t.Errorf("viewer: %d cookie %+v, want 403 and none", vr.StatusCode, nextCookie(vr))
	}
	_, page := victor.page("/decisions/" + ids[2])
	lacks(t, page, `name="auto_next"`)
}

// The cookie is Secure by the rule of the session cookie (TestSessionCookieSecure).
func TestDecisionAutoNextCookieSecure(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, baseURL, xfp string
		trusted            []string
		want               bool
	}{
		{"https base_url", "https://approk.example", "", nil, true},
		{"http base_url", "http://approk.example", "", nil, false},
		{"trusted proxy says https", "http://approk.example", "https", []string{"127.0.0.0/8"}, true},
		{"https from a peer that is not trusted", "http://approk.example", "https", nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			en := cookieEnv(t, tt.baseURL, tt.trusted...)
			bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
			alice := webLogin(t, en, "alice")
			id := webDecision(t, bot, nil)
			resp := answerRaw(t, alice, id, url.Values{"auto_next": {"1"}}, func(r *http.Request) {
				if tt.xfp != "" {
					r.Header.Set("X-Forwarded-Proto", tt.xfp)
				}
			})
			c := nextCookie(resp)
			if c == nil || c.Secure != tt.want {
				t.Errorf("cookie = %+v, want Secure = %v", c, tt.want)
			}
		})
	}
}

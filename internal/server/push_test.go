package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/push"
	"github.com/WackEarl/approk/internal/push/pushtest"
	"github.com/WackEarl/approk/internal/store"
)

type fakePusher struct {
	key   string
	tests []string
	err   error
	n     int
}

func (f *fakePusher) PublicKey() string { return f.key }
func (f *fakePusher) SendTest(_ context.Context, userID, endpoint string) (int, error) {
	f.tests = append(f.tests, userID+"|"+endpoint)
	if f.err != nil {
		return 0, f.err
	}
	return max(f.n, 1), nil
}

const iphone = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"

// doUA posts a JSON body with a given User-Agent (the device label comes from it).
func doUA(c *caller, ua, path string, in, out any) int {
	c.ua = ua
	defer func() { c.ua = "" }()
	return c.do("POST", path, in, out)
}

const chrome = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Mobile Safari/537.36"

func withPusher(t *testing.T, p Pusher) envOptions {
	t.Helper()
	var opts envOptions
	opts.afterNew = func(s *Server) { s.SetPusher(p) }
	return opts
}

func subscription(t *testing.T, endpoint string) map[string]any {
	t.Helper()
	d := pushtest.NewDevice(t, "/x")
	return map[string]any{"endpoint": endpoint, "expirationTime": nil, "keys": map[string]string{"p256dh": d.P256dh(), "auth": d.Auth()}}
}

func userID(t *testing.T, en *env, name string) string {
	t.Helper()
	us, err := en.st.Users(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range us {
		if u.Username == name {
			return u.ID
		}
	}
	t.Fatalf("no user %s", name)
	return ""
}

func auditOf(t *testing.T, en *env, event string) []store.AuditEntry {
	t.Helper()
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: event, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	return es
}

func TestPushIsOffWithoutAPusher(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	alice := webLogin(t, en, "alice")
	var st pushState
	if code := alice.do("GET", "/api/v1/me/push", nil, &st); code != 200 || st.Enabled || st.Reason == "" || len(st.Devices) != 0 {
		t.Fatalf("%d %+v", code, st)
	}
	var e struct{ Code string }
	if code := alice.do("POST", "/api/v1/me/push/subscriptions", subscription(t, "https://push.example/a"), &e); code != 503 || e.Code != "push_disabled" {
		t.Fatalf("subscribe: %d %+v", code, e)
	}
	_, body := alice.page("/account")
	if !strings.Contains(body, `id="notifications"`) || !strings.Contains(body, "Web Push is not available") ||
		strings.Contains(body, `id="push"`) || strings.Contains(body, "push.js") {
		t.Fatalf("account page without push:\n%s", body)
	}
	// An old device can still be removed.
	sub, _, _ := en.st.SavePushSubscription(t.Context(), userID(t, en, "alice"), "https://push.example/old", "k", "a", "Old")
	if code, _, _ := alice.form("/account/push/"+sub.ID+"/delete", nil); code != 303 {
		t.Fatalf("delete: %d", code)
	}
	if list, _ := en.st.PushSubscriptions(t.Context(), userID(t, en, "alice")); len(list) != 0 {
		t.Fatal("device not removed")
	}
}

func TestPushEndpointsNeedAUserSession(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withPusher(t, &fakePusher{key: "KEY"}))
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var e struct{ Code string }
	if code := bot.do("GET", "/api/v1/me/push", nil, &e); code != 403 || e.Code != "user_session_required" {
		t.Fatalf("token: %d %+v", code, e)
	}
	anon := en.bearer("")
	if code := anon.do("GET", "/api/v1/me/push", nil, &e); code != 401 {
		t.Fatalf("anonymous: %d", code)
	}
	alice := webLogin(t, en, "alice")
	alice.csrf = "wrong"
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/me/push/subscriptions"}, {"POST", "/api/v1/me/push/unsubscribe"}, {"POST", "/api/v1/me/push/test"},
		{"POST", "/api/v1/me/push/status"}, {"POST", "/api/v1/me/push/resubscribe"}, {"PUT", "/api/v1/me/push/prefs"}, {"DELETE", "/api/v1/me/push/subscriptions/x"},
	} {
		if code := alice.do(c.method, c.path, map[string]any{}, &e); code != 403 || e.Code != "csrf" {
			t.Errorf("%s %s with a wrong CSRF token: %d %+v", c.method, c.path, code, e)
		}
	}
	alice.csrf = ""
	if code, _, _ := alice.form("/account/push/prefs", url.Values{"csrf": {"wrong"}}); code != 403 {
		t.Errorf("prefs form with a wrong CSRF token: %d", code)
	}
}

func TestPushViewersGetNothing(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withPusher(t, &fakePusher{key: "KEY"}))
	victor := webLogin(t, en, "victor")
	var st pushState
	if code := victor.do("GET", "/api/v1/me/push", nil, &st); code != 200 || st.Enabled || !strings.Contains(st.Reason, "approvers") {
		t.Fatalf("%d %+v", code, st)
	}
	var e struct{ Code string }
	if code := victor.do("POST", "/api/v1/me/push/subscriptions", subscription(t, "https://push.example/v"), &e); code != 403 {
		t.Fatalf("subscribe: %d", code)
	}
	_, body := victor.page("/account")
	if strings.Contains(body, `id="push"`) || strings.Contains(body, "push.js") || !strings.Contains(body, "only approvers") {
		t.Fatalf("viewer page:\n%s", body)
	}
}

func TestAccountPageOffersNotifications(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withPusher(t, &fakePusher{key: "BASE64URLKEY"}))
	alice := webLogin(t, en, "alice")
	_, body := alice.page("/account")
	for _, want := range []string{
		`<h2 id="notifications">Notifications</h2>`,
		`id="push" class="card" data-key="BASE64URLKEY" data-csrf="` + alice.csrf + `"`,
		`id="push-enable" class="primary push-button" hidden>Enable notifications</button>`,
		`id="push-disable" class="push-button" hidden>`,
		`id="push-test" class="push-button" hidden>Send test notification</button>`,
		`<script src="/static/push.js" defer></script>`,
		`action="/account/push/prefs"`, `name="on_halted"`, `name="on_failed"`, "No device yet.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the account page lacks %s", want)
		}
	}
	if strings.Contains(body, "<script>") {
		t.Error("inline script is blocked by the CSP")
	}
	// The buttons are at least 44 px (2.75rem) high.
	css := readFile(t, "static/style.css")
	if m := regexp.MustCompile(`\.push-button \{[^}]*min-height: 2\.75rem; min-width: 2\.75rem`).FindString(css); m == "" {
		t.Error("push buttons must be at least 2.75rem (44 px) tall and wide")
	}
	if !strings.Contains(css, ".push-button[hidden]") {
		t.Error("hidden push buttons must stay hidden (button display overrides the attribute)")
	}
	if st, js := en.bearer("").page("/static/push.js"); st != 200 || !strings.Contains(js, "userVisibleOnly") {
		t.Errorf("push.js: %d", st)
	}
}

func TestPushSubscribeListAndUnsubscribe(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withPusher(t, &fakePusher{key: "KEY"}))
	alice, admin := webLogin(t, en, "alice"), webLogin(t, en, "admin")
	aid := userID(t, en, "alice")
	ep := "https://fcm.googleapis.com/fcm/send/SECRET-TOKEN-PART"

	var got struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	sub := subscription(t, ep)
	code := doUA(alice, chrome, "/api/v1/me/push/subscriptions", sub, &got)
	if code != 201 || got.ID == "" || got.Label != "Chrome on Android" {
		t.Fatalf("subscribe: %d %+v", code, got)
	}
	// Registering the same device again is fine, quiet and keeps the ID.
	var again struct {
		ID string `json:"id"`
	}
	if code := doUA(alice, chrome, "/api/v1/me/push/subscriptions", sub, &again); code != 200 || again.ID != got.ID {
		t.Fatalf("again: %d %+v", code, again)
	}
	es := auditOf(t, en, "push_subscribed")
	if len(es) != 1 || es[0].Actor != "user:alice" || !strings.Contains(es[0].Details, "device="+got.ID) ||
		!strings.Contains(es[0].Details, "label=Chrome on Android") || !strings.Contains(es[0].Details, "host=fcm.googleapis.com") ||
		strings.Contains(es[0].Details, "SECRET-TOKEN-PART") {
		t.Fatalf("audit (one entry, host only, no endpoint path): %+v", es)
	}
	var st pushState
	if alice.do("GET", "/api/v1/me/push", nil, &st); !st.Enabled || st.PublicKey != "KEY" || len(st.Devices) != 1 || st.Devices[0].ID != got.ID {
		t.Fatalf("state %+v", st)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), "SECRET-TOKEN-PART") || strings.Contains(string(raw), "p256dh") {
		t.Fatalf("the endpoint and the keys are never sent back: %s", raw)
	}
	_, page := alice.page("/account")
	if !strings.Contains(page, `data-id="`+got.ID+`"`) || !strings.Contains(page, "Chrome on Android") || strings.Contains(page, "SECRET-TOKEN-PART") ||
		!strings.Contains(page, `action="/account/push/`+got.ID+`/delete"`) {
		t.Fatalf("device list:\n%s", page)
	}

	// status
	var s struct {
		Registered bool   `json:"registered"`
		ID         string `json:"id"`
	}
	if code := alice.do("POST", "/api/v1/me/push/status", map[string]string{"endpoint": ep}, &s); code != 200 || !s.Registered || s.ID != got.ID {
		t.Fatalf("status: %d %+v", code, s)
	}
	if admin.do("POST", "/api/v1/me/push/status", map[string]string{"endpoint": ep}, &s); s.Registered {
		t.Fatal("another user's device is not registered for me")
	}

	// Another user cannot remove it, by ID or by endpoint; the device stays.
	var e struct{ Code string }
	if code := admin.do("DELETE", "/api/v1/me/push/subscriptions/"+got.ID, nil, &e); code != 404 {
		t.Fatalf("delete other's: %d", code)
	}
	admin.do("POST", "/api/v1/me/push/unsubscribe", map[string]string{"endpoint": ep}, &e)
	if code, _, _ := admin.form("/account/push/"+got.ID+"/delete", nil); code != 404 {
		t.Fatalf("form delete other's: %d", code)
	}
	if list, _ := en.st.PushSubscriptions(t.Context(), aid); len(list) != 1 {
		t.Fatal("device of another user was removed")
	}
	if len(auditOf(t, en, "push_unsubscribed")) != 0 {
		t.Fatal("nothing was removed, nothing is audited")
	}

	// The browser unsubscribes by endpoint; unknown endpoints are fine.
	if code := alice.do("POST", "/api/v1/me/push/unsubscribe", map[string]string{"endpoint": ep}, nil); code != 200 {
		t.Fatalf("unsubscribe: %d", code)
	}
	if code := alice.do("POST", "/api/v1/me/push/unsubscribe", map[string]string{"endpoint": ep}, nil); code != 200 {
		t.Fatalf("unsubscribe twice: %d", code)
	}
	es = auditOf(t, en, "push_unsubscribed")
	if len(es) != 1 || es[0].Actor != "user:alice" || !strings.Contains(es[0].Details, "device="+got.ID) || strings.Contains(es[0].Details, "SECRET-TOKEN-PART") {
		t.Fatalf("audit: %+v", es)
	}

	// Delete by ID (API) and by form (UI) both remove and audit.
	one := doUA(alice, chrome, "/api/v1/me/push/subscriptions", subscription(t, "https://push.example/one"), &got)
	two := doUA(alice, iphone, "/api/v1/me/push/subscriptions", subscription(t, "https://push.example/two"), &again)
	if one != 201 || two != 201 {
		t.Fatalf("%d %d", one, two)
	}
	if code := alice.do("DELETE", "/api/v1/me/push/subscriptions/"+got.ID, nil, nil); code != 200 {
		t.Fatalf("api delete: %d", code)
	}
	code, loc, _ := alice.form("/account/push/"+again.ID+"/delete", nil)
	if code != 303 || loc != "/account?msg=Device+removed" {
		t.Fatalf("form delete: %d %s", code, loc)
	}
	if list, _ := en.st.PushSubscriptions(t.Context(), aid); len(list) != 0 {
		t.Fatalf("devices left: %+v", list)
	}
	if n := len(auditOf(t, en, "push_unsubscribed")); n != 3 {
		t.Fatalf("%d unsubscribe entries, want 3", n)
	}
}

func TestPushSubscribeValidation(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withPusher(t, &fakePusher{key: "KEY"}))
	alice := webLogin(t, en, "alice")
	good := subscription(t, "https://push.example/a")
	bad := func(mut func(m map[string]any)) map[string]any {
		m := subscription(t, "https://push.example/a")
		mut(m)
		return m
	}
	for name, in := range map[string]any{
		"http endpoint": bad(func(m map[string]any) { m["endpoint"] = "http://push.example/a" }),
		"no endpoint":   bad(func(m map[string]any) { delete(m, "endpoint") }),
		"bad p256dh": bad(func(m map[string]any) {
			m["keys"] = map[string]string{"p256dh": "AAAA", "auth": "AAAAAAAAAAAAAAAAAAAAAA"}
		}),
		"bad auth":      bad(func(m map[string]any) { k := m["keys"].(map[string]string); k["auth"] = "AA"; m["keys"] = k }),
		"unknown field": bad(func(m map[string]any) { m["label"] = "<script>" }),
		"not an object": []string{"x"},
	} {
		var e struct{ Code string }
		if code := alice.do("POST", "/api/v1/me/push/subscriptions", in, &e); code != 400 {
			t.Errorf("%s: %d %+v", name, code, e)
		}
	}
	if list, _ := en.st.PushSubscriptions(t.Context(), userID(t, en, "alice")); len(list) != 0 {
		t.Fatalf("invalid subscriptions were stored: %+v", list)
	}
	if code := alice.do("POST", "/api/v1/me/push/subscriptions", good, nil); code != 201 {
		t.Fatalf("valid: %d", code)
	}
	// The ten device limit is reported as a conflict.
	for i := 1; i < store.MaxPushSubscriptions; i++ {
		if code := alice.do("POST", "/api/v1/me/push/subscriptions", subscription(t, fmt.Sprintf("https://push.example/%d", i)), nil); code != 201 {
			t.Fatalf("device %d: %d", i, code)
		}
	}
	var e struct{ Code string }
	if code := alice.do("POST", "/api/v1/me/push/subscriptions", subscription(t, "https://push.example/eleven"), &e); code != 409 || e.Code != "too_many_devices" {
		t.Fatalf("limit: %d %+v", code, e)
	}
}

func TestPushDeviceMovesToTheLatestUser(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withPusher(t, &fakePusher{key: "KEY"}))
	alice, admin := webLogin(t, en, "alice"), webLogin(t, en, "admin")
	sub := subscription(t, "https://push.example/shared-browser")
	if code := alice.do("POST", "/api/v1/me/push/subscriptions", sub, nil); code != 201 {
		t.Fatal(code)
	}
	if code := admin.do("POST", "/api/v1/me/push/subscriptions", sub, nil); code != 201 {
		t.Fatalf("a second user on the same browser: %d", code)
	}
	if list, _ := en.st.PushSubscriptions(t.Context(), userID(t, en, "alice")); len(list) != 0 {
		t.Fatal("the previous user must not keep getting this browser's notifications")
	}
	if n := len(auditOf(t, en, "push_subscribed")); n != 2 {
		t.Fatalf("both registrations are audited: %d", n)
	}
}

func TestPushTestAndPrefs(t *testing.T) {
	t.Parallel()
	fp := &fakePusher{key: "KEY", n: 2}
	en := newEnvWith(t, withPusher(t, fp))
	alice := webLogin(t, en, "alice")
	aid := userID(t, en, "alice")

	var q struct{ Queued int }
	if code := alice.do("POST", "/api/v1/me/push/test", map[string]string{"endpoint": "https://push.example/a"}, &q); code != 202 || q.Queued != 2 {
		t.Fatalf("test: %d %+v", code, q)
	}
	if code := alice.do("POST", "/api/v1/me/push/test", nil, &q); code != 202 {
		t.Fatalf("test without body: %d", code)
	}
	if fmt.Sprint(fp.tests) != "["+aid+"|https://push.example/a "+aid+"|]" {
		t.Fatalf("calls %v", fp.tests)
	}
	for err, want := range map[error][2]any{push.ErrNoDevice: {404, "no_device"}, push.ErrRateLimited: {429, "rate_limited"}, push.ErrBusy: {503, "busy"}} {
		fp.err = err
		var e struct{ Code string }
		if code := alice.do("POST", "/api/v1/me/push/test", map[string]string{}, &e); code != want[0] || e.Code != want[1] {
			t.Errorf("%v: %d %+v", err, code, e)
		}
	}
	fp.err = errors.New("boom")
	if code := alice.do("POST", "/api/v1/me/push/test", map[string]string{}, nil); code != 500 {
		t.Errorf("unexpected error: %d", code)
	}

	// Preferences: API and form; everything is off until chosen.
	var pr pushPrefsJSON
	var st pushState
	alice.do("GET", "/api/v1/me/push", nil, &st)
	if st.Prefs != (pushPrefsJSON{}) {
		t.Fatalf("defaults %+v", st.Prefs)
	}
	if code := alice.do("PUT", "/api/v1/me/push/prefs", pushPrefsJSON{OnHalted: true}, &pr); code != 200 || !pr.OnHalted || pr.OnFailed {
		t.Fatalf("put: %d %+v", code, pr)
	}
	if p, _ := en.st.PushPrefsOf(t.Context(), aid); !p.OnHalted || p.OnFailed {
		t.Fatalf("stored %+v", p)
	}
	_, page := alice.page("/account")
	if !strings.Contains(page, `name="on_halted" value="1" checked`) || strings.Contains(page, `name="on_failed" value="1" checked`) {
		t.Fatalf("checkboxes do not show the choice:\n%s", page)
	}
	code, loc, _ := alice.form("/account/push/prefs", url.Values{"on_failed": {"1"}})
	if code != 303 || loc != "/account?msg=Notification+settings+saved" {
		t.Fatalf("form: %d %s", code, loc)
	}
	if p, _ := en.st.PushPrefsOf(t.Context(), aid); p.OnHalted || !p.OnFailed {
		t.Fatalf("an unchecked box turns the choice off: %+v", p)
	}
	if code := alice.do("PUT", "/api/v1/me/push/prefs", map[string]any{"on_halted": true, "extra": 1}, nil); code != 400 {
		t.Fatalf("unknown field: %d", code)
	}
}

func TestDeviceLabel(t *testing.T) {
	t.Parallel()
	for ua, want := range map[string]string{
		chrome: "Chrome on Android",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1": "Safari on iPhone",
		"Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/130.0 Mobile/15E148 Safari/604.1":           "Chrome on iPad",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36 Edg/130.0":                   "Edge on Windows",
		"Mozilla/5.0 (X11; Linux x86_64; rv:130.0) Gecko/20100101 Firefox/130.0":                                                                  "Firefox on Linux",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15":                   "Safari on Mac",
		"": "Browser on unknown device",
	} {
		if got := deviceLabel(ua); got != want {
			t.Errorf("%q: %q, want %q", ua, got, want)
		}
	}
}

// pushRig is a server whose approver has registered a browser at a fake push
// service.
type pushRig struct {
	en    *env
	fake  *pushtest.Server
	keys  *push.Keys
	svc   *push.Service
	alice *caller
	ep    string
}

func newPushRig(t *testing.T) *pushRig {
	t.Helper()
	fake := pushtest.NewServer(t)
	keys, _, err := push.LoadOrCreateKey(filepath.Join(t.TempDir(), "vapid.pem"))
	if err != nil {
		t.Fatal(err)
	}
	var svc *push.Service
	var opts envOptions
	opts.beforeStart = func(e *engine.Engine, _ *config.Config, st *store.Store) {
		svc, err = push.New(st, slog.New(slog.DiscardHandler), push.Options{Keys: keys, Subject: "mailto:ops@example.org",
			Attempts: 1, Timeout: 5 * time.Second, Client: fake.Client()})
		if err != nil {
			t.Fatal(err)
		}
		e.OnEvent(svc.Notify)
		svc.Start(t.Context())
	}
	opts.afterNew = func(s *Server) { s.SetPusher(svc) } // the service exists once newEnv ran beforeStart
	en := newEnvWith(t, opts, mixedAction())
	t.Cleanup(func() { svc.Stop(5 * time.Second) })

	alice := webLogin(t, en, "alice")
	dev, ep := fake.Add("/push/alice-phone")
	if code := alice.do("POST", "/api/v1/me/push/subscriptions", map[string]any{"endpoint": ep,
		"keys": map[string]string{"p256dh": dev.P256dh(), "auth": dev.Auth()}}, nil); code != 201 {
		t.Fatalf("subscribe: %d", code)
	}
	return &pushRig{en: en, fake: fake, keys: keys, svc: svc, alice: alice, ep: ep}
}

// The whole way: a pending approval becomes an encrypted notification at the
// push service of the approver's browser; its link opens the approval page
// (behind the login), and nothing is approved by the notification.
func TestPushEndToEndFromApprovalToPage(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t)
	fake, keys, en, alice, ep := rig.fake, rig.keys, rig.en, rig.alice, rig.ep
	var tst struct{ Queued int }
	if code := alice.do("POST", "/api/v1/me/push/test", map[string]string{"endpoint": ep}, &tst); code != 202 || tst.Queued != 1 {
		t.Fatalf("test notification: %d %+v", code, tst)
	}
	var m push.Message
	if r := fake.Wait(t); json.Unmarshal(r.Raw, &m) != nil || m.Title != "Test notification" || m.URL != "/account" {
		t.Fatalf("test notification: %s", r.Raw)
	}

	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if code := bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "rotate keys", "ticket": "T-9"}, &rr); code != 201 {
		t.Fatalf("request: %d", code)
	}
	r := fake.Wait(t)
	if err := json.Unmarshal(r.Raw, &m); err != nil {
		t.Fatal(err)
	}
	apID := approvalID(t, rr.ApprovalURL)
	if m.Title != "Approval needed" || m.Body != "mixed" || m.URL != "/approvals/"+apID || m.Kind != "approval" {
		t.Fatalf("payload %s", r.Raw)
	}
	for _, leak := range []string{"rotate keys", "T-9", "reason", "ticket"} {
		if strings.Contains(string(r.Raw), leak) {
			t.Fatalf("the payload leaks %q: %s", leak, r.Raw)
		}
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") || !strings.HasSuffix(r.Header.Get("Authorization"), ", k="+keys.PublicKey()) {
		t.Fatalf("Authorization %q", r.Header.Get("Authorization"))
	}

	// Following the link: signed out it goes to the login page, signed in it is the approval page; still pending.
	anon := en.bearer("")
	if _, body := anon.page(m.URL); strings.Contains(body, "rotate keys") {
		t.Fatal("the approval page is not visible without a login")
	}
	code, body := alice.page(m.URL)
	if code != 200 || !strings.Contains(body, "rotate keys") {
		t.Fatalf("approval page: %d", code)
	}
	if run, _ := en.st.GetRun(t.Context(), rr.RunID); run.State != store.StatePendingApproval {
		t.Fatalf("the notification must not approve anything: %s", run.State)
	}
}

// A decision made anywhere (the web page, the API, a cancel by the requester)
// withdraws the notification of the approver's browser: a close message with
// the tag and the Topic of the announcement arrives at the push service.
func TestPushDecisionWithdrawsTheNotification(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"deny", "approve", "cancel"} {
		t.Run(how, func(t *testing.T) {
			rig := newPushRig(t)
			bot := rig.en.bearer(rig.en.client("bot", store.Permissions{Actions: []string{"*"}, Cancel: true}))
			var rr runResponse
			if code := bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "rotate keys"}, &rr); code != 201 {
				t.Fatalf("request: %d", code)
			}
			var shown push.Message
			r := rig.fake.Wait(t)
			if err := json.Unmarshal(r.Raw, &shown); err != nil || shown.Close || shown.Kind != "approval" {
				t.Fatalf("announcement %s (%v)", r.Raw, err)
			}
			apID := approvalID(t, rr.ApprovalURL)
			switch how {
			case "deny":
				if code := rig.alice.do("POST", "/api/v1/approvals/"+apID+"/deny", map[string]any{"reason": "no"}, nil); code != 200 {
					t.Fatalf("deny: %d", code)
				}
			case "approve":
				if code := rig.alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"double_confirm": true}, nil); code != 200 {
					t.Fatalf("approve: %d", code)
				}
			case "cancel":
				if code := bot.do("POST", "/api/v1/runs/"+rr.RunID+"/cancel", nil, nil); code != 202 {
					t.Fatalf("cancel: %d", code)
				}
			}
			var closed push.Message
			c := rig.fake.Wait(t)
			if err := json.Unmarshal(c.Raw, &closed); err != nil {
				t.Fatal(err)
			}
			if !closed.Close || closed.Tag != shown.Tag || closed.URL != shown.URL {
				t.Fatalf("close message %s, announcement %s", c.Raw, r.Raw)
			}
			if topic := c.Header.Get("Topic"); topic == "" || topic != r.Header.Get("Topic") {
				t.Fatalf("Topic %q, announcement %q", topic, r.Header.Get("Topic"))
			}
		})
	}
}

// When the browser replaces its subscription, the service worker
// hands the new one to the server and the device keeps its identity.
func TestPushResubscribeKeepsTheDevice(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, withPusher(t, &fakePusher{key: "KEY"}))
	alice, admin := webLogin(t, en, "alice"), webLogin(t, en, "admin")
	aid := userID(t, en, "alice")
	old := "https://fcm.googleapis.com/fcm/send/OLD-SECRET"
	fresh := "https://fcm.googleapis.com/fcm/send/NEW-SECRET"

	var dev struct {
		ID string `json:"id"`
	}
	if code := doUA(alice, chrome, "/api/v1/me/push/subscriptions", subscription(t, old), &dev); code != 201 {
		t.Fatalf("subscribe: %d", code)
	}
	in := subscription(t, fresh)
	in["old_endpoint"] = old
	var out struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	if code := alice.do("POST", "/api/v1/me/push/resubscribe", in, &out); code != 200 || out.ID != dev.ID || out.Label != "Chrome on Android" {
		t.Fatalf("resubscribe: %d %+v", code, out)
	}
	list, _ := en.st.PushSubscriptions(t.Context(), aid)
	if len(list) != 1 || list[0].ID != dev.ID || list[0].Endpoint != fresh {
		t.Fatalf("the device must have the new endpoint: %+v", list)
	}
	var st struct {
		Registered bool `json:"registered"`
	}
	if alice.do("POST", "/api/v1/me/push/status", map[string]string{"endpoint": old}, &st); st.Registered {
		t.Fatal("the old endpoint is gone")
	}
	es := auditOf(t, en, "push_resubscribed")
	if len(es) != 1 || es[0].Actor != "user:alice" || !strings.Contains(es[0].Details, "device="+dev.ID) ||
		!strings.Contains(es[0].Details, "host=fcm.googleapis.com") || strings.Contains(es[0].Details, "SECRET") {
		t.Fatalf("audit: %+v", es)
	}

	// An unknown old endpoint (the user removed the device) is not brought back.
	var e struct{ Code string }
	gone := subscription(t, "https://fcm.googleapis.com/fcm/send/THIRD")
	gone["old_endpoint"] = "https://fcm.googleapis.com/fcm/send/UNKNOWN"
	if code := alice.do("POST", "/api/v1/me/push/resubscribe", gone, &e); code != 404 || e.Code != "not_registered" {
		t.Fatalf("unknown old: %d %+v", code, e)
	}
	// Another user cannot take over a device by naming its endpoint.
	steal := subscription(t, "https://evil.example/x")
	steal["old_endpoint"] = fresh
	if code := admin.do("POST", "/api/v1/me/push/resubscribe", steal, &e); code != 404 {
		t.Fatalf("other user's device: %d", code)
	}
	if list, _ := en.st.PushSubscriptions(t.Context(), aid); len(list) != 1 || list[0].Endpoint != fresh {
		t.Fatalf("device was touched: %+v", list)
	}
	// Another user's endpoint is refused: nothing is deleted or taken over.
	var bobSub struct {
		ID string `json:"id"`
	}
	bobEndpoint := "https://fcm.googleapis.com/fcm/send/BOB-SECRET"
	if code := admin.do("POST", "/api/v1/me/push/subscriptions", subscription(t, bobEndpoint), &bobSub); code != 201 {
		t.Fatalf("subscribe admin: %d", code)
	}
	takeover := subscription(t, bobEndpoint)
	takeover["old_endpoint"] = fresh
	if code := alice.do("POST", "/api/v1/me/push/resubscribe", takeover, &e); code != 409 || e.Code != "endpoint_in_use" {
		t.Fatalf("another user's endpoint: %d %+v", code, e)
	}
	if list, _ := en.st.PushSubscriptions(t.Context(), userID(t, en, "admin")); len(list) != 1 || list[0].ID != bobSub.ID || list[0].Endpoint != bobEndpoint {
		t.Fatalf("the other user's device was touched: %+v", list)
	}
	if list, _ := en.st.PushSubscriptions(t.Context(), aid); len(list) != 1 || list[0].Endpoint != fresh {
		t.Fatalf("the caller's device must stay as it was: %+v", list)
	}
	// The new subscription is validated like a first one.
	badIn := subscription(t, "http://push.example/plain")
	badIn["old_endpoint"] = fresh
	if code := alice.do("POST", "/api/v1/me/push/resubscribe", badIn, &e); code != 400 || e.Code != "bad_subscription" {
		t.Fatalf("plain http: %d %+v", code, e)
	}
	// The token of a client cannot use it (a user session is needed).
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	if code := bot.do("POST", "/api/v1/me/push/resubscribe", in, &e); code != 403 || e.Code != "user_session_required" {
		t.Fatalf("client token: %d %+v", code, e)
	}
}

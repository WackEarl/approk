package server

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

// What the refused attempts enter. None of it may come back in an answer or
// in the audit log.
const (
	wrongPassword   = "wrong-confirm-password"
	wrongCode       = "not-a-code-77"
	newUserPassword = "password of the new user"
)

// stepUpRoute is a request that needs the confirmation of the acting admin.
type stepUpRoute struct {
	pattern string
	name    string // when one pattern has two actions
	audit   string // the action in the audit entry of a refusal
	// fields makes the content of a request for the client or user target.
	fields func(target string) map[string]any
	user   bool // {id} is a user
	status int  // the answer to a confirmed request
	// keeps is what a web page shows again after a refusal.
	keeps func(target string) []string
}

func noFields(string) map[string]any { return map[string]any{} }

// stepUpRoutes lists every route that needs the confirmation.
// TestStepUpEveryAdminRouteIsDecided compares it with the router.
var stepUpRoutes = []stepUpRoute{
	{pattern: "POST /api/v1/admin/users", audit: "create_user", status: 201,
		fields: func(n string) map[string]any {
			return map[string]any{"username": "new-" + n, "password": newUserPassword, "role": "approver"}
		}},
	{pattern: "POST /admin/users", audit: "create_user", status: 303,
		fields: func(n string) map[string]any {
			return map[string]any{"username": "new-" + n, "password": newUserPassword, "role": "approver"}
		},
		keeps: func(n string) []string {
			return []string{`name="username" autocomplete="username" required value="new-` + n + `"`, `<option selected>approver</option>`}
		}},
	{pattern: "POST /admin/users/{id}/delete", audit: "delete_user", user: true, status: 303, fields: noFields,
		keeps: func(n string) []string { return []string{"Delete user " + n + "?"} }},
	{pattern: "POST /api/v1/admin/clients", audit: "create_client", status: 201,
		fields: func(n string) map[string]any { return map[string]any{"name": "new-" + n} }},
	{pattern: "POST /admin/clients", audit: "create_client", status: 200,
		fields: func(n string) map[string]any {
			return map[string]any{"name": "new-" + n, "actions": "x-*, group:y", "cancel": "on"}
		},
		keeps: func(n string) []string {
			return []string{`name="name" value="new-` + n + `"`, `name="actions" value="x-*, group:y"`, `name="cancel" checked`, `name="ask_decision">`}
		}},
	{pattern: "PATCH /api/v1/admin/clients/{id}", audit: "change_rights", status: 200,
		fields: func(string) map[string]any { return map[string]any{"permissions": map[string]any{"cancel": true}} }},
	{pattern: "POST /admin/clients/{id}/rights", audit: "change_rights", status: 303,
		fields: func(string) map[string]any { return map[string]any{"cancel": "on", "actions": "z  new-*"} },
		keeps: func(string) []string {
			return []string{`name="cancel" checked`, `name="read_audit">`, `value="z  new-*"`}
		}},
	{pattern: "POST /api/v1/admin/clients/{id}/rotate", audit: "rotate_token", status: 200, fields: noFields},
	{pattern: "POST /admin/clients/{id}/rotate", audit: "rotate_token", status: 200, fields: noFields,
		keeps: func(n string) []string { return []string{"Rotate the token of " + n + "?"} }},
	{pattern: "DELETE /api/v1/admin/clients/{id}", audit: "revoke_client", status: 200, fields: noFields},
	{pattern: "POST /admin/clients/{id}/revoke", audit: "revoke_client", status: 303, fields: noFields,
		keeps: func(n string) []string { return []string{"Revoke " + n + "?"} }},
	{pattern: "PUT /api/v1/admin/clients/{id}/callback", audit: "set_callback", status: 200,
		fields: func(string) map[string]any { return map[string]any{"url": "https://hooks.example/new"} }},
	{pattern: "POST /admin/clients/{id}/callback", name: "set", audit: "set_callback", status: 200,
		fields: func(string) map[string]any { return map[string]any{"url": "https://hooks.example/new"} },
		keeps: func(n string) []string {
			return []string{"Edit the callback of " + n, `value="https://hooks.example/new"`}
		}},
	{pattern: "DELETE /api/v1/admin/clients/{id}/callback", audit: "remove_callback", status: 200, fields: noFields},
	{pattern: "POST /admin/clients/{id}/callback", name: "remove", audit: "remove_callback", status: 303,
		fields: func(string) map[string]any { return map[string]any{"url": ""} },
		keeps: func(n string) []string {
			return []string{"Edit the callback of " + n, `name="url" type="url" value=""`}
		}},
}

// stepUpExempt lists the routes that change something on the admin page and
// need no confirmation: they create no access.
var stepUpExempt = []string{
	"POST /admin/users/{id}/disabled",
	"DELETE /api/v1/admin/users/{id}", // disables only
	"POST /admin/reload",
	"POST /api/v1/admin/reload",
}

// A new route below /admin or /api/v1/admin is a decision: it needs the
// confirmation (and a row in stepUpRoutes, whose tests prove it) or a line in
// stepUpExempt.
func TestStepUpEveryAdminRouteIsDecided(t *testing.T) {
	t.Parallel()
	protected := map[string]bool{}
	for _, rt := range stepUpRoutes {
		protected[rt.pattern] = true
	}
	registered := map[string]bool{}
	for _, pattern := range newEnv(t).s.mux.patterns {
		registered[pattern] = true
		method, path, ok := strings.Cut(pattern, " ")
		if !ok { // no method: the route takes every method
			method, path = "", pattern
		}
		if method == http.MethodGet || (!strings.HasPrefix(path+"/", "/admin/") && !strings.HasPrefix(path+"/", "/api/v1/admin/")) {
			continue
		}
		if exempt := slices.Contains(stepUpExempt, pattern); exempt == protected[pattern] {
			t.Errorf("%s must be in exactly one of stepUpRoutes and stepUpExempt (protected %v, exempt %v)", pattern, protected[pattern], exempt)
		}
	}
	for pattern := range protected {
		if !registered[pattern] {
			t.Errorf("stepUpRoutes lists %s, but the router does not register it", pattern)
		}
	}
	for _, pattern := range stepUpExempt {
		if !registered[pattern] {
			t.Errorf("stepUpExempt lists %s, but the router does not register it", pattern)
		}
	}
}

// target is a client or user that a request of a route changes.
type target struct{ id, name string }

func (rt stepUpRoute) web() bool { return !strings.Contains(rt.pattern, "/api/") }

func (rt stepUpRoute) newTarget(t *testing.T, en *env, name string) target {
	t.Helper()
	if rt.user {
		u, err := admin.CreateUser(t.Context(), en.st, "test", name, password, auth.RoleViewer)
		if err != nil {
			t.Fatal(err)
		}
		return target{u.ID, name}
	}
	c, _ := en.clientRow(name, store.Permissions{Actions: []string{"a"}, ReadAudit: true})
	if err := en.st.SetClientCallback(t.Context(), c.ID, "https://hooks.example/old", "sealed"); err != nil {
		t.Fatal(err)
	}
	return target{c.ID, name}
}

// send makes the request with the confirmation; nil leaves a field out.
func (rt stepUpRoute) send(c *caller, tg target, pw, code *string) reply {
	c.en.t.Helper()
	method, path, _ := strings.Cut(rt.pattern, " ")
	path = strings.ReplaceAll(path, "{id}", tg.id)
	in := rt.fields(tg.name)
	if pw != nil {
		in["confirm_password"] = *pw
	}
	if code != nil {
		in["confirm_code"] = *code
	}
	if !rt.web() {
		if len(in) == 0 {
			return c.send(method, path, nil) // no body at all
		}
		return c.send(method, path, in)
	}
	v := url.Values{}
	for k, x := range in {
		v.Set(k, x.(string))
	}
	st, _, body := c.form(path, v)
	return reply{status: st, body: []byte(body)}
}

// accessState is everything the protected actions can change.
func accessState(t *testing.T, en *env) string {
	t.Helper()
	us, err := en.st.Users(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cs, err := en.st.Clients(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, u := range us {
		fmt.Fprintf(&b, "%+v\n", *u)
	}
	for _, c := range cs {
		secret, err := en.st.ClientCallbackSecret(t.Context(), c.ID)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%+v %s\n", *c, secret)
	}
	return b.String()
}

// freshTOTP turns TOTP on for a user (again): no code is used yet. It
// returns the current authenticator code and recovery codes.
func freshTOTP(t *testing.T, en *env, name string) (string, []string) {
	t.Helper()
	id := uidOf(t, en, name)
	secret, _, _, err := auth.NewTOTP("approk", name)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := en.s.box.Seal([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	codes, hashes := auth.NewRecoveryCodes(recoveryCodeCount)
	for _, err := range []error{en.st.DisableTOTP(t.Context(), id), en.st.SetTOTPPending(t.Context(), id, sealed), en.st.EnableTOTP(t.Context(), id, 0, hashes)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return code(t, secret, time.Now()), codes
}

func (en *env) clearStepUp(name string) {
	en.s.limiter.Reset("totp:" + uidOf(en.t, en, name))
}

func auditEvents(t *testing.T, en *env, event string) []store.AuditEntry {
	t.Helper()
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: event, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// Every protected route refuses a request without the right confirmation,
// changes nothing then, and works with it.
func TestStepUpRoutes(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	for i, rt := range stepUpRoutes {
		t.Run(strings.TrimSpace(rt.pattern+" "+rt.name), func(t *testing.T) {
			en.clearStepUp("admin")
			if err := en.st.DisableTOTP(t.Context(), uidOf(t, en, "admin")); err != nil {
				t.Fatal(err)
			}
			tg := rt.newTarget(t, en, fmt.Sprintf("t%d", i))
			before := accessState(t, en)
			auditBefore := len(auditEvents(t, en, "stepup_failed"))
			refused := 0
			refuse := func(what string, pw, code *string, wantCode, wantMsg string) {
				t.Helper()
				refused++
				r := rt.send(adm, tg, pw, code)
				if r.status != http.StatusForbidden {
					t.Errorf("%s: %d %s, want 403", what, r.status, r.excerpt())
				}
				if now := accessState(t, en); !strings.HasPrefix(what, "used") && now != before {
					t.Errorf("%s: users or clients changed:\n%s\nbefore:\n%s", what, now, before)
				}
				if !rt.web() {
					if r.errorCode() != wantCode || r.errorMessage() != wantMsg {
						t.Errorf("%s: %s, want %s %q", what, r.excerpt(), wantCode, wantMsg)
					}
					return
				}
				page := string(r.body)
				contains(t, page, "Not confirmed: "+wantMsg+". Nothing was changed.", `name="confirm_password" type="password" autocomplete="current-password" required autofocus>`)
				contains(t, page, rt.keeps(tg.name)...)
				lacks(t, page, newUserPassword, wrongPassword, wrongCode, password)
			}
			const needPassword, needCode, badPassword, badCode = "your password is required", "authenticator code required", "wrong password", "invalid authenticator or recovery code"
			right, wrong, noCode, empty := password, wrongPassword, wrongCode, ""

			refuse("no password", nil, nil, "bad_login", needPassword)
			refuse("empty password", &empty, nil, "bad_login", needPassword)
			refuse("wrong password", &wrong, nil, "bad_login", badPassword)

			otp, recovery := freshTOTP(t, en, "admin")
			before = accessState(t, en)
			refuse("no password with a code", nil, &otp, "bad_login", needPassword)
			refuse("no code", &right, nil, "bad_totp", needCode)
			refuse("blank code", &right, new("  "), "bad_totp", needCode)
			refuse("wrong password without a code", &wrong, nil, "bad_totp", needCode)
			refuse("wrong password with a right code", &wrong, &otp, "bad_login", badPassword)
			refuse("wrong code", &right, &noCode, "bad_totp", badCode)

			if r := rt.send(adm, tg, &right, &otp); r.status != rt.status {
				t.Fatalf("with a TOTP code: %d %s, want %d", r.status, r.excerpt(), rt.status)
			}
			if accessState(t, en) == before {
				t.Error("with a TOTP code: nothing changed")
			}
			tg = rt.newTarget(t, en, fmt.Sprintf("t%d-b", i))
			before = accessState(t, en)
			refuse("used TOTP code", &right, &otp, "bad_totp", badCode)
			if r := rt.send(adm, tg, &right, &recovery[0]); r.status != rt.status {
				t.Fatalf("with a recovery code: %d %s, want %d", r.status, r.excerpt(), rt.status)
			}
			if accessState(t, en) == before {
				t.Error("with a recovery code: nothing changed")
			}
			tg = rt.newTarget(t, en, fmt.Sprintf("t%d-c", i))
			before = accessState(t, en)
			refuse("used recovery code", &right, &recovery[0], "bad_totp", badCode)
			if now := accessState(t, en); now != before {
				t.Error("with a used code: users or clients changed")
			}

			// Without TOTP the password is enough.
			if err := en.st.DisableTOTP(t.Context(), uidOf(t, en, "admin")); err != nil {
				t.Fatal(err)
			}
			if r := rt.send(adm, tg, &right, nil); r.status != rt.status {
				t.Errorf("without TOTP: %d %s, want %d", r.status, r.excerpt(), rt.status)
			}

			es := auditEvents(t, en, "stepup_failed")
			if len(es)-auditBefore != refused {
				t.Errorf("%d stepup_failed entries, want %d", len(es)-auditBefore, refused)
			}
			for _, e := range es[:len(es)-auditBefore] {
				if e.Actor != "user:admin" || e.Details != "action="+rt.audit {
					t.Errorf("audit entry %+v, want user:admin action=%s", e, rt.audit)
				}
			}
			// Not the ID and the time: their random digits can contain a code.
			var all strings.Builder
			for _, e := range auditEvents(t, en, "") {
				fmt.Fprintln(&all, e.Actor, e.Event, e.RunID, e.ActionID, e.Details)
			}
			lacks(t, all.String(), wrongPassword, wrongCode, password, newUserPassword, otp, recovery[0])
		})
	}
}

// Missing fields are not counted, wrong ones are, and requests that end before
// the confirmation (invalid input, unknown client) neither count nor use up a
// code.
func TestStepUpCounting(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	c, _ := en.clientRow("bot", store.Permissions{})
	otp, recovery := freshTOTP(t, en, "admin")
	rotate := func(in map[string]string, status int, code string) {
		t.Helper()
		if r := adm.send("POST", "/api/v1/admin/clients/"+c.ID+"/rotate", in); r.status != status || r.errorCode() != code {
			t.Fatalf("rotate with %v: %d %s, want %d %q", in, r.status, r.excerpt(), status, code)
		}
	}
	for range 10 {
		rotate(nil, 403, "bad_login")
		rotate(map[string]string{"confirm_password": password}, 403, "bad_totp")
		rotate(map[string]string{"confirm_code": otp}, 403, "bad_login")
	}
	ok := map[string]any{"confirm_password": password, "confirm_code": otp}
	with := func(in map[string]any) map[string]any {
		maps.Copy(in, ok)
		return in
	}
	for range 6 {
		for _, tc := range []struct {
			method, path string
			in           map[string]any
			want         int
		}{
			{"POST", "/api/v1/admin/users", map[string]any{"username": "alice", "password": password, "role": "viewer"}, 400},
			{"POST", "/api/v1/admin/clients", map[string]any{"name": "bot"}, 400},
			{"PATCH", "/api/v1/admin/clients/" + c.ID, map[string]any{"permissions": map[string]any{"actions": []string{"a", "a"}}}, 400},
			{"PATCH", "/api/v1/admin/clients/nobody", map[string]any{"permissions": map[string]any{"cancel": true}}, 404},
			{"POST", "/api/v1/admin/clients/nobody/rotate", map[string]any{}, 404},
			{"DELETE", "/api/v1/admin/clients/nobody", map[string]any{}, 404},
			{"PUT", "/api/v1/admin/clients/" + c.ID + "/callback", map[string]any{"url": "ftp://x"}, 400},
			{"DELETE", "/api/v1/admin/clients/nobody/callback", map[string]any{}, 404},
		} {
			if r := adm.send(tc.method, tc.path, with(tc.in)); r.status != tc.want {
				t.Fatalf("%s %s: %d %s, want %d", tc.method, tc.path, r.status, r.excerpt(), tc.want)
			}
		}
		if st, _, _ := adm.form("/admin/users/"+uidOf(t, en, "admin")+"/delete", url.Values{"confirm_password": {password}, "confirm_code": {otp}}); st != 400 {
			t.Fatalf("delete yourself: %d, want 400", st)
		}
	}
	rotate(map[string]string{"confirm_password": password, "confirm_code": otp}, 200, "") // the code is still good

	for i := range 5 {
		if i%2 == 0 {
			rotate(map[string]string{"confirm_password": wrongPassword, "confirm_code": recovery[0]}, 403, "bad_login")
		} else {
			rotate(map[string]string{"confirm_password": password, "confirm_code": wrongCode}, 403, "bad_totp")
		}
	}
	rotate(map[string]string{"confirm_password": password, "confirm_code": recovery[0]}, 429, "throttled")
	if es := auditEvents(t, en, "stepup_throttled"); len(es) != 1 || es[0].Details != "action=rotate_token" {
		t.Errorf("stepup_throttled entries: %+v, want one for rotate_token", es)
	}
	// The TOTP changes share the count, the sign-in does not.
	if r := adm.send("DELETE", "/api/v1/me/totp", map[string]string{"password": password, "code": recovery[0]}); r.status != 429 {
		t.Errorf("turn off TOTP while locked: %d, want 429", r.status)
	}
	if es := auditEvents(t, en, "totp_change_throttled"); len(es) != 1 {
		t.Errorf("%d totp_change_throttled entries, want 1", len(es))
	}
	if st, out := en.login("admin", password, recovery[1]); st != 200 {
		t.Errorf("sign in while locked: %d %v, want 200", st, out)
	}
}

// A body that is not JSON is a bad request; no body is not.
func TestStepUpBody(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	c, _ := en.clientRow("bot", store.Permissions{})
	for _, route := range []string{"POST /api/v1/admin/clients/{id}/rotate", "DELETE /api/v1/admin/clients/{id}", "DELETE /api/v1/admin/clients/{id}/callback"} {
		method, path, _ := strings.Cut(route, " ")
		path = strings.ReplaceAll(path, "{id}", c.ID)
		for body, want := range map[string]int{"": 403, " \n": 403, "{}": 403, "{": 400, `{"password": "x"}`: 400} {
			if r := adm.send(method, path, []byte(body)); r.status != want {
				t.Errorf("%s with body %q: %d %s, want %d", route, body, r.status, r.excerpt(), want)
			}
		}
	}
}

// 30 parallel guesses over several actions and the removal of TOTP get five
// checks together; the rest is refused.
func TestStepUpThrottleParallel(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	freshTOTP(t, en, "admin")
	codes := map[int]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})
	pw, wrong := wrongPassword, wrongCode
	var send []func() reply
	for i, rt := range stepUpRoutes {
		tg := rt.newTarget(t, en, fmt.Sprintf("t%d", i))
		send = append(send, func() reply { return rt.send(adm, tg, &pw, &wrong) })
	}
	send = append(send, func() reply {
		return adm.send("DELETE", "/api/v1/me/totp", map[string]string{"password": pw, "code": wrong})
	})
	before := accessState(t, en)
	for i := range 30 {
		wg.Go(func() {
			<-start
			r := send[i%len(send)]()
			mu.Lock()
			codes[r.status]++
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()
	if codes[403] != 5 || codes[429] != 25 {
		t.Errorf("answers of 30 parallel attempts: %v, want 5 x 403 and 25 x 429", codes)
	}
	// The right password and code do not help now, for any action.
	_, recovery := freshTOTP(t, en, "admin")
	pw, wrong = password, recovery[0]
	for i, f := range send {
		if r := f(); r.status != 429 {
			t.Errorf("request %d with the right confirmation while locked: %d, want 429", i, r.status)
		}
	}
	if accessState(t, en) != before {
		t.Error("users or clients changed")
	}
}

// The lock ends by itself.
// Not parallel: measures how long the lock lasts in real time.
func TestStepUpThrottleParallelLockEnds(t *testing.T) {
	const lockout = 3 * time.Second
	var opts envOptions
	opts.afterNew = func(s *Server) { s.limiter = auth.NewLimiter(5, lockout) }
	en := newEnvWith(t, opts)
	adm := en.session("admin")
	c, _ := en.clientRow("bot", store.Permissions{})
	rotate := func(pw string) int {
		return adm.send("POST", "/api/v1/admin/clients/"+c.ID+"/rotate", map[string]string{"confirm_password": pw}).status
	}
	var last time.Time
	for range 5 {
		last = time.Now() // not later than the attempt is counted
		if st := rotate(wrongPassword); st != 403 {
			t.Fatalf("wrong password: %d, want 403", st)
		}
	}
	refused := 0
	for time.Since(last) < time.Minute {
		st := rotate(password)
		if st == 200 {
			if d := time.Since(last); d < lockout || refused == 0 {
				t.Errorf("accepted after %v and %d refusals, want a lock of %v", d, refused, lockout)
			}
			return
		}
		if st != 429 {
			t.Fatalf("right password while locked: %d, want 429", st)
		}
		refused++
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("the lock does not end")
}

// The pages with a confirmation: a user without TOTP sees no field for a code.
func TestStepUpPages(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	c, _ := en.clientRow("bot", store.Permissions{})
	if err := en.st.SetClientCallback(t.Context(), c.ID, "https://hooks.example/a", "sealed"); err != nil {
		t.Fatal(err)
	}
	base := "/admin/clients/" + c.ID
	pages := map[string]int{"/admin": 2, "/admin/users/" + uidOf(t, en, "alice") + "/delete": 1, base + "/edit": 1, base + "/rotate": 1, base + "/revoke": 1, base + "/callback": 1}
	check := func(codes bool) {
		t.Helper()
		for path, n := range pages {
			st, body := adm.page(path)
			want := 0
			if codes {
				want = n
			}
			if got := strings.Count(body, `<label>Your password <input name="confirm_password" type="password" autocomplete="current-password" required>`); st != 200 || got != n {
				t.Errorf("%s: %d with %d password fields, want %d", path, st, got, n)
			}
			if got := strings.Count(body, `<input name="confirm_code" autocomplete="one-time-code" required>`); got != want || strings.Count(body, "Authenticator or recovery code") != want {
				t.Errorf("%s: %d code fields, want %d", path, got, want)
			}
			if codes {
				contains(t, body, "Each code works once")
			}
			lacks(t, body, "data-confirm", "Not confirmed")
		}
	}
	check(false)
	freshTOTP(t, en, "admin")
	check(true)

	_, body := adm.page("/admin")
	contains(t, body, "Password of the new user <input", `<span class="callback-url">https://hooks.example/a</span>`,
		`href="`+base+`/callback"`, `href="`+base+`/rotate"`, `href="`+base+`/revoke"`)
	_, body = adm.page(base + "/callback")
	contains(t, body, `value="https://hooks.example/a"`)

	// Only for admins, and not for a client that is revoked or unknown.
	if err := admin.RevokeClient(t.Context(), en.st, "test", c.ID); err != nil {
		t.Fatal(err)
	}
	alice := en.session("alice")
	for _, op := range []string{"/rotate", "/revoke", "/callback"} {
		if st, _ := alice.page(base + op); st != 403 {
			t.Errorf("%s as an approver: %d, want 403", op, st)
		}
		if r := adm.req("GET", base+op, nil, ""); r.StatusCode != http.StatusSeeOther || !strings.Contains(r.Header.Get("Location"), "revoked") {
			t.Errorf("%s of a revoked client: %d %s, want 303 to /admin", op, r.StatusCode, r.Header.Get("Location"))
		}
		if st, _ := adm.page("/admin/clients/nobody" + op); st != 404 {
			t.Errorf("%s of an unknown client: %d, want 404", op, st)
		}
	}
}

// ---- the web handlers of the account page and the callback ----

var totpKeyRe = regexp.MustCompile(`Key: <code>([A-Z2-7]+)</code>`)

// badCSRF is form with a wrong CSRF token.
func badCSRF(c *caller, path string, v url.Values) int {
	v.Set("csrf", "wrong")
	st, _, _ := c.form(path, v)
	return st
}

func TestWebTOTPSetup(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c := en.session("alice")
	if st := badCSRF(c, "/account/totp", url.Values{}); st != 403 {
		t.Errorf("without CSRF: %d, want 403", st)
	}
	st, _, body := c.form("/account/totp", url.Values{"password": {password}})
	if st != 200 || totpKeyRe.FindString(body) == "" || !strings.Contains(body, "data:image/png;base64,") {
		t.Errorf("setup: %d, want the page with the key and the QR code", st)
	}
	freshTOTP(t, en, "alice")
	st, _, body = c.form("/account/totp", url.Values{"password": {password}})
	if st != 409 || !strings.Contains(body, "already enabled") || totpKeyRe.FindString(body) != "" {
		t.Errorf("setup while TOTP is on: %d, want 409 without a key", st)
	}
}

func TestWebTOTPConfirm(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c := en.session("alice")
	enabled := func() bool {
		u, err := en.st.UserByName(t.Context(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		return u.TOTPEnabled
	}
	if st, _, _ := c.form("/account/totp/confirm", url.Values{"code": {"123456"}}); st != 409 {
		t.Errorf("confirm without a setup: %d, want 409", st)
	}
	_, _, body := c.form("/account/totp", url.Values{"password": {password}})
	key := totpKeyRe.FindStringSubmatch(body)
	if key == nil {
		t.Fatal("no key on the page")
	}
	if st, loc, _ := c.form("/account/totp/confirm", url.Values{"code": {wrongCode}}); st != 303 || !strings.HasPrefix(loc, "/account?msg=the+code+does+not+match") {
		t.Errorf("wrong code: %d %s, want 303 with the reason", st, loc)
	}
	if st := badCSRF(c, "/account/totp/confirm", url.Values{"code": {code(t, key[1], time.Now())}}); st != 403 {
		t.Errorf("without CSRF: %d, want 403", st)
	}
	if enabled() {
		t.Fatal("TOTP is on after refused confirmations")
	}
	st, _, body := c.form("/account/totp/confirm", url.Values{"code": {" " + code(t, key[1], time.Now()) + " "}})
	if st != 200 || !strings.Contains(body, "TOTP is on.") || !enabled() {
		t.Errorf("right code: %d, enabled %v, want the recovery codes", st, enabled())
	}
}

func TestWebTOTPDisable(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c := en.session("alice")
	if st, _, _ := c.form("/account/totp/disable", url.Values{"password": {password}, "code": {"123456"}}); st != 409 {
		t.Errorf("disable while TOTP is off: %d, want 409", st)
	}
	otp, _ := freshTOTP(t, en, "alice")
	enabled := func() bool {
		u, err := en.st.UserByName(t.Context(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		return u.TOTPEnabled
	}
	for _, tc := range []struct{ pw, code, msg string }{
		{wrongPassword, otp, "wrong password"},
		{password, wrongCode, "invalid authenticator or recovery code"},
		{"", otp, "your password is required"},
		{password, "", "authenticator code required"},
	} {
		st, loc, _ := c.form("/account/totp/disable", url.Values{"password": {tc.pw}, "code": {tc.code}})
		if st != 303 || loc != "/account?msg="+url.QueryEscape(tc.msg)+"&kind=note" || !enabled() {
			t.Errorf("password %q code %q: %d %s, enabled %v, want %q", tc.pw, tc.code, st, loc, enabled(), tc.msg)
		}
	}
	if st := badCSRF(c, "/account/totp/disable", url.Values{"password": {password}, "code": {otp}}); st != 403 || !enabled() {
		t.Errorf("without CSRF: %d, enabled %v, want 403", st, enabled())
	}
	st, loc, _ := c.form("/account/totp/disable", url.Values{"password": {password}, "code": {otp}})
	if st != 303 || loc != "/account?msg=TOTP+disabled" || enabled() {
		t.Errorf("right confirmation: %d %s, enabled %v", st, loc, enabled())
	}
	if n := len(auditEvents(t, en, "totp_disabled")); n != 1 || len(auditEvents(t, en, "stepup_failed")) != 0 {
		t.Errorf("%d totp_disabled entries, want 1 and no stepup_failed", n)
	}
}

func TestWebSetCallback(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	c, _ := en.clientRow("bot", store.Permissions{})
	path := "/admin/clients/" + c.ID + "/callback"
	stored := func() string {
		c, err := en.st.ClientByID(t.Context(), c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return c.CallbackURL
	}
	form := func(u, pw string) url.Values { return url.Values{"url": {u}, "confirm_password": {pw}} }

	if st := badCSRF(adm, path, form("https://hooks.example/a", password)); st != 403 || stored() != "" {
		t.Errorf("without CSRF: %d, stored %q, want 403", st, stored())
	}
	if st, _, _ := adm.form(path, form("ftp://hooks.example/a", password)); st != 400 || stored() != "" {
		t.Errorf("bad URL: %d, stored %q, want 400", st, stored())
	}
	if st, _, _ := adm.form(path, form("https://hooks.example/a", wrongPassword)); st != 403 || stored() != "" {
		t.Errorf("wrong password: %d, stored %q, want 403", st, stored())
	}
	st, _, body := adm.form(path, form(" https://hooks.example/a ", password))
	if st != 200 || !strings.Contains(body, "Callback signing secret (shown once): whsec_") || stored() != "https://hooks.example/a" {
		t.Errorf("set: %d, stored %q", st, stored())
	}
	st, loc, _ := adm.form(path, form("", password))
	if st != 303 || loc != "/admin?msg=callback+removed" || stored() != "" {
		t.Errorf("remove: %d %s, stored %q", st, loc, stored())
	}
	if st, _, _ := adm.form("/admin/clients/nobody/callback", form("", password)); st != 404 {
		t.Errorf("unknown client: %d, want 404", st)
	}
}

// Wrong codes at the confirmation of a setup count for the admin actions too.
func TestWrongConfirmCodesLockAdminActions(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	if r := adm.send("POST", "/api/v1/me/totp", map[string]string{"password": password}); r.status != 200 {
		t.Fatalf("setup: %d %s", r.status, r.excerpt())
	}
	for range 5 {
		if r := adm.send("POST", "/api/v1/me/totp/confirm", map[string]string{"code": wrongCode}); r.status != 400 {
			t.Fatalf("confirm: %d %s", r.status, r.excerpt())
		}
	}
	in := map[string]any{"name": "locked", "confirm_password": password}
	if r := adm.send("POST", "/api/v1/admin/clients", in); r.status != 429 {
		t.Errorf("admin action after wrong codes: %d %s, want 429", r.status, r.excerpt())
	}
}

// A revoked client is not found before the code is checked.
func TestRevokedClientUsesNoCode(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	gone, _ := en.clientRow("gone", store.Permissions{})
	live, _ := en.clientRow("live", store.Permissions{})
	otp, recovery := freshTOTP(t, en, "admin")
	revoke := map[string]string{"confirm_password": password, "confirm_code": recovery[0]}
	if r := adm.send("DELETE", "/api/v1/admin/clients/"+gone.ID, revoke); r.status != 200 {
		t.Fatalf("revoke: %d %s", r.status, r.excerpt())
	}
	in := map[string]string{"confirm_password": password, "confirm_code": otp}
	for _, req := range [][2]string{{"POST", "/api/v1/admin/clients/" + gone.ID + "/rotate"}, {"DELETE", "/api/v1/admin/clients/" + gone.ID}} {
		if r := adm.send(req[0], req[1], in); r.status != 404 {
			t.Errorf("%s %s: %d %s, want 404", req[0], req[1], r.status, r.excerpt())
		}
	}
	for _, action := range []string{"rotate", "revoke"} {
		path := "/admin/clients/" + gone.ID + "/" + action
		if st, _, _ := adm.form(path, url.Values{"confirm_password": {password}, "confirm_code": {otp}}); st != 404 {
			t.Errorf("%s: %d, want 404", path, st)
		}
	}
	if r := adm.send("POST", "/api/v1/admin/clients/"+live.ID+"/rotate", in); r.status != 200 {
		t.Errorf("the code after the refused requests: %d %s, want 200", r.status, r.excerpt())
	}
}

// An invalid "New client" form is refused before the code is checked.
func TestWebNewClientInvalidInputUsesNoCode(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	otp, _ := freshTOTP(t, en, "admin")
	create := func(name string, want int) {
		t.Helper()
		v := url.Values{"name": {name}, "confirm_password": {password}, "confirm_code": {otp}}
		if st, _, _ := adm.form("/admin/clients", v); st != want {
			t.Fatalf("new client %q: %d, want %d", name, st, want)
		}
	}
	create("not a name", 400)
	create("valid-name", 200)
}

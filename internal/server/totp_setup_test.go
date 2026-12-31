package server

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func pendingSecret(t *testing.T, en *env, name string) string {
	t.Helper()
	totp, err := en.st.UserTOTP(t.Context(), uidOf(t, en, name))
	if err != nil {
		t.Fatal(err)
	}
	return totp.Sealed
}

// wantAdminLocked checks that the admin actions share the lock of the setup.
func wantAdminLocked(t *testing.T, adm *caller) {
	t.Helper()
	in := map[string]any{"name": "locked", "confirm_password": password}
	if r := adm.send("POST", "/api/v1/admin/clients", in); r.status != 429 {
		t.Errorf("admin action while locked: %d %s, want 429", r.status, r.excerpt())
	}
}

func TestTOTPSetupNeedsPassword(t *testing.T) {
	t.Parallel()
	t.Run("api", func(t *testing.T) {
		en := newEnv(t)
		adm := en.session("admin")
		setup := func(in any, status int, code string) reply {
			t.Helper()
			before := pendingSecret(t, en, "admin")
			r := adm.send("POST", "/api/v1/me/totp", in)
			if r.status != status || (code != "" && r.errorCode() != code) {
				t.Fatalf("setup with %v: %d %s, want %d %s", in, r.status, r.excerpt(), status, code)
			}
			if status != 200 && (strings.Contains(string(r.body), `"secret"`) || pendingSecret(t, en, "admin") != before) {
				t.Fatalf("refused setup with %v gave or changed a secret: %s", in, r.excerpt())
			}
			return r
		}
		wrong := map[string]string{"password": wrongPassword}
		right := map[string]string{"password": password}
		setup(nil, 400, "")
		setup(map[string]string{}, 403, "bad_login")
		setup(wrong, 403, "bad_login")
		if r := setup(right, 200, ""); !strings.Contains(string(r.body), `"secret"`) || pendingSecret(t, en, "admin") == "" {
			t.Fatalf("no setup with the right password: %s", r.excerpt())
		}
		// A setup in progress stays as it is, and a missing password is not counted.
		setup(map[string]string{}, 403, "bad_login")
		for range 5 {
			setup(wrong, 403, "bad_login")
		}
		setup(right, 429, "throttled")
		if es := auditEvents(t, en, "totp_change_throttled"); len(es) != 1 {
			t.Errorf("%d totp_change_throttled entries, want 1", len(es))
		}
		wantAdminLocked(t, adm)
	})

	t.Run("web", func(t *testing.T) {
		en := newEnv(t)
		adm := en.session("admin")
		setup := func(v url.Values, status int) {
			t.Helper()
			before := pendingSecret(t, en, "admin")
			st, loc, body := adm.form("/account/totp", v)
			if st != status {
				t.Fatalf("setup with %v: %d %s, want %d", v, st, loc, status)
			}
			if status == 200 {
				if !totpKeyRe.MatchString(body) || pendingSecret(t, en, "admin") == before {
					t.Fatal("no setup with the right password")
				}
				return
			}
			if totpKeyRe.MatchString(body) || pendingSecret(t, en, "admin") != before {
				t.Fatalf("refused setup with %v gave or changed a secret", v)
			}
			if status == 303 && !strings.HasPrefix(loc, "/account?msg=") {
				t.Fatalf("refused setup redirects to %q", loc)
			}
		}
		wrong := func() url.Values { return url.Values{"password": {wrongPassword}} }
		right := func() url.Values { return url.Values{"password": {password}} }
		setup(url.Values{}, 303)
		setup(wrong(), 303)
		setup(right(), 200)
		for range 5 {
			setup(wrong(), 303)
		}
		setup(right(), 429)
		wantAdminLocked(t, adm)
		if _, page := adm.page("/account"); !strings.Contains(page, `action="/account/totp" class="card"`) || !strings.Contains(page, `name="password" type="password"`) {
			t.Error("the account page has no password field for the setup")
		}
	})
}

// The right code is not counted as an attempt and keeps the earlier ones.
func TestTOTPConfirmKeepsTheCount(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c := en.session("alice")
	var setup totpSetup
	if st := c.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 {
		t.Fatal(st)
	}
	confirm := func(otp string, want int) {
		t.Helper()
		if r := c.send("POST", "/api/v1/me/totp/confirm", map[string]string{"code": otp}); r.status != want {
			t.Fatalf("confirm: %d %s, want %d", r.status, r.excerpt(), want)
		}
	}
	for range 3 {
		confirm("not-a-code", 400)
	}
	confirm(code(t, setup.Secret, time.Now()), 200)
	wrong := map[string]string{"password": wrongPassword, "code": wrongCode}
	for _, want := range []int{403, 403, 429} {
		if r := c.send("DELETE", "/api/v1/me/totp", wrong); r.status != want {
			t.Fatalf("after the confirmation: %d %s, want %d", r.status, r.excerpt(), want)
		}
	}
}

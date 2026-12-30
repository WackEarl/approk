package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/callback"
	"github.com/WackEarl/approk/internal/store"
)

// Step-up: an admin session alone does not create or change access. Every
// action on users and clients that does (see stepUpRoutes in stepup_test.go
// for the list) needs the password of the acting admin and, when they use
// TOTP, a code, so a stolen session cookie is not enough.

// confirmation is what an admin confirms such an action with. The names are
// not "password" and "code": the password of POST /admin/users is the one of
// the new user.
type confirmation struct {
	Password string `json:"confirm_password"`
	Code     string `json:"confirm_code"` // authenticator or recovery code
}

func formConfirmation(r *http.Request) confirmation {
	return confirmation{Password: r.PostFormValue("confirm_password"), Code: r.PostFormValue("confirm_code")}
}

// bodyConfirmation reads the confirmation of a request that has no other
// content (DELETE, rotate). No body is a missing confirmation, not bad JSON.
func bodyConfirmation(r *http.Request) (confirmation, error) {
	var in confirmation
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return in, errf(http.StatusBadRequest, "bad_request", "cannot read the request body")
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return in, nil
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	return in, decodeJSON(r, &in)
}

// stepUpKey is the limiter key of everything a signed-in user confirms with
// the password or a code: admin actions and TOTP changes share it, so an
// attacker does not get new guesses with every action. The sign-in has its
// own keys and is not locked by it.
func stepUpKey(u *store.User) string { return "totp:" + u.ID }

// stepUp checks the password of u and, when u uses TOTP, a code. A field that
// is missing is refused before the password is checked and is not counted: the
// answer to a missing code must not tell whether the password is right. Every
// other attempt is counted before anything is checked, so parallel requests
// cannot get more guesses.
func (s *Server) stepUp(ctx context.Context, u *store.User, password, code string) error {
	code = strings.TrimSpace(code)
	if password == "" {
		return errf(http.StatusForbidden, "bad_login", "your password is required")
	}
	if u.TOTPEnabled && code == "" {
		return errf(http.StatusForbidden, "bad_totp", errNeedCode.Error())
	}
	key := stepUpKey(u)
	if !s.limiter.Reserve(key) {
		return errf(http.StatusTooManyRequests, "throttled", errThrottled.Error())
	}
	if len(password) > auth.MaxPasswordLen || !auth.CheckPassword(u.PasswordHash, password) {
		return errf(http.StatusForbidden, "bad_login", "wrong password")
	}
	if u.TOTPEnabled {
		ok, err := s.checkCode(ctx, u, code)
		if err != nil {
			s.limiter.Release(key)
			return err
		}
		if !ok {
			return errf(http.StatusForbidden, "bad_totp", errBadCode.Error())
		}
	}
	s.limiter.Reset(key)
	return nil
}

// refusal returns the answer of stepUp when it refused the confirmation, and
// nil for success and for an internal error.
func refusal(err error) *apiError {
	if ae, ok := errors.AsType[*apiError](err); ok {
		return ae
	}
	return nil
}

// confirmAdmin is stepUp for an admin action. A refusal is audited with the
// name of the action, never with what was entered. Call it after every check
// that has no side effect: a request that cannot succeed should not use up a
// code.
func (s *Server) confirmAdmin(ctx context.Context, p *principal, action string, c confirmation) error {
	err := s.stepUp(ctx, p.user, c.Password, c.Code)
	if ae := refusal(err); ae != nil {
		event := "stepup_failed"
		if ae.status == http.StatusTooManyRequests {
			event = "stepup_throttled"
		}
		s.audit(ctx, p.actor(), event, "", "", "action="+action)
	}
	return err
}

// renderRefused shows the page of a form again after its confirmation was
// refused.
func (s *Server) renderRefused(w http.ResponseWriter, r *http.Request, p *principal, ae *apiError, page, title string, data any) error {
	s.render(w, r, p, ae.status, page, title, data)
	return nil
}

// ---- users ----

// userForm is the form "New user", as it was sent when it is shown again. The
// password of the new user is never sent back.
type userForm struct{ Username, Role, Error string }

func (s *Server) webCreateUser(w http.ResponseWriter, r *http.Request, p *principal) error {
	ctx, name, pw, role := r.Context(), r.PostFormValue("username"), r.PostFormValue("password"), r.PostFormValue("role")
	if err := admin.CheckNewUser(ctx, s.st, name, pw, role); err != nil {
		return err
	}
	err := s.confirmAdmin(ctx, p, "create_user", formConfirmation(r))
	if ae := refusal(err); ae != nil {
		return s.renderAdminPage(w, r, p, ae.status, adminPage{NewUser: userForm{Username: name, Role: role, Error: ae.msg}})
	}
	if err != nil {
		return err
	}
	if _, err := admin.CreateUser(ctx, s.st, p.actor(), name, pw, role); err != nil {
		return err
	}
	redirect(w, r, "/admin", "User created.")
	return nil
}

func (s *Server) webDeleteUser(w http.ResponseWriter, r *http.Request, p *principal) error {
	u, err := s.deletableUser(r, p)
	if err != nil {
		return err
	}
	err = s.confirmAdmin(r.Context(), p, "delete_user", formConfirmation(r))
	if ae := refusal(err); ae != nil {
		return s.renderRefused(w, r, p, ae, "userdelete", "Delete user", map[string]any{"U": u, "Error": ae.msg})
	}
	if err != nil {
		return err
	}
	if err := admin.DeleteUser(r.Context(), s.st, p.actor(), p.user.ID, u.ID); err != nil {
		return deleteUserError(err)
	}
	redirect(w, r, "/admin", "User "+u.Username+" deleted.")
	return nil
}

// ---- clients ----

// clientForm is the form "New client", as it was sent when it is shown again.
type clientForm struct {
	Name, Actions, Error string
	Rights               map[string]bool
}

func (s *Server) webCreateClient(w http.ResponseWriter, r *http.Request, p *principal) error {
	ctx, name, perms := r.Context(), r.PostFormValue("name"), permsFromForm(r)
	if err := admin.CheckNewClient(ctx, s.st, name, perms); err != nil {
		return err
	}
	err := s.confirmAdmin(ctx, p, "create_client", formConfirmation(r))
	if ae := refusal(err); ae != nil {
		return s.renderAdminPage(w, r, p, ae.status, adminPage{NewClient: &clientForm{Name: name,
			Actions: r.PostFormValue("actions"), Rights: admin.RightsOf(perms).Flags, Error: ae.msg}})
	}
	if err != nil {
		return err
	}
	c, tok, err := admin.CreateClient(ctx, s.st, p.actor(), name, perms)
	if err != nil {
		return err
	}
	return s.renderAdmin(w, r, p, "Token for "+c.Name+" (shown once): "+tok)
}

// liveClient returns the client of the {id} path value. A revoked one is not
// found: neither its token nor its revocation can change.
func (s *Server) liveClient(r *http.Request) (*store.Client, error) {
	c, err := s.st.ClientByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if !c.RevokedAt.IsZero() {
		return nil, store.ErrNotFound
	}
	return c, nil
}

// clientConfirmPage is the data of the pages that confirm one change of a
// client: rotate, revoke and callback.
type clientConfirmPage struct {
	Client *store.Client
	URL    string // the callback URL in the form
	Error  string
}

// webClientConfirm shows such a page.
func (s *Server) webClientConfirm(page, title string) webHandler {
	return func(w http.ResponseWriter, r *http.Request, p *principal) error {
		c, err := s.st.ClientByID(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		if !c.RevokedAt.IsZero() {
			redirectKind(w, r, "/admin", kindNote, "Client "+c.Name+" is revoked.")
			return nil
		}
		s.render(w, r, p, http.StatusOK, page, title, clientConfirmPage{Client: c, URL: c.CallbackURL})
		return nil
	}
}

func (s *Server) webRotateClient(w http.ResponseWriter, r *http.Request, p *principal) error {
	c, err := s.liveClient(r)
	if err != nil {
		return err
	}
	err = s.confirmAdmin(r.Context(), p, "rotate_token", formConfirmation(r))
	if ae := refusal(err); ae != nil {
		return s.renderRefused(w, r, p, ae, "clientrotate", "Rotate token", clientConfirmPage{Client: c, Error: ae.msg})
	}
	if err != nil {
		return err
	}
	tok, err := admin.RotateClient(r.Context(), s.st, p.actor(), c.ID)
	if err != nil {
		return err
	}
	return s.renderAdmin(w, r, p, "New token for "+c.Name+" (shown once): "+tok)
}

func (s *Server) webRevokeClient(w http.ResponseWriter, r *http.Request, p *principal) error {
	c, err := s.liveClient(r)
	if err != nil {
		return err
	}
	err = s.confirmAdmin(r.Context(), p, "revoke_client", formConfirmation(r))
	if ae := refusal(err); ae != nil {
		return s.renderRefused(w, r, p, ae, "clientrevoke", "Revoke client", clientConfirmPage{Client: c, Error: ae.msg})
	}
	if err != nil {
		return err
	}
	if err := admin.RevokeClient(r.Context(), s.st, p.actor(), c.ID); err != nil {
		return err
	}
	redirect(w, r, "/admin", "Client "+c.Name+" revoked.")
	return nil
}

func (s *Server) apiRotateClient(w http.ResponseWriter, r *http.Request, p *principal) error {
	in, err := bodyConfirmation(r)
	if err != nil {
		return err
	}
	c, err := s.liveClient(r)
	if err != nil {
		return err
	}
	if err := s.confirmAdmin(r.Context(), p, "rotate_token", in); err != nil {
		return err
	}
	tok, err := admin.RotateClient(r.Context(), s.st, p.actor(), c.ID)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]string{"token": tok})
	return nil
}

func (s *Server) apiRevokeClient(w http.ResponseWriter, r *http.Request, p *principal) error {
	in, err := bodyConfirmation(r)
	if err != nil {
		return err
	}
	c, err := s.liveClient(r)
	if err != nil {
		return err
	}
	if err := s.confirmAdmin(r.Context(), p, "revoke_client", in); err != nil {
		return err
	}
	if err := admin.RevokeClient(r.Context(), s.st, p.actor(), c.ID); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]string{"status": "revoked"})
	return nil
}

// ---- callbacks ----

// checkCallback returns the client of the {id} path value when rawURL can be
// its callback URL.
func (s *Server) checkCallback(r *http.Request, rawURL string) (*store.Client, error) {
	c, err := s.st.ClientByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if err := callback.ValidateURL(rawURL); err != nil {
		return nil, errf(http.StatusBadRequest, "bad_request", err.Error())
	}
	if s.box == nil {
		return nil, errf(http.StatusConflict, "no_secret_key", "callbacks need APPROK_SECRET_KEY on the server")
	}
	return c, nil
}

// setCallback stores a callback URL that checkCallback accepted with a fresh
// signing secret and returns the secret (shown once).
func (s *Server) setCallback(ctx context.Context, actor string, c *store.Client, rawURL string) (string, error) {
	secret := callback.NewSecret()
	sealed, err := s.box.Seal([]byte(secret))
	if err != nil {
		return "", err
	}
	if err := s.st.SetClientCallback(ctx, c.ID, rawURL, sealed); err != nil {
		return "", err
	}
	s.audit(ctx, actor, "callback_set", "", "", "client="+c.Name)
	if callback.BearerOverPlainHTTP(s.cfg, c.Name, rawURL) {
		s.log.Warn(callback.BearerOverHTTPWarning, "client", c.Name)
	}
	return secret, nil
}

func (s *Server) removeCallback(ctx context.Context, actor string, c *store.Client) error {
	if err := s.st.SetClientCallback(ctx, c.ID, "", ""); err != nil {
		return err
	}
	s.audit(ctx, actor, "callback_removed", "", "", "client="+c.Name)
	return nil
}

func (s *Server) apiSetCallback(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		URL string `json:"url"`
		confirmation
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	c, err := s.checkCallback(r, in.URL)
	if err != nil {
		return err
	}
	if err := s.confirmAdmin(r.Context(), p, "set_callback", in.confirmation); err != nil {
		return err
	}
	secret, err := s.setCallback(r.Context(), p.actor(), c, in.URL)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]string{"url": in.URL, "secret": secret,
		"note": "the secret is shown only once; verify " + callback.HeaderSignature + " with it"})
	return nil
}

func (s *Server) apiRemoveCallback(w http.ResponseWriter, r *http.Request, p *principal) error {
	in, err := bodyConfirmation(r)
	if err != nil {
		return err
	}
	c, err := s.st.ClientByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.confirmAdmin(r.Context(), p, "remove_callback", in); err != nil {
		return err
	}
	if err := s.removeCallback(r.Context(), p.actor(), c); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]string{"status": "callback removed"})
	return nil
}

// webSetCallback saves the page "Edit callback": an empty URL removes the
// callback.
func (s *Server) webSetCallback(w http.ResponseWriter, r *http.Request, p *principal) error {
	u, action := strings.TrimSpace(r.PostFormValue("url")), "set_callback"
	var c *store.Client
	var err error
	if u == "" {
		action = "remove_callback"
		c, err = s.st.ClientByID(r.Context(), r.PathValue("id"))
	} else {
		c, err = s.checkCallback(r, u)
	}
	if err != nil {
		return err
	}
	err = s.confirmAdmin(r.Context(), p, action, formConfirmation(r))
	if ae := refusal(err); ae != nil {
		return s.renderRefused(w, r, p, ae, "clientcallback", "Edit callback", clientConfirmPage{Client: c, URL: u, Error: ae.msg})
	}
	if err != nil {
		return err
	}
	if u == "" {
		if err := s.removeCallback(r.Context(), p.actor(), c); err != nil {
			return err
		}
		redirect(w, r, "/admin", "callback removed")
		return nil
	}
	secret, err := s.setCallback(r.Context(), p.actor(), c, u)
	if err != nil {
		return err
	}
	return s.renderAdmin(w, r, p, "Callback signing secret (shown once): "+secret)
}

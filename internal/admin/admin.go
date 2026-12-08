// Package admin holds user and client management shared by the web UI,
// the REST API and the command line.
package admin

import (
	"fmt"
	"log/slog"
	"regexp"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/testmode"
	"github.com/WackEarl/approk/internal/ulid"
)

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// audit records an administrative change. The change itself already
// happened, so a failing audit write is logged and does not fail the call.
func audit(st *store.Store, actor, event, details string) {
	if err := st.Audit(actor, event, "", "", details); err != nil {
		slog.Error("audit write failed", "event", event, "error", err)
	}
}

func invalid(msg string) error {
	return &action.ValidationError{Problems: []string{msg}}
}

func checkPassword(pw string) error {
	if utf8.RuneCountInString(pw) < auth.MinPasswordLen {
		return invalid(fmt.Sprintf("password needs at least %d characters", auth.MinPasswordLen))
	}
	return nil
}

// CreateUser adds a local user.
func CreateUser(st *store.Store, actor, username, password, role string) (*store.User, error) {
	if !nameRe.MatchString(username) {
		return nil, invalid("username: letters, digits, '.', '_' and '-' only")
	}
	if username == testmode.Username {
		return nil, invalid("username is reserved for test mode")
	}
	if !auth.ValidRole(role) {
		return nil, invalid("role must be admin, approver or viewer")
	}
	if err := checkPassword(password); err != nil {
		return nil, err
	}
	if _, err := st.UserByName(username); err == nil {
		return nil, invalid("username already exists")
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, err
	}
	u := &store.User{ID: ulid.New(), Username: username, PasswordHash: hash, Role: role}
	if err := st.CreateUser(u); err != nil {
		return nil, err
	}
	audit(st, actor, "user_created", username+" ("+role+")")
	return u, nil
}

// ResetPassword sets a new password.
func ResetPassword(st *store.Store, actor, username, password string) error {
	u, err := st.UserByName(username)
	if err != nil {
		return err
	}
	if err := checkPassword(password); err != nil {
		return err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	if err := st.SetPassword(u.ID, hash); err != nil {
		return err
	}
	audit(st, actor, "password_reset", username)
	return nil
}

// SetUserDisabled disables or enables a user. Disabling ends its sessions.
func SetUserDisabled(st *store.Store, actor, id string, disabled bool) error {
	u, err := st.UserByID(id)
	if err != nil {
		return err
	}
	if err := st.SetUserDisabled(id, disabled); err != nil {
		return err
	}
	ev := "user_enabled"
	if disabled {
		ev = "user_disabled"
	}
	audit(st, actor, ev, u.Username)
	return nil
}

// CreateClient adds an API client and returns its token (shown once).
func CreateClient(st *store.Store, actor, name string, perms store.Permissions) (*store.Client, string, error) {
	if !nameRe.MatchString(name) {
		return nil, "", invalid("client name: letters, digits, '.', '_' and '-' only")
	}
	for _, c := range mustClients(st) {
		if c.Name == name {
			return nil, "", invalid("client name already exists (names of revoked clients stay reserved)")
		}
	}
	tok, prefix, hash := auth.NewToken()
	c := &store.Client{ID: ulid.New(), Name: name, TokenPrefix: prefix, TokenHash: hash, Permissions: perms}
	if err := st.CreateClient(c); err != nil {
		return nil, "", err
	}
	audit(st, actor, "token_created", name)
	return c, tok, nil
}

func mustClients(st *store.Store) []*store.Client {
	cs, _ := st.Clients()
	return cs
}

// FindClient returns a client by ID or name.
func FindClient(st *store.Store, ref string) (*store.Client, error) {
	if c, err := st.ClientByID(ref); err == nil {
		return c, nil
	}
	for _, c := range mustClients(st) {
		if c.Name == ref {
			return c, nil
		}
	}
	return nil, store.ErrNotFound
}

// RotateClient issues a new token; the old one stops working at once.
func RotateClient(st *store.Store, actor, id string) (string, error) {
	c, err := st.ClientByID(id)
	if err != nil {
		return "", err
	}
	tok, prefix, hash := auth.NewToken()
	if err := st.UpdateClientToken(id, prefix, hash); err != nil {
		return "", err
	}
	audit(st, actor, "token_rotated", c.Name)
	return tok, nil
}

// RevokeClient revokes a client token.
func RevokeClient(st *store.Store, actor, id string) error {
	c, err := st.ClientByID(id)
	if err != nil {
		return err
	}
	if err := st.RevokeClient(id); err != nil {
		return err
	}
	audit(st, actor, "token_revoked", c.Name)
	return nil
}

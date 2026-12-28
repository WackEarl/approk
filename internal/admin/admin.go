// Package admin holds user and client management shared by the web UI,
// the REST API and the command line.
package admin

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// audit records an administrative change. The change itself already
// happened, so a failing audit write is logged and does not fail the call.
// The write is detached from ctx, so a cancelled caller does not drop the
// entry.
func audit(ctx context.Context, st *store.Store, actor, event, details string) {
	if err := st.Audit(context.WithoutCancel(ctx), actor, event, "", "", details); err != nil {
		slog.Error("audit write failed", "event", event, "error", err)
	}
}

// ValidName reports whether name is a valid username or client name.
func ValidName(name string) bool { return nameRe.MatchString(name) }

func invalid(msg string) error {
	return &action.ValidationError{Problems: []string{msg}}
}

func checkPassword(pw string) error {
	if utf8.RuneCountInString(pw) < auth.MinPasswordLen {
		return invalid(fmt.Sprintf("password needs at least %d characters", auth.MinPasswordLen))
	}
	if len(pw) > auth.MaxPasswordLen {
		return invalid(fmt.Sprintf("password must have at most %d bytes", auth.MaxPasswordLen))
	}
	return nil
}

// CheckNewUser reports why CreateUser would refuse this user. It changes
// nothing.
func CheckNewUser(ctx context.Context, st *store.Store, username, password, role string) error {
	if !nameRe.MatchString(username) {
		return invalid("username: letters, digits, '.', '_' and '-' only")
	}
	if !auth.ValidRole(role) {
		return invalid("role must be admin, approver or viewer")
	}
	if err := checkPassword(password); err != nil {
		return err
	}
	if _, err := st.UserByName(ctx, username); err == nil {
		return invalid("username already exists")
	}
	return nil
}

// CreateUser adds a local user.
func CreateUser(ctx context.Context, st *store.Store, actor, username, password, role string) (*store.User, error) {
	if err := CheckNewUser(ctx, st, username, password, role); err != nil {
		return nil, err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, err
	}
	u := &store.User{ID: ulid.New(), Username: username, PasswordHash: hash, Role: role}
	if err := st.CreateUser(ctx, u); err != nil {
		return nil, err
	}
	audit(ctx, st, actor, "user_created", username+" ("+role+")")
	return u, nil
}

// ResetPassword sets a new password.
func ResetPassword(ctx context.Context, st *store.Store, actor, username, password string) error {
	u, err := st.UserByName(ctx, username)
	if err != nil {
		return err
	}
	if u.Deleted {
		return store.ErrNotFound
	}
	if err := checkPassword(password); err != nil {
		return err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	if err := st.SetPassword(ctx, u.ID, hash); err != nil {
		return err
	}
	audit(ctx, st, actor, "password_reset", username)
	return nil
}

// SetUserDisabled disables or enables a user. Disabling ends its sessions.
func SetUserDisabled(ctx context.Context, st *store.Store, actor, id string, disabled bool) error {
	u, err := st.UserByID(ctx, id)
	if err != nil {
		return err
	}
	if u.Deleted {
		return store.ErrNotFound
	}
	if err := st.SetUserDisabled(ctx, id, disabled); err != nil {
		return err
	}
	ev := "user_enabled"
	if disabled {
		ev = "user_disabled"
	}
	audit(ctx, st, actor, ev, u.Username)
	return nil
}

// DeleteUser deletes a user (see store.DeleteUser for the rules) and writes
// the audit entry. actorID is the ID of the acting admin, or "" for the
// command line.
func DeleteUser(ctx context.Context, st *store.Store, actor, actorID, id string) error {
	u, err := st.DeleteUser(ctx, id, actorID)
	if err != nil {
		return err
	}
	audit(ctx, st, actor, "user_deleted", u.Username)
	return nil
}

// CheckNewClient reports why CreateClient would refuse this client. It changes
// nothing.
func CheckNewClient(ctx context.Context, st *store.Store, name string, perms store.Permissions) error {
	if !nameRe.MatchString(name) {
		return invalid("client name: letters, digits, '.', '_' and '-' only")
	}
	for _, c := range mustClients(ctx, st) {
		if c.Name == name {
			return invalid("client name already exists (names of revoked clients stay reserved)")
		}
	}
	_, err := CheckActions(perms.Actions)
	return err
}

// CreateClient adds an API client and returns its token (shown once).
func CreateClient(ctx context.Context, st *store.Store, actor, name string, perms store.Permissions) (*store.Client, string, error) {
	if err := CheckNewClient(ctx, st, name, perms); err != nil {
		return nil, "", err
	}
	actions, err := CheckActions(perms.Actions)
	if err != nil {
		return nil, "", err
	}
	perms.Actions = actions
	tok, prefix, hash := auth.NewToken()
	c := &store.Client{ID: ulid.New(), Name: name, TokenPrefix: prefix, TokenHash: hash, Permissions: perms}
	if err := st.CreateClient(ctx, c); err != nil {
		return nil, "", err
	}
	audit(ctx, st, actor, "token_created", name)
	return c, tok, nil
}

// CreateClientWithToken adds an API client with a token that was made
// elsewhere (startup provisioning). The token is checked and only its hash
// is stored. A name or token prefix that is taken is an error.
func CreateClientWithToken(ctx context.Context, st *store.Store, actor, name, token string, perms store.Permissions) (*store.Client, error) {
	if !nameRe.MatchString(name) {
		return nil, invalid("client name: letters, digits, '.', '_' and '-' only")
	}
	prefix, err := auth.TokenPrefix(token)
	if err != nil {
		return nil, invalid("the token is malformed")
	}
	for _, c := range mustClients(ctx, st) {
		if c.Name == name {
			return nil, invalid("client name already exists (names of revoked clients stay reserved)")
		}
		if c.TokenPrefix == prefix {
			return nil, invalid("the token belongs to another client")
		}
	}
	actions, err := CheckActions(perms.Actions)
	if err != nil {
		return nil, err
	}
	perms.Actions = actions
	c := &store.Client{ID: ulid.New(), Name: name, TokenPrefix: prefix, TokenHash: auth.SHA256(token), Permissions: perms}
	if err := st.CreateClient(ctx, c); err != nil {
		return nil, err
	}
	audit(ctx, st, actor, "token_created", name)
	return c, nil
}

func mustClients(ctx context.Context, st *store.Store) []*store.Client {
	cs, _ := st.Clients(ctx)
	return cs
}

// FindClient returns a client by ID or name.
func FindClient(ctx context.Context, st *store.Store, ref string) (*store.Client, error) {
	if c, err := st.ClientByID(ctx, ref); err == nil {
		return c, nil
	}
	for _, c := range mustClients(ctx, st) {
		if c.Name == ref {
			return c, nil
		}
	}
	return nil, store.ErrNotFound
}

// RotateClient issues a new token; the old one stops working at once.
func RotateClient(ctx context.Context, st *store.Store, actor, id string) (string, error) {
	c, err := st.ClientByID(ctx, id)
	if err != nil {
		return "", err
	}
	tok, prefix, hash := auth.NewToken()
	if err := st.UpdateClientToken(ctx, id, prefix, hash); err != nil {
		return "", err
	}
	audit(ctx, st, actor, "token_rotated", c.Name)
	return tok, nil
}

// RevokeClient revokes a client token.
func RevokeClient(ctx context.Context, st *store.Store, actor, id string) error {
	c, err := st.ClientByID(ctx, id)
	if err != nil {
		return err
	}
	if err := st.RevokeClient(ctx, id); err != nil {
		return err
	}
	audit(ctx, st, actor, "token_revoked", c.Name)
	return nil
}

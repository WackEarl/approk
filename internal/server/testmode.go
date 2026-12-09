package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/testmode"
	"github.com/WackEarl/approk/internal/ulid"
)

// testState is what the server needs while test mode is on.
type testState struct {
	// principal is the caller for requests without credentials. It is the
	// same for every request; handlers only read it.
	principal *principal
}

// EnableTestMode makes requests without credentials act as the fixed
// full-rights test user (see package testmode). Requests that do carry
// credentials, a bearer token or a session cookie, are handled as usual, and
// an invalid bearer token is still refused. It must be called before the
// server handles requests.
//
// Only authentication is affected. Approval rules, CSRF checks, roles and
// the MCP endpoint (client tokens only) work exactly as without test mode.
func (s *Server) EnableTestMode(ctx context.Context) error {
	u, err := s.st.UserByName(ctx, testmode.Username)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// Stored disabled with a hash that matches no password, so the
		// account can never sign in. Only the in-memory copy below is active.
		u = &store.User{ID: ulid.New(), Username: testmode.Username, PasswordHash: testmode.LockedHash, Role: auth.RoleAdmin, Disabled: true}
		if err := s.st.CreateUser(ctx, u); err != nil {
			return fmt.Errorf("test mode: create user: %w", err)
		}
	case err != nil:
		return fmt.Errorf("test mode: look up user: %w", err)
	case u.PasswordHash != testmode.LockedHash || u.Role != auth.RoleAdmin:
		return fmt.Errorf("test mode: a user named %q already exists and is not the test mode account; rename or remove it first", testmode.Username)
	}
	active := *u
	active.Disabled = false
	_, csrf := auth.NewSessionToken()
	s.test = &testState{principal: &principal{
		user:      &active,
		session:   &store.Session{UserID: active.ID, CSRF: csrf, ExpiresAt: time.Now().AddDate(100, 0, 0)},
		synthetic: true,
	}}
	s.audit(ctx, "system", "test_mode_enabled", "", "", "sign-in disabled")
	return nil
}

// TestMode reports whether test mode is on.
func (s *Server) TestMode() bool { return s.test != nil }

// probeBody is the JSON body of a probe or version answer. In test mode it
// carries the warning, so a monitor or a script cannot miss it.
func (s *Server) probeBody(fields map[string]any) map[string]any {
	if s.test != nil {
		fields["test_mode"] = true
		fields["warning"] = testmode.Warning
	}
	return fields
}

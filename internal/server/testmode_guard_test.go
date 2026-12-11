package server

import (
	"strings"
	"testing"
)

func TestLoopbackURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"http://localhost:8080":  true,
		"http://LOCALHOST":       true,
		"http://127.0.0.1:8080":  true,
		"http://127.9.9.9":       true,
		"http://[::1]:8080":      true,
		"https://approk.example": false,
		"http://192.168.0.5":     false,
		"http://0.0.0.0":         false,
		"://bad":                 false,
	} {
		if got := loopbackURL(raw); got != want {
			t.Errorf("loopbackURL(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestCheckTestModeSafeOnAFreshDatabase(t *testing.T) {
	en := newEnv(t)
	s := en.srv.Config.Handler.(*Server)
	s.cfg.Server.BaseURL = "http://localhost:8080"
	// newEnv creates users, so a fresh check refuses.
	if err := s.CheckTestModeSafe(t.Context(), false); err == nil || !strings.Contains(err.Error(), "users other than the test account") {
		t.Errorf("database with users: %v, want a refusal naming the users", err)
	}
	if err := s.CheckTestModeSafe(t.Context(), true); err != nil {
		t.Errorf("override: %v, want nil", err)
	}
}

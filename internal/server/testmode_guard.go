package server

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/WackEarl/approk/internal/testmode"
)

// loopbackURL reports whether the host of raw is localhost or a loopback IP.
func loopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CheckTestModeSafe refuses test mode on an instance that does not look like
// a throw-away test instance: its database has users other than the test
// account or has runs, or server.base_url is not a loopback address. Test
// mode turns off sign-in, so on a real instance anybody who reaches it would
// be an admin. allow lifts the check for a test instance that needs it.
func (s *Server) CheckTestModeSafe(ctx context.Context, allow bool) error {
	if allow {
		return nil
	}
	var why []string
	others, runs, err := s.st.CountRealUsersAndRuns(ctx, testmode.Username)
	if err != nil {
		return fmt.Errorf("test mode: %w", err)
	}
	if others > 0 {
		why = append(why, "the database has users other than the test account")
	}
	if runs > 0 {
		why = append(why, "the database has runs")
	}
	if !loopbackURL(s.cfg.Server.BaseURL) {
		why = append(why, "server.base_url is not a loopback address")
	}
	if len(why) == 0 {
		return nil
	}
	return fmt.Errorf("test mode refused: %s; test mode turns off sign-in and is only for throw-away test instances. Use a new, empty database with a loopback base_url, or set APPROK_TEST_MODE_ALLOW_EXISTING=1 if this really is a test instance", strings.Join(why, ", "))
}

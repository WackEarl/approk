package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/provision"
)

// metricsSettings are the environment settings of the Prometheus endpoint.
// /metrics is off unless one of them is set.
type metricsSettings struct {
	// bearer is the secret scrapers must send (APPROK_METRICS_TOKEN or the
	// file APPROK_METRICS_TOKEN_FILE). With it and without listen, /metrics
	// is served on the main address.
	bearer string
	// listen (APPROK_METRICS_LISTEN, host:port) serves /metrics only on that
	// separate address; the bearer is optional there.
	listen string
}

// MinMetricsTokenLength is the shortest accepted APPROK_METRICS_TOKEN.
const MinMetricsTokenLength = 16

func (m metricsSettings) enabled() bool { return m.bearer != "" || m.listen != "" }

// loadMetricsSettings reads and checks the metrics settings. Warnings name
// the setting and the problem, never a value. mainListen is server.listen.
func loadMetricsSettings(getenv func(string) string, mainListen string, script provision.ScriptUser) (metricsSettings, []string, error) {
	var m metricsSettings
	var warnings []string
	file := getenv("APPROK_METRICS_TOKEN_FILE")
	switch {
	case file != "":
		secret, warning, err := provision.ReadSecretFile(absPath(file), script)
		if err != nil {
			return m, nil, fmt.Errorf("APPROK_METRICS_TOKEN_FILE: %w", err)
		}
		if warning != "" {
			warnings = append(warnings, "APPROK_METRICS_TOKEN_FILE: "+warning)
		}
		m.bearer = secret
		if getenv("APPROK_METRICS_TOKEN") != "" {
			warnings = append(warnings, "APPROK_METRICS_TOKEN and APPROK_METRICS_TOKEN_FILE are both set; the file is used")
		}
	default:
		m.bearer = getenv("APPROK_METRICS_TOKEN")
	}
	m.listen = getenv("APPROK_METRICS_LISTEN")
	if t := m.bearer; t != "" {
		name := "APPROK_METRICS_TOKEN"
		if file != "" {
			name = "APPROK_METRICS_TOKEN_FILE"
		}
		if len(t) < MinMetricsTokenLength {
			return m, warnings, fmt.Errorf("%s must have at least %d characters (for example openssl rand -hex 32)", name, MinMetricsTokenLength)
		}
		for i := range len(t) {
			if t[i] <= ' ' || t[i] > '~' {
				return m, warnings, fmt.Errorf("%s must only contain printable ASCII characters without spaces", name)
			}
		}
	}
	if m.listen == "" {
		return m, warnings, nil
	}
	host, port, err := net.SplitHostPort(m.listen)
	if err != nil {
		return m, warnings, errors.New("APPROK_METRICS_LISTEN must be host:port, for example 127.0.0.1:9100 or :9100")
	}
	if n, convErr := strconv.ParseUint(port, 10, 16); convErr != nil || n == 0 {
		return m, warnings, errors.New("APPROK_METRICS_LISTEN needs a port between 1 and 65535")
	}
	mainHost, mainPort, err := net.SplitHostPort(mainListen)
	if err == nil && mainPort == port && (mainHost == host || isWildcardHost(mainHost) || isWildcardHost(host)) {
		return m, warnings, errors.New("APPROK_METRICS_LISTEN must not use the address of server.listen: the metrics are meant for a separate address")
	}
	return m, warnings, nil
}

func isWildcardHost(host string) bool {
	if host == "" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsUnspecified()
}

// metricsReport checks the metrics settings for validate and doctor. It
// prints warnings and problems, never a value, and returns the number of
// problems.
func metricsReport(out io.Writer, mainListen string, script provision.ScriptUser) int {
	m, warnings, err := loadMetricsSettings(os.Getenv, mainListen, script)
	for _, w := range warnings {
		fmt.Fprintf(out, "warning: %s\n", w)
	}
	if err != nil {
		fmt.Fprintf(out, "FAIL metrics: %v\n", err)
		return 1
	}
	switch {
	case !m.enabled():
	case m.listen != "":
		fmt.Fprintf(out, "ok   metrics: /metrics on %s\n", m.listen)
	default:
		fmt.Fprintln(out, "ok   metrics: /metrics on the main address (Bearer token)")
	}
	return 0
}

// isLoopbackAddr reports whether a listener is bound to a loopback address.
func isLoopbackAddr(a net.Addr) bool {
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// metricsSettingsWarnings checks the metrics settings for doctor and
// returns warnings and the error that would stop the start, if any.
func metricsSettingsWarnings(cfg *config.Config, so executor.SandboxOptions) ([]string, error) {
	m, warnings, err := loadMetricsSettings(os.Getenv, cfg.Server.Listen, provision.ScriptUser{UID: so.RunAs.UID, GID: so.RunAs.GID, Set: so.RunAs.Set})
	if err == nil && m.listen != "" && m.bearer == "" {
		if host, _, splitErr := net.SplitHostPort(m.listen); splitErr == nil && !isLoopbackHost(host) {
			warnings = append(warnings, "APPROK_METRICS_LISTEN is not a loopback address and no metrics token is set: anyone who reaches the address can read the metrics")
		}
	}
	return warnings, err
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

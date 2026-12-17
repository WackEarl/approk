package main

import (
	"os"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
)

func TestBaseURLWarning(t *testing.T) {
	tests := []struct {
		baseURL string
		warn    bool
	}{
		{"http://localhost:8080", true},
		{"http://LOCALHOST:8080", true},
		{"http://approk.localhost", true},
		{"http://127.0.0.1:18181", true},
		{"http://127.1.2.3", true},
		{"http://[::1]:8080", true},
		{"http://0.0.0.0:8080", true},
		{"https://approk.example.com", false},
		{"http://100.95.249.57:18181", true},
		{"http://192.168.0.10:8080/approk", true},
		{"HTTP://approk.example.com", true},
		{"https://localhost.example.com", false},
	}
	for _, tt := range tests {
		cfg := &config.Config{}
		cfg.Server.BaseURL = tt.baseURL
		got := baseURLWarning(cfg)
		if (got != "") != tt.warn {
			t.Errorf("baseURLWarning(%q) = %q, want a warning: %t", tt.baseURL, got, tt.warn)
		}
		if tt.warn && !strings.Contains(got, tt.baseURL) {
			t.Errorf("baseURLWarning(%q) = %q, want it to name the address", tt.baseURL, got)
		}
	}
}

// validate and doctor say so when server.base_url is left at the loopback
// default, and stay quiet about it for a real address.
func TestValidateAndDoctorWarnAboutALoopbackBaseURL(t *testing.T) {
	cfg, _ := writeConfig(t, "127.0.0.1:0") // no base_url: the default http://localhost:8080
	const want = "server.base_url http://localhost:8080 points at this machine"
	if code, out, e := cli(t, "", "-config", cfg, "validate"); code != 0 || !strings.Contains(out, "warning: "+want) {
		t.Errorf("validate: exit %d, stdout %q, stderr %q; want the base_url warning", code, out, e)
	}
	if _, out, e := cli(t, "", "-config", cfg, "doctor"); !strings.Contains(out, "WARNING: "+want) {
		t.Errorf("doctor: stdout %q, stderr %q; want the base_url warning", out, e)
	}

	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), "server:\n", "server:\n  base_url: \"https://approk.example.com\"\n", 1))
	if err := os.WriteFile(cfg, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, e := cli(t, "", "-config", cfg, "validate"); code != 0 || strings.Contains(out, "base_url") {
		t.Errorf("validate with a public base_url: exit %d, stdout %q, stderr %q; want no base_url warning", code, out, e)
	}
	if _, out, e := cli(t, "", "-config", cfg, "doctor"); strings.Contains(out, "base_url") {
		t.Errorf("doctor with a public base_url: stdout %q, stderr %q; want no base_url warning", out, e)
	}
}

// A plain http:// base_url on another machine gets its own warning: the cookie
// is not Secure and nothing is encrypted. The loopback warning must not be
// repeated for it, and an https:// address stays quiet.
func TestBaseURLWarningNamesThePlainHTTPRisk(t *testing.T) {
	for _, tt := range []struct {
		baseURL, want string
	}{
		{"http://approk.example.com", "not marked Secure"},
		{"http://192.168.0.10:8080", "https://"},
		{"http://localhost:8080", "points at this machine"},
	} {
		cfg := &config.Config{}
		cfg.Server.BaseURL = tt.baseURL
		if got := baseURLWarning(cfg); !strings.Contains(got, tt.want) {
			t.Errorf("baseURLWarning(%q) = %q, want it to contain %q", tt.baseURL, got, tt.want)
		}
	}
	cfg := &config.Config{}
	cfg.Server.BaseURL = "http://approk.example.com"
	if got := baseURLWarning(cfg); strings.Contains(got, "points at this machine") {
		t.Errorf("baseURLWarning(%q) = %q, must not claim the address points at this machine", cfg.Server.BaseURL, got)
	}
}

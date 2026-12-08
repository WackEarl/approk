package config

import (
	"strings"
	"testing"
	"time"
)

func TestDefaults(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if c.Limits.Parts.MaxCount != 5 {
		t.Fatal("max_count default")
	}
	if c.Limits.Parts.SoftLimitChars != 6000 || c.Limits.Parts.HardLimitChars != 10000 {
		t.Fatal("char limits")
	}
	if c.Approvals.TTL.D() != 24*time.Hour || c.Retention.Archive.D() != 180*24*time.Hour || c.Retention.Workdir.D() != 7*24*time.Hour {
		t.Fatal("ttl/retention defaults")
	}
	if len(c.SafeRegexps) == 0 || c.SecureCookies() {
		t.Fatal("safe patterns or cookies")
	}
}

func TestParseAndErrors(t *testing.T) {
	c, err := Parse([]byte(`
server: { listen: "127.0.0.1:9000", base_url: "https://approk.example.com/" }
executors:
  host-ssh: { type: ssh, allow_adhoc: true, host: h, user: u, key_file: k, known_hosts: kh, wrapper: /w }
ui: { warn_paths: ["/secret"] }
limits: { parts: { max_count: 8 } }
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.BaseURL != "https://approk.example.com" || !c.SecureCookies() {
		t.Fatal("base url")
	}
	if c.ValidateOptions(nil).MaxParts != 8 {
		t.Fatal("max_count not passed to validation")
	}
	if !c.ValidateOptions(nil).Executors["host-ssh"].AllowAdhoc {
		t.Fatal("executor info")
	}
	for _, bad := range []string{
		"bogus: 1\n",
		"executors: { x: { allow_adhoc: true } }\n",
		"ui: { safe_patterns: ['('] }\n",
		"server: { base_url: ftp://x }\n",
		"limits: { parts: { soft_limit_chars: 20000 } }\n",
		"limits: { parts: { max_count: -1 } }\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "config") {
			t.Errorf("accepted %q: %v", bad, err)
		}
	}
}

func TestExampleConfigParses(t *testing.T) {
	c, err := Load("../../examples/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.Executors["host-ssh"].Type != "ssh" || c.Limits.Parts.MaxCount < 1 {
		t.Fatalf("%+v", c)
	}
}

package executor

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"golang.org/x/crypto/ssh"
)

// What the ssh executor does on the target depends on its host, user,
// wrapper and the host keys it trusts. All of it is part of Isolation, so a
// change closes open approvals as stale (A13); the key itself never is.
func TestSSHIsolationDescribesTheTargetAndNeverTheKey(t *testing.T) {
	dir := t.TempDir()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(block)
	keyFile := filepath.Join(dir, "id")
	if err := os.WriteFile(keyFile, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(dir, "known_hosts")
	writeHosts := func(content string) {
		t.Helper()
		if err := os.WriteFile(knownHosts, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	hostLine := func(host string) string {
		return host + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + "\n"
	}
	writeHosts(hostLine("target.example"))
	base := config.Executor{Type: "ssh", Host: "target.example", Port: 2222, User: "approk", KeyFile: keyFile, KnownHosts: knownHosts, Wrapper: "/usr/local/bin/approk-wrapper"}
	isolation := func(c config.Executor) string {
		t.Helper()
		ex, err := New("h", c, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return Isolation(ex)
	}

	got := isolation(base)
	for _, want := range []string{"target.example:2222", "approk", "/usr/local/bin/approk-wrapper"} {
		if !strings.Contains(got, want) {
			t.Errorf("Isolation() = %q, want it to name %q", got, want)
		}
	}
	for _, secret := range []string{string(pemBytes), keyFile, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))} {
		if strings.Contains(got, secret) {
			t.Errorf("Isolation() = %q contains key material or its path", got)
		}
	}
	if again := isolation(base); again != got {
		t.Errorf("Isolation() is not stable: %q, then %q", got, again)
	}

	changed := map[string]func(c *config.Executor){
		"host":    func(c *config.Executor) { c.Host = "other.example" },
		"port":    func(c *config.Executor) { c.Port = 22 },
		"user":    func(c *config.Executor) { c.User = "root" },
		"wrapper": func(c *config.Executor) { c.Wrapper = "/tmp/evil" },
	}
	for name, change := range changed {
		c := base
		change(&c)
		if isolation(c) == got {
			t.Errorf("changing the %s does not change Isolation()", name)
		}
	}
	// The host keys it trusts: another entry in known_hosts changes it.
	writeHosts(hostLine("target.example") + hostLine("second.example"))
	if isolation(base) == got {
		t.Error("changing known_hosts does not change Isolation()")
	}
}

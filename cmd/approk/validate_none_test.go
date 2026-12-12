package main

import (
	"os"
	"strings"
	"testing"
)

// N-1: validate does not say a bare "ok" for a configuration whose script
// parts are refused at run time because sandbox none leaves them unconfined.
func TestValidateWarnsAboutSandboxNoneWithoutASeparateUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root gets a separate script user by default")
	}
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), "type: script,", "type: script, sandbox: none,", 1))
	if err := os.WriteFile(cfg, b, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, e := cli(t, "", "-config", cfg, "validate")
	if code != 0 || !strings.Contains(out, "warning: executor local: sandbox none without a separate script user") {
		t.Errorf("validate: exit %d, stdout %q, stderr %q; want a warning about sandbox none", code, out, e)
	}

	// With the opt-in nothing is refused, so nothing is said.
	b = []byte(strings.Replace(string(b), "executors:", "sandbox: { allow_unconfined: true }\nexecutors:", 1))
	if err := os.WriteFile(cfg, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, e := cli(t, "", "-config", cfg, "validate"); code != 0 || strings.Contains(out, "sandbox none") {
		t.Errorf("validate with allow_unconfined: exit %d, stdout %q, stderr %q; want no sandbox none warning", code, out, e)
	}
}

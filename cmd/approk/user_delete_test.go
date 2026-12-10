package main

import (
	"strings"
	"testing"
)

// TestUserDeleteCLI: approk user delete removes a user; the last admin and
// an already deleted user are refused.
func TestUserDeleteCLI(t *testing.T) {
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	pw := "a long enough password\n"
	if code, _, e := cli(t, pw, "-config", cfg, "user", "add", "root", "admin"); code != 0 {
		t.Fatal(code, e)
	}
	if code, _, e := cli(t, pw, "-config", cfg, "user", "add", "bob", "viewer"); code != 0 {
		t.Fatal(code, e)
	}
	if code, out, e := cli(t, "", "-config", cfg, "user", "delete", "bob"); code != 0 || !strings.Contains(out, "user deleted: bob") {
		t.Errorf("user delete bob = %d %q %q, want 0 and 'user deleted: bob'", code, out, e)
	}
	if code, _, _ := cli(t, "", "-config", cfg, "user", "delete", "bob"); code != 1 {
		t.Errorf("user delete bob again = %d, want 1", code)
	}
	if code, _, e := cli(t, "", "-config", cfg, "user", "delete", "root"); code != 1 || !strings.Contains(e, "last active admin") {
		t.Errorf("user delete last admin = %d %q, want 1 and 'last active admin'", code, e)
	}
}

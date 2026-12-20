package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

const removedEnv = "APPROK_TEST_MODE"

// The probes carry the status and nothing else, and requests without
// credentials are refused, whatever the removed variable says.
func TestServeIgnoresRemovedTestModeVariable(t *testing.T) {
	for name, value := range map[string]string{"unset": "unset", "empty": "", "zero": "0", "one": "1"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(removedEnv, value) // restored afterwards
			if value == "unset" {
				os.Unsetenv(removedEnv)
			}
			t.Setenv("APPROK_TEST_MODE_ALLOW_EXISTING", "")
			addr := freePort(t)
			cfg, _ := writeConfig(t, addr)
			stop := serveFor(t, cfg, addr)
			if st, _ := getJSON(t, "http://"+addr+"/api/v1/me"); st != http.StatusUnauthorized {
				t.Errorf("/api/v1/me without credentials: %d, want 401", st)
			}
			for _, path := range []string{"/healthz", "/livez", "/readyz", "/version"} {
				if st, body := getJSON(t, "http://"+addr+path); st != 200 || len(body) != 1 {
					t.Errorf("%s: %d %v, want 200 with one field", path, st, body)
				}
			}
			log := stop()
			warned := strings.Contains(log, "test mode was removed")
			if want := value == "1" || value == "0"; warned != want {
				t.Errorf("%s=%q: log has the removal warning = %v, want %v:\n%s", removedEnv, value, warned, want, log)
			}
			if warned && !strings.Contains(log, "level=WARN") {
				t.Errorf("the removal notice is not a warning:\n%s", log)
			}
		})
	}
}

// A flag that no longer exists fails clearly instead of being ignored.
func TestRemovedTestModeFlagIsRefused(t *testing.T) {
	t.Setenv("APPROK_CONFIG", t.TempDir()+"/missing.yaml")
	for _, cmd := range []string{"serve", "doctor"} {
		code, out, errOut := cli(t, "", cmd, "--test-mode")
		if code != 2 || out != "" || !strings.Contains(errOut, "flag provided but not defined: -test-mode") {
			t.Errorf("%s --test-mode: exit %d, stdout %q, stderr %q; want exit 2 and the unknown flag named", cmd, code, out, errOut)
		}
		if code, _, _ := cli(t, "", cmd, "extra"); code != 2 {
			t.Errorf("%s extra: exit %d, want 2", cmd, code)
		}
	}
}

// doctor names the removed variable and otherwise says nothing about test mode.
func TestDoctorWarnsAboutRemovedTestModeVariable(t *testing.T) {
	skipRoot(t)
	needLandlock(t) // doctor exits with 1 when script parts would be refused
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	t.Setenv(removedEnv, "")
	if code, out, e := cli(t, "", "-config", cfg, "doctor"); code != 0 || strings.Contains(strings.ToLower(out), "test mode") {
		t.Errorf("doctor without the variable: exit %d, output:\n%s%s", code, out, e)
	}
	t.Setenv(removedEnv, "1")
	code, out, e := cli(t, "", "-config", cfg, "doctor")
	if code != 0 || !strings.Contains(out, "WARNING: "+removedEnv+" is set, but test mode was removed") || strings.Contains(out, "No warnings.") {
		t.Errorf("doctor with the variable: exit %d, output:\n%s%s", code, out, e)
	}
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/testmode"
)

// serveFor starts `approk serve` with the given extra arguments and returns
// the address and a stop function that ends it and returns the log.
func serveFor(t *testing.T, cfg, addr string, args ...string) func() string {
	t.Helper()
	done := make(chan int, 1)
	var errb bytes.Buffer
	go func() {
		done <- run(t.Context(), append([]string{"-config", cfg, "serve"}, args...), strings.NewReader(""), io.Discard, &errb)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			resp.Body.Close()
			break
		}
		select {
		case code := <-done:
			t.Fatalf("serve exited with %d: %s", code, errb.String())
		case <-ctx.Done():
			t.Fatal("server did not start: ", errb.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
	return func() string {
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("no graceful shutdown")
		}
		return errb.String()
	}
}

func getJSON(t *testing.T, url string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

// Guardrail 1 and 6: not on without the switch. Unset, empty and "0" all
// mean off; the service refuses anonymous requests and reports no test mode.
func TestServeWithoutTestModeSwitch(t *testing.T) {
	for name, value := range map[string]string{"unset": "unset", "empty": "", "zero": "0"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(testmode.EnvEnable, value) // restored afterwards
			if value == "unset" {
				os.Unsetenv(testmode.EnvEnable)
			}
			addr := freePort(t)
			cfg, _ := writeConfig(t, addr)
			stop := serveFor(t, cfg, addr)
			if st, _ := getJSON(t, "http://"+addr+"/api/v1/me"); st != http.StatusUnauthorized {
				t.Errorf("/api/v1/me without credentials: %d, want 401", st)
			}
			if st, body := getJSON(t, "http://"+addr+"/healthz"); st != 200 || body["test_mode"] != nil {
				t.Errorf("/healthz: %d %v, want no test_mode field", st, body)
			}
			if log := stop(); strings.Contains(strings.ToLower(log), "test mode") {
				t.Errorf("log mentions test mode:\n%s", log)
			}
		})
	}
}

// Guardrail 3: with the environment variable or the flag the service logs a
// loud warning, shows test_mode in /healthz and /version, and stays healthy.
func TestServeWithTestMode(t *testing.T) {
	for name, tc := range map[string]struct {
		env  string
		args []string
	}{
		"env":  {env: "1"},
		"flag": {args: []string{"--test-mode"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(testmode.EnvEnable, tc.env)
			addr := freePort(t)
			cfg, _ := writeConfig(t, addr)
			stop := serveFor(t, cfg, addr, tc.args...)
			for _, path := range []string{"/healthz", "/version"} {
				if st, body := getJSON(t, "http://"+addr+path); st != 200 || body["test_mode"] != true {
					t.Errorf("%s: %d %v, want 200 with test_mode true", path, st, body)
				}
			}
			if st, body := getJSON(t, "http://"+addr+"/api/v1/me"); st != 200 {
				t.Errorf("/api/v1/me in test mode: %d %v, want 200", st, body)
			}
			if log := stop(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, "TEST MODE: SIGN-IN IS OFF") {
				t.Errorf("no loud start-up warning in the log:\n%s", log)
			}
		})
	}
}

// Guardrail 1: the configuration file cannot switch it on. The file is
// refused as a whole and nothing starts.
func TestServeRefusesTestModeInConfigFile(t *testing.T) {
	t.Setenv(testmode.EnvEnable, "")
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	b, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, append(b, "test_mode: true\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := cli(t, "", "-config", cfg, "serve")
	if code == 0 || !strings.Contains(errOut, "test_mode") {
		t.Errorf("serve with test_mode in the config file: exit %d, %q; want a refusal naming the key", code, errOut)
	}
}

// A mistyped value neither enables nor silently ignores the switch.
func TestServeRefusesInvalidTestModeValue(t *testing.T) {
	t.Setenv(testmode.EnvEnable, "yes")
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	code, _, errOut := cli(t, "", "-config", cfg, "serve")
	if code == 0 || !strings.Contains(errOut, testmode.EnvEnable) {
		t.Errorf("serve with %s=yes: exit %d, %q; want a refusal", testmode.EnvEnable, code, errOut)
	}
}

// Guardrail 3: doctor warns when test mode is on and says nothing otherwise.
func TestDoctorTestModeWarning(t *testing.T) {
	skipRoot(t)
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	t.Setenv(testmode.EnvEnable, "")
	if code, out, e := cli(t, "", "-config", cfg, "doctor"); code != 0 || strings.Contains(out, "TEST MODE") {
		t.Errorf("doctor without test mode: exit %d, output:\n%s%s", code, out, e)
	}
	for name, args := range map[string][]string{"flag": {"-config", cfg, "doctor", "--test-mode"}, "env": nil} {
		t.Run(name, func(t *testing.T) {
			if args == nil {
				t.Setenv(testmode.EnvEnable, "1")
				args = []string{"-config", cfg, "doctor"}
			}
			code, out, e := cli(t, "", args...)
			if code != 0 || !strings.Contains(out, "WARNING: "+testmode.Warning) || strings.Contains(out, "No warnings.") {
				t.Errorf("doctor in test mode: exit %d, output:\n%s%s", code, out, e)
			}
		})
	}
}

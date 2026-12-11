package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// serveOutcome starts serve --test-mode and reports whether it exited by
// itself (refused) and what it wrote to stderr. A server that starts is
// stopped again.
func serveOutcome(t *testing.T, cfg, addr string) (exited bool, errOut string) {
	t.Helper()
	done := make(chan int, 1)
	var errb bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		done <- run(ctx, []string{"-config", cfg, "serve", "--test-mode"}, strings.NewReader(""), &bytes.Buffer{}, &errb)
	}()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			return true, errb.String()
		default:
		}
		if resp, err := http.Get("http://" + addr + "/healthz"); err == nil {
			resp.Body.Close()
			cancel()
			<-done
			return false, errb.String()
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("serve neither started nor exited")
	return false, ""
}

// A-TESTMODE: test mode turns off sign-in, so it must not start on a
// database that belongs to a real instance.
func TestServeRefusesTestModeOnADatabaseWithUsers(t *testing.T) {
	t.Setenv("APPROK_TEST_MODE_ALLOW_EXISTING", "")
	addr := freePort(t)
	cfg, _ := writeConfig(t, addr)
	if code, _, e := cli(t, "a long enough password\n", "-config", cfg, "user", "add", "root", "admin"); code != 0 {
		t.Fatal(code, e)
	}
	exited, errOut := serveOutcome(t, cfg, addr)
	if !exited || !strings.Contains(errOut, "test mode refused") || !strings.Contains(errOut, "users other than the test account") {
		t.Fatalf("serve --test-mode on a database with a user: exited %v, stderr %q; want a refusal", exited, errOut)
	}
}

func TestServeRefusesTestModeWithAPublicBaseURL(t *testing.T) {
	t.Setenv("APPROK_TEST_MODE_ALLOW_EXISTING", "")
	addr := freePort(t)
	cfg, _ := writeConfig(t, addr)
	b, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, []byte("server:\n  base_url: \"https://approk.example\"\n"+string(b)[len("server:\n"):]), 0o600); err != nil {
		t.Fatal(err)
	}
	exited, errOut := serveOutcome(t, cfg, addr)
	if !exited || !strings.Contains(errOut, "base_url is not a loopback address") {
		t.Fatalf("serve --test-mode with a public base_url: exited %v, stderr %q; want a refusal", exited, errOut)
	}
}

// The override lets a test instance that needs it start anyway.
func TestTestModeOverrideStartsOnADatabaseWithUsers(t *testing.T) {
	t.Setenv("APPROK_TEST_MODE_ALLOW_EXISTING", "1")
	addr := freePort(t)
	cfg, _ := writeConfig(t, addr)
	if code, _, e := cli(t, "a long enough password\n", "-config", cfg, "user", "add", "root", "admin"); code != 0 {
		t.Fatal(code, e)
	}
	stop := serveFor(t, cfg, addr, "--test-mode")
	if st, body := getJSON(t, "http://"+addr+"/healthz"); st != 200 || body["test_mode"] != true {
		t.Errorf("healthz with the override: %d %v", st, body)
	}
	stop()
}

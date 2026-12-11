package main

import (
	"os"
	"strings"
	"testing"
)

// N-7: setting a callback URL for a client with a bearer token warns at once
// when the URL is a plain http target that is not local, not only at the
// first delivery.
func TestClientCallbackWarnsAboutABearerOverPlainHTTP(t *testing.T) {
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPROK_TEST_BEARER_WARN", "tok_0123456789abcdef")
	b = append(b, []byte("callbacks:\n  clients:\n    bot: { bearer_token_env: APPROK_TEST_BEARER_WARN }\n")...)
	if err := os.WriteFile(cfg, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPROK_SECRET_KEY", "k")
	if code, _, e := cli(t, "", "-config", cfg, "client", "add", "bot"); code != 0 {
		t.Fatal(code, e)
	}
	for url, want := range map[string]bool{
		"http://192.168.0.5:8080/hook": true,
		"https://hooks.example/a":      false,
		"http://127.0.0.1:9/hook":      false,
		"http://localhost/hook":        false,
	} {
		code, out, e := cli(t, "", "-config", cfg, "client", "callback", "bot", url)
		if code != 0 {
			t.Fatalf("%s: exit %d, stderr %q", url, code, e)
		}
		if got := strings.Contains(e, "warning: callback bearer token is sent over plain http"); got != want {
			t.Errorf("callback %s: warning shown = %v, want %v (stderr %q)", url, got, want, e)
		}
		if strings.Contains(e+out, "tok_0123456789abcdef") {
			t.Errorf("callback %s: the token is in the output", url)
		}
	}
}

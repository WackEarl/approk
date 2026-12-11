package main

import (
	"strings"
	"testing"
)

// `approk client list` shows the callback URL of each client as its last
// column, and "-" for a client without one.
func TestClientListShowsTheCallbackURL(t *testing.T) {
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	t.Setenv("APPROK_SECRET_KEY", "k")
	for _, name := range []string{"with-callback", "plain"} {
		if code, _, e := cli(t, "", "-config", cfg, "client", "add", name); code != 0 {
			t.Fatal(code, e)
		}
	}
	if code, _, e := cli(t, "", "-config", cfg, "client", "callback", "with-callback", "https://hooks.example/approk"); code != 0 {
		t.Fatal(code, e)
	}
	code, out, e := cli(t, "", "-config", cfg, "client", "list")
	if code != 0 {
		t.Fatal(code, e)
	}
	want := map[string]string{"with-callback": "https://hooks.example/approk", "plain": "-"}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != len(want) {
		t.Fatalf("got %d lines:\n%s", len(lines), out)
	}
	for _, line := range lines {
		cols := strings.Split(line, "\t")
		if len(cols) != 6 {
			t.Errorf("line %q has %d columns, want 6 (id, name, token prefix, state, rights, callback URL)", line, len(cols))
			continue
		}
		if w, ok := want[cols[1]]; !ok || cols[5] != w {
			t.Errorf("client %q: callback column %q, want %q", cols[1], cols[5], w)
		}
	}
}

// After `approk client callback <client> -` the list shows "-" again.
func TestClientListShowsADashAfterTheCallbackIsRemoved(t *testing.T) {
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	t.Setenv("APPROK_SECRET_KEY", "k")
	if code, _, e := cli(t, "", "-config", cfg, "client", "add", "bot"); code != 0 {
		t.Fatal(code, e)
	}
	if code, _, e := cli(t, "", "-config", cfg, "client", "callback", "bot", "https://hooks.example/a"); code != 0 {
		t.Fatal(code, e)
	}
	if code, _, e := cli(t, "", "-config", cfg, "client", "callback", "bot", "-"); code != 0 {
		t.Fatal(code, e)
	}
	_, out, _ := cli(t, "", "-config", cfg, "client", "list")
	cols := strings.Split(strings.TrimRight(out, "\n"), "\t")
	if len(cols) != 6 || cols[5] != "-" {
		t.Fatalf("list output %q, want six columns ending in \"-\"", out)
	}
}

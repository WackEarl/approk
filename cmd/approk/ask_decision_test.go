package main

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
)

// `approk client add --ask-decision` sets the right and `client list` shows
// it; a client without the flag does not have it.
func TestClientAddAskDecision(t *testing.T) {
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	t.Setenv("APPROK_SECRET_KEY", "k")
	if code, _, e := cli(t, "", "-config", cfg, "client", "add", "asker", "--ask-decision"); code != 0 {
		t.Fatal(code, e)
	}
	if code, _, e := cli(t, "", "-config", cfg, "client", "add", "plain", "--ask-decision=false"); code != 0 {
		t.Fatal(code, e)
	}
	code, out, e := cli(t, "", "-config", cfg, "client", "list")
	if code != 0 {
		t.Fatal(code, e)
	}
	for line := range strings.SplitSeq(strings.TrimRight(out, "\n"), "\n") {
		cols := strings.Split(line, "\t")
		if got, want := strings.Contains(cols[4], "ask_decision"), cols[1] == "asker"; got != want {
			t.Errorf("client %s: rights %q, ask_decision shown = %v", cols[1], cols[4], got)
		}
	}
	if _, help, _ := cli(t, "", "client", "add", "--help"); !strings.Contains(help, "--ask-decision") {
		t.Errorf("client add --help = %q, want --ask-decision", help)
	}
}

// ask_decision: true in the provision block gives the client the right.
func TestProvisionAskDecision(t *testing.T) {
	c, err := config.Parse([]byte("provision:\n  clients:\n    bot:\n      token_file: /tmp/t\n      ask_decision: true\n    other:\n      token_file: /tmp/u\n"))
	if err != nil {
		t.Fatal(err)
	}
	opts := provisionOptions(c, executor.SandboxOptions{}, func(string) string { return "" })
	got := map[string]bool{}
	for _, cl := range opts.Clients {
		got[cl.Name] = cl.Permissions.AskDecision
	}
	if !got["bot"] || !got["other"] || len(got) != 2 { // a missing key is on (#548)
		t.Errorf("ask_decision by client = %v", got)
	}
}

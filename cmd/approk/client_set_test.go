package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

func clientLine(t *testing.T, cfg, name string) []string {
	t.Helper()
	code, out, e := cli(t, "", "-config", cfg, "client", "list")
	if code != 0 {
		t.Fatal(code, e)
	}
	for line := range strings.SplitSeq(strings.TrimRight(out, "\n"), "\n") {
		if cols := strings.Split(line, "\t"); len(cols) > 4 && cols[1] == name {
			return cols
		}
	}
	t.Fatalf("no client %s in\n%s", name, out)
	return nil
}

func cliAudit(t *testing.T, dir string) []store.AuditEntry {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(dir, "data", "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	es, err := st.SearchAudit(t.Context(), store.AuditFilter{Event: admin.RightsEvent, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return es
}

func TestClientSet(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	t.Setenv("APPROK_SECRET_KEY", "k")
	code, _, e := cli(t, "", "-config", cfg, "client", "add", "b1", "--actions", "x", "--cancel")
	if code != 0 {
		t.Fatal(code, e)
	}
	before := clientLine(t, cfg, "b1")
	if !strings.Contains(before[4], "ask_decision") {
		t.Fatalf("a new client has ask_decision by default: %q", before[4])
	}

	// switch ask_decision off: one line with the new rights, exit 0, same token prefix
	code, out, e := cli(t, "", "-config", cfg, "client", "set", "b1", "--ask-decision=false")
	if code != 0 || !strings.HasPrefix(out, "b1\t") || strings.Contains(out, "ask_decision") || !strings.Contains(out, "cancel") || strings.Count(out, "\n") != 1 {
		t.Fatalf("set: %d %q %s", code, out, e)
	}
	after := clientLine(t, cfg, "b1")
	if after[2] != before[2] || after[0] != before[0] || after[3] != before[3] || strings.Contains(after[4], "ask_decision") {
		t.Errorf("list before %q, after %q: the token prefix and id must stay", before, after)
	}
	if len(cliAudit(t, dir)) != 1 {
		t.Fatalf("audit %+v", cliAudit(t, dir))
	}
	if a := cliAudit(t, dir)[0]; a.Actor != "cli" || a.Details != "client=b1 -ask_decision" {
		t.Errorf("audit %+v", a)
	}

	// the same again: unchanged, no audit entry
	code, out, _ = cli(t, "", "-config", cfg, "client", "set", "b1", "--ask-decision=false")
	if code != 0 || !strings.Contains(out, "unchanged") || len(cliAudit(t, dir)) != 1 {
		t.Errorf("second set: %d %q, %d audit entries", code, out, len(cliAudit(t, dir)))
	}

	// only the patterns that are named change
	if code, out, e = cli(t, "", "-config", cfg, "client", "set", "b1", "--add-actions", "y", "--remove-actions", "x"); code != 0 {
		t.Fatal(code, out, e)
	}
	if line := clientLine(t, cfg, "b1")[4]; !strings.HasPrefix(line, "actions=y ") || !strings.Contains(line, "cancel") {
		t.Errorf("rights after add/remove: %q", line)
	}
	// --actions replaces, empty clears
	cli(t, "", "-config", cfg, "client", "set", "b1", "--actions", "p,q", "--submit-adhoc")
	if line := clientLine(t, cfg, "b1")[4]; !strings.HasPrefix(line, "actions=p,q ") || !strings.Contains(line, "submit_adhoc") {
		t.Errorf("rights after --actions: %q", line)
	}
	cli(t, "", "-config", cfg, "client", "set", "b1", "--actions", "")
	if line := clientLine(t, cfg, "b1")[4]; !strings.HasPrefix(line, "actions= ") {
		t.Errorf("rights after --actions '': %q", line)
	}

	// errors: no flag is a usage error (2); unknown or revoked client 1; bad list 1
	if code, _, _ := cli(t, "", "-config", cfg, "client", "set", "b1"); code != 2 {
		t.Errorf("no flag: exit %d, want 2", code)
	}
	if code, _, _ := cli(t, "", "-config", cfg, "client", "set"); code != 2 {
		t.Errorf("no client: exit %d, want 2", code)
	}
	if code, _, e := cli(t, "", "-config", cfg, "client", "set", "nobody", "--cancel"); code != 1 || !strings.Contains(e, "nobody") {
		t.Errorf("unknown client: exit %d %q, want 1 and a message", code, e)
	}
	if code, _, e := cli(t, "", "-config", cfg, "client", "set", "b1", "--add-actions", "y,y"); code != 1 || e == "" {
		t.Errorf("duplicate pattern: exit %d %q, want 1", code, e)
	}
	if code, _, _ := cli(t, "", "-config", cfg, "client", "set", "b1", "--nonsense"); code != 2 {
		t.Errorf("unknown flag: exit %d, want 2", code)
	}
	before = clientLine(t, cfg, "b1")
	cli(t, "", "-config", cfg, "client", "revoke", "b1")
	if code, _, e := cli(t, "", "-config", cfg, "client", "set", "b1", "--review"); code != 1 || !strings.Contains(e, "revoked") {
		t.Errorf("revoked client: exit %d %q, want 1 and a message", code, e)
	}
	if line := clientLine(t, cfg, "b1")[4]; line != before[4] {
		t.Errorf("the rights of a revoked client changed: %q, was %q", line, before[4])
	}

	// help
	if _, help, _ := cli(t, "", "client", "--help"); !strings.Contains(help, "client set") || !strings.Contains(help, "--remove-actions") {
		t.Errorf("client --help lacks client set: %q", help)
	}
}

// ask_decision is on for a new client unless --ask-decision=false.
func TestAskDecisionDefaultCLI(t *testing.T) {
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	t.Setenv("APPROK_SECRET_KEY", "k")
	for _, args := range [][]string{{"b1", "--actions", "x"}, {"b2", "--ask-decision=false"}, {"b3", "--ask-decision"}} {
		if code, _, e := cli(t, "", append([]string{"-config", cfg, "client", "add"}, args...)...); code != 0 {
			t.Fatal(code, e)
		}
	}
	for name, want := range map[string]bool{"b1": true, "b2": false, "b3": true} {
		if got := strings.Contains(clientLine(t, cfg, name)[4], "ask_decision"); got != want {
			t.Errorf("client %s: ask_decision shown = %v, want %v", name, got, want)
		}
	}
}

// provision: ask_decision is on unless the file says false.
func TestAskDecisionDefaultProvision(t *testing.T) {
	c, err := config.Parse([]byte("provision:\n  clients:\n    plain:\n      token_file: /tmp/t\n    off:\n      token_file: /tmp/u\n      ask_decision: false\n    on:\n      token_file: /tmp/v\n      ask_decision: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	opts := provisionOptions(c, executor.SandboxOptions{}, func(string) string { return "" })
	got := map[string]bool{}
	for _, cl := range opts.Clients {
		got[cl.Name] = cl.Permissions.AskDecision
	}
	if want := map[string]bool{"plain": true, "off": false, "on": true}; len(got) != 3 || got["plain"] != want["plain"] || got["off"] != want["off"] || got["on"] != want["on"] {
		t.Errorf("ask_decision by client = %v, want %v", got, want)
	}
}

// provision.reconcile_permissions reaches the options; validate takes a
// boolean and refuses anything else with the name of the setting.
func TestProvisionReconcileOption(t *testing.T) {
	for in, want := range map[string]bool{"": false, "provision:\n  reconcile_permissions: false\n": false, "provision:\n  reconcile_permissions: true\n": true} {
		c, err := config.Parse([]byte(in))
		if err != nil {
			t.Fatal(in, err)
		}
		if got := provisionOptions(c, executor.SandboxOptions{}, func(string) string { return "" }).ReconcilePermissions; got != want {
			t.Errorf("%q: ReconcilePermissions = %v, want %v", in, got, want)
		}
	}
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("provision:\n  reconcile_permissions: true\n")
	f.Close()
	if code, out, e := cli(t, "", "-config", cfg, "validate"); code != 0 || strings.Contains(out, "FAIL") {
		t.Errorf("validate with the option: %d %s %s", code, out, e)
	}
	bad, _ := writeConfig(t, "127.0.0.1:0")
	f, _ = os.OpenFile(bad, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("provision:\n  reconcile_permissions: maybe\n")
	f.Close()
	code, out, e := cli(t, "", "-config", bad, "validate")
	if code == 0 || !strings.Contains(out+e, "maybe") {
		t.Errorf("validate with a bad value: %d %q %q, want a failure that names the bad value", code, out, e)
	}
}

// read_all_decisions is off unless it is asked for: client add, client set,
// client list and provision.
func TestClientReadAllDecisions(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	t.Setenv("APPROK_SECRET_KEY", "k")
	for _, args := range [][]string{{"plain"}, {"reader", "--read-all-decisions"}} {
		if code, _, e := cli(t, "", append([]string{"-config", cfg, "client", "add"}, args...)...); code != 0 {
			t.Fatal(code, e)
		}
	}
	has := func(name string) bool { return strings.Contains(clientLine(t, cfg, name)[4], "read_all_decisions") }
	if has("plain") || !has("reader") {
		t.Errorf("client add: plain %v, reader %v", has("plain"), has("reader"))
	}
	for _, on := range []bool{true, false} {
		if code, _, e := cli(t, "", "-config", cfg, "client", "set", "plain", fmt.Sprintf("--read-all-decisions=%v", on)); code != 0 || has("plain") != on {
			t.Errorf("client set %v: %d %s, shown %v", on, code, e, has("plain"))
		}
	}
	if es := cliAudit(t, dir); len(es) != 2 || es[1].Details != "client=plain +read_all_decisions" || es[0].Details != "client=plain -read_all_decisions" {
		t.Errorf("audit %+v", es)
	}
	if _, help, _ := cli(t, "", "client", "--help"); !strings.Contains(help, "--read-all-decisions") {
		t.Error("the help lacks --read-all-decisions")
	}

	c, err := config.Parse([]byte("provision:\n  clients:\n    a: {token_file: /tmp/a}\n    b: {token_file: /tmp/b, read_all_decisions: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, cl := range provisionOptions(c, executor.SandboxOptions{}, func(string) string { return "" }).Clients {
		if cl.Permissions.ReadAllDecisions != (cl.Name == "b") {
			t.Errorf("provision %s: %+v", cl.Name, cl.Permissions)
		}
	}
}

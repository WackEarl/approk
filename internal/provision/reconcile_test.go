package provision

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

func (e *env) rightsEntries() []store.AuditEntry {
	e.t.Helper()
	es, err := e.st.SearchAudit(e.t.Context(), store.AuditFilter{Event: admin.RightsEvent, Limit: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	return es
}

func (e *env) rightsOf(name string) store.Permissions {
	e.t.Helper()
	c, err := admin.FindClient(e.t.Context(), e.st, name)
	if err != nil {
		e.t.Fatal(err)
	}
	return c.Permissions
}

var (
	rightsA = store.Permissions{Actions: []string{"x", "y"}, Cancel: true, AskDecision: true}
	rightsB = store.Permissions{Actions: []string{"y", "z"}, Review: true}
)

// tokenFile (re)writes the token file of the test client.
func (e *env) tokenFile(token string) string {
	e.t.Helper()
	_ = os.Remove(filepath.Join(e.dir, "bot.token"))
	return e.file("bot.token", token+"\n")
}

func (e *env) clientOpts(token string, p store.Permissions, reconcile bool) Options {
	return Options{Clients: []Client{{Name: "bot", TokenFile: e.tokenFile(token), Permissions: p}}, ReconcilePermissions: reconcile}
}

// Without the option an existing client is left as it is; a difference is
// logged (names of rights only), no audit entry is written.
func TestProvisionReconcileOffLeavesRights(t *testing.T) {
	e := newEnv(t)
	if err := e.run(e.clientOpts(tokenA, rightsA, false)); err != nil {
		t.Fatal(err)
	}
	e.log.Reset()
	if err := e.run(e.clientOpts(tokenA, rightsB, false)); err != nil {
		t.Fatal(err)
	}
	if got := e.rightsOf("bot"); !reflect.DeepEqual(got, rightsA) {
		t.Errorf("rights now %+v, want unchanged %+v", got, rightsA)
	}
	if len(e.rightsEntries()) != 0 {
		t.Errorf("audit: %+v", e.rightsEntries())
	}
	log := e.log.String()
	if !strings.Contains(log, "rights differ") || !strings.Contains(log, "+review") || !strings.Contains(log, "-cancel") {
		t.Errorf("no log line about the difference:\n%s", log)
	}
	for _, secret := range []string{tokenA, "00112233445566778899aabbccddeeff"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds a secret: %s", log)
		}
	}

	// the same rights: no difference to report
	e.log.Reset()
	if err := e.run(e.clientOpts(tokenA, rightsA, false)); err != nil || strings.Contains(e.log.String(), "rights differ") {
		t.Errorf("same rights: %v\n%s", err, e.log.String())
	}
}

// With the option the rights are set to those of the file, one audit entry
// with the actor provision; a second start writes nothing.
func TestProvisionReconcileSetsRights(t *testing.T) {
	e := newEnv(t)
	if err := e.run(e.clientOpts(tokenA, rightsA, true)); err != nil {
		t.Fatal(err)
	}
	if len(e.rightsEntries()) != 0 {
		t.Fatalf("creating the client wrote a rights entry: %+v", e.rightsEntries())
	}
	before, _ := admin.FindClient(t.Context(), e.st, "bot")

	if err := e.run(e.clientOpts(tokenA, rightsB, true)); err != nil {
		t.Fatal(err)
	}
	if got := e.rightsOf("bot"); !reflect.DeepEqual(got, rightsB) {
		t.Errorf("rights now %+v, want %+v (a right that is taken away goes, the actions are replaced)", got, rightsB)
	}
	es := e.rightsEntries()
	want := "client=bot -ask_decision -cancel +review actions+=z actions-=x"
	if len(es) != 1 || es[0].Actor != Actor || es[0].Details != want {
		t.Fatalf("audit %+v, want one entry of %q with details %q", es, Actor, want)
	}
	after, _ := admin.FindClient(t.Context(), e.st, "bot")
	if after.TokenHash != before.TokenHash || after.TokenPrefix != before.TokenPrefix || after.ID != before.ID {
		t.Error("the token changed")
	}

	// second start: nothing to do, nothing written
	if err := e.run(e.clientOpts(tokenA, rightsB, true)); err != nil || len(e.rightsEntries()) != 1 {
		t.Errorf("second start: %v, %d entries", err, len(e.rightsEntries()))
	}
}

// A token that is not the one of the file, or a revoked client: untouched.
func TestProvisionReconcileLeavesOtherClients(t *testing.T) {
	e := newEnv(t)
	if err := e.run(e.clientOpts(tokenA, rightsA, true)); err != nil {
		t.Fatal(err)
	}
	e.log.Reset()
	// another token under the same prefix: the file does not belong to this client
	if err := e.run(e.clientOpts(tokenAlt, rightsB, true)); err != nil {
		t.Fatal(err)
	}
	if got := e.rightsOf("bot"); !reflect.DeepEqual(got, rightsA) || len(e.rightsEntries()) != 0 {
		t.Errorf("token mismatch: rights %+v, audit %+v", got, e.rightsEntries())
	}
	if !strings.Contains(e.log.String(), "another token") {
		t.Errorf("no warning:\n%s", e.log.String())
	}

	c, _ := admin.FindClient(t.Context(), e.st, "bot")
	if err := admin.RevokeClient(t.Context(), e.st, "test", c.ID); err != nil {
		t.Fatal(err)
	}
	e.log.Reset()
	if err := e.run(e.clientOpts(tokenA, rightsB, true)); err != nil {
		t.Fatal(err)
	}
	if got := e.rightsOf("bot"); !reflect.DeepEqual(got, rightsA) || len(e.rightsEntries()) != 0 {
		t.Errorf("revoked: rights %+v, audit %+v", got, e.rightsEntries())
	}
	if !strings.Contains(e.log.String(), "revoked") {
		t.Errorf("no log line about the revoked client:\n%s", e.log.String())
	}
}

// The file gives read_all_decisions and takes it away again.
func TestProvisionReconcileReadAllDecisions(t *testing.T) {
	e := newEnv(t)
	with := rightsA
	with.ReadAllDecisions = true
	for i, p := range []store.Permissions{rightsA, with, rightsA} {
		if err := e.run(e.clientOpts(tokenA, p, true)); err != nil {
			t.Fatal(err)
		}
		if got := e.rightsOf("bot"); !reflect.DeepEqual(got, p) {
			t.Errorf("start %d: rights %+v, want %+v", i+1, got, p)
		}
	}
	es := e.rightsEntries()
	if len(es) != 2 || es[1].Details != "client=bot +read_all_decisions" || es[0].Details != "client=bot -read_all_decisions" {
		t.Errorf("audit %+v", es)
	}
}

func spaced() store.Permissions { return store.Permissions{Actions: []string{"a "}} }

func TestProvisionTrimReconcile(t *testing.T) {
	e := newEnv(t)
	p := spaced()
	for start := 1; start <= 2; start++ {
		if err := e.run(e.clientOpts(tokenA, p, true)); err != nil {
			t.Fatal(err)
		}
		if got := e.rightsOf("bot").Actions; !reflect.DeepEqual(got, []string{"a"}) {
			t.Errorf("start %d: actions %q", start, got)
		}
		if es := e.rightsEntries(); len(es) != 0 {
			t.Errorf("start %d: audit %+v", start, es)
		}
	}
	if p.Actions[0] != "a " {
		t.Errorf("the list of the caller changed: %q", p.Actions)
	}
}

func TestProvisionTrimReconcileOff(t *testing.T) {
	e := newEnv(t)
	if err := e.run(e.clientOpts(tokenA, spaced(), false)); err != nil {
		t.Fatal(err)
	}
	e.log.Reset()
	if err := e.run(e.clientOpts(tokenA, spaced(), false)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.log.String(), "rights differ") {
		t.Errorf("second start:\n%s", e.log.String())
	}
}

// A repeated action is refused before anything is created.
func TestProvisionTrimDuplicate(t *testing.T) {
	e := newEnv(t)
	opts := e.clientOpts(tokenA, store.Permissions{Actions: []string{"a", "a "}}, false)
	opts.Users = []User{{Name: "tester", Role: "approver", SecretFile: e.file("tester", "correct-horse-battery\n")}}
	err := e.run(opts)
	if err == nil || !strings.Contains(err.Error(), "provision.clients.bot: ") || !strings.Contains(err.Error(), "listed twice") {
		t.Fatalf("err = %v", err)
	}
	if us := e.users(); len(us) != 0 {
		t.Errorf("users created: %v", us)
	}
	if cs, err := e.st.Clients(t.Context()); err != nil || len(cs) != 0 {
		t.Errorf("clients created: %d, %v", len(cs), err)
	}
}

// A client stored with the spaces is corrected once.
func TestProvisionTrimStored(t *testing.T) {
	e := newEnv(t)
	prefix, hash, err := auth.ParseToken(tokenA)
	if err != nil {
		t.Fatal(err)
	}
	old := &store.Client{ID: "01OLD", Name: "bot", TokenPrefix: prefix, TokenHash: hash, Permissions: spaced()}
	if err := e.st.CreateClient(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	for start := 1; start <= 2; start++ {
		if err := e.run(e.clientOpts(tokenA, spaced(), true)); err != nil {
			t.Fatal(err)
		}
		if got := e.rightsOf("bot").Actions; !reflect.DeepEqual(got, []string{"a"}) {
			t.Errorf("start %d: actions %q", start, got)
		}
		if es := e.rightsEntries(); len(es) != 1 {
			t.Errorf("start %d: %d audit entries, want 1", start, len(es))
		}
	}
}

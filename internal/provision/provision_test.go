package provision

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

const (
	adminPW  = "initial admin password"
	otherPW  = "a different password!"
	tokenA   = "apk_0a1b2c3d_00112233445566778899aabbccddeeff0011223344556677"
	tokenB   = "apk_4e5f6a7b_ffeeddccbbaa99887766554433221100ffeeddccbbaa9988"
	tokenAlt = "apk_0a1b2c3d_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type env struct {
	t   *testing.T
	st  *store.Store
	log bytes.Buffer
	dir string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &env{t: t, st: st, dir: t.TempDir()}
}

// file writes a private secret file.
func (e *env) file(name, content string) string {
	e.t.Helper()
	p := filepath.Join(e.dir, name)
	if err := os.WriteFile(p, []byte(content), 0o400); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) run(opts Options) error {
	e.t.Helper()
	return Run(e.t.Context(), slog.New(slog.NewTextHandler(&e.log, nil)), e.st, opts)
}

// takenPrefix makes a client whose token prefix is the one of tokenAlt.
func (e *env) takenPrefix() {
	e.t.Helper()
	// Find a stored client with the prefix by creating clients until the
	// random prefix is irrelevant: the store is told the prefix directly.
	c := &store.Client{ID: "01TAKEN", Name: "taken", TokenPrefix: "0a1b2c3d", TokenHash: "h"}
	if err := e.st.CreateClient(e.t.Context(), c); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) users() []string {
	e.t.Helper()
	us, err := e.st.Users(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, u := range us {
		out = append(out, u.Username)
	}
	return out
}

func (e *env) clients() []string {
	e.t.Helper()
	cs, err := e.st.Clients(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func TestBootstrapFromFile(t *testing.T) {
	e := newEnv(t)
	opts := Options{Bootstrap: Bootstrap{User: "root", PasswordFile: e.file("pw", adminPW+"\n")}}
	if err := e.run(opts); err != nil {
		t.Fatal(err)
	}
	u, err := e.st.UserByName(t.Context(), "root")
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != auth.RoleAdmin || !auth.CheckPassword(u.PasswordHash, adminPW) {
		t.Errorf("role %q, password does not match the file", u.Role)
	}
	if !strings.Contains(e.log.String(), "bootstrap admin created") {
		t.Errorf("log: %s", e.log.String())
	}
}

// The bootstrap only runs while there are no users: what the operator set
// afterwards is never overwritten, and a file that is gone does not matter.
func TestBootstrapOnlyWhenThereAreNoUsers(t *testing.T) {
	e := newEnv(t)
	if _, err := admin.CreateUser(t.Context(), e.st, "t", "existing", otherPW, auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	opts := Options{Bootstrap: Bootstrap{User: "root", PasswordFile: filepath.Join(e.dir, "gone")}}
	if err := e.run(opts); err != nil {
		t.Fatalf("a missing bootstrap file stopped a start that has users: %v", err)
	}
	if got := e.users(); len(got) != 1 || got[0] != "existing" {
		t.Errorf("users = %v", got)
	}
}

func TestBootstrapPasswordWinsOnlyIfNoAdminExists(t *testing.T) {
	e := newEnv(t)
	opts := Options{Bootstrap: Bootstrap{User: "root", PasswordFile: e.file("pw", adminPW)}}
	if err := e.run(opts); err != nil {
		t.Fatal(err)
	}
	// The operator changes the password, then the container restarts.
	if err := admin.ResetPassword(t.Context(), e.st, "t", "root", otherPW); err != nil {
		t.Fatal(err)
	}
	if err := e.run(opts); err != nil {
		t.Fatal(err)
	}
	u, _ := e.st.UserByName(t.Context(), "root")
	if !auth.CheckPassword(u.PasswordHash, otherPW) || auth.CheckPassword(u.PasswordHash, adminPW) {
		t.Error("a restart set the password back to the one in the file")
	}
}

func TestBootstrapLegacyEnvPasswordStillWorksAndWarns(t *testing.T) {
	e := newEnv(t)
	if err := e.run(Options{Bootstrap: Bootstrap{User: "root", Password: adminPW}}); err != nil {
		t.Fatal(err)
	}
	u, err := e.st.UserByName(t.Context(), "root")
	if err != nil || !auth.CheckPassword(u.PasswordHash, adminPW) {
		t.Fatalf("%v", err)
	}
	log := e.log.String()
	if !strings.Contains(log, "level=WARN") || !strings.Contains(log, "APPROK_BOOTSTRAP_PASSWORD holds the password in the environment") {
		t.Errorf("no warning about the plain variable: %s", log)
	}
	if strings.Contains(log, adminPW) {
		t.Error("the log has the password")
	}
}

func TestBootstrapRefusals(t *testing.T) {
	tests := []struct {
		name string
		mk   func(e *env) Bootstrap
		want string
	}{
		{"short password", func(e *env) Bootstrap { return Bootstrap{User: "root", PasswordFile: e.file("pw", "short")} }, "at least"},
		{"empty file", func(e *env) Bootstrap { return Bootstrap{User: "root", PasswordFile: e.file("pw", "\n")} }, "empty"},
		{"two lines", func(e *env) Bootstrap { return Bootstrap{User: "root", PasswordFile: e.file("pw", adminPW+"\nmore\n")} }, "one line"},
		{"missing file", func(e *env) Bootstrap { return Bootstrap{User: "root", PasswordFile: filepath.Join(e.dir, "gone")} }, "no such file"},
		{"bad user name", func(e *env) Bootstrap { return Bootstrap{User: "ro ot", PasswordFile: e.file("pw", adminPW)} }, "APPROK_BOOTSTRAP_USER"},
		{"short plain password", func(*env) Bootstrap { return Bootstrap{User: "root", Password: "short"} }, "at least"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			err := e.run(Options{Bootstrap: tc.mk(e)})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want one with %q", err, tc.want)
			}
			if got := e.users(); len(got) != 0 {
				t.Errorf("created %v although the start is refused", got)
			}
		})
	}
}

func TestUsersAreCreatedFromFiles(t *testing.T) {
	e := newEnv(t)
	opts := Options{Users: []User{
		{Name: "tester", Role: auth.RoleApprover, PasswordFile: e.file("tester", otherPW+"\r\n")},
		{Name: "watcher", Role: auth.RoleViewer, PasswordFile: e.file("watcher", adminPW)},
	}}
	if err := e.run(opts); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]struct{ role, pw string }{"tester": {auth.RoleApprover, otherPW}, "watcher": {auth.RoleViewer, adminPW}} {
		u, err := e.st.UserByName(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		if u.Role != want.role || !auth.CheckPassword(u.PasswordHash, want.pw) {
			t.Errorf("%s: role %q or password wrong", name, u.Role)
		}
	}
	entries, err := e.st.SearchAudit(t.Context(), store.AuditFilter{Actor: Actor})
	if err != nil || len(entries) != 2 {
		t.Errorf("audit entries by %q: %v %v", Actor, entries, err)
	}
}

// Running again changes nothing and never touches what exists.
func TestRunTwiceChangesNothing(t *testing.T) {
	e := newEnv(t)
	opts := Options{
		Bootstrap: Bootstrap{User: "root", PasswordFile: e.file("pw", adminPW)},
		Users:     []User{{Name: "tester", Role: auth.RoleViewer, PasswordFile: e.file("t", otherPW)}},
		Clients:   []Client{{Name: "callback", TokenFile: e.file("tok", tokenA), Permissions: store.Permissions{ReadAllRuns: true}}},
	}
	if err := e.run(opts); err != nil {
		t.Fatal(err)
	}
	before, _ := e.st.Clients(t.Context())
	hashes := map[string]string{}
	us, _ := e.st.Users(t.Context())
	for _, u := range us {
		hashes[u.Username] = u.PasswordHash
	}
	e.log.Reset()
	if err := e.run(opts); err != nil {
		t.Fatal(err)
	}
	after, _ := e.st.Clients(t.Context())
	if len(after) != 1 || after[0].ID != before[0].ID || after[0].TokenHash != before[0].TokenHash {
		t.Error("the client changed")
	}
	us, _ = e.st.Users(t.Context())
	if len(us) != 2 {
		t.Fatalf("users: %d", len(us))
	}
	for _, u := range us {
		if u.PasswordHash != hashes[u.Username] {
			t.Errorf("%s: password hash changed", u.Username)
		}
	}
	if strings.Contains(e.log.String(), "level=WARN") {
		t.Errorf("the second start warned about a matching setup:\n%s", e.log.String())
	}
	entries, _ := e.st.SearchAudit(t.Context(), store.AuditFilter{Actor: Actor})
	if len(entries) != 3 {
		t.Errorf("%d audit entries after two starts, want 3", len(entries))
	}
}

func TestExistingUsersAreNeverOverwritten(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	keep, err := admin.CreateUser(ctx, e.st, "t", "tester", otherPW, auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := admin.CreateUser(ctx, e.st, "t", "gone", otherPW, auth.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.DeleteUser(ctx, e.st, "t", keep.ID, gone.ID); err != nil {
		t.Fatal(err)
	}
	if err := admin.SetUserDisabled(ctx, e.st, "t", keep.ID, true); err != nil {
		t.Fatal(err)
	}
	opts := Options{Users: []User{
		{Name: "tester", Role: auth.RoleViewer, PasswordFile: e.file("a", adminPW)},
		{Name: "gone", Role: auth.RoleViewer, PasswordFile: e.file("b", adminPW)},
	}}
	if err := e.run(opts); err != nil {
		t.Fatal(err)
	}
	u, _ := e.st.UserByName(ctx, "tester")
	if u.Role != auth.RoleAdmin || !u.Disabled || !auth.CheckPassword(u.PasswordHash, otherPW) {
		t.Errorf("tester changed: role %q disabled %v", u.Role, u.Disabled)
	}
	d, _ := e.st.UserByName(ctx, "gone")
	if !d.Deleted {
		t.Error("a deleted user was brought back")
	}
	log := e.log.String()
	for _, want := range []string{"another password than its file", "was deleted; not created again"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

func TestClientsAreCreatedFromFiles(t *testing.T) {
	e := newEnv(t)
	perms := store.Permissions{Actions: []string{"deploy", "group:ops"}, SubmitAction: true, ReadAllRuns: true}
	opts := Options{Clients: []Client{
		{Name: "callback", TokenFile: e.file("a", tokenA+"\n"), Permissions: perms},
		{Name: "other", TokenFile: e.file("b", tokenB)},
	}}
	if err := e.run(opts); err != nil {
		t.Fatal(err)
	}
	c, err := e.st.ClientByPrefix(t.Context(), "0a1b2c3d")
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "callback" || !auth.TokenMatches(tokenA, c.TokenHash) {
		t.Errorf("client %q does not match its token", c.Name)
	}
	if got := c.Permissions; !got.SubmitAction || !got.ReadAllRuns || got.SubmitAdhoc || strings.Join(got.Actions, ",") != "deploy,group:ops" {
		t.Errorf("permissions %+v", got)
	}
	if got := e.clients(); len(got) != 2 {
		t.Errorf("clients %v", got)
	}
}

func TestExistingClientsAreNeverChanged(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	_, tok, err := admin.CreateClient(ctx, e.st, "t", "rotated", store.Permissions{Cancel: true})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := admin.CreateClient(ctx, e.st, "t", "revoked", store.Permissions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.RevokeClient(ctx, e.st, "t", r.ID); err != nil {
		t.Fatal(err)
	}
	opts := Options{Clients: []Client{
		{Name: "rotated", TokenFile: e.file("a", tokenA), Permissions: store.Permissions{SubmitAdhoc: true}},
		{Name: "revoked", TokenFile: e.file("b", tokenB)},
	}}
	if err := e.run(opts); err != nil {
		t.Fatal(err)
	}
	got, _ := e.st.Clients(ctx)
	for _, g := range got {
		switch g.Name {
		case "rotated":
			if !auth.TokenMatches(tok, g.TokenHash) || g.Permissions.SubmitAdhoc || !g.Permissions.Cancel {
				t.Error("an existing client was changed")
			}
		case "revoked":
			if g.RevokedAt.IsZero() {
				t.Error("a revoked client was enabled again")
			}
		}
	}
	if len(got) != 2 {
		t.Errorf("clients: %d, want 2", len(got))
	}
	log := e.log.String()
	for _, want := range []string{"another token than its file", "client is revoked; not enabled again"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

// Nothing is created when one file is unusable: all problems are listed at
// once and the database stays as it was.
func TestNothingIsCreatedWhenOneFileIsBad(t *testing.T) {
	bad := map[string]func(e *env) Options{
		"bad token": func(e *env) Options {
			return Options{Clients: []Client{{Name: "good", TokenFile: e.file("g", tokenA)}, {Name: "bad", TokenFile: e.file("b", "not-a-token")}}}
		},
		"uppercase hex token": func(e *env) Options {
			return Options{Clients: []Client{{Name: "bad", TokenFile: e.file("b", strings.ToUpper(tokenA))}}}
		},
		"same token twice": func(e *env) Options {
			return Options{Clients: []Client{{Name: "one", TokenFile: e.file("a", tokenA)}, {Name: "two", TokenFile: e.file("b", tokenA)}}}
		},
		"short user password": func(e *env) Options {
			return Options{
				Bootstrap: Bootstrap{User: "root", PasswordFile: e.file("r", adminPW)},
				Users:     []User{{Name: "tester", Role: auth.RoleViewer, PasswordFile: e.file("t", "short")}},
				Clients:   []Client{{Name: "good", TokenFile: e.file("g", tokenA)}},
			}
		},
		"missing user file": func(e *env) Options {
			return Options{
				Users:   []User{{Name: "tester", Role: auth.RoleViewer, PasswordFile: filepath.Join(e.dir, "gone")}},
				Clients: []Client{{Name: "good", TokenFile: e.file("g", tokenA)}},
			}
		},
		"prefix of another client": func(e *env) Options {
			e.takenPrefix()
			return Options{
				Users:   []User{{Name: "tester", Role: auth.RoleViewer, PasswordFile: e.file("t", adminPW)}},
				Clients: []Client{{Name: "mine", TokenFile: e.file("g", tokenAlt)}},
			}
		},
	}
	for name, mk := range bad {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			opts := mk(e)
			before := len(e.users()) + len(e.clients())
			if err := e.run(opts); err == nil {
				t.Fatal("no error")
			}
			if after := len(e.users()) + len(e.clients()); after != before {
				t.Errorf("created %d rows although the start is refused: users %v clients %v", after-before, e.users(), e.clients())
			}
		})
	}
}

func TestAllProblemsAreListed(t *testing.T) {
	e := newEnv(t)
	err := e.run(Options{
		Users:   []User{{Name: "a", Role: auth.RoleViewer, PasswordFile: e.file("a", "short")}},
		Clients: []Client{{Name: "b", TokenFile: e.file("b", "nope")}},
	})
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"provision.users.a.password_file", "provision.clients.b.token_file"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
}

func TestCheckIsAdvisoryForTheBootstrap(t *testing.T) {
	e := newEnv(t)
	warnings, problems := Check(Options{
		Bootstrap: Bootstrap{User: "root", PasswordFile: filepath.Join(e.dir, "gone")},
		Users:     []User{{Name: "a", Role: auth.RoleViewer, PasswordFile: filepath.Join(e.dir, "gone2")}},
	})
	if len(problems) != 1 || !strings.Contains(problems[0].Error(), "provision.users.a.password_file") {
		t.Errorf("problems = %v", problems)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "APPROK_BOOTSTRAP_PASSWORD_FILE") || !strings.Contains(warnings[0], "no users") {
		t.Errorf("warnings = %v", warnings)
	}
}

func TestWorldReadableFilesWarn(t *testing.T) {
	e := newEnv(t)
	p := filepath.Join(e.dir, "pw")
	if err := os.WriteFile(p, []byte(adminPW), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.run(Options{Bootstrap: Bootstrap{User: "root", PasswordFile: p}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.log.String(), "readable by every user") {
		t.Errorf("no permission warning:\n%s", e.log.String())
	}
}

func TestNoUsersWarning(t *testing.T) {
	e := newEnv(t)
	if err := e.run(Options{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.log.String(), "no users yet") {
		t.Errorf("log: %s", e.log.String())
	}
}

// No secret, no part of a token and no prefix reaches a log line, an error,
// a warning or the output of Check, in any outcome.
func TestSecretsNeverLeak(t *testing.T) {
	secrets := []string{adminPW, otherPW, tokenA, tokenB, tokenAlt, "0a1b2c3d", "4e5f6a7b", "00112233445566778899", "ffeeddccbbaa"}
	if len(tokenA) != len("apk_0a1b2c3d_")+48 || len(tokenB) != len(tokenA) || len(tokenAlt) != len(tokenA) {
		t.Fatal("test tokens have the wrong length")
	}
	scenarios := map[string]func(e *env) Options{
		"created": func(e *env) Options {
			return Options{
				Bootstrap: Bootstrap{User: "root", PasswordFile: e.file("r", adminPW)},
				Users:     []User{{Name: "t", Role: auth.RoleViewer, PasswordFile: e.file("t", otherPW)}},
				Clients:   []Client{{Name: "c", TokenFile: e.file("c", tokenA)}},
			}
		},
		"plain env password": func(*env) Options {
			return Options{Bootstrap: Bootstrap{User: "root", Password: adminPW}}
		},
		"bad contents": func(e *env) Options {
			return Options{
				Users:   []User{{Name: "t", Role: auth.RoleViewer, PasswordFile: e.file("t", otherPW[:5])}},
				Clients: []Client{{Name: "c", TokenFile: e.file("c", tokenA+"\n"+tokenB)}, {Name: "d", TokenFile: e.file("d", tokenB+"x")}},
			}
		},
		"world readable": func(e *env) Options {
			p := e.file("c", tokenA)
			if err := os.Chmod(p, 0o644); err != nil {
				e.t.Fatal(err)
			}
			return Options{Clients: []Client{{Name: "c", TokenFile: p}}}
		},
		"token of another client": func(e *env) Options {
			e.takenPrefix()
			return Options{Clients: []Client{{Name: "c", TokenFile: e.file("c", tokenAlt)}, {Name: "d", TokenFile: e.file("d", tokenAlt)}}}
		},
		"different secrets than the files": func(e *env) Options {
			ctx := e.t.Context()
			if _, err := admin.CreateUser(ctx, e.st, "t", "t", otherPW+"x", auth.RoleViewer); err != nil {
				e.t.Fatal(err)
			}
			if _, _, err := admin.CreateClient(ctx, e.st, "t", "c", store.Permissions{}); err != nil {
				e.t.Fatal(err)
			}
			return Options{
				Users:   []User{{Name: "t", Role: auth.RoleViewer, PasswordFile: e.file("t", otherPW)}},
				Clients: []Client{{Name: "c", TokenFile: e.file("c", tokenB)}},
			}
		},
	}
	for name, mk := range scenarios {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			opts := mk(e)
			var out strings.Builder
			if err := e.run(opts); err != nil {
				out.WriteString(err.Error())
			}
			warnings, problems := Check(opts)
			out.WriteString(strings.Join(warnings, "\n"))
			for _, err := range problems {
				out.WriteString(err.Error())
			}
			out.WriteString(e.log.String())
			// "different secrets" stores otherPW+"x" itself, and the
			// first password of this scenario is not a file secret.
			for _, s := range secrets {
				if strings.Contains(out.String(), s) {
					t.Errorf("output contains %q:\n%s", s, out.String())
				}
			}
			if out.Len() == 0 {
				t.Error("scenario produced no output at all")
			}
		})
	}
}

func TestErrorsNameTheSetting(t *testing.T) {
	e := newEnv(t)
	err := e.run(Options{Bootstrap: Bootstrap{User: "root", PasswordFile: e.file("pw", "short")}})
	if err == nil || !strings.Contains(err.Error(), "APPROK_BOOTSTRAP_PASSWORD_FILE") {
		t.Errorf("error does not name the setting: %v", err)
	}
}

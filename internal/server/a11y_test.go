package server

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

// TestAccessibilityAxe runs axe-core in a real browser against the main pages,
// in the light and the dark theme, and checks the skip link and the focus
// outline (internal/server/a11y/axe.mjs). It needs the npm packages of
// internal/server/a11y (npm ci) and a browser, so it is skipped without them;
// APPROK_REQUIRE_AXE=1 (CI) makes that a failure.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestAccessibilityAxe(t *testing.T) {
	dir, err := filepath.Abs("a11y")
	if err != nil {
		t.Fatal(err)
	}
	skip := func(why string) {
		t.Helper()
		if os.Getenv("APPROK_REQUIRE_AXE") == "1" {
			t.Fatal(why)
		}
		t.Skip(why + " (APPROK_REQUIRE_AXE=1 makes this mandatory)")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		skip("node not found")
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules", "@axe-core")); err != nil {
		skip("run `npm ci` in internal/server/a11y first")
	}

	// The status page with its update hint.
	rel := releaseServer(t, `{"tag_name":"v99.0.0"}`, 200)
	opts := withBuild(t, Build{Version: "v1.0.0", Commit: testCommit, Date: "2026-12-13T10:20:30Z"}, rel.URL)
	en := newEnvWith(t, opts, mixedAction(), hello(), argsAction(), cleanAction(), windowAction(time.Now().Add(30*24*time.Hour)))
	runID, apID := requestMixed(t, en)
	// The approval page with a failed review and the form to ask for another.
	addFailedReview(t, en, runID, apID)
	// An approval with an attached document and its preview.
	docApproval := requestWithDocument(t, en)
	// An approval with the one-line warnings and the folded details.
	warnApproval := requestClean(t, en)
	// It also waits for the answer of a reviewer.
	if st, _, _ := en.session("alice").form("/approvals/"+warnApproval+"/reviews", url.Values{"reviewer": {"third"}}); st != 303 {
		t.Fatalf("ask for a review: %d", st)
	}
	// An approval and a run with long script arguments, shown as a structure.
	callRun, callApproval := requestCall(t, en, map[string]any{"server": "box", "tool": "exec", "arguments": callArguments(longScript(40), "echo second")})
	_, nestedApproval := requestCall(t, en, map[string]any{"server": "approk", "tool": "call_tool", "arguments": callToolArguments(submitScriptArgs(longScript(30)))})
	// An approval with the hint about similar earlier approvals and its diff,
	// and the page of an approved ad-hoc run with the form "Save as template".
	adhoc, alice := en.bearer(en.client("adhoc", store.Permissions{SubmitAdhoc: true})), en.session("alice")
	var savedRun string
	for i, w := range []string{"alpha", "beta", "gamma"} {
		savedRun = approvedAdhoc(t, en, adhoc, alice, deploy(i+1, w))
	}
	var hint runResponse
	if st := adhoc.do("POST", "/api/v1/runs", deploy(7, "delta"), &hint); st != 201 {
		t.Fatalf("ad-hoc run for the hint: %d", st)
	}
	// With two approvals needed: a run and a storage review that one user
	// approved already (progress, the list of approvals, the note).
	en.cfg.Approvals.MinApprovals = 2
	_, twoAp := requestHello(t, en.bearer(en.client("two", store.Permissions{Actions: []string{"*"}, SubmitAction: true})))
	if st := alice.do("POST", "/api/v1/approvals/"+twoAp+"/approve", map[string]any{"comment": "Draft A, please"}, nil); st != 200 {
		t.Fatalf("first approval: %d", st)
	}
	var twoSub struct {
		ID string `json:"submission_id"`
	}
	twoDef := map[string]any{"id": "saved-two", "title": "Saved two", "parts": []any{map[string]any{
		"id": "a", "title": "a", "purpose": "p", "category": "safe", "executor": "local", "language": "bash",
		"code": "# --- a ---\necho saved", "test": map[string]any{"run": "true"}}}}
	if st := en.bearer(en.client("two-sub", store.Permissions{Actions: []string{"*"}, SubmitAction: true})).do("POST", "/api/v1/action-submissions", twoDef, &twoSub); st != 201 {
		t.Fatalf("submit: %d", st)
	}
	if st, _, _ := alice.form("/submissions/"+twoSub.ID+"/approve", url.Values{"comment": {"ok for me"}}); st != 303 {
		t.Fatalf("first approval of the review: %d", st)
	}
	// Decisions: open (with a document and a ticket), answered and expired.
	decBot := en.bearer(en.client("decider", store.Permissions{AskDecision: true}))
	openDec := webDecision(t, decBot, func(m map[string]any) {
		m["context"], m["ticket_url"] = "## Why\n\nBecause.", "https://vikunja.example/tasks/544"
	})
	answerDec := webDecision(t, decBot, nil)
	if st, _, _ := alice.form("/decisions/"+answerDec+"/answer", url.Values{"key": {"a"}, "comment": {"Go on"}}); st != 303 {
		t.Fatalf("answer a decision: %d", st)
	}
	// The same with several answers.
	multiDec := webDecision(t, decBot, multipleOf(1, 2))
	multiAnswered := webDecision(t, decBot, multipleOf(1, 2))
	if st, _, _ := alice.form("/decisions/"+multiAnswered+"/answer", url.Values{"key": {"a", "c"}}); st != 303 {
		t.Fatalf("answer a decision with two options: %d", st)
	}
	// The same with an answer that is none of the options.
	allowOther := func(m map[string]any) { m["allow_other"] = true }
	otherDec := webDecision(t, decBot, allowOther)
	otherAnswered := webDecision(t, decBot, allowOther)
	if st, _, _ := alice.form("/decisions/"+otherAnswered+"/answer", url.Values{"other": {"1"}, "comment": {"Neither, wait"}}); st != 303 {
		t.Fatalf("answer a decision with none of the options: %d", st)
	}
	expiredDec := storeDecision(t, en, "decider", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })
	// A second open decision: the first one and the answered one have a Next
	// decision button. A freely shared document is a card of the inbox.
	webDecision(t, decBot, nil)
	shareDoc(t, en.bearer(en.client("sharer", store.Permissions{ShareDocument: true})), "# New report")
	rightsBot, _ := en.clientRow("rights-bot", store.Permissions{Actions: []string{"deploy-*"}, Cancel: true, AskDecision: true})
	// A definition with files (one binary, both long enough to scroll), env and
	// parameters: a storage review and an action page.
	full := func(a *action.Action) {
		a.Files = []action.File{{Name: "helpers.sh", Content: longScript(60)}, {Name: "data.bin", ContentBase64: b64s(randomBytes(1 << 14))}}
		a.Env = map[string]string{"MODE": "fast", "NOTHING": ""}
		a.Params = []action.Param{{Name: "who", Type: "choice", Values: []string{"a", "b"}, Default: "a", Description: "Who"},
			{Name: "token", Type: "string", Secret: true, Default: "x"}, {Name: "flag", Type: "bool", Secret: true, Default: true}}
	}
	fullSub := storeVersion(t, en, "full-review", false, full)
	storeVersion(t, en, "full-action", true, full)
	pages := []string{"/submissions/" + fullSub.ID, "/actions/full-action", "/decisions", "/decisions/" + openDec, "/decisions/" + answerDec, "/decisions/" + expiredDec, "/decisions/" + multiDec, "/decisions/" + multiAnswered, "/decisions/" + otherDec, "/decisions/" + otherAnswered, "/approvals/" + twoAp, "/submissions/" + twoSub.ID, "/", "/actions", "/actions/mixed", "/actions/auto", "/approvals/" + apID, "/approvals/" + docApproval, "/approvals/" + warnApproval, "/approvals/" + approvalID(t, hint.ApprovalURL), "/runs/" + savedRun, "/runs/" + savedRun + "#template", "/approvals/" + callApproval, "/approvals/" + nestedApproval, "/runs", "/runs/" + runID, "/runs/" + callRun, "/audit", "/documents", "/account", "/admin", "/admin/clients/" + rightsBot.ID + "/edit", "/admin/clients/" + rightsBot.ID + "/rotate", "/admin/clients/" + rightsBot.ID + "/revoke", "/admin/clients/" + rightsBot.ID + "/callback", "/admin/users/" + uidOf(t, en, "alice") + "/delete", "/status", "/runs/unknown"}

	// run checks the pages as the user with the given environment
	// (APPROK_UI_USER and APPROK_UI_PASSWORD), or signed out without one.
	run := func(base string, extra []string, paths ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, node, append([]string{"axe.mjs", base}, paths...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), extra...)
		out, err := cmd.CombinedOutput()
		t.Logf("%s", out)
		if err != nil {
			t.Fatalf("accessibility check failed: %v", err)
		}
	}
	run(en.srv.URL, signInEnv("admin"), pages...)
	// The pages that need a confirmation, for an admin who uses TOTP: they have
	// a second field for the code. The scripts sign in without a code, so this
	// admin is signed in here and hands over the session cookie.
	if _, err := admin.CreateUser(t.Context(), en.st, "test", "dora", password, auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	dora := webLogin(t, en, "dora")
	freshTOTP(t, en, "dora")
	srvURL, err := url.Parse(en.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var session string
	for _, c := range dora.hc.Jar.Cookies(srvURL) {
		if c.Name == sessionCookie {
			session = c.Name + "=" + c.Value
		}
	}
	confirmPages := []string{"/admin", "/admin/users/" + uidOf(t, en, "alice") + "/delete"}
	for _, op := range []string{"/edit", "/rotate", "/revoke", "/callback"} {
		confirmPages = append(confirmPages, "/admin/clients/"+rightsBot.ID+op)
	}
	if _, body := dora.page(confirmPages[len(confirmPages)-1]); !strings.Contains(body, `name="confirm_code"`) {
		t.Fatal("the pages of an admin with TOTP have no field for the code")
	}
	run(en.srv.URL, []string{"APPROK_UI_USER=", "APPROK_UI_COOKIE=" + session}, confirmPages...)
	// The open decision with the option "go to the next open decision" on
	// (the cookie fills the checkbox).
	run(en.srv.URL, append(signInEnv("admin"), "APPROK_UI_COOKIE=approk_next=1"), "/decisions/"+openDec)

	// The decision page without another open decision ("No more open
	// decisions.") and the empty inbox.
	empty := newEnvWith(t, opts, hello())
	last := webDecision(t, empty.bearer(empty.client("decider", store.Permissions{AskDecision: true})), nil)
	if st, _, _ := webLogin(t, empty, "alice").form("/decisions/"+last+"/answer", url.Values{"key": {"a"}}); st != 303 {
		t.Fatalf("answer the last decision: %d", st)
	}
	run(empty.srv.URL, signInEnv("admin"), "/decisions/"+last, "/")

	// The sign-in page is for visitors without a session.
	plain := newEnvWith(t, opts, hello())
	run(plain.srv.URL, nil, "/login")
}

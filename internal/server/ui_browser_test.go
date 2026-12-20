package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

// signInEnv is the environment that tells the browser scripts in
// internal/server/a11y which user to sign in as (password: the test password).
// The scripts get it through the environment, not the command line, so it does
// not show up in a process list.
func signInEnv(user string) []string {
	return []string{"APPROK_UI_USER=" + user, "APPROK_UI_PASSWORD=" + password}
}

// uiBrowser runs internal/server/a11y/ui.mjs <suite> as an administrator
// that signs in first, against an instance with a few users. It needs node and the Playwright browser of the
// accessibility check (npm ci in internal/server/a11y).
func uiBrowser(t *testing.T, suite string) {
	t.Helper()
	uiBrowserWith(t, suite, nil)
}

// uiBrowserWith is uiBrowser for a suite that needs data: setup runs once the
// instance is up and returns the paths the suite opens.
func uiBrowserWith(t *testing.T, suite string, setup func(en *env) []string) {
	t.Helper()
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
	if _, err := os.Stat(filepath.Join(dir, "node_modules", "playwright")); err != nil {
		skip("run `npm ci` in internal/server/a11y first")
	}
	en := newEnv(t, mixedAction(), hello(), argsAction())
	// newEnv already has the users admin, alice and victor.
	if _, err := admin.CreateUser(t.Context(), en.st, "test", "carol", password, auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	args := []string{"ui.mjs", en.srv.URL, suite}
	if setup != nil {
		args = append(args, setup(en)...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), signInEnv("admin")...)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("browser check %s failed: %v", suite, err)
	}
}

// TestThemeToggleBrowser: the header has a sun/moon toggle instead of the
// theme dropdown; it works with mouse and keyboard on desktop and at 390 px,
// follows the browser on the first visit and for a stored "system", keeps
// the choice across reloads and syncs other tabs.
func TestThemeToggleBrowser(t *testing.T) { uiBrowser(t, "theme") }

// TestUsersTableMobile: on the admin page every user has a Delete action
// that is visible and on one line, on desktop and at 390 px, and it opens a
// confirmation page.
func TestUsersTableMobile(t *testing.T) { uiBrowser(t, "users") }

// TestStatusPageBrowser: every page has a Status link in the navigation (no
// version footer); the status page shows the version, the build, the lights
// and the update hint, on a phone and on a desktop, without sideways scrolling.
func TestStatusPageBrowser(t *testing.T) {
	rel := releaseServer(t, `{"tag_name":"v99.0.0"}`, 200)
	withBuild(t, Build{Version: "v9.8.7", Commit: testCommit, Date: "2026-12-13T10:20:30Z"}, rel.URL)
	uiBrowser(t, "status")
}

// TestArgumentsViewBrowser: the arguments of a call with long scripts are
// readable on a phone and on a desktop: parts as cards, long code folded and
// opened by a click or the keyboard, the raw text behind "Show raw", markup
// shown as text, no sideways scrolling, and Approve and Deny in reach.
func TestArgumentsViewBrowser(t *testing.T) {
	uiBrowserWith(t, "args", func(en *env) []string {
		evil := "<img src=x onerror=\"window.__xss=1\">"
		codes := []string{longScript(60) + "\n" + evil, longScript(45), "echo " + strings.Repeat("x", 300)}
		_, apID := requestCall(t, en, map[string]any{"server": "box", "tool": "exec", "arguments": callArguments(codes...)})
		// A call_tool call whose arguments carry the inner tool's arguments as
		// a JSON string, with markup in the code.
		inner := submitScriptArgs(longScript(30) + "\necho " + evil)
		_, nestedID := requestCall(t, en, map[string]any{"server": "approk", "tool": "call_tool", "arguments": callToolArguments(inner)})
		// A decided approval, for the status text.
		_, decidedID := requestCall(t, en, map[string]any{"server": "box"})
		alice := webLogin(t, en, "alice")
		if st, _, _ := alice.form("/approvals/"+decidedID+"/approve", nil); st != 303 {
			t.Fatalf("approve: %d", st)
		}
		return []string{"/approvals/" + apID, "/approvals/" + nestedID, "/approvals/" + decidedID}
	})
}

// TestSaveAsTemplateBrowser: "Save as template…" is a closed box at the end of
// the run page of an approved ad-hoc run, on a phone and on a desktop. The
// link in the hint of the approval page opens it and scrolls to it, a change
// of the address does the same, the keyboard opens and closes it, and without
// JavaScript the link ends at the closed box, which still opens on a click.
func TestSaveAsTemplateBrowser(t *testing.T) {
	uiBrowserWith(t, "template", func(en *env) []string {
		bot, alice := en.bearer(en.client("adhoc", store.Permissions{SubmitAdhoc: true})), en.session("alice")
		var runID string
		for i, w := range []string{"alpha", "beta", "gamma"} {
			runID = approvedAdhoc(t, en, bot, alice, deploy(i+1, w))
		}
		var rr runResponse
		if st := bot.do("POST", "/api/v1/runs", deploy(7, "delta"), &rr); st != 201 {
			t.Fatalf("ad-hoc run for the hint: %d", st)
		}
		return []string{"/approvals/" + approvalID(t, rr.ApprovalURL), "/runs/" + runID}
	})
}

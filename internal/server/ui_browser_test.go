package server

import (
	"context"
	"database/sql"
	"fmt"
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
	uiBrowserOn(t, envOptions{}, browserActions(), suite, setup)
}

// browserActions are the actions of an instance of uiBrowser.
func browserActions() []action.Action {
	return []action.Action{mixedAction(), hello(), argsAction(), unlockAction()}
}

// uiBrowserOn is uiBrowserWith for a suite that needs its own actions.
func uiBrowserOn(t *testing.T, opts envOptions, actions []action.Action, suite string, setup func(en *env) []string) {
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
	en := newEnvWith(t, opts, actions...)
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
// Not parallel: drives a real browser, which needs the machine to itself.
func TestThemeToggleBrowser(t *testing.T) { uiBrowser(t, "theme") }

// TestUsersTableMobile: on the admin page every user has a Delete action
// that is visible and on one line, on desktop and at 390 px, and it opens a
// confirmation page.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestUsersTableMobile(t *testing.T) { uiBrowser(t, "users") }

// TestClientsTableBrowser: a client with every right keeps a short row on the
// admin page. The rights are chips that wrap in the full width of the card (at
// most two lines at 1280 px, light and dark), the page does not scroll
// sideways, and the phone layout at 390 px stays inside the viewport.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestClientsTableBrowser(t *testing.T) {
	uiBrowserWith(t, "clients", func(en *env) []string {
		en.client("all-rights-bot", store.Permissions{
			Actions: []string{"restart-*", "group:maintenance"}, SubmitAdhoc: true, SubmitAction: true, ShareDocument: true,
			ReadAllRuns: true, ReadAudit: true, Cancel: true, RequestRevert: true, Review: true, AskDecision: true, ReadAllDecisions: true,
		})
		return []string{"all-rights-bot"}
	})
}

// TestStatusPageBrowser: every page has a Status link in the navigation (no
// version footer); the status page shows the version, the build, the lights
// and the update hint, on a phone and on a desktop, without sideways scrolling.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestStatusPageBrowser(t *testing.T) {
	rel := releaseServer(t, `{"tag_name":"v99.0.0"}`, 200)
	uiBrowserOn(t, withBuild(t, Build{Version: "v9.8.7", Commit: testCommit, Date: "2026-12-13T10:20:30Z"}, rel.URL), browserActions(), "status", nil)
}

// TestArgumentsViewBrowser: the arguments of a call with long scripts are
// readable on a phone and on a desktop: parts as cards, long code folded and
// opened by a click or the keyboard, the raw text behind "Show raw", markup
// shown as text, no sideways scrolling, and Approve and Deny in reach.
// Not parallel: drives a real browser, which needs the machine to itself.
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
// Not parallel: drives a real browser, which needs the machine to itself.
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

// TestDecisionPageBrowser: the page of a decision has one big button per
// answer (at least 56 px high and 12 px apart, the full width at 390 px), the
// recommended answer first, highlighted and announced as "(recommended)" to
// screen readers but without the word in its visible text, reachable by the
// keyboard, in the light and the dark theme; an answered and an expired
// decision have no buttons.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestDecisionPageBrowser(t *testing.T) {
	uiBrowserWith(t, "decision", func(en *env) []string {
		en.client("bot", store.Permissions{AskDecision: true})
		bot := en.bearer(en.client("asker", store.Permissions{AskDecision: true}))
		open := webDecision(t, bot, func(m map[string]any) {
			m["options"] = []map[string]any{{"key": "a", "label": "Keep the old way"}, {"key": "b", "label": "Switch to the new one, with a long label that wraps on a phone", "recommended": true}, {"key": "c", "label": "Ask me again tomorrow"}}
		})
		answered := webDecision(t, bot, nil)
		if st, _, _ := webLogin(t, en, "alice").form("/decisions/"+answered+"/answer", url.Values{"key": {"a"}, "comment": {"Fine"}}); st != 303 {
			t.Fatalf("answer: %d", st)
		}
		expired := storeDecision(t, en, "bot", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })
		return []string{"/decisions/" + open, "/decisions/" + answered, "/decisions/" + expired}
	})
}

// TestNavBrowser: the grouped navigation on a phone, on both sides of the
// break point and on a desktop, light and dark, with and without JavaScript,
// for an administrator with the longest user name: no sideways scrolling,
// targets of at least 44 px, axe with closed and open menus, the Tab order,
// Enter, and Escape with the focus back on its button.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestNavBrowser(t *testing.T) {
	uiBrowserWith(t, "nav", func(en *env) []string {
		long := strings.Repeat("longname", 8)
		if _, err := admin.CreateUser(t.Context(), en.st, "test", long, password, auth.RoleAdmin); err != nil {
			t.Fatal(err)
		}
		bot := en.bearer(en.client("asker", store.Permissions{AskDecision: true}))
		webDecision(t, bot, nil)
		return []string{long}
	})
}

// longOptions are six options with the longest keys and labels there are; the
// last one is recommended.
func longOptions() []map[string]any {
	var out []map[string]any
	for _, c := range "abcdef" {
		label := strings.Repeat(string(c)+" long label that wraps ", 4)
		out = append(out, map[string]any{"key": strings.Repeat(string(c), 32), "label": strings.TrimSpace(label[:80]), "recommended": c == 'f'})
	}
	return out
}

// TestDecisionMultipleBrowser: a decision that takes several answers has the
// comment above its options like every decision, checkboxes in rows of at least
// 56 px of which only the ticked ones are filled, sends nothing on Enter, and shows wrong input again with the message
// in view (390 px and 1280 px, light and dark, without JavaScript, axe).
// Not parallel: drives a real browser, which needs the machine to itself.
func TestDecisionMultipleBrowser(t *testing.T) {
	uiBrowserWith(t, "multiple", func(en *env) []string {
		bot := en.bearer(en.client("asker", store.Permissions{AskDecision: true}))
		long := func(lo, hi int) string {
			return webDecision(t, bot, func(m map[string]any) {
				opts := longOptions()
				opts[4]["recommended"] = true // two of them, to compare a ticked one with one that is not
				m["options"], m["multiple"], m["min_choices"], m["max_choices"] = opts, true, lo, hi
				m["context"] = strings.Repeat("A paragraph of the long background.\n\n", 80)
			})
		}
		single, open, answered, plain := webDecision(t, bot, nil), long(2, 3), long(1, 6), long(2, 3)
		var keys []string
		for _, o := range longOptions() {
			keys = append(keys, o["key"].(string))
		}
		if st, _, _ := webLogin(t, en, "alice").form("/decisions/"+answered+"/answer", url.Values{"key": keys}); st != 303 {
			t.Fatalf("answer: %d", st)
		}
		return []string{"/decisions/" + single, "/decisions/" + open, "/decisions/" + answered, "/decisions/" + plain}
	})
}

// TestDecisionOtherBrowser: a decision with allow_other has one text field
// above its options and the button "None of these" below them; without a text or
// with ticks the button stores nothing and the page says why, in view (390 px
// and 1280 px, light and dark, keyboard, without JavaScript, axe).
// Not parallel: drives a real browser, which needs the machine to itself.
func TestDecisionOtherBrowser(t *testing.T) {
	uiBrowserWith(t, "other", func(en *env) []string {
		en.cfg.Decisions.MaxOpenPerClient = 0
		bot := en.bearer(en.client("asker", store.Permissions{AskDecision: true}))
		long := func(multiple bool) func(map[string]any) {
			return withOther(func(m map[string]any) {
				if m["options"] = longOptions(); multiple {
					m["multiple"], m["max_choices"] = true, 3
				}
				m["context"] = strings.Repeat("A paragraph of the long background.\n\n", 80)
			})
		}
		paths := []string{webDecision(t, bot, func(m map[string]any) { m["allow_comment"] = false })}
		// For each of the four sizes one to answer with an option and one of
		// each kind to answer in own words, then two without JavaScript.
		for range 5 {
			paths = append(paths, webDecision(t, bot, long(false)), webDecision(t, bot, long(false)), webDecision(t, bot, long(true)))
		}
		for i := range paths {
			paths[i] = "/decisions/" + paths[i]
		}
		return paths
	})
}

// TestInboxBrowser: the inbox with approvals, decisions and new documents has
// no sideways scrolling at 1280 px and 390 px (light and dark), every meta line
// is one line and "Mark all as read" is a 44 px target.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestInboxBrowser(t *testing.T) {
	uiBrowserWith(t, "inbox", func(en *env) []string {
		bot := en.bearer(en.client("asker", store.Permissions{AskDecision: true, ShareDocument: true, SubmitAdhoc: true}))
		for i := range 5 {
			webDecision(t, bot, func(m map[string]any) {
				m["question"] = strings.Repeat("Which variant of the very long question should we take? ", 1+i%2)
			})
		}
		for _, title := range []string{"alpha", "beta", "gamma"} {
			var rr runResponse
			run := deploy(len(title), title)
			run["title"] = "Deploy " + title
			if st := bot.do("POST", "/api/v1/runs", run, &rr); st != 201 {
				t.Fatalf("ad-hoc run %s: %d", title, st)
			}
		}
		// A fixed action of a client with the longest name there is.
		long := en.bearer(en.client(strings.Repeat("longname", 8), store.Permissions{Actions: []string{"*"}}))
		if st := long.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, nil); st != 201 {
			t.Fatalf("run of hello: %d", st)
		}
		for _, title := range []string{"Weekly report", "Screenshot sheet", "Spec"} {
			if st := bot.do("POST", "/api/v1/documents", map[string]any{"title": title, "format": "text", "content": title}, nil); st != 201 {
				t.Fatalf("document %s: %d", title, st)
			}
		}
		return []string{"/"}
	})
}

// TestDecisionNextBrowser: the Next decision button on an open decision (after
// the form) and on an answered one (primary, under the answer card) is a 44 px
// target at 390 px without sideways scrolling; when no decision is open the
// page says so and links to the inbox.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestDecisionNextBrowser(t *testing.T) {
	uiBrowserWith(t, "next", func(en *env) []string {
		bot := en.bearer(en.client("asker", store.Permissions{AskDecision: true}))
		answered := webDecision(t, bot, nil)
		open := webDecision(t, bot, nil)
		webDecision(t, bot, nil)
		if st, _, _ := webLogin(t, en, "alice").form("/decisions/"+answered+"/answer", url.Values{"key": {"a"}, "comment": {"Fine"}}); st != 303 {
			t.Fatalf("answer: %d", st)
		}
		return []string{"/decisions/" + open, "/decisions/" + answered}
	})
}

// TestReviewFormBrowser: the form "Request review" of the approval page is a
// block as wide as the column at 390 px and 1280 px (light and dark), with the
// select and the button inside the card.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestReviewFormBrowser(t *testing.T) {
	uiBrowserWith(t, "review-form", func(en *env) []string {
		en.client("second", store.Permissions{Review: true})
		_, apID := requestMixed(t, en)
		return []string{"/approvals/" + apID}
	})
}

// TestReviewStatusBrowser: what the reviews say is visible without scrolling
// under the title of the approval page and, while not everything is ok, at the
// buttons; the lines are 44 px links to the reviews and nothing scrolls
// sideways, also with the longest reviewer name.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestReviewStatusBrowser(t *testing.T) {
	uiBrowserWith(t, "review-status", func(en *env) []string {
		bot := en.bearer(en.client("runner", store.Permissions{SubmitAdhoc: true}))
		long := strings.Repeat("longname", 8)
		var paths []string
		for i, c := range []struct {
			name, reviewer, state string
			valid                 bool
		}{
			{"failed", long, store.ReviewFailed, true},
			{"queued", long, store.ReviewRequested, true},
			{"stale", "second", store.ReviewOK, false},
			{"succeeded", long, store.ReviewOK, true},
		} {
			var rr runResponse
			run := deploy(i+1, c.name)
			run["title"] = "Update the shop to 2.4.1 in production, " + c.name
			part := run["parts"].([]any)[0].(map[string]any)
			part["code"] = part["code"].(string) + "rm -rf ./old\n" // a warning, above the reviews
			if st := bot.do("POST", "/api/v1/runs", run, &rr); st != 201 {
				t.Fatalf("ad-hoc run %s: %d", c.name, st)
			}
			putReview(t, en, rr.RunID, c.reviewer, c.state, strings.Repeat("The revert does not restore the old file. ", 8), c.valid)
			paths = append(paths, "/approvals/"+approvalID(t, rr.ApprovalURL)+"?state="+c.name)
		}
		return paths
	})
}

// TestSimilarTagBrowser: the tag about similar earlier approvals is visible
// without scrolling, is a 44 px link to the box also without JavaScript, and
// nothing scrolls sideways on the approval page and in the inbox, with three
// digits in every number.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestSimilarTagBrowser(t *testing.T) {
	uiBrowserWith(t, "similar-tag", func(en *env) []string {
		bot, alice := en.bearer(en.client("runner", store.Permissions{SubmitAdhoc: true})), en.session("alice")
		lines := func(word string) map[string]any {
			sub := deploy(1, word)
			sub["title"] = "Deploy the shop"
			sub["parts"].([]any)[0].(map[string]any)["code"] = "# --- main ---\n" + strings.Repeat("echo \""+word+"\"\n", 120)
			return sub
		}
		copyApproval(t, en, approvedAdhoc(t, en, bot, alice, lines("old")), 122)
		var paths []string
		add := func(name string, sub map[string]any) {
			var rr runResponse
			if st := bot.do("POST", "/api/v1/runs", sub, &rr); st != 201 {
				t.Fatalf("ad-hoc run %s: %d", name, st)
			}
			paths = append(paths, "/approvals/"+approvalID(t, rr.ApprovalURL)+"?case="+name)
		}
		add("lines", lines("new"))
		same := lines("old")
		same["title"] = "Deploy the shop again"
		add("same", same)
		return paths
	})
}

// copyApproval stores n older copies of an approved ad-hoc run with its
// fingerprint.
func copyApproval(t *testing.T, en *env, runID string, n int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.cfg.Paths.Data, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var cols string
	if err := db.QueryRowContext(t.Context(), `SELECT group_concat('"' || name || '"') FROM pragma_table_info('runs') WHERE name != 'id'`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		id := fmt.Sprintf("copy-%04d", i)
		if _, err := db.ExecContext(t.Context(), `INSERT INTO runs (id, `+cols+`) SELECT ?, `+cols+` FROM runs WHERE id = ?`, id, runID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), `INSERT INTO run_fingerprints (run_id, requester, executors, languages, simhash, code_hash, approved_at)
			SELECT ?, requester, executors, languages, simhash, code_hash, '2020-01-01T00:00:00.000Z' FROM run_fingerprints WHERE run_id = ?`, id, runID); err != nil {
			t.Fatal(err)
		}
	}
}

// TestDisplayBrowser: the pages of a run with a display block and the longest
// values there are do not scroll sideways (390 px and 1280 px, light and dark).
// The reason is as wide as the content of its card; on the run page it takes at
// most four lines until "Show more" is used, also without JavaScript, and the
// button is only there while something is cut. Cancel is a 44 px target.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestDisplayBrowser(t *testing.T) {
	uiBrowserWith(t, "display", func(en *env) []string {
		bot := portal(en)
		var paths []string
		for _, reason := range []string{strings.Repeat("The monitor points to the old address. ", 50), "Short.", strings.Repeat("It fits on a wide screen. ", 9)} {
			rr := requestUnlock(t, bot, reason, map[string]any{"server": strings.Repeat("longname", 8), "bot": strings.Repeat("b", 64), "tool": strings.Repeat("t", 200),
				"arguments": callArguments(longScript(60), strings.Repeat("x", 400)), "note": reason})
			paths = append(paths, "/approvals/"+approvalID(t, rr.ApprovalURL), "/runs/"+rr.RunID)
		}
		return append(paths, "/", "/runs")
	})
}

// TestCodeViewBrowser: on the approval, review, action and run page every script
// names its language and is coloured, and the checkbox "Also show formatted
// code" (a 44 px row) shows the formatted versions without a reload, so a
// comment, a chosen category and the backup tick stay; without JavaScript a
// button does it. Enter on it decides nothing (390 px and 1280 px, light and
// dark, axe).
// Not parallel: drives a real browser, which needs the machine to itself.
func TestCodeViewBrowser(t *testing.T) {
	uiBrowserWith(t, "code-view", func(en *env) []string {
		paths := definitionPaths(t, en, func(a *action.Action) {
			bash := part("wipe", action.Irreversible, "set -eu\nif [ -d \"$HOME/cache\" ];then\nrm -rf \"$HOME/cache\" # "+strings.Repeat("a long comment ", 20)+"\necho 7 >out\nfi\n")
			bash.Backup = &action.Step{Run: "true", Test: script("true")}
			sh := part("tweak", action.Reversible, "for x in 1 2;do echo \"$x\"\ndone\n")
			sh.Language = "sh"
			python := part("probe", action.Safe, "def f(x):\n    return 'a' * 3  # "+strings.Repeat("x", 200)+"\n\n\nprint(f(1))\n")
			python.Language = "python"
			a.Parts = []action.Part{bash, sh, python}
		})
		var out []string
		for _, name := range []string{"approval", "review", "action", "run"} {
			out = append(out, paths[name]+"?page="+name)
		}
		return out
	})
}

// TestListsBrowser: the lists of actions, runs, documents and decisions as
// compact rows, and the versions of an action, with long titles, words and
// client names.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestListsBrowser(t *testing.T) {
	long := "Back up the document archive and rotate the old copies " + strings.Repeat("longword", 20)
	actions := []action.Action{hello(), {ID: "long", Title: long, Description: long, Group: strings.Repeat("group", 20),
		Parts: []action.Part{part("p", action.Irreversible, "echo")}}, {ID: "loose", Title: "No group", Parts: []action.Part{part("p", action.Safe, "echo")}}}
	uiBrowserOn(t, envOptions{}, actions, "lists", func(en *env) []string {
		name := "client-" + strings.Repeat("x", 57)
		bot := en.bearer(en.client(name, store.Permissions{SubmitAction: true, AskDecision: true}))
		def := map[string]any{"id": "saved-long", "title": long, "parts": []any{map[string]any{"id": "a", "title": "a", "purpose": "p",
			"category": "safe", "executor": "local", "language": "bash", "code": "true", "test": map[string]any{"run": "true"}}}}
		var sub map[string]any
		if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
			t.Fatal(st, sub)
		}
		submission := "/submissions/" + sub["submission_id"].(string)
		alice := webLogin(t, en, "alice")
		if st, _, _ := alice.form(submission+"/approve", nil); st != 303 {
			t.Fatalf("approve: %d", st)
		}
		cs, err := en.st.Clients(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for i, state := range []string{store.StatePendingApproval, store.StateSucceeded, store.StateHalted} {
			err := en.st.CreateRun(t.Context(), &store.Run{ID: fmt.Sprintf("r%d", i), ActionID: "hello", Kind: "fixed", Title: long, State: state,
				Message: long, ClientID: cs[0].ID, CreatedAt: time.Now().Add(-time.Duration(i) * 30 * time.Hour)}, nil)
			if err != nil {
				t.Fatal(err)
			}
		}
		listDoc(t, en, long, "text", time.Now())
		storeDecision(t, en, name, func(d *store.Decision) { d.Question = long })
		id := storeDecision(t, en, name, func(d *store.Decision) {
			d.Question, d.Options = long, []store.DecisionOption{{Key: "a", Label: long}, {Key: "b", Label: "B"}}
		})
		if st, _, _ := alice.form("/decisions/"+id+"/answer", url.Values{"key": {"a"}}); st != 303 {
			t.Fatalf("answer: %d", st)
		}
		return []string{"/actions", "/runs", "/documents", "/decisions", "/actions/saved-long", "/runs/r0"}
	})
}

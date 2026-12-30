package server

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// haltingAction: a is reversible, b irreversible, c fails. The way back
// stops at b and leaves a changed.
func haltingAction(revertRun string) action.Action {
	a := part("a", action.Reversible, "echo a")
	a.Revert = &action.Step{Run: revertRun, Test: script("true")}
	return action.Action{ID: "halts", Title: "Halting change", Parts: []action.Part{a, part("b", action.Irreversible, "echo b"), part("c", action.Safe, "exit 1")}}
}

// haltedRun requests the halting action, approves it with the double
// confirmation and waits until it has halted.
func haltedRun(t *testing.T, en *env) string {
	t.Helper()
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/halts/runs", map[string]any{"reason": "x"}, &rr)
	alice := en.session("alice")
	if st := alice.do("POST", "/api/v1/approvals/"+approvalID(t, rr.ApprovalURL)+"/approve", map[string]any{"double_confirm": true}, nil); st != 200 {
		t.Fatalf("approve: %d", st)
	}
	if r := en.waitRun(rr.RunID); r.State != store.StateHalted {
		t.Fatalf("setup: %s (%s)", r.State, r.Message)
	}
	return rr.RunID
}

func partState(t *testing.T, en *env, runID, part string) string {
	t.Helper()
	r, err := en.st.GetRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range r.Parts {
		if p.PartID == part {
			return p.State
		}
	}
	t.Fatalf("no part %s", part)
	return ""
}

func TestRunPageOffersTheRemainingRevertToApprovers(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, haltingAction("true"), hello())
	id := haltedRun(t, en)
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/runs/" + id)
	for _, want := range []string{
		`<h2 id="revert-h">Remaining revert</h2>`, `<code>a</code>`, `Irreversible parts that stay as they are: <code>b</code>`,
		`action="/runs/` + id + `/revert"`, `name="csrf"`, `class="danger revert-start">Start remaining revert</button>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("run page lacks %q", want)
		}
	}
	// Viewers see what is left, but get no button.
	victor := webLogin(t, en, "victor")
	_, vpage := victor.page("/runs/" + id)
	if !strings.Contains(vpage, "Remaining revert") || strings.Contains(vpage, "Start remaining revert") || !strings.Contains(vpage, "Only approvers can start it") {
		t.Error("the viewer's run page is wrong")
	}
	// A run that did not halt has no such section.
	hello := en.bearer(en.client("h", store.Permissions{Actions: []string{"hello"}}))
	var rr runResponse
	hello.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr)
	en.session("alice").do("POST", "/api/v1/approvals/"+approvalID(t, rr.ApprovalURL)+"/approve", map[string]any{}, nil)
	en.waitRun(rr.RunID)
	if _, p := alice.page("/runs/" + rr.RunID); strings.Contains(p, "Remaining revert") {
		t.Error("a succeeded run offers a revert")
	}
}

func TestRemainingRevertWebNeedsConfirmationAndStartsOnce(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, haltingAction("sleep 0.4"))
	id := haltedRun(t, en)
	alice := webLogin(t, en, "alice")
	path := "/runs/" + id + "/revert"

	// Step 1 only shows the plan: nothing is reverted.
	st, _, body := alice.form(path, nil)
	if st != 200 {
		t.Fatalf("step 1: %d %s", st, body)
	}
	for _, want := range []string{"Confirm the remaining revert", `<code>a</code>`, `name="confirm" value="revert"`, `class="danger big revert-start">Yes, revert now</button>`, "run then ends as halted, rest reverted"} {
		if !strings.Contains(body, want) {
			t.Errorf("confirmation page lacks %q", want)
		}
	}
	m := regexpFind(t, `name="plan" value="([0-9a-f]+)"`, body)
	if got := partState(t, en, id, "a"); got != "not_reverted" {
		t.Fatalf("part a is %s after step 1", got)
	}

	// Refused: no CSRF token, a viewer, and an unknown plan.
	noCSRF := *alice
	noCSRF.csrf = ""
	if st, _, _ := noCSRF.form(path, url.Values{"confirm": {"revert"}, "plan": {m}}); st != 403 {
		t.Errorf("without CSRF token: %d", st)
	}
	victor := webLogin(t, en, "victor")
	if st, _, _ := victor.form(path, url.Values{"confirm": {"revert"}, "plan": {m}}); st != 403 {
		t.Errorf("viewer: %d", st)
	}
	if st, _, _ := alice.form(path, url.Values{"confirm": {"revert"}, "plan": {"deadbeef"}}); st != 409 {
		t.Errorf("unknown plan: %d", st)
	}
	if st, _, _ := alice.form(path, url.Values{"confirm": {"revert"}}); st != 409 {
		t.Errorf("no plan: %d", st)
	}
	if r, _ := en.st.GetRun(t.Context(), id); r.State != store.StateHalted {
		t.Fatalf("a refused request changed the run: %s", r.State)
	}

	// Confirmed: it starts, a second press while it runs does not start another.
	st, loc, _ := alice.form(path, url.Values{"confirm": {"revert"}, "plan": {m}})
	if st != 303 || !strings.HasPrefix(loc, "/runs/"+id+"?msg=Remaining+revert+started") {
		t.Fatalf("confirmed: %d %q", st, loc)
	}
	st, loc, _ = alice.form(path, url.Values{"confirm": {"revert"}, "plan": {m}})
	if st != 303 || !strings.Contains(loc, "already+running") {
		t.Fatalf("second press: %d %q", st, loc)
	}
	_, page := alice.page("/runs/" + id)
	if strings.Contains(page, "Start remaining revert") {
		t.Error("the button is still offered while the revert runs")
	}
	en.e.Wait()
	r := en.waitRun(id)
	if r.State != store.StateHaltedReverted || partState(t, en, id, "a") != "reverted" {
		t.Fatalf("after the revert: %s, part a %s (%s)", r.State, partState(t, en, id, "a"), r.Message)
	}
	_, page = alice.page("/runs/" + id)
	if strings.Contains(page, "Start remaining revert") || !strings.Contains(page, "irreversible parts stay changed: b") {
		t.Error("run page after the revert")
	}
	// After the end the same confirmation is stale.
	if st, _, _ := alice.form(path, url.Values{"confirm": {"revert"}, "plan": {m}}); st != 409 {
		t.Errorf("press after the end: %d", st)
	}
	// And without a plan the first step has nothing to show.
	if st, _, body := alice.form(path, nil); st != 422 && st != 400 || !strings.Contains(body, "nothing is left to revert") {
		t.Errorf("step 1 after the end: %d %s", st, body)
	}
	var events []string
	es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{RunID: id, Limit: 100})
	for _, e := range es {
		events = append(events, e.Event+":"+e.Actor)
	}
	if !slices.Contains(events, "revert_started:user:alice") {
		t.Errorf("audit: %v", events)
	}
}

func TestRemainingRevertAPI(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, haltingAction("true"))
	id := haltedRun(t, en)
	alice := en.session("alice")
	var got struct {
		Remaining struct {
			Parts        []string `json:"parts"`
			Irreversible []string `json:"irreversible"`
			Plan         string   `json:"plan"`
			Blocked      string   `json:"blocked"`
		} `json:"remaining_revert"`
	}
	if st := alice.do("GET", "/api/v1/runs/"+id, nil, &got); st != 200 || len(got.Remaining.Parts) != 1 || got.Remaining.Parts[0] != "a" || got.Remaining.Irreversible[0] != "b" || got.Remaining.Plan == "" {
		t.Fatalf("run json: %d %+v", st, got)
	}
	path := "/api/v1/runs/" + id + "/revert"
	body := map[string]any{"plan": got.Remaining.Plan, "confirm": true}

	// API tokens cannot start it, whatever their permissions.
	tok := en.bearer(en.client("cl", store.Permissions{Actions: []string{"*"}, Cancel: true}))
	if st := tok.do("POST", path, body, nil); st != 403 {
		t.Errorf("client token: %d", st)
	}
	if st := en.session("victor").do("POST", path, body, nil); st != 403 {
		t.Errorf("viewer: %d", st)
	}
	noCSRF := *alice
	noCSRF.csrf = ""
	if st := noCSRF.do("POST", path, body, nil); st != 403 {
		t.Errorf("without CSRF token: %d", st)
	}
	if st := alice.do("POST", path, map[string]any{"plan": got.Remaining.Plan}, nil); st == 202 || st < 400 {
		t.Errorf("without confirmation: %d", st)
	}
	if st := alice.do("POST", path, map[string]any{"plan": "nope", "confirm": true}, nil); st != 409 {
		t.Errorf("old plan: %d", st)
	}
	if partState(t, en, id, "a") != "not_reverted" {
		t.Fatal("a refused request reverted something")
	}
	if st := alice.do("POST", path, body, nil); st != 202 {
		t.Fatalf("start: %d", st)
	}
	en.e.Wait()
	if partState(t, en, id, "a") != "reverted" {
		t.Errorf("part a is %s", partState(t, en, id, "a"))
	}
	if st := alice.do("POST", path, body, nil); st != 409 {
		t.Errorf("second start: %d", st)
	}
	var after map[string]any
	alice.do("GET", "/api/v1/runs/"+id, nil, &after)
	if _, ok := after["remaining_revert"]; ok {
		t.Error("remaining_revert is still reported after everything was reverted")
	}
}

func TestRemainingRevertIsRefusedAfterConfigChange(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, haltingAction("true"))
	id := haltedRun(t, en)
	alice := webLogin(t, en, "alice")
	st, _, conf := alice.form("/runs/"+id+"/revert", nil)
	if st != 200 {
		t.Fatal(st)
	}
	token := regexpFind(t, `name="plan" value="([0-9a-f]+)"`, conf)
	db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE run_parts SET isolation = isolation || ', write paths /srv/wp' WHERE run_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	_, page := alice.page("/runs/" + id)
	if !strings.Contains(page, "The revert cannot be started") || !strings.Contains(page, "configuration changed") || strings.Contains(page, "Start remaining revert") {
		t.Error("stale run page")
	}
	if st, _, _ := alice.form("/runs/"+id+"/revert", url.Values{"confirm": {"revert"}, "plan": {token}}); st != 409 {
		t.Errorf("confirmed after the change: %d", st)
	}
	if st, _, _ := alice.form("/runs/"+id+"/revert", nil); st != 422 && st != 400 {
		t.Errorf("step 1 after the change: %d", st)
	}
	en.e.Wait()
	if partState(t, en, id, "a") != "not_reverted" {
		t.Error("a stale revert ran")
	}
}

func TestRevertButtonIsATouchTarget(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	if b := cssBlock(t, string(css), ".revert-start {"); !strings.Contains(b, "min-height: 2.75rem") || !strings.Contains(b, "min-width: 2.75rem") {
		t.Errorf("the revert button is not a 44px touch target: %s", b)
	}
}

// regexpFind returns the first group of the first match of pattern in s.
func regexpFind(t *testing.T, pattern, s string) string {
	t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(s)
	if len(m) < 2 {
		t.Fatalf("no match for %s", pattern)
	}
	return m[1]
}

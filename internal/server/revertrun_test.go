package server

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// deployAction has one reversible part with a stored revert.
func deployAction() action.Action {
	return action.Action{ID: "deploy", Title: "Deploy", Parts: []action.Part{
		part("a", action.Reversible, "echo a"), part("b", action.Safe, "echo b"),
	}}
}

// succeededDeploy requests the action as a bot, approves it and waits for the
// clean end. The bot client has the given permissions.
func succeededDeploy(t *testing.T, en *env, perms store.Permissions) (runID string, bot *caller) {
	t.Helper()
	perms.Actions = []string{"*"}
	bot = en.bearer(en.client("bot", perms))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/deploy/runs", map[string]any{"reason": "roll out", "ticket": "T-7"}, &rr); st != 201 {
		t.Fatalf("request: %d", st)
	}
	if st := en.session("alice").do("POST", "/api/v1/approvals/"+approvalID(t, rr.ApprovalURL)+"/approve", map[string]any{"double_confirm": true}, nil); st != 200 {
		t.Fatalf("approve: %d", st)
	}
	if r := en.waitRun(rr.RunID); r.State != store.StateSucceeded {
		t.Fatalf("setup: %s (%s)", r.State, r.Message)
	}
	return rr.RunID, bot
}

func TestRunPageOffersRequestRevertToApproversOnly(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, deployAction(), hello())
	id, _ := succeededDeploy(t, en, store.Permissions{})
	path := "/runs/" + id + "/request-revert"

	_, body := webLogin(t, en, "alice").page("/runs/" + id)
	for _, want := range []string{`<h2 id="revert-run-h">Revert this run</h2>`, `<code>a</code>`, `action="` + path + `"`, `name="csrf"`,
		`class="danger revert-request" data-confirm=`, `>Request revert</button>`, "Nothing is reverted before it is approved."} {
		if !strings.Contains(body, want) {
			t.Errorf("approver page lacks %q", want)
		}
	}
	_, body = webLogin(t, en, "victor").page("/runs/" + id)
	if !strings.Contains(body, "Only approvers can request it") || strings.Contains(body, "Request revert</button>") || strings.Contains(body, path) {
		t.Error("a viewer is offered the revert request")
	}

	// A run without anything to revert offers nothing.
	var rr runResponse
	en.bearer(en.client("bot2", store.Permissions{Actions: []string{"*"}})).do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr)
	if _, body := webLogin(t, en, "alice").page("/runs/" + rr.RunID); strings.Contains(body, "Revert this run") {
		t.Error("a run without reversible parts offers a revert")
	}
}

func TestRequestRevertWeb(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, deployAction())
	id, _ := succeededDeploy(t, en, store.Permissions{})
	alice := webLogin(t, en, "alice")
	path := "/runs/" + id + "/request-revert"

	noCSRF := *alice
	noCSRF.csrf = ""
	if st, _, _ := noCSRF.form(path, nil); st != 403 {
		t.Errorf("without CSRF token: %d", st)
	}
	if st, _, _ := webLogin(t, en, "victor").form(path, nil); st != 403 {
		t.Errorf("viewer: %d", st)
	}
	if runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{}); len(runs) != 1 {
		t.Fatalf("a refused request created a run: %d runs", len(runs))
	}

	st, loc, _ := alice.form(path, url.Values{"reason": {"broke the cache"}})
	if st != 303 || !strings.HasPrefix(loc, "/approvals/") || !strings.Contains(loc, "own+approval") {
		t.Fatalf("request revert: %d %q", st, loc)
	}
	apID := strings.TrimPrefix(strings.SplitN(loc, "?", 2)[0], "/approvals/")
	ap, err := en.st.GetApproval(t.Context(), apID)
	if err != nil || ap.State != "pending" {
		t.Fatalf("approval %+v %v", ap, err)
	}
	rev, _ := en.st.GetRun(t.Context(), ap.RunID)
	if rev.Kind != action.KindRevert || rev.RevertOf != id || rev.State != store.StatePendingApproval || !strings.Contains(rev.Reason, "broke the cache") || rev.Ticket != "T-7" {
		t.Fatalf("revert run %+v", rev)
	}
	en.e.Wait()
	for _, p := range rev.Parts {
		if p.State != "pending" {
			t.Errorf("part %s is %s: nothing may run before the approval", p.PartID, p.State)
		}
	}

	// Both sides link to each other.
	_, orig := alice.page("/runs/" + id)
	if !strings.Contains(orig, `href="/runs/`+rev.ID+`"`) || strings.Contains(orig, "Request revert</button>") {
		t.Error("the original run page does not point to the open revert run")
	}
	_, revPage := alice.page("/runs/" + rev.ID)
	if !strings.Contains(revPage, `<dt>Reverts</dt>`) || !strings.Contains(revPage, `href="/runs/`+id+`"`) {
		t.Error("the revert run page does not point to the original")
	}
	_, apPage := alice.page("/approvals/" + apID)
	if !strings.Contains(apPage, `<dt>Reverts</dt>`) || !strings.Contains(apPage, `href="/runs/`+id+`"`) {
		t.Error("the approval page does not point to the original")
	}

	// A second press does not pile up requests.
	st, loc, _ = alice.form(path, nil)
	if st != 303 || !strings.Contains(loc, "already+open") || !strings.Contains(loc, apID) {
		t.Errorf("second press: %d %q", st, loc)
	}
	if runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{}); len(runs) != 2 {
		t.Errorf("%d runs", len(runs))
	}

	// After the approval the revert runs and the original cannot be reverted twice.
	if st := en.session("alice").do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"double_confirm": true}, nil); st != 200 {
		t.Fatalf("approve: %d", st)
	}
	if r := en.waitRun(rev.ID); r.State != store.StateSucceeded {
		t.Fatalf("revert run: %s (%s)", r.State, r.Message)
	}
	if st, _, _ := alice.form(path, nil); st != 409 {
		t.Errorf("second revert after a finished one: %d", st)
	}
	if _, orig := alice.page("/runs/" + id); strings.Contains(orig, "Request revert</button>") {
		t.Error("a reverted run offers another revert")
	}
	// A revert run is no run to revert again.
	if st, _, _ := alice.form("/runs/"+rev.ID+"/request-revert", nil); st != 409 {
		t.Errorf("revert of a revert run: %d", st)
	}

	var events []string
	es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Limit: 200})
	for _, e := range es {
		events = append(events, e.Event+":"+e.RunID)
	}
	for _, want := range []string{"revert_requested:" + id, "revert_requested:" + rev.ID, "revert_finished:" + id} {
		if !slices.Contains(events, want) {
			t.Errorf("audit lacks %s: %v", want, events)
		}
	}
}

func TestRequestRevertAPI(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, deployAction())
	id, owner := succeededDeploy(t, en, store.Permissions{RequestRevert: true})
	path := "/api/v1/runs/" + id + "/request-revert"
	alice := en.session("alice")

	if st := en.session("victor").do("POST", path, nil, nil); st != 403 {
		t.Errorf("viewer: %d", st)
	}
	noCSRF := *alice
	noCSRF.csrf = ""
	if st := noCSRF.do("POST", path, nil, nil); st != 403 {
		t.Errorf("without CSRF token: %d", st)
	}
	// Without the permission, with it but another client's run, and an unknown run.
	plain := en.bearer(en.client("plain", store.Permissions{Actions: []string{"*"}, ReadAllRuns: true}))
	if st := plain.do("POST", path, nil, nil); st != 403 {
		t.Errorf("client without the permission: %d", st)
	}
	stranger := en.bearer(en.client("stranger", store.Permissions{Actions: []string{"*"}, RequestRevert: true}))
	if st := stranger.do("POST", path, nil, nil); st != 404 {
		t.Errorf("client that cannot see the run: %d", st)
	}
	if st := owner.do("POST", "/api/v1/runs/nope/request-revert", nil, nil); st != 404 {
		t.Errorf("unknown run: %d", st)
	}
	if n := runCount(t, en); n != 1 {
		t.Fatalf("a refused request created a run: %d runs", n)
	}

	var rr runResponse
	if st := owner.do("POST", path, map[string]any{"reason": "bad release"}, &rr); st != 201 || rr.RunID == id || rr.State != store.StatePendingApproval || rr.ApprovalURL == "" || rr.Deduped {
		t.Fatalf("request revert: %d %+v", st, rr)
	}
	var again runResponse
	if st := owner.do("POST", path, nil, &again); st != 200 || !again.Deduped || again.RunID != rr.RunID {
		t.Errorf("second request: %d %+v", st, again)
	}
	if st := alice.do("POST", path, nil, nil); st != 200 {
		t.Errorf("an approver asks while one is open: %d", st)
	}
	var bad any
	if st := owner.do("POST", path, map[string]any{"nope": 1}, &bad); st != 400 {
		t.Errorf("unknown field: %d", st)
	}
	en.e.Wait()
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval {
		t.Errorf("revert run is %s, it must wait for an approval", r.State)
	}

	// Both runs link to each other in the API.
	var orig struct {
		Plan struct {
			Parts      []string `json:"parts"`
			OpenRevert string   `json:"open_revert"`
		} `json:"revert_plan"`
		Reverts []struct {
			RunID string `json:"run_id"`
			State string `json:"state"`
		} `json:"revert_runs"`
	}
	if st := alice.do("GET", "/api/v1/runs/"+id, nil, &orig); st != 200 || !slices.Equal(orig.Plan.Parts, []string{"a"}) || orig.Plan.OpenRevert != rr.RunID ||
		len(orig.Reverts) != 1 || orig.Reverts[0].RunID != rr.RunID || orig.Reverts[0].State != store.StatePendingApproval {
		t.Fatalf("original: %d %+v", st, orig)
	}
	var rev struct {
		Run struct {
			RevertOf string `json:"revert_of"`
			Kind     string `json:"kind"`
		} `json:"run"`
	}
	if st := alice.do("GET", "/api/v1/runs/"+rr.RunID, nil, &rev); st != 200 || rev.Run.RevertOf != id || rev.Run.Kind != "revert" {
		t.Fatalf("revert run: %d %+v", st, rev)
	}
}

func runCount(t *testing.T, en *env) int {
	t.Helper()
	runs, err := en.st.ListRuns(t.Context(), store.RunFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return len(runs)
}

func TestClientPermissionRequestRevertCanBeGranted(t *testing.T) {
	t.Parallel()
	en := newEnv(t, deployAction())
	adm := webLogin(t, en, "admin")
	st, _, _ := adm.form("/admin/clients", url.Values{"confirm_password": {password}, "name": {"reverter"}, "request_revert": {"on"}, "actions": {"*"}})
	if st != 303 && st != 200 {
		t.Fatalf("create client: %d", st)
	}
	cs, _ := en.st.Clients(t.Context())
	var got bool
	for _, c := range cs {
		if c.Name == "reverter" {
			got = c.Permissions.RequestRevert
		}
	}
	if !got {
		t.Error("the client does not have request_revert")
	}
}

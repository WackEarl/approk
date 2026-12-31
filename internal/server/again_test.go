package server

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// staleMixedRun requests the "mixed" action and lets the sandbox
// configuration differ from the stored one, so the open approval goes stale
// on the first attempt to use it.
func staleMixedRun(t *testing.T, en *env) (runID, apID string) {
	t.Helper()
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "rotate keys", "ticket": "T-9"}, &rr); st != 201 {
		t.Fatalf("request: %d", st)
	}
	apID = approvalID(t, rr.ApprovalURL)
	db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE run_parts SET isolation = isolation || ', write paths /srv/wp' WHERE run_id = ?`, rr.RunID); err != nil {
		t.Fatal(err)
	}
	alice := webLogin(t, en, "alice")
	if st, _, _ := alice.form("/runs/"+rr.RunID+"/dry-run", nil); st != 409 {
		t.Fatalf("setup: %d", st)
	}
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StateStale {
		t.Fatalf("setup: run is %s", r.State)
	}
	return rr.RunID, apID
}

func TestStalePagesOfferRequestAgainToApproversOnly(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	runID, apID := staleMixedRun(t, en)
	alice := webLogin(t, en, "alice")
	victor := webLogin(t, en, "victor")
	path := "/runs/" + runID + "/request-again"
	for _, page := range []string{"/approvals/" + apID, "/runs/" + runID} {
		_, body := alice.page(page)
		for _, want := range []string{`action="` + path + `"`, `class="primary again-button">Request again</button>`, "It needs a new approval."} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: approver page lacks %q", page, want)
			}
		}
		if strings.Contains(body, `form="approve"`) {
			t.Errorf("%s: a stale approval offers Approve", page)
		}
		if _, body := victor.page(page); strings.Contains(body, "Request again") || strings.Contains(body, path) {
			t.Errorf("%s: a viewer is offered Request again", page)
		}
	}
	// Only stale runs: a fresh request does not get the button.
	bot := en.bearer(en.client("bot2", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "y"}, &rr)
	if _, body := alice.page("/approvals/" + approvalID(t, rr.ApprovalURL)); strings.Contains(body, "Request again") {
		t.Error("a pending approval offers Request again")
	}
}

func TestRequestAgainWeb(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	runID, _ := staleMixedRun(t, en)
	alice := webLogin(t, en, "alice")
	path := "/runs/" + runID + "/request-again"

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

	st, loc, _ := alice.form(path, nil)
	if st != 303 || !strings.HasPrefix(loc, "/approvals/") || !strings.Contains(loc, "msg=Requested+again.") {
		t.Fatalf("request again: %d %q", st, loc)
	}
	newAP := strings.TrimPrefix(strings.SplitN(loc, "?", 2)[0], "/approvals/")
	ap, err := en.st.GetApproval(t.Context(), newAP)
	if err != nil || ap.RunID == runID || ap.State != "pending" {
		t.Fatalf("approval %+v %v", ap, err)
	}
	r, _ := en.st.GetRun(t.Context(), ap.RunID)
	if r.State != store.StatePendingApproval || r.ActionID != "mixed" || r.Ticket != "T-9" || !strings.Contains(r.Reason, "rotate keys") {
		t.Fatalf("new run %+v", r)
	}
	en.e.Wait()
	for _, p := range r.Parts {
		if p.State != "pending" {
			t.Errorf("part %s is %s: nothing may run before the approval", p.PartID, p.State)
		}
	}
	// The new approval page asks for the human decision, it is no stale page.
	_, body := alice.page("/approvals/" + newAP)
	if !strings.Contains(body, `form="approve"`) || strings.Contains(body, "Request again") {
		t.Error("the new request is not open for approval")
	}

	// A second press does not pile up requests.
	st, loc, _ = alice.form(path, nil)
	if st != 303 || !strings.Contains(loc, "/approvals/"+newAP) || !strings.Contains(loc, "already+exists") {
		t.Errorf("second press: %d %q", st, loc)
	}
	if runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{}); len(runs) != 2 {
		t.Errorf("%d runs", len(runs))
	}
	// A run that is not stale is refused.
	if st, _, _ := alice.form("/runs/"+ap.RunID+"/request-again", url.Values{}); st != 409 {
		t.Errorf("pending run: %d", st)
	}
}

func TestRequestAgainAPI(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	runID, _ := staleMixedRun(t, en)
	path := "/api/v1/runs/" + runID + "/request-again"
	alice := en.session("alice")

	tok := en.bearer(en.client("cl", store.Permissions{Actions: []string{"*"}, Cancel: true}))
	if st := tok.do("POST", path, nil, nil); st != 403 {
		t.Errorf("client token: %d", st)
	}
	if st := en.session("victor").do("POST", path, nil, nil); st != 403 {
		t.Errorf("viewer: %d", st)
	}
	noCSRF := *alice
	noCSRF.csrf = ""
	if st := noCSRF.do("POST", path, nil, nil); st != 403 {
		t.Errorf("without CSRF token: %d", st)
	}
	if st := alice.do("POST", "/api/v1/runs/nope/request-again", nil, nil); st != 404 {
		t.Errorf("unknown run: %d", st)
	}

	var rr runResponse
	if st := alice.do("POST", path, nil, &rr); st != 201 || rr.RunID == runID || rr.State != store.StatePendingApproval || rr.ApprovalURL == "" || rr.Deduped {
		t.Fatalf("request again: %d %+v", st, rr)
	}
	var again runResponse
	if st := alice.do("POST", path, nil, &again); st != 200 || !again.Deduped || again.RunID != rr.RunID {
		t.Errorf("second press: %d %+v", st, again)
	}
	if st := alice.do("POST", "/api/v1/runs/"+rr.RunID+"/request-again", nil, nil); st != 409 {
		t.Errorf("pending run: %d", st)
	}
	en.e.Wait()
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval {
		t.Errorf("new run is %s, it must wait for an approval", r.State)
	}
}

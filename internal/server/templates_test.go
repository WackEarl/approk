package server

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// deploy is the ad-hoc submission of a script that only differs in literals.
func deploy(n int, word string) map[string]any {
	code := "# --- main ---\nset -e\necho \"<i>deploying " + word + "</i>\"\nsleep 0." + string(rune('0'+n)) + "\ntrue\necho one\necho two\necho three\n"
	return map[string]any{"title": "deploy", "reason": "r", "parts": []any{map[string]any{
		"id": "main", "title": "main", "purpose": "deploy", "category": "safe", "executor": "local",
		"language": "bash", "code": code, "test": map[string]any{"run": "true"}}}}
}

// approvedAdhoc submits an ad-hoc script as bot and lets alice approve it.
func approvedAdhoc(t *testing.T, en *env, bot, alice *caller, sub map[string]any) string {
	t.Helper()
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", sub, &rr); st != 201 {
		t.Fatal(st)
	}
	if st := alice.do("POST", "/api/v1/approvals/"+approvalID(t, rr.ApprovalURL)+"/approve", map[string]any{}, nil); st != 200 {
		t.Fatalf("approve: %d", st)
	}
	en.waitRun(rr.RunID)
	return rr.RunID
}

func TestSimilarHintOnApprovalPage(t *testing.T) {
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	alice := en.session("alice")
	web := webLogin(t, en, "alice")
	for i, w := range []string{"alpha", "beta", "gamma"} {
		approvedAdhoc(t, en, bot, alice, deploy(i+1, w))
	}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", deploy(7, "delta"), &rr); st != 201 {
		t.Fatal(st)
	}
	apID := approvalID(t, rr.ApprovalURL)

	_, page := web.page("/approvals/" + apID)
	for _, want := range []string{"Similar earlier approvals", "approved 3 times before", "Save it as a template", "ignores comments", "Similar is not the same"} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	// The diff is exact and escaped: the new line is added, the old one removed.
	if !strings.Contains(page, `<span class="ln add">+ echo &#34;&lt;i&gt;deploying delta&lt;/i&gt;&#34;</span>`) ||
		!strings.Contains(page, `<span class="ln del">- echo &#34;&lt;i&gt;deploying gamma&lt;/i&gt;&#34;</span>`) || strings.Contains(page, "<i>deploying") {
		t.Errorf("diff of the approval page:\n%s", page)
	}
	// The hint is no way around the approval: the run still waits.
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval {
		t.Fatalf("state %s", r.State)
	}

	var got struct {
		Similar *engine.Similar `json:"similar"`
	}
	if st := alice.do("GET", "/api/v1/runs/"+rr.RunID+"/similar", nil, &got); st != 200 || got.Similar == nil ||
		got.Similar.Count != 3 || !got.Similar.Suggest || got.Similar.Best == nil || len(got.Similar.Diff) == 0 {
		t.Fatalf("%d %+v", st, got.Similar)
	}
	// Clients never see it (it shows the code of earlier runs), and neither do viewers.
	if st := bot.do("GET", "/api/v1/runs/"+rr.RunID+"/similar", nil, nil); st != 403 {
		t.Fatalf("a client read the hint: %d", st)
	}
	if st := en.session("victor").do("GET", "/api/v1/runs/"+rr.RunID+"/similar", nil, nil); st != 403 {
		t.Fatalf("a viewer read the hint: %d", st)
	}
	// Nor do the approval and run details of the API carry it.
	var ad map[string]any
	bot.do("GET", "/api/v1/approvals/"+apID, nil, &ad)
	if _, has := ad["similar"]; has {
		t.Fatalf("the approval detail of the API carries the hint: %v", ad)
	}

	// Another client: nothing to compare with.
	other := en.bearer(en.client("other", store.Permissions{SubmitAdhoc: true}))
	var rr2 runResponse
	other.do("POST", "/api/v1/runs", deploy(7, "delta"), &rr2)
	var none struct {
		Similar *engine.Similar `json:"similar"`
	}
	if st := alice.do("GET", "/api/v1/runs/"+rr2.RunID+"/similar", nil, &none); st != 200 || none.Similar != nil {
		t.Fatalf("hint across clients: %d %+v", st, none.Similar)
	}
	_, page = web.page("/approvals/" + approvalID(t, rr2.ApprovalURL))
	if strings.Contains(page, "Similar earlier approvals") {
		t.Fatal("the approval page of another client shows a hint")
	}
}

// A viewer may open the approval page, but the hint (it shows the code of
// earlier runs) is for approvers, like GET /runs/{id}/similar.
func TestSimilarHintNotForViewers(t *testing.T) {
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	alice := en.session("alice")
	for i, w := range []string{"alpha", "beta", "gamma"} {
		approvedAdhoc(t, en, bot, alice, deploy(i+1, w))
	}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", deploy(7, "delta"), &rr); st != 201 {
		t.Fatal(st)
	}
	path := "/approvals/" + approvalID(t, rr.ApprovalURL)

	_, page := webLogin(t, en, "alice").page(path)
	if !strings.Contains(page, "Similar earlier approvals") {
		t.Fatal("the approver does not get the hint")
	}
	st, page := webLogin(t, en, "victor").page(path)
	if st != 200 || !strings.Contains(page, "deploying delta") {
		t.Fatalf("a viewer cannot open the approval page: %d", st)
	}
	for _, leak := range []string{"Similar earlier approvals", "deploying gamma", "Save it as a template"} {
		if strings.Contains(page, leak) {
			t.Errorf("a viewer sees %q on the approval page", leak)
		}
	}
}

// After retention.archive the archive of a run is gone: that is an expected
// state, not a server error.
func TestSimilarWithoutArchive(t *testing.T) {
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	alice := en.session("alice")
	runID := approvedAdhoc(t, en, bot, alice, deploy(1, "alpha"))
	run, err := en.st.GetRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(run.ArchivePath, "action.json")
	os.Chmod(p, 0o600) // archives are read-only
	good, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Similar *engine.Similar `json:"similar"`
		Note    string          `json:"note"`
	}
	// Changed archive: the code hash does not match.
	if err := os.WriteFile(p, []byte(strings.Replace(string(good), "deploying", "deployed", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := alice.do("GET", "/api/v1/runs/"+runID+"/similar", nil, &got); st != 200 || got.Similar != nil || !strings.Contains(got.Note, "code hash") {
		t.Fatalf("changed archive: %d %+v %q", st, got.Similar, got.Note)
	}
	// Gone archive.
	os.Chmod(run.ArchivePath, 0o700)
	if err := os.RemoveAll(run.ArchivePath); err != nil {
		t.Fatal(err)
	}
	got.Note = ""
	if st := alice.do("GET", "/api/v1/runs/"+runID+"/similar", nil, &got); st != 200 || got.Similar != nil || !strings.Contains(got.Note, "gone") {
		t.Fatalf("gone archive: %d %+v %q", st, got.Similar, got.Note)
	}
	// Anything else is a real failure, not a note: broken JSON and a file the
	// server cannot read (the archive has to be put back first).
	os.Mkdir(run.ArchivePath, 0o700)
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := alice.do("GET", "/api/v1/runs/"+runID+"/similar", nil, nil); st != 500 {
		t.Fatalf("broken archive: %d, want 500", st)
	}
	if os.Geteuid() != 0 { // root reads anything
		if err := os.WriteFile(p, good, 0o000); err != nil {
			t.Fatal(err)
		}
		os.Chmod(p, 0o000)
		if st := alice.do("GET", "/api/v1/runs/"+runID+"/similar", nil, nil); st != 500 {
			t.Fatalf("unreadable archive: %d, want 500", st)
		}
		os.Chmod(p, 0o600)
	}
	// An unknown run is still a 404.
	if st := alice.do("GET", "/api/v1/runs/nope/similar", nil, nil); st != 404 {
		t.Fatalf("unknown run: %d", st)
	}
}

func TestSaveRunAsTemplate(t *testing.T) {
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true, Actions: []string{"*"}}))
	alice := en.session("alice")
	web := webLogin(t, en, "alice")
	runID := approvedAdhoc(t, en, bot, alice, deploy(1, "alpha"))
	body := map[string]any{"id": "deploy-web", "title": "Deploy web", "description": "routine"}

	// Only an approver. Clients and viewers cannot.
	if st := bot.do("POST", "/api/v1/runs/"+runID+"/template", body, nil); st != 403 {
		t.Fatalf("a client saved a template: %d", st)
	}
	if st := en.session("victor").do("POST", "/api/v1/runs/"+runID+"/template", body, nil); st != 403 {
		t.Fatalf("a viewer saved a template: %d", st)
	}
	if st, _, _ := webLogin(t, en, "victor").form("/runs/"+runID+"/template", url.Values{"id": {"x"}}); st != 403 {
		t.Fatalf("a viewer used the form: %d", st)
	}
	// A run that waits for approval cannot be saved.
	var pending runResponse
	bot.do("POST", "/api/v1/runs", deploy(2, "beta"), &pending)
	if st := alice.do("POST", "/api/v1/runs/"+pending.RunID+"/template", body, nil); st != 409 {
		t.Fatalf("a pending run was saved: %d", st)
	}

	var made struct {
		SubmissionID string `json:"submission_id"`
		ActionID     string `json:"action_id"`
		State        string `json:"state"`
		Deduped      bool   `json:"deduped"`
		ApprovalURL  string `json:"approval_url"`
	}
	if st := alice.do("POST", "/api/v1/runs/"+runID+"/template", body, &made); st != 201 || made.State != "pending" || made.ActionID != "deploy-web" || made.Deduped ||
		!strings.HasSuffix(made.ApprovalURL, "/submissions/"+made.SubmissionID) {
		t.Fatalf("%d %+v", st, made)
	}
	if st := alice.do("POST", "/api/v1/runs/"+runID+"/template", body, &made); st != 200 || !made.Deduped {
		t.Fatalf("again: %d %+v", st, made)
	}
	// Nothing is active before the storage review is approved.
	if st := bot.do("POST", "/api/v1/actions/deploy-web/runs", map[string]any{}, nil); st != 404 {
		t.Fatalf("a template that was not reviewed can be started: %d", st)
	}
	_, page := web.page("/submissions/" + made.SubmissionID)
	for _, want := range []string{"Storage review: Deploy web", "Saved from", runID, "deploying alpha", "Save action"} {
		if !strings.Contains(page, want) {
			t.Errorf("storage review page lacks %q", want)
		}
	}
	var sv struct {
		Submission store.SavedVersion `json:"submission"`
	}
	run, _ := en.st.GetRun(t.Context(), runID)
	if st := alice.do("GET", "/api/v1/action-submissions/"+made.SubmissionID, nil, &sv); st != 200 || sv.Submission.CodeHash != run.CodeHash {
		t.Fatalf("code hash of the template %q, of the run %q", sv.Submission.CodeHash, run.CodeHash)
	}
	// A client that is no approver can not approve it.
	if st := bot.do("POST", "/api/v1/action-submissions/"+made.SubmissionID+"/approve", nil, nil); st != 403 {
		t.Fatalf("a client approved the storage review: %d", st)
	}
	if st := alice.do("POST", "/api/v1/action-submissions/"+made.SubmissionID+"/approve", nil, nil); st != 200 {
		t.Fatalf("approve: %d", st)
	}
	// Every run of the template needs its own approval.
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/deploy-web/runs", map[string]any{}, &rr); st != 201 || rr.ApprovalURL == "" {
		t.Fatalf("run of the template: %d %+v", st, rr)
	}
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval || r.CodeHash != run.CodeHash {
		t.Fatalf("run of the template: %s %s", r.State, r.CodeHash)
	}
	// The ID is taken now.
	if st := alice.do("POST", "/api/v1/runs/"+runID+"/template", body, nil); st != 409 {
		t.Fatalf("an existing id: %d", st)
	}
	if st := alice.do("POST", "/api/v1/runs/"+runID+"/template", map[string]any{"id": "Not A Slug"}, nil); st != 400 {
		t.Fatalf("a bad id: %d", st)
	}
	if st := alice.do("POST", "/api/v1/runs/"+runID+"/template", map[string]any{"id": "x", "bogus": 1}, nil); st != 400 {
		t.Fatalf("an unknown field: %d", st)
	}
}

func TestSaveAsTemplateForm(t *testing.T) {
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true, Actions: []string{"*"}}))
	alice := en.session("alice")
	web := webLogin(t, en, "alice")
	runID := approvedAdhoc(t, en, bot, alice, deploy(1, "alpha"))

	_, page := web.page("/runs/" + runID)
	if !strings.Contains(page, `action="/runs/`+runID+`/template"`) || !strings.Contains(page, "Save as template") {
		t.Fatal("the run page has no form")
	}
	// Not offered to a viewer, for a fixed run, or for a run that waits.
	if _, p := webLogin(t, en, "victor").page("/runs/" + runID); strings.Contains(p, "Save as template") {
		t.Error("the form is offered to a viewer")
	}
	var fx runResponse
	bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{}, &fx)
	alice.do("POST", "/api/v1/approvals/"+approvalID(t, fx.ApprovalURL)+"/approve", map[string]any{}, nil)
	en.waitRun(fx.RunID)
	if _, p := web.page("/runs/" + fx.RunID); strings.Contains(p, "Save as template") {
		t.Error("the form is offered for a fixed run")
	}
	var pending runResponse
	bot.do("POST", "/api/v1/runs", deploy(5, "pending"), &pending)
	if _, p := web.page("/runs/" + pending.RunID); strings.Contains(p, "Save as template") {
		t.Error("the form is offered for a run that waits")
	}

	st, loc, _ := web.form("/runs/"+runID+"/template", url.Values{"id": {"deploy-form"}, "title": {"From the form"}})
	if st != 303 || !strings.HasPrefix(loc, "/submissions/") {
		t.Fatalf("%d %q", st, loc)
	}
	st, _, errPage := web.form("/runs/"+runID+"/template", url.Values{"id": {"hello"}})
	if st != 409 || !strings.Contains(errPage, "already an action") {
		t.Fatalf("a taken id: %d %s", st, errPage)
	}
	// Without the CSRF token the form does nothing.
	if st, _, _ := web.form("/runs/"+runID+"/template", url.Values{"id": {"other-id"}, "csrf": {"wrong"}}); st < 400 {
		t.Fatalf("a form without a valid CSRF token: %d", st)
	}
	if _, err := en.st.PendingSavedVersion(t.Context(), "other-id"); err == nil {
		t.Fatal("a template was created without a valid CSRF token")
	}
}

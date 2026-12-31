package server

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// shareDoc stores a Markdown document of the client bot (which needs the
// right share_document) and returns its id. A client can only attach its own
// documents to a request.
func shareDoc(t *testing.T, bot *caller, content string) string {
	t.Helper()
	var created map[string]string
	if st := bot.do("POST", "/api/v1/documents", map[string]any{"title": "Draft A or B", "format": "markdown", "content": content}, &created); st != 201 {
		t.Fatalf("share: %d %v", st, created)
	}
	return created["document_id"]
}

// A request can name a document: it must exist, the approval shows a link and
// a preview, and the same request with another document is another request.
func TestRunRequestWithDocument(t *testing.T) {
	t.Parallel()
	en := newEnv(t, action.Action{ID: "hello", Title: "Hello", Parts: []action.Part{part("p", action.Safe, "echo hi\n")}})
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, ShareDocument: true}))
	alice := webLogin(t, en, "alice")
	docID := shareDoc(t, bot, "# Spec\n\n| draft | choice |\n|---|---|\n| A | yes |\n\n```go\nfunc main() {}\n```\n")

	var e map[string]any
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"document_id": "nope"}, &e); st != 400 || e["code"] != "validation_failed" || !strings.Contains(fmt.Sprint(e), "no such document") {
		t.Fatalf("unknown document: %d %v", st, e)
	}

	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"document_id": docID, "reason": "pick a draft"}, &rr); st != 201 {
		t.Fatalf("request: %d", st)
	}
	apID := approvalID(t, rr.ApprovalURL)
	_, page := alice.page("/approvals/" + apID)
	for _, want := range []string{`href="/documents/` + docID + `"`, "Draft A or B", `aria-label="Document preview"`, "<th>draft</th>", "<td>yes</td>", "func main() {}"} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	if strings.Index(page, `id="attached-h"`) > strings.Index(page, `id="approve"`) {
		t.Error("the document comes after the parts: read it before deciding")
	}
	var got struct {
		Run store.Run `json:"run"`
	}
	if st := bot.do("GET", "/api/v1/runs/"+rr.RunID, nil, &got); st != 200 || got.Run.DocumentID != docID {
		t.Fatalf("run: %d %+v", st, got.Run)
	}
	_, runPage := alice.page("/runs/" + rr.RunID)
	if !strings.Contains(runPage, `href="/documents/`+docID+`"`) {
		t.Error("the run page does not link the document")
	}

	// Same request and document: the open one. Without the document, or with
	// another one: a request of its own, because the approver must see what it names.
	var again runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"document_id": docID, "reason": "pick a draft"}, &again); st != 200 || !again.Deduped || again.RunID != rr.RunID {
		t.Fatalf("same request: %d %+v", st, again)
	}
	var other runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "pick a draft"}, &other); st != 201 || other.RunID == rr.RunID {
		t.Fatalf("request without the document: %d %+v", st, other)
	}

	// The approval says who attached the document and that approk did not check it.
	for _, want := range []string{"Attached by client", "approk has not checked it"} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}

	// Another client cannot attach it: the answer is the one for a missing document.
	thief := en.bearer(en.client("thief", store.Permissions{Actions: []string{"*"}}))
	var foreign, missing map[string]any
	if st := thief.do("POST", "/api/v1/actions/hello/runs", map[string]any{"document_id": docID}, &foreign); st != 400 || !strings.Contains(fmt.Sprint(foreign), "no such document") {
		t.Fatalf("foreign document: %d %v", st, foreign)
	}
	if st := thief.do("POST", "/api/v1/actions/hello/runs", map[string]any{"document_id": "nope"}, &missing); st != 400 || strings.ReplaceAll(fmt.Sprint(foreign), docID, "ID") != strings.ReplaceAll(fmt.Sprint(missing), "nope", "ID") {
		t.Fatalf("the answers differ:\n%v\n%v", foreign, missing)
	}

	// The retention may have removed the document: the approval says so.
	if err := en.st.RemoveDocument(t.Context(), docID); err != nil {
		t.Fatal(err)
	}
	st, page := alice.page("/approvals/" + apID)
	if st != 200 || !strings.Contains(page, "not available any more") {
		t.Fatalf("approval after the document is gone: %d", st)
	}
}

// Approve takes an optional comment, like Deny. The requester reads it in the
// approval of the run; deny_reason stays as the old name for a denial.
func TestApproveAndDenyWithComment(t *testing.T) {
	t.Parallel()
	en := newEnv(t, action.Action{ID: "hello", Title: "Hello", Parts: []action.Part{part("p", action.Safe, "echo hi\n")}})
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	alice := en.session("alice")
	request := func(reason string) (string, string) {
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": reason}, &rr); st != 201 {
			t.Fatalf("request: %d", st)
		}
		return rr.RunID, approvalID(t, rr.ApprovalURL)
	}
	approvalOf := func(runID string) store.Approval {
		var out struct {
			Approval store.Approval `json:"approval"`
		}
		if st := bot.do("GET", "/api/v1/runs/"+runID, nil, &out); st != 200 {
			t.Fatal(st)
		}
		return out.Approval
	}

	runID, apID := request("one")
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"comment": "  take draft B  "}, nil); st != 200 {
		t.Fatal(st)
	}
	en.waitRun(runID)
	if ap := approvalOf(runID); ap.State != "approved" || ap.Comment != "take draft B" || ap.DenyReason != "" {
		t.Fatalf("approved: %+v", ap)
	}

	runID, apID = request("two")
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/deny", map[string]any{"comment": "too early"}, nil); st != 200 {
		t.Fatal(st)
	}
	if ap := approvalOf(runID); ap.State != "denied" || ap.Comment != "too early" || ap.DenyReason != "too early" {
		t.Fatalf("denied with comment: %+v", ap)
	}
	runID, apID = request("three")
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/deny", map[string]any{"reason": "old name"}, nil); st != 200 {
		t.Fatal(st)
	}
	if ap := approvalOf(runID); ap.Comment != "old name" || ap.DenyReason != "old name" {
		t.Fatalf("denied with reason: %+v", ap)
	}

	// A comment is cut to 2000 characters, not refused.
	runID, apID = request("four")
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"comment": strings.Repeat("ä", 2500)}, nil); st != 200 {
		t.Fatal(st)
	}
	en.waitRun(runID)
	if ap := approvalOf(runID); len([]rune(ap.Comment)) != 2000 {
		t.Fatalf("comment of %d characters", len([]rune(ap.Comment)))
	}

	// The audit log has it, and the MCP status gives the requester both names.
	runID, apID = request("five")
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"comment": "go"}, nil); st != 200 {
		t.Fatal(st)
	}
	en.waitRun(runID)
	var audit struct {
		Entries []struct {
			Event  string `json:"event"`
			Detail string `json:"details"`
		} `json:"entries"`
	}
	if st := alice.do("GET", "/api/v1/audit?event=approved&run="+runID, nil, &audit); st != 200 || len(audit.Entries) != 1 || !strings.Contains(audit.Entries[0].Detail, `comment="go"`) {
		t.Fatalf("audit: %d %+v", st, audit)
	}
	cs := en.mcp(en.client("mcpbot", store.Permissions{Actions: []string{"*"}}))
	out, isErr, text := call(t, cs, "approk_run_action", map[string]any{"action": "hello", "reason": "via mcp"})
	if isErr {
		t.Fatal(text)
	}
	if st := alice.do("POST", "/api/v1/approvals/"+approvalID(t, out["approval_url"].(string))+"/approve", map[string]any{"comment": "ok via mcp"}, nil); st != 200 {
		t.Fatal(st)
	}
	got, _, text := call(t, cs, "approk_get_approval", map[string]any{"run_id": out["run_id"]})
	if ap, _ := got["approval"].(map[string]any); ap == nil || ap["comment"] != "ok via mcp" {
		t.Fatalf("mcp status: %s", text)
	}
}

// The web form has one comment field for both buttons; the second step of an
// irreversible approval keeps the text.
func TestWebCommentOnApproveAndDeny(t *testing.T) {
	t.Parallel()
	en := newEnv(t,
		action.Action{ID: "hello", Title: "Hello", Parts: []action.Part{part("p", action.Safe, "echo hi\n")}},
		action.Action{ID: "wipe", Title: "Wipe", Parts: []action.Part{part("wipe", action.Irreversible, "echo wiped\n")}})
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	alice := webLogin(t, en, "alice")
	request := func(id string) (string, string) {
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/"+id+"/runs", map[string]any{"reason": "x"}, &rr); st != 201 {
			t.Fatalf("request: %d", st)
		}
		return rr.RunID, approvalID(t, rr.ApprovalURL)
	}
	_, helloAp := request("hello")
	_, page := alice.page("/approvals/" + helloAp)
	for _, want := range []string{`name="comment" form="approve"`, `formaction="/approvals/`} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}

	runID, apID := request("wipe")
	// First step: the confirmation page carries the comment on.
	st, _, body := alice.form("/approvals/"+apID+"/approve", url.Values{"cat_wipe": {"irreversible"}, "comment": {"draft B, please"}})
	if st != 200 || !strings.Contains(body, `name="comment" value="draft B, please"`) {
		t.Fatalf("confirmation page: %d", st)
	}
	st, _, _ = alice.form("/approvals/"+apID+"/approve", url.Values{"cat_wipe": {"irreversible"}, "confirm": {"irreversible"}, "comment": {"draft B, please"}})
	if st != 303 {
		t.Fatal(st)
	}
	en.waitRun(runID)
	if ap, _ := en.st.GetApproval(t.Context(), apID); ap.Comment != "draft B, please" {
		t.Fatalf("%+v", ap)
	}
	_, shown := alice.page("/approvals/" + apID)
	if !strings.Contains(shown, "<dt>Comment</dt><dd class=\"comment-text\">draft B, please</dd>") {
		t.Error("the decided approval does not show the comment")
	}

	apID = helloAp
	if st, _, _ := alice.form("/approvals/"+apID+"/deny", url.Values{"comment": {"not this one"}}); st != 303 {
		t.Fatal(st)
	}
	if ap, _ := en.st.GetApproval(t.Context(), apID); ap.Comment != "not this one" || ap.DenyReason != "not this one" {
		t.Fatalf("%+v", ap)
	}
}

// Reviews of stored actions take the same comment, in the API and in the web
// form; an approval without a body still works.
func TestSubmissionDecisionComment(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAction: true}))
	alice, web := en.session("alice"), webLogin(t, en, "alice")
	submit := func(id string) string {
		def := map[string]any{"id": id, "title": id, "parts": []any{map[string]any{
			"id": "a", "title": "a", "purpose": "p", "category": "safe", "executor": "local", "language": "bash",
			"code": "# --- a ---\necho " + id, "test": map[string]any{"run": "true"}}}}
		var sub map[string]any
		if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
			t.Fatal(st, sub)
		}
		return sub["submission_id"].(string)
	}
	version := func(id string) store.SavedVersion {
		var out struct {
			Submission store.SavedVersion `json:"submission"`
		}
		if st := bot.do("GET", "/api/v1/action-submissions/"+id, nil, &out); st != 200 {
			t.Fatal(st)
		}
		return out.Submission
	}

	id := submit("one")
	if st := alice.do("POST", "/api/v1/action-submissions/"+id+"/approve", map[string]any{"comment": "looks right"}, nil); st != 200 {
		t.Fatal(st)
	}
	if v := version(id); v.State != store.VersionActive || v.Comment != "looks right" || v.DenyReason != "" {
		t.Fatalf("approved: %+v", v)
	}
	id = submit("two")
	if st := alice.do("POST", "/api/v1/action-submissions/"+id+"/deny", map[string]any{"comment": "wrong name"}, nil); st != 200 {
		t.Fatal(st)
	}
	if v := version(id); v.State != store.VersionDenied || v.Comment != "wrong name" || v.DenyReason != "wrong name" {
		t.Fatalf("denied: %+v", v)
	}
	id = submit("three")
	if st := alice.do("POST", "/api/v1/action-submissions/"+id+"/deny", map[string]any{"reason": "old name"}, nil); st != 200 {
		t.Fatal(st)
	}
	if v := version(id); v.Comment != "old name" || v.DenyReason != "old name" {
		t.Fatalf("denied with reason: %+v", v)
	}
	id = submit("four")
	if st, _, _ := web.form("/submissions/"+id+"/approve", url.Values{"comment": {"from the form"}}); st != 303 {
		t.Fatal(st)
	}
	if v := version(id); v.State != store.VersionActive || v.Comment != "from the form" {
		t.Fatalf("web approve: %+v", v)
	}
	id = submit("five")
	if st, _, _ := web.form("/submissions/"+id+"/deny", url.Values{"comment": {"no thanks"}}); st != 303 {
		t.Fatal(st)
	}
	if v := version(id); v.State != store.VersionDenied || v.DenyReason != "no thanks" {
		t.Fatalf("web deny: %+v", v)
	}
	id = submit("six")
	_, page := web.page("/submissions/" + id)
	if !strings.Contains(page, `name="comment" form="approve"`) || !strings.Contains(page, `formaction="/submissions/`+id+`/deny"`) {
		t.Error("the submission page has no comment field for both buttons")
	}
	if st := alice.do("POST", "/api/v1/action-submissions/"+id+"/approve", nil, nil); st != 200 {
		t.Fatalf("approve without a body: %d", st)
	}
}

// An ad-hoc request and the MCP tools take the document as well.
func TestAdhocAndMCPRequestsWithDocument(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	tok := en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAdhoc: true, ShareDocument: true})
	docID := shareDoc(t, en.bearer(tok), "# Design\n")
	cs := en.mcp(tok)
	out, isErr, text := call(t, cs, "approk_run_action", map[string]any{"action": "hello", "document_id": docID})
	if isErr {
		t.Fatal(text)
	}
	run, err := en.st.GetRun(t.Context(), out["run_id"].(string))
	if err != nil || run.DocumentID != docID {
		t.Fatalf("%+v %v", run, err)
	}
	if _, isErr, text := call(t, cs, "approk_run_action", map[string]any{"action": "hello", "document_id": "missing"}); !isErr || !strings.Contains(text, "no such document") {
		t.Fatalf("unknown document over MCP: %s", text)
	}
	sub := map[string]any{"title": "Check disk", "reason": "test", "document_id": docID, "parts": []any{map[string]any{
		"id": "df", "title": "df", "purpose": "show disk", "category": "safe", "executor": "local", "language": "bash",
		"code": "df -h", "test": map[string]any{"run": "true"}}}}
	out, isErr, text = call(t, cs, "approk_submit_script", sub)
	if isErr {
		t.Fatal(text)
	}
	if run, err = en.st.GetRun(t.Context(), out["run_id"].(string)); err != nil || run.DocumentID != docID {
		t.Fatalf("ad-hoc over MCP: %+v %v", run, err)
	}

	bot := en.bearer(tok) // the client that shared the document
	sub["title"] = "Check disk again"
	sub["parts"].([]any)[0].(map[string]any)["code"] = "df -h /" // not a duplicate of the MCP request above
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", sub, &rr); st != 201 {
		t.Fatalf("ad-hoc over REST: %d", st)
	}
	if run, err = en.st.GetRun(t.Context(), rr.RunID); err != nil || run.DocumentID != docID {
		t.Fatalf("ad-hoc over REST: %+v %v", run, err)
	}
	sub["document_id"] = "missing"
	sub["title"] = "Check disk third"
	if st := bot.do("POST", "/api/v1/runs", sub, nil); st != 400 {
		t.Fatalf("unknown document for an ad-hoc run: %d", st)
	}
}

// requestWithDocument shares a document with a table and a code block, asks
// for the action "hello" with it and returns the id of the approval.
func requestWithDocument(t *testing.T, en *env) string {
	t.Helper()
	bot := en.bearer(en.client("doc-bot", store.Permissions{Actions: []string{"hello"}, ShareDocument: true}))
	docID := shareDoc(t, bot, "# Design\n\n| draft | choice |\n|---|---|\n| A | no |\n| B | yes |\n\n```sh\nmake release\n```\n")
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"document_id": docID, "reason": "pick a draft"}, &rr); st != 201 {
		t.Fatalf("request with a document: %d", st)
	}
	return approvalID(t, rr.ApprovalURL)
}

// With two approvals needed the comment of the first approver stays visible:
// in the votes of the API and on the approval page, after the second one decided.
func TestCommentOfEarlierVoteIsKept(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	en.cfg.Approvals.MinApprovals = 2
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{}, &rr); st != 201 {
		t.Fatalf("request: %d", st)
	}
	apID := approvalID(t, rr.ApprovalURL)
	alice, adm := webLogin(t, en, "alice"), en.session("admin")
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"comment": "first: draft A"}, nil); st != 200 {
		t.Fatalf("first: %d", st)
	}
	if st := adm.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"comment": "second: agreed"}, nil); st != 200 {
		t.Fatalf("second: %d", st)
	}
	var got struct {
		Approval struct {
			Comment string       `json:"comment"`
			Votes   []store.Vote `json:"votes"`
		} `json:"approval"`
	}
	if st := bot.do("GET", "/api/v1/runs/"+rr.RunID, nil, &got); st != 200 {
		t.Fatalf("run: %d", st)
	}
	comments := map[string]string{}
	for _, v := range got.Approval.Votes {
		comments[v.Username] = v.Comment
	}
	if got.Approval.Comment != "alice: first: draft A\nadmin: second: agreed" || comments["alice"] != "first: draft A" || comments["admin"] != "second: agreed" {
		t.Fatalf("comment %q votes %v", got.Approval.Comment, comments)
	}
	_, page := alice.page("/approvals/" + apID)
	if !strings.Contains(page, "first: draft A") || !strings.Contains(page, "second: agreed") {
		t.Errorf("the approval page lacks a comment:\n%s", page)
	}
}

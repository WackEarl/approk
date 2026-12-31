package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

const (
	secretPin  = "s3cr3t-pin-4711"
	dryRunPlan = "[open/dryrun] plan: would open the vault"
)

// vault has a secret parameter: no tool may ever show its value.
func vault() action.Action {
	return action.Action{ID: "vault", Title: "Open the vault",
		Params: []action.Param{{Name: "who", Type: "string"}, {Name: "pin", Type: "string", Secret: true}},
		Parts:  []action.Part{dryPart("open", action.Safe, `echo "opening with $APPROK_PARAM_PIN"`)}}
}

// mcpReviews has a run of the client "bot" (secret parameter) that waits for
// approval, a review of it asked of "second", and MCP sessions for second, for
// a third reviewer "third" and for "plain", a client without the right.
type mcpReviews struct {
	en                    *env
	botREST, secondREST   *caller
	second, third, plain  *mcp.ClientSession
	bot                   *mcp.ClientSession
	runID, apID, reviewID string
	review                store.Review
}

func newMCPReviews(t *testing.T) *mcpReviews {
	t.Helper()
	m := &mcpReviews{en: newEnv(t, hello(), vault())}
	en := m.en
	botTok := en.client("bot", store.Permissions{Actions: []string{"hello", "vault"}, Review: true})
	secondTok := en.client("second", store.Permissions{Review: true})
	m.botREST, m.secondREST = en.bearer(botTok), en.bearer(secondTok)
	m.bot, m.second = en.mcp(botTok), en.mcp(secondTok)
	m.third = en.mcp(en.client("third", store.Permissions{Review: true}))
	m.plain = en.mcp(en.client("plain", store.Permissions{Actions: []string{"hello"}}))

	var rr runResponse
	if st := m.botREST.do("POST", "/api/v1/actions/vault/runs", map[string]any{"params": map[string]any{"who": "world", "pin": secretPin}, "reason": "test"}, &rr); st != 201 {
		t.Fatal(st)
	}
	m.runID, m.apID = rr.RunID, approvalID(t, rr.ApprovalURL)
	// The plan of the dry run, as the executor leaves it in the archive. It is
	// written here so that the test does not depend on a sandbox (Landlock).
	run, err := en.st.GetRun(t.Context(), m.runID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.ArchivePath, "dryrun.log"), []byte(dryRunPlan+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var made reviewResp
	if st := en.session("alice").do("POST", "/api/v1/runs/"+m.runID+"/reviews", map[string]any{"reviewer": "second"}, &made); st != 201 {
		t.Fatal(st)
	}
	m.reviewID, m.review = made.Review.ID, made.Review.Review
	return m
}

// answerArgs are valid arguments of approk_answer_review.
func (m *mcpReviews) answerArgs(over map[string]any) map[string]any {
	a := map[string]any{"review_id": m.reviewID, "result": "ok", "code_hash": m.review.CodeHash, "params_hash": m.review.ParamsHash}
	for k, v := range over {
		if v == nil {
			delete(a, k)
		} else {
			a[k] = v
		}
	}
	return a
}

// callErr calls a tool that has to fail, as a tool error (the model can read
// it) or as a protocol error, and returns its text.
func callErr(t *testing.T, cs *mcp.ClientSession, name string, args any) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error()
	}
	if !res.IsError {
		t.Fatalf("%s(%v) was not refused", name, args)
	}
	return res.Content[0].(*mcp.TextContent).Text
}

var reviewTools = []string{"approk_list_reviews", "approk_get_review", "approk_answer_review"}

func TestMCPReviewToolsFollowTheRight(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)
	for name, cs := range map[string]*mcp.ClientSession{"second": m.second, "third": m.third, "bot": m.bot} {
		tools := toolNames(t, cs)
		for _, want := range reviewTools {
			if tools[want] == nil {
				t.Errorf("%s: missing %s", name, want)
			}
		}
		for _, ro := range []string{"approk_list_reviews", "approk_get_review"} {
			if tl := tools[ro]; tl != nil && (tl.Annotations == nil || !tl.Annotations.ReadOnlyHint) {
				t.Errorf("%s: %s is not marked read only", name, ro)
			}
		}
	}

	// Without the right the tools are not listed and not callable, and the
	// right is read at every request: a client that loses it loses the tools.
	tools := toolNames(t, m.plain)
	for _, name := range reviewTools {
		if tools[name] != nil {
			t.Errorf("plain: %s is listed", name)
		}
		callErr(t, m.plain, name, map[string]any{"review_id": m.reviewID, "result": "ok", "code_hash": "x", "params_hash": "y"})
	}
	if v, err := m.en.st.ReviewByID(t.Context(), m.reviewID); err != nil || v.State != store.ReviewRequested {
		t.Fatalf("a client without the right changed the review: %+v %v", v, err)
	}

	// Nothing here approves, denies or cancels.
	for name := range toolNames(t, m.second) {
		if strings.Contains(name, "approve") || strings.Contains(name, "deny") || strings.Contains(name, "cancel") {
			t.Errorf("a reviewer is offered %s", name)
		}
	}
}

// The right is checked in the functions the REST handlers and the tools
// share, not only by listing the tools.
func TestReviewFunctionsNeedTheRight(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)
	plain, err := m.en.st.ActiveClientByName(t.Context(), "plain")
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]*principal{
		"client without the right": {client: plain},
		"user":                     {user: &store.User{Username: "alice"}},
	} {
		if _, err := m.en.s.reviewList(t.Context(), p, true, ""); !errors.Is(err, engine.ErrForbidden) {
			t.Errorf("%s: list: %v", name, err)
		}
		if _, err := m.en.s.reviewDetail(t.Context(), p, m.reviewID); !errors.Is(err, engine.ErrForbidden) {
			t.Errorf("%s: detail: %v", name, err)
		}
		if _, err := m.en.s.reviewAnswer(t.Context(), p, m.reviewID, engine.ReviewInput{Result: "ok", CodeHash: m.review.CodeHash, ParamsHash: m.review.ParamsHash}); !errors.Is(err, engine.ErrForbidden) {
			t.Errorf("%s: answer: %v", name, err)
		}
	}
	if v, _ := m.en.st.ReviewByID(t.Context(), m.reviewID); v.State != store.ReviewRequested {
		t.Fatalf("review state %s", v.State)
	}
}

// decode reads a JSON text into a generic value.
func decode(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return v
}

func TestMCPReviewListAndGetMatchREST(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)

	out, isErr, text := call(t, m.second, "approk_list_reviews", map[string]any{})
	if isErr {
		t.Fatal(text)
	}
	var rest any
	if st := m.secondREST.do("GET", "/api/v1/reviews", nil, &rest); st != 200 {
		t.Fatal(st)
	}
	if !reflect.DeepEqual(decode(t, text), rest) {
		t.Fatalf("list differs from GET /reviews:\n%s\n%v", text, rest)
	}
	list, _ := out["reviews"].([]any)
	if len(list) != 1 {
		t.Fatalf("%v", out)
	}
	it := list[0].(map[string]any)
	for k, want := range map[string]any{"id": m.reviewID, "run_id": m.runID, "action": "vault", "state": store.ReviewRequested, "run_state": store.StatePendingApproval} {
		if it[k] != want {
			t.Errorf("%s = %v, want %v", k, it[k], want)
		}
	}
	if s, _ := it["requested_at"].(string); s == "" || strings.HasPrefix(s, "0001") {
		t.Errorf("requested_at %v", it["requested_at"])
	}

	detail, isErr, dtext := call(t, m.second, "approk_get_review", map[string]any{"review_id": m.reviewID})
	if isErr {
		t.Fatal(dtext)
	}
	var restDetail any
	if st := m.secondREST.do("GET", "/api/v1/reviews/"+m.reviewID, nil, &restDetail); st != 200 {
		t.Fatal(st)
	}
	if !reflect.DeepEqual(decode(t, dtext), restDetail) {
		t.Fatalf("get differs from GET /reviews/{id}:\n%s\n%v", dtext, restDetail)
	}
	if detail["valid"] != true {
		t.Errorf("valid: %v", detail["valid"])
	}
	// The reviewer sees the complete code of the archived action and the hashes
	// to repeat.
	if !strings.Contains(dtext, "opening with") {
		t.Errorf("the code of the action is missing:\n%s", dtext)
	}

	// What the approver reads with the approval: the reason, the deadline and
	// the plan of the dry run. The hint about similar earlier approvals is for
	// approvers only and is not part of it.
	if rev := detail["review"].(map[string]any); rev["reason"] != "test" {
		t.Errorf("reason %v", rev["reason"])
	}
	ap, err := m.en.st.ApprovalByRun(t.Context(), m.runID)
	if err != nil {
		t.Fatal(err)
	}
	app, _ := detail["approval"].(map[string]any)
	if app["state"] != "pending" || app["expires_at"] != ap.ExpiresAt.UTC().Format(time.RFC3339Nano) {
		t.Errorf("approval %v, deadline of the approval %s", app, ap.ExpiresAt)
	}
	if log, _ := detail["dry_run_log"].(string); !strings.Contains(log, dryRunPlan) || detail["dry_run_log_truncated"] != false {
		t.Errorf("dry-run log %q %v", detail["dry_run_log"], detail["dry_run_log_truncated"])
	}
	for k := range detail {
		if strings.Contains(k, "similar") {
			t.Errorf("a reviewer got %s", k)
		}
	}
	rev := detail["review"].(map[string]any)
	if rev["code_hash"] != m.review.CodeHash || rev["params_hash"] != m.review.ParamsHash {
		t.Errorf("hashes %v", rev)
	}
	if run := detail["run"].(map[string]any); run["id"] != m.runID || run["state"] != store.StatePendingApproval {
		t.Errorf("run %v", run)
	}
}

// A secret parameter never reaches a reviewer: not as the value, not in a
// hash that could be used to guess it.
func TestMCPReviewNeverShowsASecret(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)
	run, err := m.en.st.GetRun(t.Context(), m.runID)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	_, _, text := call(t, m.second, "approk_list_reviews", map[string]any{"all": true})
	seen = append(seen, text)
	detail, _, text := call(t, m.second, "approk_get_review", map[string]any{"review_id": m.reviewID})
	seen = append(seen, text)
	_, _, text = call(t, m.second, "approk_answer_review", m.answerArgs(map[string]any{"result": "failed", "comment": "looks wrong"}))
	seen = append(seen, text)
	for _, text := range seen {
		for _, leak := range []string{secretPin, run.ParamsHash} {
			if leak != "" && strings.Contains(text, leak) {
				t.Errorf("%q leaks:\n%s", leak, text)
			}
		}
	}
	params := detail["run"].(map[string]any)["params"].(map[string]any)
	if params["pin"] != "***" || params["who"] != "world" {
		t.Errorf("params %v", params)
	}
	// The review is bound to the masked parameters.
	if ph := detail["review"].(map[string]any)["params_hash"]; ph != store.ParamsViewHash(run.Params) || ph == run.ParamsHash {
		t.Errorf("params_hash %v", ph)
	}
}

func TestMCPReviewAnswerFlow(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)
	approvalState := func() string {
		ap, err := m.en.st.GetApproval(t.Context(), m.apID)
		if err != nil {
			t.Fatal(err)
		}
		return ap.State
	}
	was := approvalState()

	out, isErr, text := call(t, m.second, "approk_answer_review", m.answerArgs(map[string]any{"result": "failed", "comment": "  writes to the wrong host "}))
	if isErr {
		t.Fatal(text)
	}
	v, _ := out["review"].(map[string]any)
	if v["state"] != store.ReviewFailed || v["comment"] != "writes to the wrong host" || v["id"] != m.reviewID {
		t.Fatalf("%v", out)
	}

	// It is audited like the REST answer, as the client.
	es, err := m.en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "review_submitted", Limit: 10})
	if err != nil || len(es) != 1 || es[0].Actor != "client:second" || es[0].RunID != m.runID || !strings.Contains(es[0].Details, "result=failed") {
		t.Fatalf("audit %+v %v", es, err)
	}

	// The approver sees it as for an answer over REST: a valid failed review.
	var ad approvalDetail
	if st := m.en.session("alice").do("GET", "/api/v1/approvals/"+m.apID, nil, &ad); st != 200 || len(ad.Reviews) != 1 || !ad.Reviews[0].Valid || ad.Reviews[0].State != store.ReviewFailed {
		t.Fatal(st, ad.Reviews)
	}

	// An answered review is no longer open, but it is listed with a state
	// filter and with all.
	out, _, _ = call(t, m.second, "approk_list_reviews", nil)
	if l, _ := out["reviews"].([]any); len(l) != 0 {
		t.Fatalf("open: %v", out)
	}
	for _, a := range []map[string]any{{"all": true}, {"state": "failed"}} {
		out, _, _ = call(t, m.second, "approk_list_reviews", a)
		if l, _ := out["reviews"].([]any); len(l) != 1 {
			t.Fatalf("%v: %v", a, out)
		}
	}
	out, _, _ = call(t, m.second, "approk_list_reviews", map[string]any{"state": "ok"})
	if l, _ := out["reviews"].([]any); len(l) != 0 {
		t.Fatalf("state ok: %v", out)
	}

	// The answer can be changed while the run waits; the last one counts.
	if _, isErr, text := call(t, m.second, "approk_answer_review", m.answerArgs(nil)); isErr {
		t.Fatal(text)
	}
	if v, _ := m.en.st.ReviewByID(t.Context(), m.reviewID); v.State != store.ReviewOK {
		t.Fatalf("%+v", v)
	}
	out, _, _ = call(t, m.second, "approk_list_reviews", map[string]any{"state": "ok"})
	if l, _ := out["reviews"].([]any); len(l) != 1 {
		t.Fatalf("state ok: %v", out)
	}

	// A review never decides: the run still waits for the person.
	if got := approvalState(); got != was || got != "pending" {
		t.Fatalf("approval %s, was %s", got, was)
	}
	if r, _ := m.en.st.GetRun(t.Context(), m.runID); r.State != store.StatePendingApproval {
		t.Fatalf("run %s", r.State)
	}
}

func TestMCPReviewOfAnotherClientDoesNotExist(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)

	// "third" has the right, but the review was not asked of it. The same for
	// the client that requested the run.
	for name, cs := range map[string]*mcp.ClientSession{"third": m.third, "bot": m.bot} {
		out, isErr, text := call(t, cs, "approk_list_reviews", map[string]any{"all": true})
		if l, _ := out["reviews"].([]any); isErr || len(l) != 0 {
			t.Errorf("%s lists the review of another client: %s", name, text)
		}
		if text := callErr(t, cs, "approk_get_review", map[string]any{"review_id": m.reviewID}); !strings.Contains(text, "not_found") || strings.Contains(text, m.runID) {
			t.Errorf("%s read the review of another client: %s", name, text)
		}
		if text := callErr(t, cs, "approk_answer_review", m.answerArgs(nil)); !strings.Contains(text, "not_found") {
			t.Errorf("%s answered the review of another client: %s", name, text)
		}
	}
	// An unknown ID looks the same.
	if text := callErr(t, m.second, "approk_get_review", map[string]any{"review_id": "nope"}); !strings.Contains(text, "not_found") {
		t.Error(text)
	}
	if v, _ := m.en.st.ReviewByID(t.Context(), m.reviewID); v.State != store.ReviewRequested {
		t.Fatalf("another client changed the review: %+v", v)
	}
	if es, _ := m.en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "review_submitted", Limit: 10}); len(es) != 0 {
		t.Fatalf("audit %+v", es)
	}
}

func TestMCPReviewAnswerRefusals(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)

	for name, c := range map[string]struct {
		over map[string]any
		want string
	}{
		"other code hash":   {map[string]any{"code_hash": "x" + m.review.CodeHash}, "conflict"},
		"other params hash": {map[string]any{"params_hash": "x" + m.review.ParamsHash}, "conflict"},
		"hash of the real values": {map[string]any{"params_hash": func() string {
			r, _ := m.en.st.GetRun(t.Context(), m.runID)
			return r.ParamsHash
		}()}, "conflict"},
		"failed without comment": {map[string]any{"result": "failed"}, "needs a comment"},
		"failed, blank comment":  {map[string]any{"result": "failed", "comment": " \n\t "}, "needs a comment"},
		"comment too long":       {map[string]any{"result": "failed", "comment": strings.Repeat("a", engine.MaxReviewComment+1)}, "2000"},
		"bad result":             {map[string]any{"result": "maybe"}, "result"},
		"empty code hash":        {map[string]any{"code_hash": ""}, "hash"},
		"no params hash":         {map[string]any{"params_hash": nil}, "params_hash"},
		"unknown argument":       {map[string]any{"approve": true}, ""},
	} {
		text := callErr(t, m.second, "approk_answer_review", m.answerArgs(c.over))
		if !strings.Contains(text, c.want) {
			t.Errorf("%s: %s", name, text)
		}
	}
	// The longest comment is fine.
	if _, isErr, text := call(t, m.second, "approk_answer_review", m.answerArgs(map[string]any{"result": "failed", "comment": strings.Repeat("a", engine.MaxReviewComment)})); isErr {
		t.Fatal(text)
	}
	// None of the refused answers was recorded: only the last one is.
	if es, _ := m.en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "review_submitted", Limit: 10}); len(es) != 1 {
		t.Fatalf("audit %+v", es)
	}

	// Not a valid state filter.
	if text := callErr(t, m.second, "approk_list_reviews", map[string]any{"state": "pending"}); !strings.Contains(text, "state") {
		t.Error(text)
	}
}

// The review is bound to the run it was asked about: a review of other code
// or parameters than the run has now is shown as not valid, and an answer is
// refused even with the hashes of that review.
func TestMCPReviewOfAChangedRun(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)
	third, err := m.en.st.ActiveClientByName(t.Context(), "third")
	if err != nil {
		t.Fatal(err)
	}
	stale := &store.Review{ID: "stale", RunID: m.runID, ReviewerClientID: third.ID, CodeHash: "old-code", ParamsHash: "old-params", RequestedBy: "user:alice"}
	if err := m.en.st.CreateReview(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	detail, isErr, text := call(t, m.third, "approk_get_review", map[string]any{"review_id": "stale"})
	if isErr || detail["valid"] != false {
		t.Fatalf("%v %s", isErr, text)
	}
	text = callErr(t, m.third, "approk_answer_review", map[string]any{"review_id": "stale", "result": "ok", "code_hash": "old-code", "params_hash": "old-params"})
	if !strings.Contains(text, "conflict") {
		t.Fatal(text)
	}
	if v, _ := m.en.st.ReviewByID(t.Context(), "stale"); v.State != store.ReviewRequested {
		t.Fatalf("%+v", v)
	}
}

// After the decision the run no longer waits: the review leaves the open
// list, can still be read, and an answer is refused.
func TestMCPReviewOfADecidedRun(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)
	if st := m.en.session("alice").do("POST", "/api/v1/approvals/"+m.apID+"/deny", map[string]any{"reason": "no"}, nil); st != 200 {
		t.Fatal(st)
	}
	out, _, _ := call(t, m.second, "approk_list_reviews", nil)
	if l, _ := out["reviews"].([]any); len(l) != 0 {
		t.Fatalf("a decided run is still open: %v", out)
	}
	out, _, _ = call(t, m.second, "approk_list_reviews", map[string]any{"all": true})
	if l, _ := out["reviews"].([]any); len(l) != 1 {
		t.Fatalf("all: %v", out)
	}
	detail, isErr, text := call(t, m.second, "approk_get_review", map[string]any{"review_id": m.reviewID})
	if isErr || detail["run"].(map[string]any)["state"] != store.StateDenied {
		t.Fatalf("%v %s", isErr, text)
	}
	text = callErr(t, m.second, "approk_answer_review", m.answerArgs(nil))
	if !strings.Contains(text, "conflict") || !strings.Contains(text, "no longer waits") {
		t.Fatal(text)
	}
	if v, _ := m.en.st.ReviewByID(t.Context(), m.reviewID); v.State != store.ReviewRequested {
		t.Fatalf("%+v", v)
	}
}

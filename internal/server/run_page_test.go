package server

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

const (
	showMore   = `<details class="reason-more"><summary><span class="more-closed">Show more</span><span class="more-open">Show less</span></summary></details>`
	revertNote = "The revert is running and goes to its end; it cannot be cancelled."
)

// The reason has its own block in the full width, is never cut in the page,
// and is folded only on the run page and only when it is long.
func TestReasonBlock(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot, alice := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}})), webLogin(t, en, "alice")
	show := func(reason string) (run, approval string) {
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": reason}, &rr); st != 201 {
			t.Fatalf("request: %d", st)
		}
		run, approval = getPage(t, alice, "/runs/"+rr.RunID), getPage(t, alice, "/approvals/"+approvalID(t, rr.ApprovalURL))
		if err := en.e.Cancel(t.Context(), rr.RunID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		return run, approval
	}
	long := strings.Repeat("word ", 399) + "last."
	run, approval := show(long)
	wantAll(t, "run page, long", run, `<div class="reason fold">`, `<p class="reason-text">`+long+"</p>", showMore)
	wantAll(t, "approval page, long", approval, `<div class="reason">`, `<p class="reason-text">`+long+"</p>")
	wantNone(t, "approval page, long", approval, "Show more", "reason fold")

	run, approval = show("line 1\n<b>line 2</b>")
	for name, page := range map[string]string{"run page": run, "approval page": approval} {
		wantAll(t, name, page, `<h2 class="reason-title">Reason</h2>`, "line 1\n&lt;b&gt;line 2&lt;/b&gt;</p>")
		wantNone(t, name, page, "Show more", "<dt>Reason</dt>", "not checked by approk")
	}
	if run, _ = show("1\n2\n3\n4"); strings.Contains(run, "Show more") {
		t.Error("four lines are folded")
	}
	if run, _ = show("1\n2\n3\n4\n5"); !strings.Contains(run, showMore) {
		t.Error("five lines are not folded")
	}
}

// With a valid bot the reason is a quotation with its source.
func TestDisplayReasonIsAQuotation(t *testing.T) {
	t.Parallel()
	en := newEnv(t, unlockAction())
	bot, alice := portal(en), webLogin(t, en, "alice")
	rr := requestUnlock(t, bot, "say \"hi\"\n</blockquote><script>x</script>", nil)
	for _, path := range []string{"/runs/" + rr.RunID, "/approvals/" + approvalID(t, rr.ApprovalURL)} {
		page := getPage(t, alice, path)
		wantAll(t, path, page, "<blockquote><p class=\"reason-text\">say &#34;hi&#34;\n&lt;/blockquote&gt;&lt;script&gt;x&lt;/script&gt;</p></blockquote>",
			`<p class="muted reason-source">homey, via mcportal, not checked by approk</p>`)
		wantNone(t, path, page, "<script>x")
	}
	rr = requestUnlock(t, bot, "why not", map[string]any{"bot": "ho mey"})
	page := getPage(t, alice, "/runs/"+rr.RunID)
	wantAll(t, "without a valid bot", page, `<p class="reason-text">why not</p>`)
	wantNone(t, "without a valid bot", page, "<blockquote>", "not checked by approk")
}

func TestRiskLine(t *testing.T) {
	t.Parallel()
	one := func(id string, parts ...action.Part) action.Action {
		return action.Action{ID: id, Title: id, Parts: parts}
	}
	en := newEnv(t, one("calm", part("a", action.Safe, "true")), one("pair", part("a", action.Safe, "true"), part("b", action.Safe, "true")),
		one("back", part("a", action.Reversible, "true")), one("gone", part("a", action.Irreversible, "true")))
	bot, alice := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}})), webLogin(t, en, "alice")
	for id, want := range map[string]string{"calm": "", "pair": "safe", "back": "reversible", "gone": "irreversible"} {
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/"+id+"/runs", map[string]any{"reason": "x"}, &rr); st != 201 {
			t.Fatalf("request: %d", st)
		}
		for _, path := range []string{"/runs/" + rr.RunID, "/approvals/" + approvalID(t, rr.ApprovalURL), "/actions/" + id} {
			page := getPage(t, alice, path)
			wantNone(t, path, page, "Overall risk")
			if id == "calm" && !strings.HasPrefix(path, "/actions/") {
				wantNone(t, path, page, `<span class="sr-only">Risk:</span>`, "cannot be undone")
				continue
			}
			if want == "" {
				want = "safe"
			}
			wantAll(t, path, page, `<p class="ribbon cat-`+want+`"><span class="sr-only">Risk:</span>`)
			if has := strings.Contains(page, "Some parts cannot be undone") || strings.Contains(page, "Approving asks for a second confirmation"); has != (id == "gone") {
				t.Errorf("%s: \"Some parts cannot be undone\" = %v", path, has)
			}
		}
	}
}

func TestRunState(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot, alice := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}})), webLogin(t, en, "alice")
	for _, c := range []struct {
		state, message string
		shown          bool
	}{{store.StateSucceeded, "all parts ok", false}, {store.StateSucceeded, "another message", true}, {store.StateReverted, "all parts ok", true}} {
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr); st != 201 {
			t.Fatalf("request: %d", st)
		}
		if ok, err := en.st.SetRunState(t.Context(), rr.RunID, []string{store.StatePendingApproval}, c.state, c.message); !ok || err != nil {
			t.Fatal(ok, err)
		}
		page := getPage(t, alice, "/runs/"+rr.RunID)
		if got := strings.Contains(page, `id="run-state">`+c.state+"</span> \u2013 "+c.message+"</dd>"); got != c.shown {
			t.Errorf("%s, %q: shown = %v, want %v", c.state, c.message, got, c.shown)
		}
		if !c.shown {
			wantAll(t, "run page", page, `id="run-state">succeeded</span></dd>`)
			wantNone(t, "run page", page, c.message)
		}
		var out struct {
			Run store.Run `json:"run"`
		}
		if bot.do("GET", "/api/v1/runs/"+rr.RunID, nil, &out); out.Run.Message != c.message {
			t.Errorf("API message %q, want %q", out.Run.Message, c.message)
		}
	}
}

// heldExecutor runs nothing: "exit 1" fails, and "hold" ends when the test
// says so.
type heldExecutor struct{ started, release chan struct{} }

func (h heldExecutor) Prepare(context.Context, string) (executor.Session, error) { return h, nil }
func (h heldExecutor) Status(context.Context, string) (bool, string, error)      { return false, "", nil }
func (h heldExecutor) Workdir() string                                           { return "/work" }
func (h heldExecutor) Put(context.Context, string, []byte) error                 { return nil }
func (h heldExecutor) Get(context.Context, string, int) ([]byte, error)          { return nil, nil }
func (h heldExecutor) Close(context.Context, bool) error                         { return nil }
func (h heldExecutor) Exec(_ context.Context, req executor.ExecRequest, _ io.Writer) (executor.ExecResult, error) {
	if strings.Contains(req.Code, "exit 1") {
		return executor.ExecResult{ExitCode: 1}, nil
	}
	if strings.Contains(req.Code, "hold") {
		close(h.started)
		<-h.release
	}
	return executor.ExecResult{}, nil
}

func TestRunPageCancel(t *testing.T) {
	t.Parallel()
	h := heldExecutor{started: make(chan struct{}), release: make(chan struct{})}
	var opts envOptions
	opts.extraExecutors = func(*testing.T, *config.Config) map[string]executor.Executor {
		return map[string]executor.Executor{"local": h}
	}
	a := haltingAction("hold")
	a.Parts[0].Targets = []string{"container:web"}
	en := newEnvWith(t, opts, a, hello())
	alice, victor := webLogin(t, en, "alice"), webLogin(t, en, "victor")
	check := func(what, id string, button bool, note string) {
		t.Helper()
		page := getPage(t, alice, "/runs/"+id)
		if got := strings.Contains(page, `action="/runs/`+id+`/cancel"`); got != button {
			t.Errorf("%s: Cancel button = %v, want %v", what, got, button)
		}
		for _, n := range []string{revertNote, restartNote} {
			if got := strings.Contains(page, n); got != (n == note) {
				t.Errorf("%s: note %q = %v", what, n, got)
			}
		}
		wantNone(t, what+", viewer", getPage(t, victor, "/runs/"+id), "/cancel\"")
	}

	var rr runResponse
	if st := en.bearer(en.client("other", store.Permissions{Actions: []string{"*"}})).do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr); st != 201 {
		t.Fatal(st)
	}
	from := store.StatePendingApproval
	for _, state := range []string{store.StateQueued, store.StateRunning} {
		if ok, err := en.st.SetRunState(t.Context(), rr.RunID, []string{from}, state, ""); !ok || err != nil {
			t.Fatal(ok, err)
		}
		check(state, rr.RunID, true, "")
		from = state
	}
	// Reverting without active work: nothing that could be cancelled.
	if ok, err := en.st.SetRunState(t.Context(), rr.RunID, []string{from}, store.StateReverting, ""); !ok || err != nil {
		t.Fatal(ok, err)
	}
	check("reverting without work", rr.RunID, false, revertNote)

	// A remaining revert waits for a lock, then runs.
	id := haltedRun(t, en)
	if holder, err := en.st.TryLock(t.Context(), rr.RunID, []string{"container:web"}); holder != "" || err != nil {
		t.Fatal(holder, err)
	}
	r, err := en.st.GetRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if st, _, body := alice.form("/runs/"+id+"/revert", url.Values{"confirm": {"revert"}, "plan": {en.e.RemainingRevert(r).Plan}}); st != 303 {
		t.Fatalf("start the revert: %d %s", st, body)
	}
	for end := time.Now().Add(5 * time.Second); !en.e.RevertWaits(id); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the revert does not wait")
		}
	}
	check("waiting revert", id, true, "")
	if err := en.st.Unlock(t.Context(), rr.RunID); err != nil {
		t.Fatal(err)
	}
	<-h.started
	check("running revert", id, false, revertNote)
	close(h.release)
	en.waitRun(id)
	check("ended", id, false, "")
}

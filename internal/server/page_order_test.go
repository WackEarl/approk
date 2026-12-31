package server

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// inOrder fails unless every marker is in the page, in the given order.
func inOrder(t *testing.T, page string, markers ...string) {
	t.Helper()
	last, lastM := -1, ""
	for _, m := range markers {
		i := strings.Index(page, m)
		if i < 0 {
			t.Errorf("page lacks %q", m)
			return
		}
		if i < last {
			t.Errorf("%q comes before %q, want it after", m, lastM)
		}
		last, lastM = i, m
	}
}

// The approval page gives the code first: the parts come before the reviews,
// the hint about similar approvals and the dry run, and the decision is last.
func TestApprovalPageShowsThePartsBeforeReviewsAndHints(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	alice := en.session("alice")
	web := webLogin(t, en, "alice")
	for i, w := range []string{"alpha", "beta", "gamma"} {
		approvedAdhoc(t, en, bot, alice, deploy(i+1, w))
	}
	var rr runResponse
	sub := deploy(7, "delta")
	sub["parts"].([]any)[0].(map[string]any)["dry_run"] = true // for the button
	if st := bot.do("POST", "/api/v1/runs", sub, &rr); st != 201 {
		t.Fatal(st)
	}
	apID := approvalID(t, rr.ApprovalURL)
	en.client("second", store.Permissions{Review: true})

	_, page := web.page("/approvals/" + apID)
	inOrder(t, page, `<h1>`, `<h2 class="section">Parts</h2>`, `<h2 class="section" id="reviews">`, `<h2 class="section" id="similar">`,
		">Start dry run</button>", `id="decision"`, `class="actionbar"`)

	// What the hint says stays in view: the count and the link. The liability
	// text is folded, and says so in its summary.
	for _, want := range []string{"approved 3 times before", "Save it as a template", "Similar is not the same: how to read this hint"} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	_, box, found := strings.Cut(page, `id="similar"`)
	if !found {
		t.Fatal("no hint about similar approvals")
	}
	box, _, _ = strings.Cut(box, "</div>")
	inOrder(t, box, "approved 3 times before", "Save it as a template", `<details class="info" id="similar-diff"`, `<details class="info">`, "ignores comments")
	details := regexpDetails.FindAllString(box, -1)
	for _, d := range details {
		if strings.Contains(d, "Closest:") || strings.Contains(d, "Save it as a template") {
			t.Errorf("the count or the link is folded: %s", d)
		}
	}
	// Same code except quoted text and numbers: the hash cannot tell, so the
	// diff is the only evidence and stays open.
	if !strings.Contains(box, `id="similar-diff" open>`) {
		t.Errorf("the diff of a script that differs only in quoted text and numbers is folded:\n%s", box)
	}
}

// A diff of scripts that the comparison can tell apart is folded.
func TestSimilarDiffIsFoldedWhenTheHashesDiffer(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	alice := en.session("alice")
	web := webLogin(t, en, "alice")
	base := func(last string) map[string]any {
		s := deploy(1, "x")
		var code strings.Builder
		code.WriteString("# --- main ---\nset -e\n")
		for step := range strings.FieldsSeq("alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike november oscar papa quebec romeo sierra tango uniform victor whiskey xray yankee zulu") {
			code.WriteString("check_" + step + " --all\n")
		}
		s["parts"].([]any)[0].(map[string]any)["code"] = code.String() + last + "\ntrue\n"
		return s
	}
	for range 3 {
		approvedAdhoc(t, en, bot, alice, base("cleanup_tmp --old"))
	}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", base("wipe_data --force"), &rr); st != 201 {
		t.Fatal(st)
	}
	_, page := web.page("/approvals/" + approvalID(t, rr.ApprovalURL))
	if !strings.Contains(page, `id="similar-diff"`) {
		t.Fatalf("no diff on the page:\n%s", page)
	}
	if strings.Contains(page, `id="similar-diff" open`) {
		t.Errorf("the diff is open although the scripts differ:\n%s", page)
	}
}

// The run page asks for what matters first: cancel while the run is open,
// then the parts and the log, and only then the tools to manage the run.
func TestRunPageOrder(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	runID, _ := requestHello(t, bot)
	_, page := webLogin(t, en, "alice").page("/runs/" + runID)
	inOrder(t, page, `<h1>`, `/cancel"`, `<h2 class="section">Parts</h2>`, `<h2 id="log">`, `<h2 class="section" id="manage">Manage this run</h2>`, ">Check targets</a>")
	if !strings.Contains(page, `href="/runs/`+runID+`?status=1#manage"`) {
		t.Error("Check targets does not lead back to the manage section")
	}

	// The result of Check targets shows in the manage section, below the log.
	_, page = webLogin(t, en, "alice").page("/runs/" + runID + "?status=1")
	inOrder(t, page, `<h2 id="log">`, `id="manage"`)
}

// The chip about the standing approval is a sentence with a date or a name:
// it wraps, so that the page is not wider than a phone.
func TestStandingChipsWrapOnANarrowScreen(t *testing.T) {
	t.Parallel()
	en := newEnv(t, windowAction(time.Now().Add(30*24*time.Hour)))
	alice := webLogin(t, en, "alice")
	for _, path := range []string{"/actions", "/actions/auto"} {
		_, page := alice.page(path)
		if !strings.Contains(page, `<span class="chip irreversible">`) || !strings.Contains(page, "no approval") {
			t.Errorf("%s: the page lacks the chip of the standing approval", path)
		}
	}
	if b := cssBlock(t, readFile(t, "static/style.css"), ".kv .chip, .card.action .chip {"); !strings.Contains(b, "white-space: normal") || !strings.Contains(b, "max-width: 100%") {
		t.Errorf("the rule of the wrapping chips: %s", b)
	}
}

var regexpDetails = regexp.MustCompile(`(?s)<details.*?</details>`)

// With two approvers the run page names them ("alice, admin") and gives each
// comment its own line, muted, below the state.
func TestRunPageNamesTheApproversAndMutesTheComments(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	en.cfg.Approvals.MinApprovals = 2
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	runID, apID := requestHello(t, bot)
	if st := en.session("alice").do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"comment": "Draft A, please"}, nil); st != 200 {
		t.Fatalf("alice approves: %d", st)
	}
	if st := en.session("admin").do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"comment": "fine with me"}, nil); st != 200 {
		t.Fatalf("admin approves: %d", st)
	}
	en.waitRun(runID)
	_, page := webLogin(t, en, "alice").page("/runs/" + runID)
	if want := "</a> by alice, admin<br><span class=\"comment-text muted\">alice: Draft A, please\nadmin: fine with me</span>"; !strings.Contains(page, want) {
		t.Errorf("run page lacks %q", want)
	}
	if strings.Contains(page, "user:alice") {
		t.Error("the run page shows the internal user: prefix")
	}
}

package server

import (
	"database/sql"
	"html"
	"path/filepath"

	"math"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

var (
	partRe    = regexp.MustCompile(`(?s)<section class="card part cat-(\w+)" id="part-([\w-]+)">(.*?)</section>`)
	codeRe    = regexp.MustCompile(`<details class="code"( open)?>`)
	infoRe    = regexp.MustCompile(`(?s)<details class="info">.*?</details>`)
	chipRe    = regexp.MustCompile(`<span class="chip (safe|reversible|irreversible)"><svg class="icon"[^>]*aria-hidden="true"[^>]*>.*?</svg>(safe|reversible|irreversible)</span>`)
	ribbonRe  = regexp.MustCompile(`<p class="ribbon cat-(safe|reversible|irreversible)">`)
	summaryRe = regexp.MustCompile(`<section class="summary cat-(\w+)">`)
)

func mixedAction() action.Action {
	return action.Action{ID: "mixed", Title: "Mixed change", Parts: []action.Part{
		dryPart("probe", action.Safe, "echo probe"),
		part("tweak", action.Reversible, "echo tweak"),
		part("wipe", action.Irreversible, "echo wipe"),
	}}
}

type partHTML struct{ cat, body string }

func partsOf(t *testing.T, page string) map[string]partHTML {
	t.Helper()
	out := map[string]partHTML{}
	for _, m := range partRe.FindAllStringSubmatch(page, -1) {
		out[m[2]] = partHTML{cat: m[1], body: m[3]}
	}
	return out
}

func TestApprovalPageStructure(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "needs a change"}, &rr)
	apID := approvalID(t, rr.ApprovalURL)
	alice := webLogin(t, en, "alice")
	run, _ := en.st.GetRun(t.Context(), rr.RunID)
	if run.CodeHash == "" {
		t.Fatal("test needs the code hash")
	}

	_, page := alice.page("/approvals/" + apID)

	// Summary: overall risk is the highest category; count; requester; reason.
	if m := summaryRe.FindStringSubmatch(page); m == nil || m[1] != "irreversible" {
		t.Errorf("summary does not carry the overall risk class: %v", m)
	}
	for _, want := range []string{"<p class=\"ribbon cat-irreversible\"><span class=\"sr-only\">Risk:</span>", "3 parts", "client:bot", "needs a change", "Deadline", "Approving asks for a second confirmation"} {
		if !strings.Contains(page, want) {
			t.Errorf("summary lacks %q", want)
		}
	}

	// Each part is a card with its category class and a row that has an icon and a text label.
	parts := partsOf(t, page)
	for id, cat := range map[string]string{"probe": "safe", "tweak": "reversible", "wipe": "irreversible"} {
		p, ok := parts[id]
		if !ok || p.cat != cat {
			t.Fatalf("part %s: card with class cat-%s missing (%v)", id, cat, ok)
		}
		m := ribbonRe.FindStringSubmatch(p.body)
		if m == nil || m[1] != cat || !strings.Contains(p.body, "</svg><span>"+strings.ToUpper(cat[:1])+cat[1:]+"</span>") {
			t.Errorf("part %s lacks an icon+label row for %s", id, cat)
		}
		if !strings.Contains(p.body, "test "+id) { // purpose
			t.Errorf("part %s lacks its purpose", id)
		}
	}

	// Hashes and IDs live inside a details disclosure and nowhere else.
	outside := infoRe.ReplaceAllString(page, "")
	for name, v := range map[string]string{"code hash": run.CodeHash, "run id": run.ID, "approval id": apID} {
		var inInfo bool
		for _, blk := range infoRe.FindAllString(page, -1) {
			inInfo = inInfo || strings.Contains(blk, v)
		}
		if !inInfo {
			t.Errorf("%s is not in the details disclosure", name)
		}
		// The approval id is part of the form action URLs, everything else must be out of the main view.
		if name != "approval id" && name != "run id" && strings.Contains(outside, v) {
			t.Errorf("%s is shown outside the details disclosure", name)
		}
	}
	if !strings.Contains(infoRe.FindString(page), "Code hash") {
		t.Error("summary details lack the label Code hash")
	}

	// A decision is open: every script is expanded, so nothing is approved unseen.
	opened := codeRe.FindAllStringSubmatch(page, -1)
	if len(opened) == 0 {
		t.Fatal("no code disclosure on the page")
	}
	for _, m := range opened {
		if m[1] != " open" {
			t.Fatalf("a script is collapsed on a pending approval")
		}
	}
	for _, code := range []string{"echo probe", "echo tweak", "echo wipe"} {
		if !strings.Contains(uncoloured(page), code) {
			t.Errorf("full code %q is not in the page", code)
		}
	}

	// Sticky decision bar: both buttons submit forms that live elsewhere in the page.
	for _, want := range []string{`<div class="actionbar"`, `<button class="primary" form="approve">Approve</button>`, `<button class="danger" form="approve" formaction="/approvals/`, `name="comment" form="approve"`, `id="approve"`} {
		if !strings.Contains(page, want) {
			t.Errorf("decision bar lacks %s", want)
		}
	}
	// No inline script or style (the CSP forbids them).
	for _, bad := range []string{"<script>", ` style="`, "<style"} {
		if strings.Contains(page, bad) {
			t.Errorf("page contains %q", bad)
		}
	}

	// The double confirmation for irreversible parts stays.
	st, _, body := alice.form("/approvals/"+apID+"/approve", url.Values{"cat_wipe": {"irreversible"}})
	if st != 200 || !strings.Contains(body, "Confirm irreversible changes") {
		t.Fatalf("double confirmation is gone: %d", st)
	}
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval {
		t.Fatal("ran before the second confirmation")
	}
}

func TestRunPageOpensOnlyIrreversibleParts(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/runs/" + rr.RunID)
	parts := partsOf(t, page)
	if len(parts) != 3 {
		t.Fatalf("want 3 part cards, got %d", len(parts))
	}
	for id, wantOpen := range map[string]bool{"probe": false, "tweak": false, "wipe": true} {
		ms := codeRe.FindAllStringSubmatch(parts[id].body, -1)
		if len(ms) == 0 {
			t.Fatalf("part %s has no code disclosure", id)
		}
		for _, m := range ms {
			if (m[1] == " open") != wantOpen {
				t.Errorf("part %s: open=%v, want %v", id, m[1] == " open", wantOpen)
			}
		}
		if !strings.Contains(uncoloured(parts[id].body), "echo "+id) {
			t.Errorf("part %s: code is not in the page, even when collapsed", id)
		}
	}
	if !strings.Contains(page, "<p class=\"ribbon cat-irreversible\"><span class=\"sr-only\">Risk:</span>") {
		t.Error("run page lacks the overall risk")
	}
	if !strings.Contains(infoRe.FindString(page), "Code hash") {
		t.Error("run details lack the code hash")
	}
}

func TestRunDetailsHoldTheBindingHash(t *testing.T) {
	t.Parallel()
	rev := action.Action{ID: "tweak", Title: "Tweak", Parts: []action.Part{part("tweak", action.Reversible, "echo tweak")}}
	en := newEnv(t, rev)
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/tweak/runs", map[string]any{"reason": "x"}, &rr)
	alice := webLogin(t, en, "alice")
	if st, _, _ := alice.form("/approvals/"+approvalID(t, rr.ApprovalURL)+"/approve", url.Values{"cat_tweak": {"reversible"}}); st != 303 {
		t.Fatal(st)
	}
	run := en.waitRun(rr.RunID)
	if run.BindingHash == "" {
		t.Fatal("approved run has no binding hash")
	}
	_, page := alice.page("/runs/" + rr.RunID)
	info := strings.Join(infoRe.FindAllString(page, -1), "\n")
	if !strings.Contains(info, run.BindingHash) || !strings.Contains(info, run.CodeHash) {
		t.Error("hashes are not in the details disclosure")
	}
	if strings.Contains(infoRe.ReplaceAllString(page, ""), run.BindingHash) {
		t.Error("binding hash is shown outside the details disclosure")
	}
}

func TestStorageReviewAndActionPagesUseCards(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAction: true}))
	def := map[string]any{"id": "tidy", "title": "Tidy", "approval": "required",
		"parts": []any{
			map[string]any{"id": "look", "title": "look", "purpose": "p", "category": "safe", "executor": "local", "language": "bash", "code": "# --- look ---\necho look", "test": map[string]any{"run": "true"}},
			map[string]any{"id": "drop", "title": "drop", "purpose": "p", "category": "irreversible", "executor": "local", "language": "bash", "code": "# --- drop ---\necho drop", "test": map[string]any{"run": "true"}}}}
	var sub map[string]any
	if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
		t.Fatal(st, sub)
	}
	alice := webLogin(t, en, "alice")
	_, review := alice.page("/submissions/" + sub["submission_id"].(string))
	parts := partsOf(t, review)
	if parts["look"].cat != "safe" || parts["drop"].cat != "irreversible" {
		t.Fatalf("storage review lacks the category cards: %v", parts)
	}
	for _, m := range codeRe.FindAllStringSubmatch(review, -1) {
		if m[1] != " open" {
			t.Error("a script is collapsed in a pending storage review")
		}
	}
	if !strings.Contains(infoRe.FindString(review), "Code hash") || !strings.Contains(review, `form="approve">Save action</button>`) {
		t.Error("storage review lacks the details disclosure or the decision bar")
	}
	if st, _, _ := alice.form("/submissions/"+sub["submission_id"].(string)+"/approve", nil); st != 303 {
		t.Fatalf("approving the review: %d", st)
	}
	_, act := alice.page("/actions/tidy")
	parts = partsOf(t, act)
	if parts["look"].cat != "safe" || parts["drop"].cat != "irreversible" {
		t.Fatalf("saved action page lacks the category cards: %v", parts)
	}
}

// parseVars reads the --name: #hex declarations of one CSS block.
func parseVars(block string) map[string]string {
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`(--[\w-]+):\s*(#[0-9a-fA-F]{6})`).FindAllStringSubmatch(block, -1) {
		out[m[1]] = m[2]
	}
	return out
}

func luminance(hex string) float64 {
	f := func(s string) float64 {
		v, _ := strconv.ParseUint(s, 16, 8)
		c := float64(v) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*f(hex[1:3]) + 0.7152*f(hex[3:5]) + 0.0722*f(hex[5:7])
}

func contrast(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestCategoryColoursMeetWCAGAA checks the colours that are actually in style.css:
// text at least 4.5:1 (SC 1.4.3) and the border and icon at least 3:1 (SC 1.4.11),
// on the page, the card and the tinted header, in the light and in both dark blocks.
func TestCategoryColoursMeetWCAGAA(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	block := func(start string) map[string]string {
		i := strings.Index(css, start)
		if i < 0 {
			t.Fatalf("style.css lacks %s", start)
		}
		j := strings.Index(css[i:], "}")
		return parseVars(css[i : i+j])
	}
	light := block(":root {")
	themes := map[string]map[string]string{
		"light":        light,
		"dark(media)":  block(`:root:not([data-theme="light"]) {`),
		"dark(forced)": block(`:root[data-theme="dark"] {`),
	}
	for name, v := range themes {
		for _, cat := range []string{"safe", "reversible", "irreversible"} {
			fg, tint := v["--cat-"+cat], v["--cat-"+cat+"-bg"]
			if fg == "" || tint == "" {
				t.Fatalf("%s: --cat-%s variables missing", name, cat)
			}
			for what, bg := range map[string]string{"page": v["--bg"], "card": v["--card"], "tint": tint} {
				if bg == "" {
					t.Fatalf("%s: background %s missing", name, what)
				}
				if c := contrast(fg, bg); c < 4.5 {
					t.Errorf("%s %s on %s: contrast %.2f < 4.5", name, cat, what, c)
				}
			}
		}
		// Buttons: label on the button colour.
		for _, pair := range [][2]string{{"--on-accent", "--accent"}, {"--on-danger", "--danger"}} {
			if v[pair[0]] == "" || v[pair[1]] == "" {
				t.Fatalf("%s: %v missing", name, pair)
			}
			if c := contrast(v[pair[0]], v[pair[1]]); c < 4.5 {
				t.Errorf("%s %s on %s: contrast %.2f < 4.5", name, pair[0], pair[1], c)
			}
		}
	}
}

// allScriptsOpen reports whether the page has script disclosures and all of them are expanded.
func allScriptsOpen(page string) bool {
	ms := codeRe.FindAllStringSubmatch(page, -1)
	for _, m := range ms {
		if m[1] != " open" {
			return false
		}
	}
	return len(ms) > 0
}

func submitTidy(t *testing.T, en *env) string {
	t.Helper()
	bot := en.bearer(en.client("submitter", store.Permissions{SubmitAction: true}))
	def := map[string]any{"id": "tidy", "title": "Tidy", "approval": "required",
		"parts": []any{
			map[string]any{"id": "look", "title": "look", "purpose": "p", "category": "safe", "executor": "local", "language": "bash", "code": "# --- look ---\necho look", "test": map[string]any{"run": "true"}},
			map[string]any{"id": "drop", "title": "drop", "purpose": "p", "category": "irreversible", "executor": "local", "language": "bash", "code": "# --- drop ---\necho drop", "test": map[string]any{"run": "true"}}}}
	var sub map[string]any
	if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
		t.Fatal(st, sub)
	}
	return sub["submission_id"].(string)
}

// F2: while a decision is open, viewers see every script expanded, like deciders.
func TestViewerSeesAllScriptsOfOpenDecisions(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	subID := submitTidy(t, en)
	victor := webLogin(t, en, "victor")

	for name, path := range map[string]string{
		"approval":       "/approvals/" + approvalID(t, rr.ApprovalURL),
		"storage review": "/submissions/" + subID,
	} {
		st, page := victor.page(path)
		if st != 200 {
			t.Fatalf("%s: %d", name, st)
		}
		if strings.Contains(page, `<div class="actionbar"`) {
			t.Errorf("%s: viewer sees the decision bar", name)
		}
		if !allScriptsOpen(page) {
			t.Errorf("%s: viewer sees collapsed scripts", name)
		}
	}
}

// F3: the second-confirmation hint only appears on a run's approval page, where
// approving an irreversible run really asks for a second confirmation.
func TestSecondConfirmationHintOnlyOnApprovalPage(t *testing.T) {
	t.Parallel()
	const hint = "Approving asks for a second confirmation"
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	subID := submitTidy(t, en)
	alice := webLogin(t, en, "alice")

	if _, page := alice.page("/approvals/" + approvalID(t, rr.ApprovalURL)); !strings.Contains(page, hint) {
		t.Error("approval page lacks the second-confirmation hint")
	}
	if _, review := alice.page("/submissions/" + subID); !strings.Contains(review, "Some parts cannot be undone") {
		t.Error("storage review lacks the irreversible hint")
	} else if strings.Contains(review, hint) {
		t.Error("storage review claims a second confirmation")
	}
	if st, _, _ := alice.form("/submissions/"+subID+"/approve", nil); st != 303 {
		t.Fatalf("approving the review: %d", st)
	}
	for name, path := range map[string]string{"saved action": "/actions/tidy", "run details": "/runs/" + rr.RunID} {
		_, page := alice.page(path)
		if !strings.Contains(page, "Some parts cannot be undone") {
			t.Errorf("%s lacks the irreversible hint", name)
		}
		if strings.Contains(page, hint) {
			t.Errorf("%s claims a second confirmation", name)
		}
	}
}

// F4: the line count of a script uses the singular for one line.
func TestScriptLineCountPluralization(t *testing.T) {
	t.Parallel()
	one := part("solo", action.Safe, "echo one")
	one.Code = "echo one"
	one.Test = nil
	many := part("trio", action.Safe, "echo a")
	many.Code = "echo a\necho b\necho c"
	en := newEnv(t, action.Action{ID: "count", Title: "Count", Parts: []action.Part{one, many}})
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/count/runs", map[string]any{"reason": "x"}, &rr)
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/approvals/" + approvalID(t, rr.ApprovalURL))
	parts := partsOf(t, page)
	if !strings.Contains(parts["solo"].body, " · 1 line<") {
		t.Errorf("one-line script is not labelled \"1 line\": %s", parts["solo"].body)
	}
	if !strings.Contains(parts["trio"].body, " · 3 lines<") {
		t.Errorf("three-line script is not labelled \"3 lines\"")
	}
}

// F4: summary rows are at least 44px tall touch targets.
func TestSummaryTouchTarget(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	sum := cssBlock(t, string(b), "details > summary {")
	if !strings.Contains(sum, "min-height: 2.75rem") {
		t.Errorf("summary is not a 44px touch target: %s", sum)
	}
}

// cssBlock returns the block that starts with start, up to its closing brace.
func cssBlock(t *testing.T, css, start string) string {
	t.Helper()
	i := strings.Index(css, start)
	if i < 0 {
		t.Fatalf("style.css lacks %q", start)
	}
	rest := css[i:]
	depth := 0
	for j, c := range rest {
		switch c {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return rest[:j+1]
			}
		}
	}
	t.Fatalf("unbalanced block %q", start)
	return ""
}

// The part card shows the sandbox of every part that has a run result
// recorded for it, on the approval page and on the run page, as the old
// part sections did before the card layout.
func TestPartCardShowsSandbox(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	alice := webLogin(t, en, "alice")
	for _, page := range []string{"/approvals/" + approvalID(t, rr.ApprovalURL), "/runs/" + rr.RunID} {
		_, body := alice.page(page)
		parts := partsOf(t, body)
		if len(parts) != 3 {
			t.Fatalf("%s: want 3 part cards, got %d", page, len(parts))
		}
		for id, p := range parts {
			if !strings.Contains(p.body, `<p class="muted sandbox">Sandbox: `) {
				t.Errorf("%s: part %s has no sandbox line", page, id)
			}
		}
	}
}

// Before a part has run, the line above the code says only what this host
// enforces; the configured isolation moves into the details of the card.
func TestApprovalSandboxLineIsShort(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	apID := approvalID(t, rr.ApprovalURL)
	alice := webLogin(t, en, "alice")
	pages := []string{"/approvals/" + apID, "/runs/" + rr.RunID}

	run, err := en.st.GetRun(t.Context(), rr.RunID)
	if err != nil || len(run.Parts) != 3 {
		t.Fatalf("run with 3 parts: %v", err)
	}
	rows := run.Parts
	for _, page := range pages {
		_, body := alice.page(page)
		parts := partsOf(t, body)
		for _, rp := range rows {
			p := parts[rp.PartID].body
			loc := sandboxLineRe.FindStringSubmatchIndex(p)
			code := strings.Index(p, `<details class="code"`)
			if loc == nil || code < 0 || loc[1] > code {
				t.Fatalf("%s: part %s: no sandbox line before the code", page, rp.PartID)
			}
			line := p[loc[2]:loc[3]]
			if !strings.HasPrefix(line, "enforced on this host: ") {
				t.Errorf("%s: part %s: sandbox line %q", page, rp.PartID, line)
			}
			for _, not := range []string{"configured", "landlock required", "read paths", "limits:"} {
				if strings.Contains(line, not) {
					t.Errorf("%s: part %s: sandbox line contains %q: %q", page, rp.PartID, not, line)
				}
			}
			if rp.Isolation == "" {
				t.Fatalf("part %s: no stored isolation", rp.PartID)
			}
			want := "<dt>Configured sandbox</dt><dd>" + html.EscapeString(rp.Isolation) + ", not started yet</dd>"
			if info := infoRe.FindString(p); !strings.Contains(info, want) {
				t.Errorf("%s: part %s: details lack %q: %s", page, rp.PartID, want, info)
			}
		}
	}

	if st, _, _ := alice.form("/approvals/"+apID+"/approve", url.Values{"confirm": {"irreversible"}}); st != 303 {
		t.Fatalf("approve: %d", st)
	}
	rows = en.waitRun(rr.RunID).Parts
	for _, page := range pages {
		_, body := alice.page(page)
		parts := partsOf(t, body)
		for _, rp := range rows {
			p := parts[rp.PartID].body
			if rp.Sandbox == "" {
				t.Fatalf("part %s did not run", rp.PartID)
			}
			if m := sandboxLineRe.FindStringSubmatch(p); m == nil || m[1] != html.EscapeString(rp.Sandbox) {
				t.Errorf("%s: part %s: sandbox line %q, want %q", page, rp.PartID, m, rp.Sandbox)
			}
			if strings.Contains(p, "Configured sandbox") {
				t.Errorf("%s: part %s ran and still shows the configured sandbox", page, rp.PartID)
			}
		}
	}
}

func TestStaleApprovalPageHasNoApproveButton(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	apID := approvalID(t, rr.ApprovalURL)
	if err := en.st.CloseApproval(t.Context(), apID, store.StateStale, "system", "sandbox configuration changed since the request, request the run again", store.StateStale, "sandbox configuration changed since the request, request the run again"); err != nil {
		t.Fatal(err)
	}
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/approvals/" + apID)
	if !strings.Contains(page, `<span class="state stale">stale</span>`) || !strings.Contains(page, "– sandbox configuration changed since the request, request the run again") {
		t.Error("stale approval page does not say why")
	}
	if strings.Contains(page, `form="approve"`) {
		t.Error("stale approval still offers Approve")
	}
	// The state is said once: no "approval stale" next to the stale state chip.
	if strings.Contains(page, "approval stale") || strings.Contains(page, "· approval") {
		t.Error("the stale status text repeats itself")
	}
}

// F3: after a real isolation change, every POST that could start something
// on an open approval is refused with 409 and the run ends stale.
func TestPostPathsRefuseAfterIsolationChange(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"web approve", "web second confirmation", "web dry run", "api approve", "api dry run"} {
		t.Run(path, func(t *testing.T) {
			en := newEnv(t, mixedAction())
			bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
			var rr runResponse
			bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
			apID := approvalID(t, rr.ApprovalURL)
			db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			// The stored isolation differs from the current one: as if the
			// sandbox configuration had been changed after the request.
			if _, err := db.Exec(`UPDATE run_parts SET isolation = isolation || ', write paths /srv/wp' WHERE run_id = ?`, rr.RunID); err != nil {
				t.Fatal(err)
			}
			alice := webLogin(t, en, "alice")
			var st int
			switch path {
			case "web approve":
				st, _, _ = alice.form("/approvals/"+apID+"/approve", url.Values{"cat_wipe": {"safe"}, "cat_tweak": {"safe"}})
			case "web second confirmation":
				st, _, _ = alice.form("/approvals/"+apID+"/approve", url.Values{"confirm": {"irreversible"}})
			case "web dry run":
				st, _, _ = alice.form("/runs/"+rr.RunID+"/dry-run", nil)
			case "api approve":
				st = alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"double_confirm": true}, nil)
			case "api dry run":
				st = alice.do("POST", "/api/v1/runs/"+rr.RunID+"/dry-run", nil, nil)
			}
			if st != 409 {
				t.Errorf("%s: status %d, want 409", path, st)
			}
			en.e.Wait()
			r, _ := en.st.GetRun(t.Context(), rr.RunID)
			if r.State != store.StateStale {
				t.Errorf("%s: run %s, want stale", path, r.State)
			}
			for _, p := range r.Parts {
				if p.State != "pending" {
					t.Errorf("%s: part %s is %s, nothing should have run", path, p.PartID, p.State)
				}
			}
		})
	}
}

// The category of a part is shown once, as the row in the card header. The
// body must not repeat it; the control to change it on a pending approval lives
// in the Details disclosure.
func TestPartCategoryIsShownOnlyInTheHeader(t *testing.T) {
	t.Parallel()
	headRe := regexp.MustCompile(`(?s)<header class="part-head">.*?</header>`)
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	alice := webLogin(t, en, "alice")
	pages := map[string]string{}
	_, pages["approval"] = alice.page("/approvals/" + approvalID(t, rr.ApprovalURL))
	_, pages["run"] = alice.page("/runs/" + rr.RunID)
	_, pages["action"] = alice.page("/actions/mixed")
	for name, page := range pages {
		parts := partsOf(t, page)
		if len(parts) != 3 {
			t.Fatalf("%s page: want 3 part cards, got %d", name, len(parts))
		}
		for id, cat := range map[string]string{"probe": "safe", "tweak": "reversible", "wipe": "irreversible"} {
			head := headRe.FindString(parts[id].body)
			if m := ribbonRe.FindStringSubmatch(head); m == nil || m[1] != cat {
				t.Errorf("%s page, part %s: header lacks the %s row", name, id, cat)
			}
			body := infoRe.ReplaceAllString(headRe.ReplaceAllString(parts[id].body, ""), "")
			if chipRe.MatchString(body) || ribbonRe.MatchString(body) || strings.Contains(body, "<select") || strings.Contains(body, "Category") {
				t.Errorf("%s page, part %s: the body repeats the category", name, id)
			}
		}
	}
	// A pending approval still lets the approver change the category, inside Details.
	for id := range map[string]bool{"probe": true, "tweak": true, "wipe": true} {
		info := infoRe.FindString(partsOf(t, pages["approval"])[id].body)
		if !strings.Contains(info, `<select id="cat_`+id+`" name="cat_`+id+`">`) || !strings.Contains(info, "Change category") {
			t.Errorf("approval page, part %s: category control is missing from Details", id)
		}
	}
	if strings.Contains(pages["run"], `name="cat_`) || strings.Contains(pages["action"], `name="cat_`) {
		t.Error("a read-only page offers a category control")
	}
}

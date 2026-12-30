package server

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// "Save as template" is a rare action: on the run page it is a closed box at
// the very end, after the log, and not a card above the buttons, the parts and
// the log of every approved ad-hoc run.
func TestSaveAsTemplateIsAClosedBoxAtTheEnd(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	alice := en.session("alice")
	runID := approvedAdhoc(t, en, bot, alice, deploy(1, "alpha"))
	_, page := webLogin(t, en, "alice").page("/runs/" + runID)

	const tag = `<details id="template" class="card">`
	box := strings.Index(page, tag)
	if box < 0 {
		t.Fatalf("the run page has no closed box with the id template (it must be %s without the open attribute)", tag)
	}
	for _, before := range []string{"Check targets", `<h2 class="section">Parts</h2>`, `<h2 id="log">`, `class="log"`} {
		if i := strings.Index(page, before); i < 0 || i > box {
			t.Errorf("%q must come before the box (found at %d, box at %d)", before, i, box)
		}
	}
	rest := page[box:]
	if !strings.HasPrefix(rest, tag+"\n  <summary>Save as template…</summary>") {
		t.Errorf("the box does not start with the summary %q: %.120s", "Save as template…", rest)
	}
	if strings.Contains(page[:box], "Save as template") {
		t.Error("the form is also somewhere above the box")
	}
	// Nothing but the box follows: no heading, no other form, no other button.
	if n := strings.Count(rest, "<form"); n != 1 || strings.Contains(rest, "<h2") || strings.Contains(rest, "Check targets") {
		t.Errorf("after the box there is more than the form (%d forms)", n)
	}
	if !strings.Contains(rest, "<button>Continue to review</button>") || strings.Contains(page, "Create storage review") {
		t.Error("the button must say \"Continue to review\"")
	}
	// The form itself did not change: the address, the token and the fields.
	for _, want := range []string{`action="/runs/` + runID + `/template"`, `name="csrf"`, `<label>Action ID <input name="id" required maxlength="64" pattern="[a-z0-9\-]+"`,
		`<label>Title <input name="title" required maxlength="200" value="deploy">`, `<label>Description (optional) <input name="description" maxlength="1000"`} {
		if !strings.Contains(rest, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
}

// The ID of the template is proposed from the title, unless that ID is taken.
func TestSaveAsTemplateProposesTheActionID(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	alice := en.session("alice")
	web := webLogin(t, en, "alice")
	idInput := regexp.MustCompile(`<input name="id"[^>]*>`)

	free := approvedAdhoc(t, en, bot, alice, deploy(1, "alpha"))
	if _, p := web.page("/runs/" + free); !strings.Contains(idInput.FindString(p), ` value="deploy"`) {
		t.Errorf("no proposal from the title \"deploy\": %s", idInput.FindString(p))
	}

	taken := deploy(2, "beta")
	taken["title"] = "Hello!"
	takenRun := approvedAdhoc(t, en, bot, alice, taken)
	if _, p := web.page("/runs/" + takenRun); strings.Contains(idInput.FindString(p), "value=") {
		t.Errorf("the ID of the action hello is proposed although it is taken: %s", idInput.FindString(p))
	}

	// A proposal is only a value in the field: the form is checked as before.
	if st, _, _ := web.form("/runs/"+takenRun+"/template", url.Values{"id": {"hello"}}); st != 409 {
		t.Errorf("a taken ID: %d, want 409", st)
	}
}

func TestSuggestTemplateID(t *testing.T) {
	t.Parallel()
	for title, want := range map[string]string{
		"Deploy web":                         "deploy-web",
		"  Restart nginx (host-3)! ":         "restart-nginx-host-3",
		"2026 report":                        "2026-report",
		"already-a-slug":                     "already-a-slug",
		"a___b":                              "a-b",
		"":                                   "",
		"Überall":                            "berall",
		"!!!":                                "",
		"äöü":                                "",
		strings.Repeat("a", 63) + " b c":     strings.Repeat("a", 63),
		strings.Repeat("ab", 50):             strings.Repeat("ab", 32),
		"x" + strings.Repeat(" ", 500) + "y": "x-y",
	} {
		got := suggestTemplateID(title)
		if got != want {
			t.Errorf("suggestTemplateID(%q) = %q, want %q", title, got, want)
		}
		if got != "" && !regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`).MatchString(got) {
			t.Errorf("suggestTemplateID(%q) = %q is not a valid action ID", title, got)
		}
	}
}

// The link in the hint of the approval page leads to the box: the box has the
// id the link names, and it is a <details> element, which app.js opens when
// it is the target of the address (checked in a browser by
// TestSaveAsTemplateBrowser).
func TestSimilarHintLinksToTheTemplateBox(t *testing.T) {
	t.Parallel()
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
	_, approval := web.page("/approvals/" + approvalID(t, rr.ApprovalURL))
	m := regexp.MustCompile(`<a href="(/runs/[^"#]+)#template">Save it as a template</a>`).FindStringSubmatch(approval)
	if m == nil {
		t.Fatal("the hint has no link to the template box of the closest run")
	}
	if _, run := web.page(m[1]); !strings.Contains(run, `<details id="template" class="card">`) {
		t.Errorf("%s has no <details id=\"template\">, the link leads nowhere", m[1])
	}
	// The script that opens the box is the one the layout loads.
	if js := readFile(t, "static/app.js"); !strings.Contains(js, `el.tagName !== "DETAILS"`) || !strings.Contains(js, `"hashchange"`) {
		t.Error("app.js does not open a <details> that is the target of the address")
	}
}

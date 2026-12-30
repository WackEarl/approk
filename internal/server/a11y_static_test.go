package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// The browser check (TestAccessibilityAxe) needs npm packages and a browser.
// These tests pin the same basics with plain HTML checks, so they run in every
// test run.

func TestEveryTableHeaderHasAScope(t *testing.T) {
	t.Parallel()
	files, _ := filepath.Glob("templates/*.html")
	th := regexp.MustCompile(`<th(\s[^>]*)?>`)
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, m := range th.FindAllString(string(b), -1) {
			if !strings.Contains(m, "scope=") {
				t.Errorf("%s: %s has no scope", f, m)
			}
		}
		if strings.Contains(string(b), "<th></th>") || strings.Contains(string(b), `<th scope="col"></th>`) {
			t.Errorf("%s: empty table header cell (give it a hidden text)", f)
		}
	}
}

func TestPagesStartWithASkipLinkToTheMainContent(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	runID, apID := requestMixed(t, en)
	alice := en.session("alice")
	for _, path := range []string{"/", "/actions", "/approvals/" + apID, "/runs/" + runID, "/runs", "/admin"} {
		_, body := alice.page(path)
		link := strings.Index(body, `<a href="#main" class="skip-link">`)
		if link < 0 {
			t.Errorf("%s: no skip link", path)
			continue
		}
		if first := strings.Index(body, "<a "); first != link {
			t.Errorf("%s: the skip link is not the first link", path)
		}
		if !strings.Contains(body, `<main id="main" tabindex="-1">`) {
			t.Errorf("%s: the skip link has no target", path)
		}
	}
}

func TestStyleSheetShowsKeyboardFocus(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	for _, want := range []string{":focus-visible {", ".skip-link:focus", ".sr-only {"} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css lacks %q", want)
		}
	}
	// No rule may take the outline away from focused controls.
	if regexp.MustCompile(`:focus(-visible)?\s*\{[^}]*outline:\s*(none|0)`).MatchString(css) && !strings.Contains(css, "main:focus { outline: none; }") {
		t.Error("a :focus rule removes the outline")
	}
}

func TestLiveLogIsALogRegion(t *testing.T) {
	t.Parallel()
	b, _ := os.ReadFile("templates/run.html")
	if !strings.Contains(string(b), `id="live-log" role="log" aria-live="off" aria-label="Live log" tabindex="0"`) {
		t.Error("the live log is not a labelled, keyboard-scrollable log region")
	}
}

func TestFilterSelectsHaveAName(t *testing.T) {
	t.Parallel()
	b, _ := os.ReadFile("templates/runs.html")
	if !strings.Contains(string(b), `<select name="state" aria-label="State">`) {
		t.Error("the state filter has no accessible name")
	}
}

// The review block of the approval page and the page that asks to confirm a
// failed review have the same basics as the other pages: a skip link, a main
// region, one heading, a name for the select and an alert for the warning.
// (The browser check sees the approval page, but only pages that can be
// opened with GET.)
func TestReviewPagesHaveTheBasics(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	runID, apID := requestMixed(t, en)
	addFailedReview(t, en, runID, apID)
	alice := webLogin(t, en, "alice")

	_, approval := alice.page("/approvals/" + apID)
	for _, want := range []string{`id="reviews"`, `<blockquote`, `<select name="reviewer"`, "Request review"} {
		if !strings.Contains(approval, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	if !regexp.MustCompile(`<label[^>]*>[^<]*Ask for a review\s*<select name="reviewer"`).MatchString(approval) {
		t.Error("the select to ask for a review has no label around it")
	}
	if !strings.Contains(approval, `class="state failed">failed</span>`) {
		t.Error("the state of a review is not given as text")
	}

	st, _, confirm := alice.form("/approvals/"+apID+"/approve", nil)
	if st != 200 {
		t.Fatalf("confirmation page: %d", st)
	}
	if !strings.Contains(confirm, `<a href="#main" class="skip-link">`) || !strings.Contains(confirm, `<main id="main" tabindex="-1">`) {
		t.Error("the confirmation page has no skip link or main region")
	}
	if n := strings.Count(confirm, "<h1"); n != 1 {
		t.Errorf("the confirmation page has %d h1 headings, want 1", n)
	}
	if !strings.Contains(confirm, `role="alert"`) || !strings.Contains(confirm, "<blockquote>") {
		t.Error("the confirmation page does not show the warning as an alert with the comment")
	}
	if !strings.Contains(confirm, `<button class="danger big">`) {
		t.Error("the confirmation page has no button")
	}
}

// The hint about similar approvals and the form "Save as template" have the
// basics: a heading, text next to the colour of the diff, a name for every
// field of the form.
func TestTemplatePagesHaveTheBasics(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot, alice := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true})), en.session("alice")
	var runID string
	for i, w := range []string{"alpha", "beta", "gamma"} {
		runID = approvedAdhoc(t, en, bot, alice, deploy(i+1, w))
	}
	var rr runResponse
	bot.do("POST", "/api/v1/runs", deploy(7, "delta"), &rr)
	web := webLogin(t, en, "alice")

	_, approval := web.page("/approvals/" + approvalID(t, rr.ApprovalURL))
	for _, want := range []string{`<h2 class="section" id="similar">`, `<pre class="diff" role="group" aria-labelledby="similar-diff-h"`, `<span class="ln add">+ `, `<span class="ln del">- `} {
		if !strings.Contains(approval, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	_, run := web.page("/runs/" + runID)
	for _, field := range []string{"Action ID", "Title", "Description (optional)"} {
		if !regexp.MustCompile(`<label>` + regexp.QuoteMeta(field) + ` <input name="[a-z]+"`).MatchString(run) {
			t.Errorf("the form of the run page has no label around the field %q", field)
		}
	}
	// The form sits in a disclosure that a keyboard opens: <details> with a
	// <summary>, closed until it is asked for.
	if !strings.Contains(run, "<details id=\"template\" class=\"card\">\n  <summary>Save as template…</summary>") {
		t.Error("the template form is not a closed disclosure with a summary")
	}
	for _, id := range []string{"template-id-help", "template-description-help"} {
		if !strings.Contains(run, `aria-describedby="`+id+`"`) || !strings.Contains(run, `id="`+id+`"`) {
			t.Errorf("the help text %s is not tied to its field", id)
		}
	}
}

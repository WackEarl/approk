package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The browser check (TestAccessibilityAxe) needs npm packages and a browser.
// These tests pin the same basics with plain HTML checks, so they run in every
// test run.

func TestEveryTableHeaderHasAScope(t *testing.T) {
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
	en, _ := testModeEnv(t, true)
	runID, apID := requestMixed(t, en)
	alice := en.session("alice")
	for _, path := range []string{"/", "/actions", "/approvals/" + apID, "/runs/" + runID, "/runs", "/admin"} {
		_, body := alice.page(path)
		link := strings.Index(body, `<a href="#main" class="skip-link">`)
		if link < 0 {
			t.Errorf("%s: no skip link", path)
			continue
		}
		if first := strings.Index(body, "<a "); first != link && !strings.Contains(body[:link], "testmode-banner") {
			t.Errorf("%s: the skip link is not the first link", path)
		}
		if !strings.Contains(body, `<main id="main" tabindex="-1">`) {
			t.Errorf("%s: the skip link has no target", path)
		}
	}
}

func TestStyleSheetShowsKeyboardFocus(t *testing.T) {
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
	b, _ := os.ReadFile("templates/run.html")
	if !strings.Contains(string(b), `id="live-log" role="log" aria-live="off" aria-label="Live log" tabindex="0"`) {
		t.Error("the live log is not a labelled, keyboard-scrollable log region")
	}
}

func TestFilterSelectsHaveAName(t *testing.T) {
	b, _ := os.ReadFile("templates/runs.html")
	if !strings.Contains(string(b), `<select name="state" aria-label="State">`) {
		t.Error("the state filter has no accessible name")
	}
}

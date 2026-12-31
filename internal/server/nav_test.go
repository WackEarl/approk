package server

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

var (
	navHref    = regexp.MustCompile(`href="([^"]+)"`)
	navCurrent = regexp.MustCompile(`<a href="([^"]+)" aria-current="page">`)
)

// mainNav is the main navigation of a page.
func mainNav(t *testing.T, body string) string {
	t.Helper()
	nav := between(body, `<nav aria-label="Main">`, `</nav>`)
	if nav == "" {
		t.Fatal("the page has no main navigation")
	}
	return nav
}

func submatches(re *regexp.Regexp, s string) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// TestNavGroups: the navigation has the sections, "System" and the user in this
// order, Admin (in the user group) only for administrators, and marks the link of the page.
func TestNavGroups(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	runID, apID := requestMixed(t, en)
	bot := en.bearer(en.client("asker", store.Permissions{AskDecision: true, ShareDocument: true}))
	decID := webDecision(t, bot, nil)
	docID := shareDoc(t, bot, "text")
	admin, alice := en.session("admin"), en.session("alice")

	for who, c := range map[string]*caller{"admin": admin, "alice": alice} {
		_, body := c.page("/")
		nav := mainNav(t, body)
		want := []string{"/", "/actions", "/runs", "/decisions", "/status", "/audit", "/account", "/admin"}
		if who != "admin" {
			want = slices.DeleteFunc(want, func(s string) bool { return s == "/admin" })
		}
		if got := submatches(navHref, nav); !slices.Equal(got, want) {
			t.Errorf("%s: links %v, want %v", who, got, want)
		}
		contains(t, nav, `class="grp grp-main"`, `aria-controls="nav-system"`, `id="nav-system"`, `aria-controls="nav-user"`, `id="nav-user"`,
			`>Decisions</a>`, `>Sign out</button>`, `Signed in as <span class="uname">`+who+`</span>`)
		if strings.Contains(nav, `role="menu`) {
			t.Errorf("%s: the groups are lists of links, not menus", who)
		}
		if out := strings.Index(nav, `>Sign out<`); out < strings.Index(nav, `href="/account"`) || out < strings.Index(nav, `href="/admin"`) {
			t.Errorf("%s: the user group must be Account, Admin, Sign out", who)
		}
		if strings.Contains(nav, "theme-toggle") {
			t.Errorf("%s: the navigation has a theme switch", who)
		}
	}

	// Every address of navSection marks one link, and the button of its group.
	for path, want := range map[string]struct{ link, group string }{
		"/": {"/", ""}, "/approvals/" + apID: {"/", ""},
		"/actions": {"/actions", ""}, "/actions/hello": {"/actions", ""},
		"/runs": {"/runs", ""}, "/runs/" + runID: {"/runs", ""},
		"/decisions": {"/decisions", ""}, "/decisions/" + decID: {"/decisions", ""},
		"/documents": {"/decisions", ""}, "/documents/" + docID: {"/decisions", ""},
		"/status": {"/status", "nav-system"}, "/audit": {"/audit", "nav-system"}, "/admin": {"/admin", "nav-user"},
		"/account": {"/account", "nav-user"},
	} {
		st, body := admin.page(path)
		if st != 200 {
			t.Errorf("%s: status %d", path, st)
			continue
		}
		nav := mainNav(t, body)
		if got := submatches(navCurrent, nav); !slices.Equal(got, []string{want.link}) {
			t.Errorf("%s: aria-current on %v, want %s", path, got, want.link)
		}
		for _, group := range []string{"nav-system", "nav-user"} {
			btn := regexp.MustCompile(`<button type="button" class="([^"]*)" aria-expanded="false" aria-controls="` + group + `"`).FindStringSubmatch(nav)
			if btn == nil || strings.Contains(btn[1], "current") != (group == want.group) {
				t.Errorf("%s: button of %s: %v", path, group, btn)
			}
		}
	}
	for path, want := range map[string]string{"/submissions/x": "inbox", "/documents/x": "documents", "/decisions/x": "decisions", "/nope": ""} {
		if got := navSection(path); got != want {
			t.Errorf("navSection(%q) = %q, want %q", path, got, want)
		}
	}

	// The sign-in page has no navigation, only the theme button.
	_, login := en.bearer("").page("/")
	if strings.Contains(login, `<nav aria-label="Main">`) || !strings.Contains(login, `class="theme-toggle" id="theme-toggle"`) {
		t.Error("the sign-in page must have the theme button and no navigation")
	}
}

// TestDecisionTabs: both lists are headed "Decisions" with the tabs Decisions and
// Documents, the number of open decisions stands at its tab and not at the menu
// entry, and the pages below the lists answer as before.
func TestDecisionTabs(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("asker", store.Permissions{AskDecision: true, ShareDocument: true}))
	decID := webDecision(t, bot, nil)
	webDecision(t, bot, nil)
	docID := shareDoc(t, bot, "text")
	alice := en.session("alice")

	for _, path := range []string{"/decisions", "/documents"} {
		st, body := alice.page(path)
		if st != 200 {
			t.Fatalf("%s: %d", path, st)
		}
		contains(t, body, `<h1>Decisions</h1>`, `<title>`+map[string]string{"/decisions": "Decisions", "/documents": "Documents"}[path]+` · approk</title>`)
		tabs := between(body, `<nav aria-label="Decisions" class="tabs">`, `</nav>`)
		if got := submatches(navHref, tabs); !slices.Equal(got, []string{"/decisions", "/documents"}) {
			t.Errorf("%s: tabs %v", path, got)
		}
		if got := submatches(navCurrent, tabs); !slices.Equal(got, []string{path}) {
			t.Errorf("%s: current tab %v", path, got)
		}
		contains(t, tabs, `>Decisions <span class="count">2<span class="sr-only"> open</span></span></a>`, `>Documents</a>`)
		contains(t, mainNav(t, body), `>Decisions</a>`, `Inbox <span class="count">2<`)
	}
	for _, path := range []string{"/decisions/" + decID, "/documents/" + docID} {
		if st, body := alice.page(path); st != 200 || strings.Contains(body, `aria-label="Decisions"`) {
			t.Errorf("%s: %d, or it has the tabs of the lists", path, st)
		}
	}
	if st, _ := alice.page("/documents/" + docID + "/raw"); st != 200 {
		t.Errorf("raw document: %d", st)
	}
}

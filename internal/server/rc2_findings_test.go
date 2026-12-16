package server

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/sandbox"
	"github.com/WackEarl/approk/internal/store"
)

// rc2 F1: once an approval is approved with a changed category, the approval
// page and the run page show the confirmed category in the part card header
// and in the overall risk, not the category of the archived action.
func TestDecidedPagesShowConfirmedCategory(t *testing.T) {
	headRe := regexp.MustCompile(`(?s)<header class="part-head">.*?</header>`)
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr)
	apID := approvalID(t, rr.ApprovalURL)
	alice := webLogin(t, en, "alice")

	// Pending: the archived category.
	_, page := alice.page("/approvals/" + apID)
	if m := summaryRe.FindStringSubmatch(page); m == nil || m[1] != "safe" {
		t.Fatalf("pending approval: summary %v, want safe", m)
	}

	// safe -> irreversible needs the second confirmation.
	if st, _, _ := alice.form("/approvals/"+apID+"/approve", url.Values{"cat_greet": {"irreversible"}}); st != 200 {
		t.Fatalf("first approve step: %d", st)
	}
	if st, _, _ := alice.form("/approvals/"+apID+"/approve", url.Values{"cat_greet": {"irreversible"}, "confirm": {"irreversible"}}); st != 303 {
		t.Fatalf("confirm step: %d", st)
	}
	en.waitRun(rr.RunID)

	for _, page := range []string{"/approvals/" + apID, "/runs/" + rr.RunID} {
		_, body := alice.page(page)
		if m := summaryRe.FindStringSubmatch(body); m == nil || m[1] != "irreversible" {
			t.Errorf("%s: summary class %v, want irreversible", page, m)
		}
		if !strings.Contains(body, "Overall risk: <strong>irreversible</strong>") {
			t.Errorf("%s: overall risk is not the confirmed irreversible", page)
		}
		p := partsOf(t, body)["greet"]
		if m := chipRe.FindStringSubmatch(headRe.FindString(p.body)); m == nil || m[1] != "irreversible" {
			t.Errorf("%s: part header chip %v, want irreversible", page, m)
		}
		if p.cat != "irreversible" {
			t.Errorf("%s: part card class cat-%s, want irreversible", page, p.cat)
		}
	}
}

// rc2 F1: a denied approval confirms nothing, so the archived category stays.
func TestDeniedApprovalKeepsArchivedCategory(t *testing.T) {
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{}, &rr)
	apID := approvalID(t, rr.ApprovalURL)
	alice := webLogin(t, en, "alice")
	if st, _, _ := alice.form("/approvals/"+apID+"/deny", url.Values{"reason": {"no"}}); st != 303 {
		t.Fatal(st)
	}
	for _, page := range []string{"/approvals/" + apID, "/runs/" + rr.RunID} {
		_, body := alice.page(page)
		if m := summaryRe.FindStringSubmatch(body); m == nil || m[1] != "safe" {
			t.Errorf("%s: summary %v, want safe", page, m)
		}
	}
}

var sandboxLineRe = regexp.MustCompile(`<p class="muted sandbox">Sandbox: ([^<]*)</p>`)

// rc2 F2: before a part has run, the sandbox line of the approval view says
// what the script executor enforces on this host, for example that Landlock
// is unavailable.
func TestSandboxLineShowsEnforcedIsolationBeforeRun(t *testing.T) {
	for _, tc := range []struct {
		abi  string
		want string
	}{
		{"0", "landlock unavailable: files and network NOT enforced"},
		{"6", "landlock ABI 6: files enforced"},
	} {
		t.Run("abi "+tc.abi, func(t *testing.T) {
			// The variable can only lower the ABI of the host, not raise it.
			if want, _ := strconv.Atoi(tc.abi); sandbox.ABI() < want {
				t.Skipf("this kernel has Landlock ABI %d, the case needs %d", sandbox.ABI(), want)
			}
			t.Setenv(sandbox.TestABIEnv, tc.abi)
			en := newEnv(t, hello())
			bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
			var rr runResponse
			bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{}, &rr)
			alice := webLogin(t, en, "alice")
			for _, page := range []string{"/approvals/" + approvalID(t, rr.ApprovalURL), "/runs/" + rr.RunID} {
				_, body := alice.page(page)
				m := sandboxLineRe.FindStringSubmatch(body)
				if m == nil {
					t.Fatalf("%s: no sandbox line", page)
				}
				if !strings.Contains(m[1], "not started yet; enforced on this host: ") || !strings.Contains(m[1], tc.want) {
					t.Errorf("%s: sandbox line %q, want the configured isolation and %q", page, m[1], tc.want)
				}
			}
		})
	}
}

// rc2 F3: on narrow screens the logo link in the header is a touch target of
// at least 44 px (2.75rem), without changing the 2rem logo.
func TestLogoLinkIsTouchTargetOnNarrowScreens(t *testing.T) {
	css := readFile(t, "static/style.css")
	narrow := regexp.MustCompile(`(?s)@media \(max-width: 40rem\) \{(.*?)\n\}`).FindAllStringSubmatch(css, -1)
	found := false
	for _, m := range narrow {
		if body, ok := cssRule(m[1], ".brand"); ok && strings.Contains(body, "min-height: 2.75rem") {
			found = true
		}
	}
	if !found {
		t.Error("style.css: no min-height 2.75rem for .brand on narrow screens")
	}
	if body, ok := cssRule(css, ".brand .logo"); !ok || !strings.Contains(body, "height: 2rem") {
		t.Error("style.css: the logo itself must stay 2rem high")
	}
}

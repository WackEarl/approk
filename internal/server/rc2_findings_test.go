package server

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/sandbox"
	"github.com/WackEarl/approk/internal/store"
)

// rc2 F1: once an approval is approved with a changed category, the approval
// page and the run page show the confirmed category in the part card header
// and in the overall risk, not the category of the archived action.
func TestDecidedPagesShowConfirmedCategory(t *testing.T) {
	t.Parallel()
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
		if !strings.Contains(body, "<p class=\"ribbon cat-irreversible\"><span class=\"sr-only\">Risk:</span>") {
			t.Errorf("%s: overall risk is not the confirmed irreversible", page)
		}
		p := partsOf(t, body)["greet"]
		if m := ribbonRe.FindStringSubmatch(headRe.FindString(p.body)); m == nil || m[1] != "irreversible" {
			t.Errorf("%s: part header row %v, want irreversible", page, m)
		}
		if p.cat != "irreversible" {
			t.Errorf("%s: part card class cat-%s, want irreversible", page, p.cat)
		}
	}
}

// rc2 F1: a denied approval confirms nothing, so the archived category stays.
func TestDeniedApprovalKeepsArchivedCategory(t *testing.T) {
	t.Parallel()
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
// Not parallel: sets environment variables of the process.
func TestSandboxLineShowsEnforcedIsolationBeforeRun(t *testing.T) {
	for _, tc := range []struct {
		abi  string
		want string
	}{
		{"0", "landlock unavailable: files and network NOT enforced"},
		{"6", "landlock ABI 6: files enforced"},
	} {
		t.Run("abi "+tc.abi, func(t *testing.T) {
			// The variable can only lower the ABI of the host, not raise it:
			// the kernel must offer the ABI of the case (skips, or fails in CI).
			want, _ := strconv.Atoi(tc.abi)
			sandbox.RequireLandlockABI(t, want)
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
				if !strings.HasPrefix(m[1], "enforced on this host: ") || !strings.Contains(m[1], tc.want) {
					t.Errorf("%s: sandbox line %q, want only what the host enforces, with %q", page, m[1], tc.want)
				}
			}
		})
	}
}

// rc2 F3: on narrow screens the logo link in the header is a touch target of
// at least 44 px (2.75rem), without changing the 2rem logo.
func TestLogoLinkIsTouchTargetOnNarrowScreens(t *testing.T) {
	t.Parallel()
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

// A refusal of the sandbox stands in the sandbox line before the approval, on
// the approval and on the run page.
// Not parallel: sets environment variables of the process.
func TestApprovalShowsSandboxRefusal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		abi     int
		network string
		so      executor.SandboxOptions
		want    string // "": not refused
	}{
		{"no Landlock", 0, "allow", executor.SandboxOptions{Required: true}, "landlock is not available in this kernel"},
		{"network", 3, "deny", executor.SandboxOptions{Required: true, RunAs: sandbox.RunAs{UID: 10001, GID: 10001, Set: true}}, "network: deny cannot be enforced, Landlock ABI 3"},
		{"signals", 3, "allow", executor.SandboxOptions{Required: true}, "Landlock ABI 3 cannot scope signals"},
		{"allowed unconfined", 0, "allow", executor.SandboxOptions{AllowUnconfined: true}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.abi > 0 {
				sandbox.RequireLandlockABI(t, tc.abi)
			}
			t.Setenv(sandbox.TestABIEnv, strconv.Itoa(tc.abi))
			var opts envOptions
			opts.extraExecutors = func(t *testing.T, cfg *config.Config) map[string]executor.Executor {
				t.Helper()
				c := cfg.Executors["local"]
				c.Network = tc.network
				cfg.Executors["local"] = c
				ex, err := executor.New("local", c, executor.Options{DataDir: cfg.Paths.Data, Sandbox: tc.so})
				if err != nil {
					t.Fatal(err)
				}
				return map[string]executor.Executor{"local": ex}
			}
			en := newEnvWith(t, opts, hello())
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
				_, reason, refused := strings.Cut(m[1], "refused: ")
				if refused != (tc.want != "") || !strings.Contains(reason, tc.want) {
					t.Errorf("%s: sandbox line %q, want refusal %q", page, m[1], tc.want)
				}
			}
		})
	}
}

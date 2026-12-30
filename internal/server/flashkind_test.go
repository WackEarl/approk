package server

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

var flashRe = regexp.MustCompile(`(?s)<p class="(flash[^"]*)"[^>]*><span class="mrib"><svg.*?</svg>(\w+)</span>`)

func wantFlash(t *testing.T, c *caller, loc, class, word string) {
	t.Helper()
	_, page := c.page(loc)
	m := flashRe.FindStringSubmatch(page)
	if m == nil || m[1] != class || m[2] != word {
		t.Errorf("%s: message %v, want %q %q", loc, m, class, word)
	}
}

func TestFlashKindFromTheAddress(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	alice := webLogin(t, en, "alice")
	wantFlash(t, alice, "/?msg=x&kind=denied", "flash denied", "Denied")
	wantFlash(t, alice, "/?msg=x&kind=note", "flash note", "Note")
	for _, k := range []string{"", "DENIED", "denied%20x", "%22%3E%3Cscript%3E", "error"} {
		loc := "/?msg=x&kind=" + k
		wantFlash(t, alice, loc, "flash", "Done")
		if raw, _ := url.QueryUnescape(k); raw != "" && raw != "error" {
			_, page := alice.page(loc)
			lacks(t, page, raw)
		}
	}
	_, page := alice.page("/?kind=denied")
	lacks(t, page, `class="flash`, "Denied")
}

func TestFlashKindOfAnswers(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, hello(), action.Action{ID: "back", Title: "back", Parts: []action.Part{part("a", action.Reversible, "true")}})
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAction: true}))
	alice := webLogin(t, en, "alice")
	request := func(id string) (string, string) {
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/"+id+"/runs", map[string]any{"reason": "x"}, &rr); st != 201 {
			t.Fatalf("request: %d", st)
		}
		return rr.RunID, approvalID(t, rr.ApprovalURL)
	}
	follow := func(path string, v url.Values, class, word string) {
		t.Helper()
		st, loc, _ := alice.form(path, v)
		if st != 303 {
			t.Fatalf("%s: %d", path, st)
		}
		if class == "flash denied" && !strings.HasSuffix(loc, "&kind=denied") {
			t.Errorf("%s: %s lacks kind=denied", path, loc)
		}
		wantFlash(t, alice, loc, class, word)
	}

	_, apID := request("hello")
	follow("/approvals/"+apID+"/deny", nil, "flash denied", "Denied")
	var sub map[string]any
	def := map[string]any{"id": "new", "title": "new", "parts": []any{map[string]any{"id": "a", "title": "a", "purpose": "p", "category": "safe", "executor": "local", "language": "bash", "code": "# --- a ---\necho 1", "test": map[string]any{"run": "true"}}}}
	if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
		t.Fatal(st, sub)
	}
	follow("/submissions/"+sub["submission_id"].(string)+"/deny", nil, "flash denied", "Denied")

	runID, apID := request("back")
	follow("/approvals/"+apID+"/approve", nil, "flash", "Done")
	en.waitRun(runID)
	follow("/runs/"+runID+"/release-locks", nil, "flash note", "Note")
	follow("/runs/"+runID+"/request-revert", url.Values{"reason": {"undo"}}, "flash", "Done")
	follow("/runs/"+runID+"/request-revert", url.Values{"reason": {"undo"}}, "flash note", "Note")

	_, _, body := alice.form("/account/totp", url.Values{"password": {password}})
	if !totpKeyRe.MatchString(body) {
		t.Fatal("no TOTP setup")
	}
	follow("/account/totp/confirm", url.Values{"code": {"000000x"}}, "flash note", "Note")
}

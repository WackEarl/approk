package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

func ribbonOf(cat, word string) string {
	return `<p class="ribbon cat-` + cat + `"><span class="sr-only">Risk:</span> <svg`
}

func TestRibbonOverviewCards(t *testing.T) {
	one := func(id string, parts ...action.Part) action.Action {
		return action.Action{ID: id, Title: id, Parts: parts}
	}
	en := newEnv(t, one("calm", part("a", action.Safe, "true")), one("pair", part("a", action.Safe, "true"), part("b", action.Safe, "true")),
		one("back", part("a", action.Reversible, "true")), one("gone", part("a", action.Irreversible, "true")))
	bot, alice := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAction: true})), webLogin(t, en, "alice")
	check := func(path, cat, text, count string) {
		t.Helper()
		page := getPage(t, alice, path)
		contains(t, page, ribbonOf(cat, text), "<span>"+text+"</span>", `<span class="r">`+count+`</span></p>`)
		inOrder(t, page, `<p class="ribbon cat-`+cat, "<h1>")
	}
	for _, c := range []struct{ id, cat, text, count string }{
		{"pair", "safe", "Safe", "2 parts"},
		{"back", "reversible", "Reversible: can be undone", "1 part"},
		{"gone", "irreversible", "Irreversible: cannot be undone", "1 part"},
		{"calm", "safe", "Safe", "1 part"},
	} {
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/"+c.id+"/runs", map[string]any{"reason": "x"}, &rr); st != 201 {
			t.Fatalf("request: %d", st)
		}
		check("/actions/"+c.id, c.cat, c.text, c.count)
		for _, path := range []string{"/runs/" + rr.RunID, "/approvals/" + approvalID(t, rr.ApprovalURL)} {
			if c.id == "calm" {
				lacks(t, getPage(t, alice, path), `<span class="sr-only">Risk:</span>`, `<section class="summary cat-safe">\n  <p class="ribbon`)
				continue
			}
			check(path, c.cat, c.text, c.count)
		}
	}
	for _, c := range []struct{ cat, text string }{{"safe", "Safe"}, {"irreversible", "Irreversible: cannot be undone"}} {
		def := map[string]any{"id": "sub-" + c.cat, "title": "sub", "parts": []any{map[string]any{
			"id": "a", "title": "a", "purpose": "p", "category": c.cat, "executor": "local", "language": "bash",
			"code": "# --- a ---\necho 1", "test": map[string]any{"run": "true"}}}}
		var sub map[string]any
		if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
			t.Fatal(st, sub)
		}
		check("/submissions/"+sub["submission_id"].(string), c.cat, c.text, "1 part")
	}
}

func TestRibbonPartHeadAndHint(t *testing.T) {
	en := newEnv(t, mixedAction())
	bot, alice := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}})), webLogin(t, en, "alice")
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	approval := getPage(t, alice, "/approvals/"+approvalID(t, rr.ApprovalURL))
	parts := partsOf(t, approval)
	for i, c := range []struct{ id, cat, word string }{{"probe", "safe", "Safe"}, {"tweak", "reversible", "Reversible"}, {"wipe", "irreversible", "Irreversible"}} {
		body := parts[c.id].body
		contains(t, body, `<p class="ribbon cat-`+c.cat+`"><svg`, "<span>"+c.word+"</span>", `<span class="r">Part `+string(rune('1'+i))+` of 3</span></p>`)
		inOrder(t, body, `<header class="part-head">`, `<p class="ribbon`, "<h2>")
		lacks(t, body, `class="step`)
	}
	contains(t, approval, `<p class="muted riskhint">Approving asks for a second confirmation.</p>`)
	lacks(t, approval, "Some parts cannot be undone.")
	for _, path := range []string{"/runs/" + rr.RunID, "/actions/mixed"} {
		page := getPage(t, alice, path)
		contains(t, page, `<p class="muted riskhint">Some parts cannot be undone.</p>`)
		lacks(t, page, "second confirmation")
	}
}

func TestRibbonDecisionIsNeutral(t *testing.T) {
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, AskDecision: true}))
	id := webDecision(t, bot, nil)
	page := getPage(t, webLogin(t, en, "alice"), "/decisions/"+id)
	contains(t, page, `<p class="ribbon"><span>Decision</span></p>`)
	inOrder(t, page, `<p class="ribbon">`, "<h1>")
}

func TestRibbonArgumentParts(t *testing.T) {
	en := newEnv(t, argsAction())
	_, apID := requestCall(t, en, map[string]any{"arguments": `{"parts":[{"category":"safe","code":"echo 1\n"},{"category":"mystery","code":"echo 2\n"},{"code":"echo 3\n"}]}`})
	_, page := webLogin(t, en, "alice").page("/approvals/" + apID)
	sec := argsSectionRe.FindString(page)
	contains(t, sec, `<p class="ribbon cat-safe"><svg`, `<span class="r">Part 1 of 3</span>`,
		`<p class="ribbon"><span>mystery</span><span class="r">Part 2 of 3</span></p>`,
		`<p class="ribbon"><span class="r">Part 3 of 3</span></p>`)
	if n := strings.Count(sec, `class="ribbon cat-`); n != 1 {
		t.Errorf("%d coloured rows, want 1", n)
	}
}

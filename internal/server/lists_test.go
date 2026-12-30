package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
)

func TestActionsList(t *testing.T) {
	plain := action.Action{ID: "plain", Title: "Plain <b>one</b>", Description: "Does a thing.",
		Parts: []action.Part{part("p", action.Safe, "echo")}}
	en := newEnv(t, plain, hello(), mixedAction())
	_, page := webLogin(t, en, "alice").page("/actions")
	contains(t, page, `<h2 class="day">demo</h2>`, `<h2 class="day">Other</h2>`, `<a href="/actions/plain">`,
		"Plain &lt;b&gt;one&lt;/b&gt;", "Does a thing.", `<span class="chip">File</span>`)
	if strings.Index(page, ">demo</h2>") > strings.Index(page, ">Other</h2>") {
		t.Error("actions without a group are not at the end")
	}
	lacks(t, page, "chip safe", ">yaml")
	// The risk is the strictest one, once per row.
	_, row, _ := strings.Cut(page, `<a href="/actions/mixed">`)
	row, _, _ = strings.Cut(row, "</a>")
	if n := strings.Count(row, `class="chip irreversible"`) + strings.Count(row, `class="chip reversible"`); n != 1 {
		t.Errorf("%d risk chips in %s", n, row)
	}
}

func TestActionsListNoGroups(t *testing.T) {
	en := newEnv(t, action.Action{ID: "one", Title: "One", Parts: []action.Part{part("p", action.Safe, "echo")}})
	_, page := webLogin(t, en, "alice").page("/actions")
	contains(t, page, `<a href="/actions/one">`)
	lacks(t, page, `class="day"`, ">Other<")
}

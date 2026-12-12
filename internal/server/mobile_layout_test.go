package server

import (
	"regexp"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

func cssHas(t *testing.T, css, rule string) bool {
	t.Helper()
	norm := regexp.MustCompile(`\s+`).ReplaceAllString(css, " ")
	return strings.Contains(norm, rule)
}

// Key/value lists (Parameters, Target status, the summary) keep name and
// value side by side on narrow screens instead of stacking every value
// under its name.
func TestKeyValueListsStayTwoColumnsOnNarrowScreens(t *testing.T) {
	css := readStyle(t)
	if strings.Contains(css, "dl.kv { grid-template-columns: 1fr; }") {
		t.Error("style.css stacks dl.kv into one column on narrow screens")
	}
	if !cssHas(t, css, "dl.kv { display: grid; grid-template-columns: minmax(0, max-content) minmax(0, 1fr);") {
		t.Error("style.css: dl.kv is not a two-column grid")
	}
	if !cssHas(t, css, "white-space: pre-wrap; max-height: 16rem; overflow: auto;") {
		t.Error("style.css: parameter values do not keep line breaks with a scrolling maximum height")
	}
}

// Every checkbox keeps its size in a flex row, even next to a label that
// wraps, and sits on the first line of the label.
func TestCheckboxesKeepTheirSize(t *testing.T) {
	css := readStyle(t)
	if !cssHas(t, css, "input[type=checkbox] { flex: none;") {
		t.Error("style.css: checkboxes can shrink in a flex row")
	}
	if !cssHas(t, css, "label.check { display: flex; gap: .5rem; align-items: flex-start; }") {
		t.Error("style.css: checkboxes are not aligned to the first line of the label")
	}
}

func TestParameterMarkupOnRunAndApprovalPages(t *testing.T) {
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"params": map[string]any{"who": "moon"}}, &rr); st != 201 {
		t.Fatal(st)
	}
	alice := webLogin(t, en, "alice")
	for _, p := range []string{"/runs/" + rr.RunID, "/approvals/" + approvalID(t, rr.ApprovalURL)} {
		st, body := alice.page(p)
		if st != 200 {
			t.Fatalf("%s: %d", p, st)
		}
		if !strings.Contains(body, `<dl class="kv params">`) || !strings.Contains(body, `<dt>who</dt><dd><code class="param-value">moon</code></dd>`) {
			t.Errorf("%s: parameters are not rendered as a kv grid with param-value chips", p)
		}
	}
}

var auditRowRe = regexp.MustCompile(`(?s)<tr><td class="audit-head"><span class="audit-time">.*?</span> <span class="audit-actor">([^<]*)</span> <span class="audit-event">([^<]*)</span></td><td class="audit-col">([^<]*)</td><td class="audit-col">([^<]*)</td><td class="audit-ref[^"]*"`)

// On narrow screens every audit entry is a card whose first line shows
// time, actor and event; the table keeps its Actor and Event columns on
// wide screens.
func TestAuditRowsCarryCardHeader(t *testing.T) {
	en := newEnv(t, hello())
	alice := webLogin(t, en, "alice")
	st, body := alice.page("/audit")
	if st != 200 {
		t.Fatal(st)
	}
	if !strings.Contains(body, `<form method="get" class="filters audit-filters">`) {
		t.Error("audit filter form lacks the audit-filters class")
	}
	rows := auditRowRe.FindAllStringSubmatch(body, -1)
	if len(rows) == 0 {
		t.Fatalf("no audit row with the card header markup:\n%s", body)
	}
	for _, m := range rows {
		if m[1] != m[3] || m[2] != m[4] {
			t.Errorf("card header (%q, %q) differs from the columns (%q, %q)", m[1], m[2], m[3], m[4])
		}
	}
	css := readStyle(t)
	for _, want := range []string{"td.audit-head .audit-actor, td.audit-head .audit-event { display: none; }", "table.audit td.audit-col { display: none; }"} {
		if !cssHas(t, css, want) {
			t.Errorf("style.css lacks %q", want)
		}
	}
}

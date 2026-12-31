package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// The warnings sit in the summary as one line in plain words; the details
// are folded away. A part that is not safe is checked against the patterns
// as well.
// cleanAction has a reversible part that deletes a file.
func cleanAction() action.Action {
	return action.Action{ID: "clean", Title: "Clean up", Parts: []action.Part{part("clean", action.Reversible, "rm -f /tmp/approk-old\n")}}
}

// requestClean asks for the clean action and returns the id of its approval.
func requestClean(t *testing.T, en *env) string {
	t.Helper()
	bot := en.bearer(en.client("cleaner", store.Permissions{Actions: []string{"clean"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/clean/runs", map[string]any{"reason": "tidy"}, &rr); st != 201 && st != 202 {
		t.Fatalf("request: %d", st)
	}
	return approvalID(t, rr.ApprovalURL)
}

func TestApprovalCondensesWarningsToOneLine(t *testing.T) {
	t.Parallel()
	en := newEnv(t, cleanAction())
	id := requestClean(t, en)
	_, page := webLogin(t, en, "alice").page("/approvals/" + id)
	line := strings.Index(page, `<strong>1 warning: rm</strong>`)
	summaryEnd := strings.Index(page, `</section>`)
	if line < 0 || line > summaryEnd {
		t.Fatalf("no risk line in the summary (at %d, summary ends at %d)", line, summaryEnd)
	}
	for _, want := range []string{
		`<details class="warndetails"><summary>Warning details</summary>`,
		`The code deletes files (rm).`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	if strings.Contains(page, `<details class="warndetails" open`) {
		t.Error("the details are open")
	}
	if strings.Count(page, "1 warning: rm") != 1 {
		t.Error("the warnings are shown more than once")
	}
}

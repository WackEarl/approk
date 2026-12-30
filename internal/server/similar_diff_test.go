package server

import (
	"strconv"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/similar"
	"github.com/WackEarl/approk/internal/store"
)

// similarDiffEnv has three approved scripts and a new pending one (the same
// setup as TestSimilarHintOnApprovalPage). It returns the ID of the run and
// of its approval, and the size of the diff under the default limits.
func similarDiffEnv(t *testing.T) (en *env, alice *caller, web *caller, runID, apID string, lines, bytes int) {
	t.Helper()
	en = newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	alice = en.session("alice")
	web = webLogin(t, en, "alice")
	for i, w := range []string{"alpha", "beta", "gamma"} {
		approvedAdhoc(t, en, bot, alice, deploy(i+1, w))
	}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", deploy(7, "delta"), &rr); st != 201 {
		t.Fatal(st)
	}
	var got struct {
		Similar *engine.Similar `json:"similar"`
	}
	if st := alice.do("GET", "/api/v1/runs/"+rr.RunID+"/similar", nil, &got); st != 200 || got.Similar == nil || len(got.Similar.Diff) == 0 {
		t.Fatalf("%d %+v", st, got.Similar)
	}
	lines, bytes = similar.Measure(got.Similar.Diff)
	return en, alice, web, rr.RunID, approvalID(t, rr.ApprovalURL), lines, bytes
}

func TestSimilarDiffOmittedOnApprovalPage(t *testing.T) {
	t.Parallel()
	en, _, web, runID, apID, lines, bytes := similarDiffEnv(t)
	first := ""
	for _, tc := range []struct {
		name         string
		maxLines     int
		maxBytes     int
		omitted      bool
		wantContains string
	}{
		{"at the limit", lines, bytes, false, ""},
		{"one line over", lines - 1, bytes, true, "the limit is " + strconv.Itoa(lines-1) + " lines"},
		{"one byte over", lines, bytes - 1, true, "the limit is " + strconv.Itoa(bytes-1) + " bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			en.cfg.Limits.DiffMaxLines, en.cfg.Limits.DiffMaxBytes = tc.maxLines, tc.maxBytes
			_, page := web.page("/approvals/" + apID)
			if !strings.Contains(page, "Similar earlier approvals") || !strings.Contains(page, "Closest:") {
				t.Fatalf("no hint:\n%s", page)
			}
			if !tc.omitted {
				if !strings.Contains(page, `<pre class="diff"`) || strings.Contains(page, "too large for a diff") {
					t.Errorf("at the limit the diff is shown:\n%s", page)
				}
				return
			}
			for _, want := range []string{`id="similar-diff-omitted"`, "too large for a diff", tc.wantContains, "lines added", "Code hash of that approval", "Read the full code above"} {
				if !strings.Contains(page, want) {
					t.Errorf("approval page lacks %q", want)
				}
			}
			// No diff, not even a part: no pre, no changed line, no folded details.
			for _, bad := range []string{`<pre class="diff"`, `id="similar-diff"`, `class="ln add"`, `class="ln del"`} {
				if strings.Contains(page, bad) {
					t.Errorf("the page still has %q", bad)
				}
			}
			// The link to the earlier approval stays, and so does the full code.
			if first == "" {
				_, rest, _ := strings.Cut(page, `Closest: <a href="/runs/`)
				first, _, _ = strings.Cut(rest, `"`)
			}
			if first == "" || !strings.Contains(page, `href="/runs/`+first+`"`) || !strings.Contains(page, "deploying delta") {
				t.Errorf("link %q or full code missing", first)
			}
		})
	}
	// The hint blocks nothing: the run still waits for its decision.
	if r, _ := en.st.GetRun(t.Context(), runID); r.State != store.StatePendingApproval {
		t.Fatalf("state %s", r.State)
	}
}

func TestSimilarDiffOmittedInJSON(t *testing.T) {
	t.Parallel()
	en, alice, _, runID, _, lines, _ := similarDiffEnv(t)
	en.cfg.Limits.DiffMaxLines = lines - 1
	var got map[string]map[string]any
	if st := alice.do("GET", "/api/v1/runs/"+runID+"/similar", nil, &got); st != 200 || got["similar"] == nil {
		t.Fatalf("%d %v", st, got)
	}
	sim := got["similar"]
	if _, has := sim["diff"]; has {
		t.Errorf("diff is present: %v", sim["diff"])
	}
	if same, _ := sim["same"].(bool); same {
		t.Error("same is true")
	}
	sum, _ := sim["diff_summary"].(map[string]any)
	if sum == nil || sum["reason"] != "lines" || sum["limit"] != float64(lines-1) || sum["added"] == nil || sum["removed"] == nil || sum["old_code_hash"] == "" || sum["new_code_hash"] == "" {
		t.Errorf("diff_summary %v", sum)
	}
	if note, _ := sim["diff_note"].(string); !strings.Contains(note, "too large for a diff") {
		t.Errorf("diff_note %q", note)
	}
	// Backward compatible: the other fields are as before.
	for _, k := range []string{"count", "suggest", "best"} {
		if _, has := sim[k]; !has {
			t.Errorf("field %q is gone", k)
		}
	}

	// Under the limit the diff is back and there is no summary.
	en.cfg.Limits.DiffMaxLines = lines
	got = nil
	if st := alice.do("GET", "/api/v1/runs/"+runID+"/similar", nil, &got); st != 200 || got["similar"]["diff"] == nil || got["similar"]["diff_summary"] != nil {
		t.Errorf("at the limit: %d %v", st, got)
	}
}

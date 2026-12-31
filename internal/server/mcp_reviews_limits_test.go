package server

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/engine"
)

// The dry-run log of a review is what the dry run of the run wrote, with the
// secret values masked by the engine, not by the review code. This runs the
// dry run for real (a script, so it needs Landlock like the other tests that
// run scripts): the reviewer sees *** and never the value.
func TestMCPReviewDryRunLogHasNoSecretAfterARealDryRun(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	m := newMCPReviews(t)
	if st := m.en.session("alice").do("POST", "/api/v1/runs/"+m.runID+"/dry-run", nil, nil); st != 200 && st != 202 {
		t.Fatal(st)
	}
	m.en.e.Wait()
	run, err := m.en.st.GetRun(t.Context(), m.runID)
	if err != nil || run.DryRunState != "done" {
		t.Fatalf("dry run %q %v %q", run.DryRunState, err, run.DryRunResult)
	}

	detail, isErr, text := call(t, m.second, "approk_get_review", map[string]any{"review_id": m.reviewID})
	if isErr {
		t.Fatal(text)
	}
	log, _ := detail["dry_run_log"].(string)
	if !strings.Contains(log, "opening with ***") {
		t.Errorf("the plan of the dry run is not in the log, or not masked:\n%s", log)
	}
	if strings.Contains(text, secretPin) {
		t.Errorf("the secret is in the answer:\n%s", text)
	}
}

// The reviewer gets the last 300 lines of the dry-run log, and
// dry_run_log_truncated says whether older lines were left out.
func TestMCPReviewDryRunLogLimit(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)
	run, err := m.en.st.GetRun(t.Context(), m.runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		lines     int
		truncated bool
	}{{299, false}, {300, false}, {301, true}, {5000, true}} {
		t.Run(fmt.Sprint(c.lines, " lines"), func(t *testing.T) {
			var b strings.Builder
			for i := 1; i <= c.lines; i++ {
				fmt.Fprintf(&b, "plan line %d\n", i)
			}
			if err := os.WriteFile(filepath.Join(run.ArchivePath, "dryrun.log"), []byte(b.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			detail, isErr, text := call(t, m.second, "approk_get_review", map[string]any{"review_id": m.reviewID})
			if isErr {
				t.Fatal(text)
			}
			log, _ := detail["dry_run_log"].(string)
			kept := min(c.lines, 300)
			first := fmt.Sprintf("plan line %d\n", c.lines-kept+1)
			last := fmt.Sprintf("plan line %d\n", c.lines)
			if n := strings.Count(log, "\n"); n != kept || !strings.HasPrefix(log, first) || !strings.HasSuffix(log, last) {
				t.Errorf("%d lines in the log, want %d from %q to %q", n, kept, first, last)
			}
			if detail["dry_run_log_truncated"] != c.truncated {
				t.Errorf("dry_run_log_truncated = %v, want %v", detail["dry_run_log_truncated"], c.truncated)
			}
		})
	}
}

// The limit of a comment is in characters (runes), not bytes: 2000 letters
// with two or four bytes each are fine, one more is refused.
func TestMCPReviewCommentLimitCountsCharacters(t *testing.T) {
	t.Parallel()
	m := newMCPReviews(t)
	for _, c := range []struct {
		name, char string
	}{{"two bytes", "ä"}, {"three bytes", "€"}, {"four bytes", "😀"}} {
		t.Run(c.name, func(t *testing.T) {
			full := strings.Repeat(c.char, engine.MaxReviewComment)
			if len(full) <= engine.MaxReviewComment {
				t.Fatalf("%d bytes: not a multibyte comment", len(full))
			}
			if _, isErr, text := call(t, m.second, "approk_answer_review", m.answerArgs(map[string]any{"result": "failed", "comment": full})); isErr {
				t.Fatalf("%d characters, %d bytes: %s", engine.MaxReviewComment, len(full), text)
			}
			if v, _ := m.en.st.ReviewByID(t.Context(), m.reviewID); v.Comment != full {
				t.Errorf("the comment was changed: %d bytes, want %d", len(v.Comment), len(full))
			}
			if text := callErr(t, m.second, "approk_answer_review", m.answerArgs(map[string]any{"result": "failed", "comment": full + c.char})); !strings.Contains(text, "2000") {
				t.Errorf("one character too many: %s", text)
			}
			if v, _ := m.en.st.ReviewByID(t.Context(), m.reviewID); v.Comment != full {
				t.Errorf("a refused answer changed the comment")
			}
		})
	}
}

// The list is newest first and holds at most 100 reviews; a state filter is
// part of the query, so it finds an old review beyond the newest 100. The
// REST list is the same as before.
func TestMCPReviewListOrderLimitAndState(t *testing.T) {
	t.Parallel()
	const total = 105
	m := newMCPReviews(t)
	m.en.cfg.Limits.MaxPendingPerClient = total // 100 reviews need as many open runs of the client
	ids := []string{m.reviewID}                 // oldest first
	for i := 1; i < total; i++ {
		var rr runResponse
		if st := m.botREST.do("POST", "/api/v1/actions/vault/runs", map[string]any{"params": map[string]any{"who": fmt.Sprint("w", i), "pin": secretPin}, "reason": "test"}, &rr); st != 201 {
			t.Fatalf("run %d: %d", i, st)
		}
		var made reviewResp
		if st := m.en.session("alice").do("POST", "/api/v1/runs/"+rr.RunID+"/reviews", map[string]any{"reviewer": "second"}, &made); st != 201 {
			t.Fatalf("review %d: %d", i, st)
		}
		ids = append(ids, made.Review.ID)
	}
	ids100 := func(out map[string]any) []string {
		var got []string
		list, _ := out["reviews"].([]any)
		for _, it := range list {
			got = append(got, it.(map[string]any)["id"].(string))
		}
		return got
	}
	newest := make([]string, 0, 100) // the newest 100, newest first
	for i := total - 1; i >= total-100; i-- {
		newest = append(newest, ids[i])
	}

	for name, args := range map[string]map[string]any{"open": {}, "all": {"all": true}, "state requested": {"state": "requested"}} {
		out, isErr, text := call(t, m.second, "approk_list_reviews", args)
		if isErr {
			t.Fatal(text)
		}
		if got := ids100(out); !reflect.DeepEqual(got, newest) {
			t.Errorf("%s: %d reviews, want the newest 100, newest first (first %v, last %v)", name, len(got), got[:min(len(got), 1)], got[max(len(got)-1, 0):])
		}
	}

	// REST has no state filter and the same list as before.
	var rest map[string]any
	if st := m.secondREST.do("GET", "/api/v1/reviews?all=true", nil, &rest); st != 200 || !reflect.DeepEqual(ids100(rest), newest) {
		t.Errorf("GET /reviews?all=true: %d, %d reviews", st, len(ids100(rest)))
	}

	// The oldest review is beyond the limit of 100. With its state the filter
	// still finds it.
	if _, isErr, text := call(t, m.second, "approk_answer_review", m.answerArgs(map[string]any{"result": "failed", "comment": "old"})); isErr {
		t.Fatal(text)
	}
	out, _, _ := call(t, m.second, "approk_list_reviews", map[string]any{"state": "failed"})
	if got := ids100(out); !reflect.DeepEqual(got, []string{m.reviewID}) {
		t.Errorf("state failed: %v, want only the oldest review %s", got, m.reviewID)
	}
	out, _, _ = call(t, m.second, "approk_list_reviews", map[string]any{"state": "ok"})
	if got := ids100(out); len(got) != 0 {
		t.Errorf("state ok: %v", got)
	}
	out, _, _ = call(t, m.second, "approk_list_reviews", map[string]any{"all": true})
	if got := ids100(out); !reflect.DeepEqual(got, newest) {
		t.Errorf("all: the list changed after an answer to the oldest review")
	}
	// Open: still the newest 100.
	out, _, _ = call(t, m.second, "approk_list_reviews", nil)
	if got := ids100(out); len(got) != 100 || got[0] != ids[total-1] || got[99] != ids[total-100] {
		t.Errorf("open: %d reviews", len(got))
	}
}

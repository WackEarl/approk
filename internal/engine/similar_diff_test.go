package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/similar"
	"github.com/WackEarl/approk/internal/store"
)

// diffLimits sets limits.diff_max_lines and limits.diff_max_bytes the way
// config.Parse would have (the tests may use values below its minimum).
func diffLimits(lines, bytes int) func(*config.Config) {
	return func(c *config.Config) { c.Limits.DiffMaxLines, c.Limits.DiffMaxBytes = lines, bytes }
}

// similarFixture approves one script and returns the environment, the
// earlier run and a new ad-hoc run whose literals all differ.
func similarFixture(t *testing.T, tweak func(*config.Config)) (en *env, first, r *store.Run) {
	t.Helper()
	en = newEnv(t, tweak)
	first = en.approved(bot, scriptOf(1, "a"))
	r = en.adhoc(bot, scriptOf(7, "b"))
	return en, first, r
}

// The size of the diff of the fixture, counted by the same functions as the
// code, so that the limits of the tests sit exactly on it.
func fixtureDiffSize(t *testing.T) (lines, bytes, added, removed int) {
	t.Helper()
	en, _, r := similarFixture(t, nil)
	s := en.similarTo(r)
	if s == nil || len(s.Diff) == 0 || s.DiffSummary != nil {
		t.Fatalf("default limits: %+v", s)
	}
	lines, bytes = similar.Measure(s.Diff)
	added, removed = similar.Changes(s.Diff)
	return lines, bytes, added, removed
}

func TestSimilarDiffOmittedWithSummary(t *testing.T) {
	lines, bytes, added, removed := fixtureDiffSize(t)
	for _, tc := range []struct {
		name         string
		maxLines     int
		maxBytes     int
		reason       string
		limit        int
		omittedWhere bool
	}{
		{"lines at the limit: shown", lines, bytes, "", 0, false},
		{"lines limit minus one: omitted", lines - 1, bytes, similar.OmitLines, lines - 1, true},
		{"bytes limit minus one: omitted", lines, bytes - 1, similar.OmitBytes, bytes - 1, true},
		{"limit 1: omitted", 1, 1, similar.OmitLines, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			en, first, r := similarFixture(t, diffLimits(tc.maxLines, tc.maxBytes))
			s := en.similarTo(r)
			if s == nil || s.Best == nil || s.Best.RunID != first.ID {
				t.Fatalf("hint %+v", s)
			}
			if !tc.omittedWhere {
				if len(s.Diff) == 0 || s.DiffSummary != nil || s.DiffNote != "" {
					t.Fatalf("at the limit the diff is shown: %+v", s)
				}
				return
			}
			// Omitted means no line of a diff at all, never a part.
			if len(s.Diff) != 0 || s.Same || s.DiffNote == "" || s.DiffSummary == nil {
				t.Fatalf("omitted: %+v", s)
			}
			sum := s.DiffSummary
			if sum.Reason != tc.reason || sum.Limit != tc.limit || sum.DiffLines != lines || sum.DiffBytes != bytes {
				t.Errorf("summary %+v, want reason %s limit %d (%d lines, %d bytes)", sum, tc.reason, tc.limit, lines, bytes)
			}
			if sum.Added == nil || sum.Removed == nil || *sum.Added != added || *sum.Removed != removed {
				t.Errorf("added/removed %v/%v, want %d/%d", sum.Added, sum.Removed, added, removed)
			}
			if sum.OldCodeHash != first.CodeHash || sum.NewCodeHash != r.CodeHash || first.CodeHash == r.CodeHash {
				t.Errorf("hashes %s %s, runs %s %s", sum.OldCodeHash, sum.NewCodeHash, first.CodeHash, r.CodeHash)
			}
			oa, _ := LoadArchivedAction(first)
			na, _ := LoadArchivedAction(r)
			oldDoc, newDoc := similar.Document(oa), similar.Document(na)
			if sum.OldLines != len(oldDoc) || sum.NewLines != len(newDoc) || sum.OldBytes != len(strings.Join(oldDoc, "\n"))+1 || sum.NewBytes != len(strings.Join(newDoc, "\n"))+1 {
				t.Errorf("sizes %+v", sum)
			}
		})
	}
}

// Too many differing lines to compute: no diff, a summary without
// added/removed.
func TestSimilarDiffOmittedCells(t *testing.T) {
	big := func(word string) string {
		var b strings.Builder
		for i := range 2100 {
			fmt.Fprintf(&b, "echo \"%s %d\"\n", word, i)
		}
		return b.String()
	}
	en := newEnv(t, func(c *config.Config) {
		c.Limits.Parts.SoftLimitChars, c.Limits.Parts.HardLimitChars = 100_000, 100_000
	})
	first := en.approved(bot, big("old"))
	r := en.adhoc(bot, big("new"))
	s := en.similarTo(r)
	if s == nil || s.Best == nil || s.Best.RunID != first.ID {
		t.Fatalf("hint %+v", s)
	}
	if len(s.Diff) != 0 || s.Same || s.DiffSummary == nil || s.DiffNote == "" {
		t.Fatalf("cells: %+v", s)
	}
	sum := s.DiffSummary
	if sum.Reason != similar.OmitCells || sum.Added != nil || sum.Removed != nil || sum.Limit != 0 || sum.OldLines < 2100 || sum.NewLines < 2100 ||
		sum.OldCodeHash != first.CodeHash || sum.NewCodeHash != r.CodeHash {
		t.Errorf("summary %+v", sum)
	}
}

// The limit only bounds the display: code hash, params hash and binding of
// the run, the approval and its outcome do not depend on it, and viewing the
// hint writes no audit entry.
func TestSimilarDiffLimitDoesNotTouchApproval(t *testing.T) {
	type snapshot struct {
		codeHash, paramsHash, state string
	}
	probe := func(tweak func(*config.Config)) (snapshot, *Similar) {
		en, _, r := similarFixture(t, tweak)
		ctx := t.Context()
		count := func() int {
			es, err := en.st.SearchAudit(ctx, store.AuditFilter{Limit: 1000})
			if err != nil {
				t.Fatal(err)
			}
			return len(es)
		}
		before := count()
		s := en.similarTo(r) // the hint, as the page and the API ask for it
		en.similarTo(r)
		if after := count(); after != before {
			t.Errorf("viewing the hint wrote %d audit entries", after-before)
		}
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatalf("approve: %v", err)
		}
		done := en.wait(r.ID)
		ap, err := en.st.ApprovalByRun(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		// The run checks code hash and binding hash against the approval
		// before every part: it ended as succeeded, so both held.
		if ap.BindingHash == "" || ap.BindingHash != done.BindingHash {
			t.Errorf("binding of the approval %q, of the run %q", ap.BindingHash, done.BindingHash)
		}
		return snapshot{done.CodeHash, done.ParamsHash, done.State}, s
	}
	limited, ls := probe(diffLimits(1, 1))
	standard, ds := probe(nil)
	if ls == nil || ls.DiffSummary == nil || len(ls.Diff) != 0 || ds == nil || ds.DiffSummary != nil || len(ds.Diff) == 0 {
		t.Fatalf("limited %+v, default %+v", ls, ds)
	}
	if limited != standard || limited.codeHash == "" || limited.state != "succeeded" {
		t.Fatalf("limit 1: %+v, default: %+v", limited, standard)
	}
}

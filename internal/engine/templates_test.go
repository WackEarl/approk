package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/similar"
	"github.com/WackEarl/approk/internal/store"
)

var otherBot = Requester{ClientID: "c2", Actor: "client:other"}

// script is a script of ten lines; n and word only change literals.
func scriptOf(n int, word string) string {
	return "set -e\necho \"deploying " + word + "\"\ndocker pull img:" + string(rune('0'+n)) + "\ndocker stop web\ndocker rm web\n" +
		"docker run -d --name web img\nsleep " + string(rune('0'+n)) + "\ncurl -fsS localhost/health\ndocker image prune -f\nlogger done\n"
}

func (en *env) adhoc(req Requester, code string) *store.Run {
	en.t.Helper()
	return en.adhocAs(req, "deploy", code)
}

// adhocAs is adhoc with a title: a client has one open request per title.
func (en *env) adhocAs(req Requester, title, code string) *store.Run {
	en.t.Helper()
	sub := &action.Submission{Title: title, Reason: "r", Parts: []action.Part{part("a", action.Safe, code)}}
	c, err := en.e.SubmitAdhoc(context.Background(), req, sub)
	if err != nil {
		en.t.Fatal(err)
	}
	return c.Run
}

// approved submits an ad-hoc script and approves it.
func (en *env) approved(req Requester, code string) *store.Run {
	en.t.Helper()
	return en.approvedAs(req, "deploy", code)
}

// approvedAs is approved with a title.
func (en *env) approvedAs(req Requester, title, code string) *store.Run {
	en.t.Helper()
	r := en.adhocAs(req, title, code)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		en.t.Fatal(err)
	}
	return en.wait(r.ID)
}

func (en *env) similarTo(r *store.Run) *Similar {
	en.t.Helper()
	a, err := LoadArchivedAction(r)
	if err != nil {
		en.t.Fatal(err)
	}
	s, err := en.e.SimilarApprovals(context.Background(), r, a)
	if err != nil {
		en.t.Fatal(err)
	}
	return s
}

func TestFingerprintOnlyForApprovedAdhocRuns(t *testing.T) {
	en := newEnv(t, nil)
	ctx := t.Context()
	pending := en.adhoc(bot, scriptOf(1, "a"))
	denied := en.adhocAs(bot, "deploy (denied)", scriptOf(2, "b"))
	ap, _ := en.st.ApprovalByRun(ctx, denied.ID)
	if err := en.e.Deny(ctx, ap.ID, approver, "no"); err != nil {
		t.Fatal(err)
	}
	ok := en.approvedAs(bot, "deploy (approved)", scriptOf(3, "c"))
	en.addAction(action.Action{ID: "fixed", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	fx := en.request("fixed", nil)
	en.approve(fx.ID, ApprovalInput{})
	en.wait(fx.ID)

	for _, tc := range []struct {
		name string
		run  *store.Run
		want bool
	}{{"pending", pending, false}, {"denied", denied, false}, {"approved ad-hoc", ok, true}, {"approved fixed", fx, false}} {
		got, err := en.st.HasFingerprint(ctx, tc.run.ID)
		if err != nil || got != tc.want {
			t.Errorf("%s: fingerprint %v (%v), want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestSimilarApprovalsCountAndDiff(t *testing.T) {
	en := newEnv(t, nil) // min_similar 3, max_distance 8
	for i, w := range []string{"alpha", "beta", "gamma"} {
		en.approved(bot, scriptOf(i+1, w))
	}
	// A script that differs in literals only: identical after normalising.
	r := en.adhoc(bot, scriptOf(7, "delta"))
	s := en.similarTo(r)
	if s == nil || s.Count != 3 || !s.Suggest || s.Best == nil || s.Best.Distance != 0 {
		t.Fatalf("hint %+v", s)
	}
	if s.Best.Identical {
		t.Fatal("the code differs byte for byte, it is not identical")
	}
	// The diff is exact: it shows the changed literals, not the normalised lines.
	var removed, added []string
	for _, l := range s.Diff {
		switch l.Op {
		case similar.OpRemove:
			removed = append(removed, l.Text)
		case similar.OpAdded:
			added = append(added, l.Text)
		}
	}
	if !slices.Contains(added, `echo "deploying delta"`) || !slices.Contains(added, "sleep 7") || len(removed) == 0 {
		t.Fatalf("diff added %q removed %q", added, removed)
	}
	// The newest of the equally close ones is the best.
	if s.Best.Title != "deploy" {
		t.Fatalf("best %+v", s.Best)
	}

	// Two earlier approvals are below min_similar: a diff, but no suggestion.
	en2 := newEnv(t, nil)
	en2.approved(bot, scriptOf(1, "a"))
	en2.approved(bot, scriptOf(2, "b"))
	if s := en2.similarTo(en2.adhoc(bot, scriptOf(5, "c"))); s == nil || s.Count != 2 || s.Suggest || len(s.Diff) == 0 {
		t.Fatalf("two approvals: %+v", s)
	}
}

func TestSimilarApprovalsIdenticalCode(t *testing.T) {
	en := newEnv(t, nil)
	first := en.approved(bot, scriptOf(1, "a"))
	r := en.adhoc(bot, scriptOf(1, "a"))
	s := en.similarTo(r)
	if s == nil || s.Best == nil || s.Best.RunID != first.ID || !s.Best.Identical || !s.Same || len(s.Diff) != 0 {
		t.Fatalf("identical code: %+v", s)
	}
}

func TestSimilarApprovalsOnlyComparableRuns(t *testing.T) {
	en := newEnv(t, nil)
	en.approved(bot, scriptOf(1, "a"))
	// Another client never sees what bot got approved.
	if s := en.similarTo(en.adhoc(otherBot, scriptOf(1, "a"))); s != nil {
		t.Fatalf("hint across clients: %+v", s)
	}
	// A very different script of the same client: no hint.
	if s := en.similarTo(en.adhoc(bot, "rm -rf /srv/data\ntar cf /b/x.tar /srv\nscp /b/x.tar host:/\nshutdown -r now\n")); s != nil {
		t.Fatalf("hint for a different script: %+v", s)
	}
	// Other executors or languages are another group, even with the same
	// SimHash: no hint.
	en = newEnv(t, nil)
	prev := en.approved(bot, scriptOf(2, "b"))
	r := en.adhoc(bot, scriptOf(1, "a"))
	if s := en.similarTo(r); s == nil || s.Count != 1 {
		t.Fatalf("same group: %+v", s) // the control: it is a hint in the same group
	}
	a, _ := LoadArchivedAction(r)
	h, _ := similar.SimHash(a)
	for i, g := range [][2]string{{"other", "bash"}, {"fake", "python"}} {
		if _, err := en.st.PurgeFingerprints(t.Context(), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		f := &store.Fingerprint{RunID: prev.ID, Requester: "client:c1", Executors: g[0], Languages: g[1],
			SimHash: similar.Hex(h), CodeHash: prev.CodeHash, ApprovedAt: time.Now()}
		if err := en.st.SaveFingerprint(t.Context(), f); err != nil {
			t.Fatal(err)
		}
		if s := en.similarTo(r); s != nil {
			t.Fatalf("case %d: hint across groups: %+v", i, s)
		}
	}
}

func TestSimilarApprovalsOff(t *testing.T) {
	off := false
	en := newEnv(t, func(c *config.Config) { c.Templates.Hints = &off })
	r := en.approved(bot, scriptOf(1, "a"))
	if has, _ := en.st.HasFingerprint(t.Context(), r.ID); has {
		t.Fatal("fingerprint recorded with templates.hints: false")
	}
	if s := en.similarTo(en.adhoc(bot, scriptOf(1, "a"))); s != nil {
		t.Fatalf("hint with templates.hints: false: %+v", s)
	}
}

// The hint changes nothing about the approval: a run that resembles three
// approved ones still waits, and nothing runs until a person approves it.
func TestSimilarRunStillNeedsItsOwnApproval(t *testing.T) {
	en := newEnv(t, nil)
	for i := range 3 {
		en.approved(bot, scriptOf(i+1, "x"))
	}
	calls := len(en.fake.Calls())
	r := en.adhoc(bot, scriptOf(1, "x")) // byte-identical to an approved one
	time.Sleep(50 * time.Millisecond)
	got, _ := en.st.GetRun(t.Context(), r.ID)
	if got.State != store.StatePendingApproval || got.BindingHash != "" || len(en.fake.Calls()) != calls {
		t.Fatalf("a similar run must wait for its approval: %s %q, calls %d -> %d", got.State, got.BindingHash, calls, len(en.fake.Calls()))
	}
	if s := en.similarTo(got); s == nil || !s.Suggest {
		t.Fatalf("hint %+v", s)
	}
	// Only a person with the right can approve.
	ap, _ := en.st.ApprovalByRun(t.Context(), r.ID)
	if err := en.e.Approve(t.Context(), ap.ID, viewer, ApprovalInput{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
}

func TestSimilarApprovalsArchiveGone(t *testing.T) {
	en := newEnv(t, nil)
	first := en.approved(bot, scriptOf(1, "a"))
	if err := os.RemoveAll(first.ArchivePath); err != nil {
		t.Fatal(err)
	}
	s := en.similarTo(en.adhoc(bot, scriptOf(2, "b")))
	if s == nil || s.Count != 1 || s.Best == nil || len(s.Diff) != 0 || !strings.Contains(s.DiffNote, "archive") {
		t.Fatalf("archive gone: %+v", s)
	}
}

func TestSimilarApprovalsArchiveTampered(t *testing.T) {
	en := newEnv(t, nil)
	first := en.approved(bot, scriptOf(1, "a"))
	p := first.ArchivePath + "/action.json"
	b, _ := os.ReadFile(p)
	os.Chmod(p, 0o600)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "docker stop web", "docker stop db", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	s := en.similarTo(en.adhoc(bot, scriptOf(2, "b")))
	if s == nil || len(s.Diff) != 0 || !strings.Contains(s.DiffNote, "code hash") {
		t.Fatalf("a changed archive must not be diffed: %+v", s)
	}
}

func TestFingerprintBackfillAndRetention(t *testing.T) {
	en := newEnv(t, nil)
	r := en.approved(bot, scriptOf(1, "a"))
	ctx := t.Context()
	// Runs approved before the feature existed get their fingerprint later.
	if n, err := en.st.PurgeFingerprints(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("purge %d %v", n, err)
	}
	if has, _ := en.st.HasFingerprint(ctx, r.ID); has {
		t.Fatal("still there")
	}
	en.e.Janitor(ctx)
	if has, _ := en.st.HasFingerprint(ctx, r.ID); !has {
		t.Fatal("the janitor did not catch up")
	}
	fp, err := en.st.FingerprintCandidates(ctx, "client:c1", "fake", "bash", "none", 10)
	if err != nil || len(fp) != 1 || fp[0].CodeHash != r.CodeHash {
		t.Fatalf("%+v %v", fp, err)
	}
	// An old run is not caught up: the archive may be gone.
	if _, err := en.st.PurgeFingerprints(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	en.cfg.Retention.Archive = action.Duration(time.Nanosecond)
	time.Sleep(5 * time.Millisecond)
	en.e.backfillFingerprints(ctx)
	if has, _ := en.st.HasFingerprint(ctx, r.ID); has {
		t.Fatal("a run approved before the retention window was fingerprinted")
	}
}

// A run whose archive is gone (or does not match) gets a marker once: the
// janitor does not try it again, so such runs cannot keep the older ones from
// being caught up. The marker is never a candidate for a hint.
func TestFingerprintBackfillMarksUnreadableRuns(t *testing.T) {
	en := newEnv(t, nil)
	ctx := t.Context()
	good := en.approved(bot, scriptOf(1, "a"))
	gone := en.approved(bot, scriptOf(2, "b"))
	bad := en.approved(bot, scriptOf(3, "c"))
	if _, err := en.st.PurgeFingerprints(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone.ArchivePath); err != nil {
		t.Fatal(err)
	}
	p := bad.ArchivePath + "/action.json"
	b, _ := os.ReadFile(p)
	os.Chmod(p, 0o600)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "docker stop web", "docker stop db", 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	en.e.backfillFingerprints(ctx)
	for _, r := range []*store.Run{good, gone, bad} {
		if has, _ := en.st.HasFingerprint(ctx, r.ID); !has {
			t.Fatalf("run %s has neither a fingerprint nor a marker", r.ID)
		}
	}
	// Nothing is left for the next pass.
	left, err := en.st.UnfingerprintedAdhocRuns(ctx, time.Now().Add(-time.Hour), backfillLimit)
	if err != nil || len(left) != 0 {
		t.Fatalf("still to try: %d %v", len(left), err)
	}
	// Only the readable run can be a candidate.
	cands, err := en.st.FingerprintCandidates(ctx, "client:c1", "fake", "bash", "none", 10)
	if err != nil || len(cands) != 1 || cands[0].RunID != good.ID || cands[0].SimHash == "" {
		t.Fatalf("candidates %+v %v", cands, err)
	}
	if s := en.similarTo(en.adhoc(bot, scriptOf(4, "d"))); s == nil || s.Count != 1 || s.Best.RunID != good.ID {
		t.Fatalf("hint %+v", s)
	}
}

// An archive that cannot be read for now (permissions) is no reason to give up
// on a run: no marker, so the next pass tries it again.
func TestFingerprintBackfillRetriesUnreadableArchive(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	en := newEnv(t, nil)
	ctx := t.Context()
	r := en.approved(bot, scriptOf(1, "a"))
	if _, err := en.st.PurgeFingerprints(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	p := r.ArchivePath + "/action.json"
	if err := os.Chmod(p, 0o000); err != nil {
		t.Fatal(err)
	}
	en.e.backfillFingerprints(ctx)
	if has, _ := en.st.HasFingerprint(ctx, r.ID); has {
		t.Fatal("a run with an archive that cannot be read got a marker")
	}
	left, err := en.st.UnfingerprintedAdhocRuns(ctx, time.Now().Add(-time.Hour), backfillLimit)
	if err != nil || len(left) != 1 {
		t.Fatalf("not left for the next pass: %d %v", len(left), err)
	}
	if err := os.Chmod(p, 0o400); err != nil {
		t.Fatal(err)
	}
	en.e.backfillFingerprints(ctx)
	cands, err := en.st.FingerprintCandidates(ctx, "client:c1", "fake", "bash", "none", 10)
	if err != nil || len(cands) != 1 || cands[0].RunID != r.ID || cands[0].SimHash == "" {
		t.Fatalf("the next pass did not fingerprint it: %+v %v", cands, err)
	}
}

// Targets, time limit and dry run are in the document the diff compares: the
// hint does not show "the same" for a script that moved to another target.
func TestSimilarDiffShowsPartSettings(t *testing.T) {
	en := newEnv(t, nil)
	first := en.approved(bot, scriptOf(1, "a"))
	r := en.adhoc(bot, scriptOf(1, "a"))
	a, err := LoadArchivedAction(r)
	if err != nil {
		t.Fatal(err)
	}
	a.Parts[0].Targets = []string{"prod"}
	a.Parts[0].Timeout = action.Duration(time.Hour)
	a.Parts[0].DryRun = new(true)
	s, err := en.e.SimilarApprovals(t.Context(), r, a)
	if err != nil || s == nil || s.Best == nil || s.Best.RunID != first.ID || s.Same || len(s.Diff) == 0 {
		t.Fatalf("hint %+v %v", s, err)
	}
	var lines []string
	for _, l := range s.Diff {
		if l.Op == similar.OpAdded {
			lines = append(lines, l.Text)
		}
	}
	added := strings.Join(lines, "\n")
	for _, want := range []string{"targets prod", "timeout 1h0m0s", "dry run true"} {
		if !strings.Contains(added, want) {
			t.Errorf("diff lacks %q:\n%s", want, added)
		}
	}
}

func TestSaveRunAsAction(t *testing.T) {
	en := newEnv(t, nil)
	ctx := t.Context()
	r := en.approved(bot, scriptOf(1, "a"))
	in := TemplateInput{ID: "deploy-web", Title: "Deploy web", Description: "from an ad-hoc run"}

	if _, _, err := en.e.SaveRunAsAction(ctx, viewer, r.ID, in); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if _, _, err := en.e.SaveRunAsAction(ctx, nil, r.ID, in); !errors.Is(err, ErrForbidden) {
		t.Fatalf("nobody: %v", err)
	}
	if _, _, err := en.e.SaveRunAsAction(ctx, approver, "nope", in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown run: %v", err)
	}
	v, deduped, err := en.e.SaveRunAsAction(ctx, approver, r.ID, in)
	if err != nil || deduped {
		t.Fatalf("save: %v %v", err, deduped)
	}
	// What is stored is exactly the code that was approved for the run.
	if v.State != store.VersionPending || v.ActionID != "deploy-web" || v.CodeHash != r.CodeHash || v.ClientID != "" || v.VersionNo != 1 {
		t.Fatalf("version %+v", v)
	}
	a, err := SubmissionAction(v)
	if err != nil {
		t.Fatal(err)
	}
	orig, _ := LoadArchivedAction(r)
	if a.Kind != action.KindFixed || a.Approval != action.ApprovalRequired || a.Title != "Deploy web" || a.Description != "from an ad-hoc run" ||
		len(a.Parts) != 1 || a.Parts[0].Code != orig.Parts[0].Code || action.CodeHash(a) != r.CodeHash {
		t.Fatalf("definition %+v", a)
	}
	o, err := en.st.OriginOfVersion(ctx, v.ID)
	if err != nil || o.RunID != r.ID || o.CreatedBy != "user:alice" {
		t.Fatalf("origin %+v %v", o, err)
	}
	if ev := en.auditEvents(r.ID); !slices.Contains(ev, "template_saved") {
		t.Errorf("audit of the run %v", ev)
	}
	// Nothing is active, nothing can be started, before a person reviews it.
	if _, err := en.e.RequestFixed(ctx, bot, "deploy-web", nil, "", "", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a pending template is startable: %v", err)
	}
	// The same request again is the same open review.
	if again, dedup, err := en.e.SaveRunAsAction(ctx, approver, r.ID, in); err != nil || !dedup || again.ID != v.ID {
		t.Fatalf("again: %v %v", err, dedup)
	}
	// The review is a normal storage review: approve it, then every run of the
	// template needs its own approval and is bound to the reviewed code.
	if err := en.e.ApproveSubmission(ctx, v.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	run := en.request("deploy-web", nil)
	if run.State != store.StatePendingApproval || run.CodeHash != r.CodeHash {
		t.Fatalf("run of the template %s %s", run.State, run.CodeHash)
	}
	// The pin of the saved version holds for a template like for any saved action.
	if err := en.st.TamperDefinitionForTest(ctx, v.ID, strings.Replace(v.Definition, "docker stop web", "docker stop db", 1)); err != nil {
		t.Fatal(err)
	}
	en.approve(run.ID, ApprovalInput{})
	if got := en.wait(run.ID); got.State != store.StateHalted {
		t.Fatalf("a tampered template ran: %s", got.State)
	}
}

func TestSaveRunAsActionRefusals(t *testing.T) {
	en := newEnv(t, nil)
	ctx := t.Context()
	in := TemplateInput{ID: "tpl"}

	pending := en.adhoc(bot, scriptOf(1, "a"))
	if _, _, err := en.e.SaveRunAsAction(ctx, approver, pending.ID, in); !errors.Is(err, ErrConflict) {
		t.Fatalf("a run that waits for approval: %v", err)
	}
	denied := en.adhocAs(bot, "deploy (denied)", scriptOf(2, "b"))
	ap, _ := en.st.ApprovalByRun(ctx, denied.ID)
	en.e.Deny(ctx, ap.ID, approver, "no")
	if _, _, err := en.e.SaveRunAsAction(ctx, approver, denied.ID, in); !errors.Is(err, ErrConflict) {
		t.Fatalf("a denied run: %v", err)
	}
	en.addAction(action.Action{ID: "fixed", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	fx := en.request("fixed", nil)
	en.approve(fx.ID, ApprovalInput{})
	en.wait(fx.ID)
	if _, _, err := en.e.SaveRunAsAction(ctx, approver, fx.ID, in); !errors.Is(err, ErrConflict) {
		t.Fatalf("a fixed run: %v", err)
	}

	ok := en.approvedAs(bot, "deploy (approved)", scriptOf(3, "c"))
	// Taken IDs: a YAML action, a saved action; and an ID that is no slug.
	if _, _, err := en.e.SaveRunAsAction(ctx, approver, ok.ID, TemplateInput{ID: "fixed"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("YAML id: %v", err)
	}
	sv, _, err := en.e.SubmitAction(ctx, bot, def(t, "saved-one", "echo v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(ctx, sv.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := en.e.SaveRunAsAction(ctx, approver, ok.ID, TemplateInput{ID: "saved-one"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("saved id: %v", err)
	}
	for _, bad := range []string{"", "Has Space", "UPPER", "../x", strings.Repeat("a", 80)} {
		_, _, err := en.e.SaveRunAsAction(ctx, approver, ok.ID, TemplateInput{ID: bad})
		if _, ok := errors.AsType[*action.ValidationError](err); !ok {
			t.Errorf("id %q: %v", bad, err)
		}
	}
	// A tampered archive is refused: the template is made from the approved code only.
	p := ok.ArchivePath + "/action.json"
	b, _ := os.ReadFile(p)
	os.Chmod(p, 0o600)
	os.WriteFile(p, []byte(strings.Replace(string(b), "docker stop web", "docker stop db", 1)), 0o600)
	if _, _, err := en.e.SaveRunAsAction(ctx, approver, ok.ID, TemplateInput{ID: "tpl2"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("tampered archive: %v", err)
	}
	if _, err := en.st.PendingSavedVersion(ctx, "tpl2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a refused template left a review: %v", err)
	}
}

// Without a description of its own the template gets the reason of the run
// (an ad-hoc script has no description), and the title of the run.
func TestSaveRunAsActionDefaults(t *testing.T) {
	en := newEnv(t, nil)
	ctx := t.Context()
	r := en.approved(bot, scriptOf(1, "a"))
	v, _, err := en.e.SaveRunAsAction(ctx, approver, r.ID, TemplateInput{ID: "deploy-web"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := SubmissionAction(v)
	if err != nil {
		t.Fatal(err)
	}
	if a.Title != r.Title || a.Description != r.Reason || r.Reason == "" {
		t.Fatalf("title %q description %q, run %q / %q", a.Title, a.Description, r.Title, r.Reason)
	}
	// What the person typed wins.
	v, _, err = en.e.SaveRunAsAction(ctx, approver, r.ID, TemplateInput{ID: "deploy-web2", Description: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	if a, _ = SubmissionAction(v); a.Description != "mine" {
		t.Fatalf("description %q", a.Description)
	}
}

// changedLines is Changed as text.
func changedLines(s *Similar) string {
	if s == nil {
		return "no hint"
	}
	c := s.Changed()
	if c == nil {
		return "not compared"
	}
	return fmt.Sprintf("+%d -%d", c.Added, c.Removed)
}

// The number of differing lines comes from the diff, also from one that is too
// long to show, and is unknown when there was none.
func TestSimilarChangedLines(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tweak func(*config.Config)
	}{{"shown", nil}, {"too many lines", diffLimits(1, 100_000)}, {"too many bytes", diffLimits(100_000, 1)}} {
		en, _, r := similarFixture(t, tc.tweak) // echo, docker pull and sleep differ
		s := en.similarTo(r)
		if got := changedLines(s); got != "+3 -3" || (s.DiffSummary != nil) != (tc.tweak != nil) {
			t.Errorf("%s: %s, %+v", tc.name, got, s)
		}
	}

	en := newEnv(t, nil)
	first := en.approved(bot, scriptOf(1, "a"))
	r := en.adhoc(bot, scriptOf(1, "a"))
	if s := en.similarTo(r); changedLines(s) != "+0 -0" || !s.Same {
		t.Errorf("same: %s", changedLines(s))
	}
	// The same code for another target: the code hash cannot tell, the diff can.
	a, err := LoadArchivedAction(r)
	if err != nil {
		t.Fatal(err)
	}
	a.Parts[0].Targets = []string{"prod"}
	s, err := en.e.SimilarApprovals(t.Context(), r, a)
	if err != nil || s == nil || !s.Best.Identical || s.Same || changedLines(s) != "+1 -1" {
		t.Errorf("other target: %s, %+v %v", changedLines(s), s, err)
	}
	if err := os.RemoveAll(first.ArchivePath); err != nil {
		t.Fatal(err)
	}
	if s := en.similarTo(r); changedLines(s) != "not compared" {
		t.Errorf("archive gone: %s", changedLines(s))
	}
	if s := (&Similar{DiffSummary: &DiffSummary{Reason: similar.OmitCells}}); changedLines(s) != "not compared" {
		t.Errorf("cells: %s", changedLines(s))
	}
}

// The numbers of the inbox are those of the approval page, without reading
// the archives of the earlier runs.
func TestSimilarCountsMatchTheHint(t *testing.T) {
	en := newEnv(t, nil)
	ctx := t.Context()
	other := "tar cf /b/x.tar /srv\nscp /b/x.tar host:/\nrm -rf /srv/data\nshutdown -r now\n"
	var earlier []*store.Run
	for i := range 3 {
		earlier = append(earlier, en.approved(bot, scriptOf(i+1, "a")))
	}
	earlier = append(earlier, en.approved(bot, other), en.approved(otherBot, scriptOf(1, "a")))
	en.addAction(action.Action{ID: "fixed", Title: "t", Parts: []action.Part{part("a", action.Safe, scriptOf(1, "a"))}})

	want := map[string]int{}
	var ids []string
	for _, tc := range []struct {
		req         Requester
		title, code string
		count       int
	}{
		{bot, "one", scriptOf(5, "b"), 3},
		{bot, "two", scriptOf(1, "a"), 3},
		{bot, "three", other, 1},
		{bot, "four", "useradd backup\npasswd -l backup\nchage -E 0 backup\nid backup\n", 0},
		{otherBot, "five", scriptOf(6, "c"), 1},
		{otherBot, "six", other, 0},
	} {
		r := en.adhocAs(tc.req, tc.title, tc.code)
		ids = append(ids, r.ID)
		n := 0
		if s := en.similarTo(r); s != nil {
			n = s.Count
		}
		if n != tc.count {
			t.Errorf("%s: the hint counts %d, want %d", tc.title, n, tc.count)
		}
		if n > 0 {
			want[r.ID] = n
		}
	}
	// A fixed action has no hint. An approved run is not similar to itself.
	ids = append(ids, en.request("fixed", nil).ID, earlier[0].ID)
	want[earlier[0].ID] = 2
	for _, r := range earlier[1:] {
		if err := os.RemoveAll(r.ArchivePath); err != nil {
			t.Fatal(err)
		}
	}
	got, err := en.e.SimilarCounts(ctx, ids)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("counts %v (%v), want %v", got, err, want)
	}

	// One run that cannot be read does not take the others with it.
	r, err := en.st.GetRun(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(r.ArchivePath); err != nil {
		t.Fatal(err)
	}
	delete(want, ids[0])
	got, err = en.e.SimilarCounts(ctx, ids)
	if err == nil || !strings.Contains(err.Error(), ids[0]) || !maps.Equal(got, want) {
		t.Fatalf("one archive gone: %v (%v), want %v", got, err, want)
	}

	off := false
	en.cfg.Templates.Hints = &off
	if got, err := en.e.SimilarCounts(ctx, ids); err != nil || len(got) != 0 {
		t.Fatalf("hints off: %v %v", got, err)
	}
}

// A revert of an ad-hoc run has no hint.
func TestSimilarCountsNotForReverts(t *testing.T) {
	en := newEnv(t, nil)
	r := en.approved(bot, scriptOf(1, "a"))
	pending := en.adhoc(bot, scriptOf(1, "a"))
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.dbDir, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), `UPDATE runs SET kind = 'revert' WHERE id = ?`, pending.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := en.e.SimilarCounts(t.Context(), []string{pending.ID}); err != nil || len(got) != 0 {
		t.Fatalf("counts %v %v (approved %s)", got, err, r.ID)
	}
}

// Only the first 50 ad-hoc runs are looked at; more are no error.
func TestSimilarCountsLimit(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Limits.MaxPendingPerClient = 100 })
	en.approved(bot, scriptOf(1, "a"))
	var ids []string
	for i := range similarCountLimit + 1 {
		ids = append(ids, en.adhocAs(bot, fmt.Sprintf("deploy %d", i), scriptOf(2, strconv.Itoa(i))).ID)
	}
	got, err := en.e.SimilarCounts(t.Context(), ids)
	if err != nil || len(got) != 50 || got[ids[49]] != 1 || got[ids[50]] != 0 {
		t.Fatalf("%d counts, %v", len(got), err)
	}
}

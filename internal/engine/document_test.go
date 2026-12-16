package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

func (en *env) addDoc(id, client string) {
	en.t.Helper()
	if err := en.st.CreateDocument(en.t.Context(), &store.Document{ID: id, ClientID: client, Title: id, Format: "text", Size: 1, Path: "/none"}); err != nil {
		en.t.Fatal(err)
	}
}

func (en *env) requestWithDoc(id string, docID string) (*Created, error) {
	en.t.Helper()
	r := bot
	r.DocumentID = docID
	return en.e.RequestFixed(en.t.Context(), r, id, map[string]any{"n": 1}, "", "", false)
}

func docAction() action.Action {
	return action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "int"}},
		Parts: []action.Part{part("a", action.Reversible, "exit 0")}}
}

// The same request with another document is another request, and only the
// same document is a duplicate: A, B, B, B, none, none, A is three open
// requests (A, B and one without), however many are open before.
func TestDedupWithDocuments(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(docAction())
	en.addDoc("docA", bot.ClientID)
	en.addDoc("docB", bot.ClientID)
	ids := map[string]bool{}
	var deduped int
	for _, doc := range []string{"docA", "docB", "docB", "docB", "", "", "docA"} {
		c, err := en.requestWithDoc("act", doc)
		if err != nil {
			t.Fatal(err)
		}
		ids[c.Run.ID] = true
		if c.Deduped {
			deduped++
			if c.Run.DocumentID != doc {
				t.Fatalf("a duplicate of %q is a run with %q", doc, c.Run.DocumentID)
			}
		}
	}
	if len(ids) != 3 || deduped != 4 {
		t.Fatalf("%d open requests and %d duplicates, want 3 and 4", len(ids), deduped)
	}
}

// A client attaches its own documents. The refusal is the same for a document
// that does not exist and one of another client, so it tells nothing about
// which ids exist. A person can name any document.
func TestDocumentOfAnotherClientIsRefused(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(docAction())
	en.addDoc("mine", bot.ClientID)
	en.addDoc("theirs", "someone-else")
	_, errMissing := en.requestWithDoc("act", "does-not-exist")
	_, errForeign := en.requestWithDoc("act", "theirs")
	var v1, v2 *action.ValidationError
	if !errors.As(errMissing, &v1) || !errors.As(errForeign, &v2) {
		t.Fatalf("missing: %v, foreign: %v", errMissing, errForeign)
	}
	norm := func(e *action.ValidationError, id string) string { return strings.ReplaceAll(e.Error(), id, "ID") }
	if norm(v1, "does-not-exist") != norm(v2, "theirs") {
		t.Fatalf("the answers differ:\n%v\n%v", v1, v2)
	}
	if _, err := en.requestWithDoc("act", "mine"); err != nil {
		t.Fatalf("own document: %v", err)
	}
	r := Requester{UserID: approver.ID, Actor: "user:" + approver.Username, DocumentID: "theirs"}
	if _, err := en.e.RequestFixed(t.Context(), r, "act", map[string]any{"n": 2}, "", "", false); err != nil {
		t.Fatalf("a person attaches any document: %v", err)
	}
}

// "Request again" keeps the document of the stale run, or leaves it out when
// it is gone; it never fails for that.
func TestRequestAgainWithAndWithoutDocument(t *testing.T) {
	for _, gone := range []bool{false, true} {
		en, iso := newIsoEnv(t)
		en.addAction(docAction())
		en.addDoc("docA", bot.ClientID)
		c, err := en.requestWithDoc("act", "docA")
		if err != nil {
			t.Fatal(err)
		}
		old := staleRun(t, en, iso, c.Run.ID)
		if gone {
			if err := en.st.RemoveDocument(t.Context(), "docA"); err != nil {
				t.Fatal(err)
			}
		}
		got, err := en.e.RequestAgain(t.Context(), old.ID, approver)
		if err != nil {
			t.Fatalf("gone=%v: %v", gone, err)
		}
		want := "docA"
		if gone {
			want = ""
		}
		if got.Run.DocumentID != want {
			t.Errorf("gone=%v: document %q, want %q", gone, got.Run.DocumentID, want)
		}
		if gone && !strings.Contains(got.Run.Reason, "its document is gone") {
			t.Errorf("the reason does not say that the document is gone: %q", got.Run.Reason)
		}
	}
}

// Control characters never reach the stored comment (a NUL or a CR ends up
// in logs, callbacks and terminals); lines and tabs stay.
func TestClipCommentDropsControlCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"ok\x00 then\r\nnext\tline\x1b[31m":    "ok then\nnext\tline[31m",
		"  trimmed \n":                         "trimmed",
		"\x00\x01":                             "",
		"grüße":                                "grüße",
		"ok \u202etxt.exe\u202c \u2066x\u2069": "ok txt.exe x",               // direction overrides and isolates
		"a\u200bb\u200e\u200f\u2060c\ufeff":    "abc",                        // zero-width space, marks, word joiner, BOM
		"a\u00adb\u2061c\U000E0049\U000E007Fd": "abcd",                       // soft hyphen, invisible operator, tag characters
		"a\u3164b\uffa0c\u034fd\u2028e\u2029f": "abcdef",                     // fillers, grapheme joiner, line and paragraph separators
		"a\u200cb":                             "a\u200cb",                   // the non-joiner stays
		"\U0001F468\u200d\U0001F469":           "\U0001F468\u200d\U0001F469", // the joiner of emoji stays
	} {
		if got := clipComment(in); got != want {
			t.Errorf("clipComment(%q) = %q, want %q", in, got, want)
		}
	}
	if got := clipComment(strings.Repeat("x", MaxCommentLength+10)); len([]rune(got)) != MaxCommentLength {
		t.Errorf("not cut: %d", len([]rune(got)))
	}
}

// With several approvals needed every approver's comment is kept with the
// vote: the comment of the approval is the one of the vote that decided, and
// the earlier ones stay readable in the votes (they were lost before).
func TestCommentsOfEveryVoteAreKept(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	en.addSimple()
	r := en.request("act", map[string]any{"n": "1"})
	ap := en.approvalOf(r.ID)
	if err := en.e.Approve(t.Context(), ap.ID, approver, ApprovalInput{Comment: "first: draft A"}); err != nil {
		t.Fatal(err)
	}
	ap = en.approvalOf(r.ID)
	if ap.State != "pending" || ap.Comment != "" || len(ap.Votes) != 1 || ap.Votes[0].Comment != "first: draft A" {
		t.Fatalf("after the first vote: %+v votes %+v", ap, ap.Votes)
	}
	if err := en.e.Approve(t.Context(), ap.ID, carol, ApprovalInput{Comment: "second\x00 ok"}); err != nil {
		t.Fatal(err)
	}
	ap = en.approvalOf(r.ID)
	if ap.State != "approved" || ap.Comment != "alice: first: draft A\ncarol: second ok" {
		t.Fatalf("approval %+v", ap)
	}
	got := map[string]string{}
	for _, v := range ap.Votes {
		got[v.Username] = v.Comment
	}
	if got["alice"] != "first: draft A" || got["carol"] != "second ok" {
		t.Fatalf("comments of the votes: %v", got)
	}
	// A denial keeps its comment with the vote as well.
	r2 := en.request("act", map[string]any{"n": "2"})
	ap2 := en.approvalOf(r2.ID)
	if err := en.e.Deny(t.Context(), ap2.ID, approver, "no, wrong draft"); err != nil {
		t.Fatal(err)
	}
	ap2 = en.approvalOf(r2.ID)
	if ap2.Comment != "no, wrong draft" || len(ap2.Votes) != 1 || ap2.Votes[0].Comment != "no, wrong draft" {
		t.Fatalf("denied: %+v votes %+v", ap2, ap2.Votes)
	}
}

// The same for a storage review: the version has the comment of the vote
// that activated it, every vote keeps its own.
func TestSubmissionVoteComments(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	v, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-c", "echo c"))
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, "looks fine"); err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, carol, "same here"); err != nil {
		t.Fatal(err)
	}
	got, err := en.st.SavedVersionByID(t.Context(), v.ID)
	if err != nil || got.State != store.VersionActive || got.Comment != "alice: looks fine\ncarol: same here" {
		t.Fatalf("version %+v %v", got, err)
	}
	votes, err := en.st.SubmissionVotes(t.Context(), v.ID)
	if err != nil || len(votes) != 2 || votes[0].Comment != "looks fine" || votes[1].Comment != "same here" {
		t.Fatalf("votes %+v %v", votes, err)
	}
}

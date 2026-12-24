package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// invisibleChars hide or reorder text: a bidi override, a bidi isolate, a
// zero-width space, the byte order mark, a bell, a next-line control and the
// carriage return.
var invisibleChars = []rune{0x202E, 0x2066, 0x200B, 0xFEFF, 0x0007, 0x0085, 0x000D}

// adhocSubmission is a valid ad-hoc request; set changes it before it is
// sent.
func adhocSubmission(set func(sub, part map[string]any)) map[string]any {
	part := map[string]any{"id": "df", "title": "df", "purpose": "show disk usage", "category": "safe", "executor": "local",
		"language": "bash", "code": "# --- df ---\ndf -h /", "test": map[string]any{"run": "true"}, "targets": []string{"host:a"}}
	sub := map[string]any{"title": "check disk", "reason": "r", "ticket": "T-1", "parts": []any{part}}
	if set != nil {
		set(sub, part)
	}
	return sub
}

// A client cannot hand in a text with an invisible character: not in the
// reason, the ticket, the title, the title, purpose or a target of a part,
// nor in the code. The answer names the field and the character as U+XXXX.
func TestInvisibleSubmissionIsRefused(t *testing.T) {
	en := newEnv(t, hello())
	adhoc := en.bearer(en.client("adhoc", store.Permissions{SubmitAdhoc: true, Actions: []string{"hello"}}))
	if st := adhoc.do("POST", "/api/v1/runs", adhocSubmission(nil), nil); st != 201 {
		t.Fatalf("the clean submission: %d", st)
	}
	fields := []struct {
		name string
		set  func(sub, part map[string]any, s string)
		in   string
	}{
		{"reason", func(sub, _ map[string]any, s string) { sub["reason"] = s }, "reason: "},
		{"ticket", func(sub, _ map[string]any, s string) { sub["ticket"] = s }, "ticket: "},
		{"title", func(sub, _ map[string]any, s string) { sub["title"] = s }, "title: "},
		{"part title", func(_, part map[string]any, s string) { part["title"] = s }, "(df): title: "},
		{"purpose", func(_, part map[string]any, s string) { part["purpose"] = s }, "(df): purpose: "},
		{"target", func(_, part map[string]any, s string) { part["targets"] = []string{s} }, "(df): target 1: "},
		{"code", func(_, part map[string]any, s string) { part["code"] = s }, "(df): code: "},
		{"test", func(_, part map[string]any, s string) { part["test"] = map[string]any{"run": s} }, "(df): test: "},
	}
	for _, f := range fields {
		for _, ch := range invisibleChars {
			t.Run(fmt.Sprintf("adhoc %s/U+%04X", f.name, ch), func(t *testing.T) {
				bad := adhocSubmission(func(sub, part map[string]any) { f.set(sub, part, "x"+string(ch)+"y") })
				var e map[string]any
				st := adhoc.do("POST", "/api/v1/runs", bad, &e)
				b, _ := json.Marshal(e)
				if st != 400 {
					t.Fatalf("status %d, want 400: %s", st, b)
				}
				want := fmt.Sprintf("%scontains the invisible character U+%04X (not allowed)", f.in, ch)
				if !strings.Contains(string(b), want) {
					t.Errorf("answer %s lacks %q", b, want)
				}
			})
		}
	}

	// The request of a fixed action has a reason and a ticket too.
	for _, f := range []string{"reason", "ticket"} {
		for _, ch := range invisibleChars {
			t.Run(fmt.Sprintf("fixed %s/U+%04X", f, ch), func(t *testing.T) {
				var e map[string]any
				st := adhoc.do("POST", "/api/v1/actions/hello/runs", map[string]any{f: "x" + string(ch) + "y"}, &e)
				b, _ := json.Marshal(e)
				want := fmt.Sprintf("%s: contains the invisible character U+%04X (not allowed)", f, ch)
				if st != 400 || !strings.Contains(string(b), want) {
					t.Errorf("status %d, answer %s, want 400 with %q", st, b, want)
				}
			})
		}
	}

	// A line break and a tab are allowed.
	ok := adhocSubmission(func(sub, part map[string]any) {
		sub["title"], sub["reason"], sub["ticket"] = "line break", "a\nb\tc", "d\te"
		part["code"] = "# --- df ---\ndf -h /\n\tdf -i /"
	})
	if st := adhoc.do("POST", "/api/v1/runs", ok, nil); st != 201 {
		t.Errorf("a line break and a tab are refused: %d", st)
	}
}

// The request to revert a run has a reason and a ticket that the approver
// reads as well.
func TestInvisibleRevertRequestIsRefused(t *testing.T) {
	en := newEnv(t, hello())
	adhoc := en.bearer(en.client("adhoc", store.Permissions{SubmitAdhoc: true}))
	var rr runResponse
	if st := adhoc.do("POST", "/api/v1/runs", adhocSubmission(nil), &rr); st != 201 {
		t.Fatal(st)
	}
	alice := en.session("alice")
	for _, f := range []string{"reason", "ticket"} {
		var e map[string]any
		st := alice.do("POST", "/api/v1/runs/"+rr.RunID+"/request-revert", map[string]any{f: "x\u202ey"}, &e)
		b, _ := json.Marshal(e)
		if st != 400 || !strings.Contains(string(b), f+": contains the invisible character U+202E (not allowed)") {
			t.Errorf("%s: status %d, answer %s", f, st, b)
		}
	}
}

// seedHidden rewrites a run that was requested with plain text so that the
// stored definition and the stored run carry the invisible character: as if
// they came from before the check existed, or from a database that was
// edited. The code hash and the version are recomputed so that the archive
// still matches its run. It returns the markers of the texts and the texts.
func seedHidden(t *testing.T, en *env, runID string, ch rune) map[string]string {
	t.Helper()
	r, err := en.st.GetRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(r.ArchivePath, "action.json")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var a action.Action
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	c := string(ch)
	texts := map[string]string{
		"title": "TITLE" + c + "end", "reason": "REASON" + c + "end", "ticket": "TICKET" + c + "end",
		"part title": "PARTTITLE" + c + "end", "purpose": "PURPOSE" + c + "end", "target": "host:TARGET" + c + "end",
		"code": "echo CODE" + c + "end", "precheck": "echo PRECHECK" + c + "end", "test": "echo TEST" + c + "end",
	}
	a.Title = texts["title"]
	p := &a.Parts[0]
	p.Title, p.Purpose, p.Targets = texts["part title"], texts["purpose"], []string{texts["target"]}
	p.Code, p.Precheck, p.Test.Run = texts["code"], texts["precheck"], texts["test"]
	a.Version = action.Version(&a)
	out, err := json.MarshalIndent(&a, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, out, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE runs SET title = ?, reason = ?, ticket = ?, code_hash = ?, action_version = ? WHERE id = ?`,
		texts["title"], texts["reason"], texts["ticket"], action.CodeHash(&a), a.Version, runID); err != nil {
		t.Fatal(err)
	}
	return texts
}

// A run that is stored with an invisible character in the text that the
// approver reads (it was approved or requested before the check, or came in
// another way) shows the character as <U+XXXX> on the approval page, on the
// run page and in the lists, and no page has the character itself.
func TestInvisibleStoredRunIsShownVisible(t *testing.T) {
	for _, ch := range invisibleChars {
		t.Run(fmt.Sprintf("U+%04X", ch), func(t *testing.T) {
			en := newEnv(t, hello())
			adhoc := en.bearer(en.client("adhoc", store.Permissions{SubmitAdhoc: true}))
			sub := adhocSubmission(func(_, part map[string]any) {
				part["precheck"] = "true"
			})
			var rr runResponse
			if st := adhoc.do("POST", "/api/v1/runs", sub, &rr); st != 201 {
				t.Fatal(st)
			}
			texts := seedHidden(t, en, rr.RunID, ch)
			shown := fmt.Sprintf("&lt;U&#43;%04X&gt;", ch)
			alice := webLogin(t, en, "alice")
			for _, p := range []string{"/approvals/" + approvalID(t, rr.ApprovalURL), "/runs/" + rr.RunID} {
				st, body := alice.page(p)
				if st != 200 {
					t.Fatalf("%s: %d", p, st)
				}
				if strings.ContainsRune(body, ch) {
					t.Errorf("%s: the page has the character U+%04X itself", p, ch)
				}
				// Title, reason and ticket are on both pages; the scripts, the
				// part and its targets too.
				for name, text := range texts {
					marker := strings.SplitN(strings.TrimPrefix(text, "echo "), string(ch), 2)[0] + shown + "end"
					if !strings.Contains(body, marker) {
						t.Errorf("%s: the %s is not shown with %s (looked for %q)", p, name, shown, marker)
					}
				}
			}
			for _, p := range []string{"/", "/runs"} {
				st, body := alice.page(p)
				if st != 200 {
					t.Fatalf("%s: %d", p, st)
				}
				if strings.ContainsRune(body, ch) {
					t.Errorf("%s: the page has the character U+%04X itself", p, ch)
				}
				if !strings.Contains(body, "TITLE"+shown+"end") {
					t.Errorf("%s: the title is not shown with %s", p, shown)
				}
			}
		})
	}
}

// The raw text of the arguments and the JSON text of a value that holds a
// document are shown with the characters made visible too (Show raw).
func TestInvisibleRawArgumentsAreShownVisible(t *testing.T) {
	en := newEnv(t, argsAction())
	// The characters are in the text itself, not written as \u escapes.
	inner := "{\"code\":\"echo \u202eA\"}"
	arguments := "{\"cmd\":\"echo \u202eB\",\"js\":" + jsonString(inner) + "}"
	runID, apID := requestCall(t, en, map[string]any{"server": "box", "tool": "exec", "arguments": arguments})
	alice := webLogin(t, en, "alice")
	for _, p := range []string{"/approvals/" + apID, "/runs/" + runID} {
		_, body := alice.page(p)
		if strings.Contains(body, "\u202e") {
			t.Errorf("%s: the page has U+202E itself", p)
		}
		sec := argsSectionRe.FindString(body)
		_, afterRaw, _ := strings.Cut(sec, `<summary>Show raw</summary><pre class="code">`)
		raw, _, _ := strings.Cut(afterRaw, "</pre>")
		for _, want := range []string{"echo &lt;U&#43;202E&gt;B", "echo &lt;U&#43;202E&gt;A"} {
			if !strings.Contains(raw, want) {
				t.Errorf("%s: Show raw lacks %q: %s", p, want, raw)
			}
		}
		if !strings.Contains(sec, `<summary>JSON text</summary><pre class="code">`) {
			t.Errorf("%s: no JSON text of the nested document", p)
		}
	}
}

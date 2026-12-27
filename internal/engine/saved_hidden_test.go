package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// storeHiddenVersion records a version as an earlier release stored it: the
// text in the field has a hidden character that Validate refuses now. The
// version is inserted without the check, like the database of an upgraded
// installation (or one that was rewritten) would hold it.
func (en *env) storeHiddenVersion(id, approval string, set func(a *action.Action), activate bool) *store.SavedVersion {
	en.t.Helper()
	p := part("a", action.Reversible, "exit 0")
	p.Targets = []string{"svc:a"}
	a := action.Action{Kind: action.KindFixed, ID: id, Title: "saved " + id, Parts: []action.Part{p}}
	if _, err := action.Validate(&a, en.e.opts); err != nil {
		en.t.Fatal(err)
	}
	a.Approval = approval
	set(&a)
	a.Version = action.Version(&a)
	def, err := json.Marshal(&a)
	if err != nil {
		en.t.Fatal(err)
	}
	v := &store.SavedVersion{ID: ulid.New(), ActionID: id, Definition: string(def), CodeHash: action.CodeHash(&a),
		Version: a.Version, ExpiresAt: time.Now().Add(time.Hour)}
	if err := en.st.CreateSavedVersion(en.t.Context(), v); err != nil {
		en.t.Fatal(err)
	}
	if activate {
		if err := en.st.ActivateSavedVersion(en.t.Context(), v.ID, "user:alice"); err != nil {
			en.t.Fatal(err)
		}
	}
	got, err := en.st.SavedVersionByID(en.t.Context(), v.ID)
	if err != nil {
		en.t.Fatal(err)
	}
	return got
}

var hiddenSavedFields = []struct {
	name string
	set  func(a *action.Action)
	at   string
}{
	{"action title", func(a *action.Action) { a.Title += "\u202e" }, "title: "},
	{"env value", func(a *action.Action) { a.Env = map[string]string{"MODE": "x\u202e"} }, `env "MODE": `},
	{"part title", func(a *action.Action) { a.Parts[0].Title += "\u202e" }, "part 1 (a): title: "},
	{"purpose", func(a *action.Action) { a.Parts[0].Purpose += "\u202e" }, "part 1 (a): purpose: "},
	{"target", func(a *action.Action) { a.Parts[0].Targets[0] += "\u202e" }, "part 1 (a): target 1: "},
	{"code", func(a *action.Action) { a.Parts[0].Code += "\u202e" }, "part 1 (a): code: "},
	{"test", func(a *action.Action) { a.Parts[0].Test.Run += "\u202e" }, "part 1 (a): test: "},
	{"revert", func(a *action.Action) { a.Parts[0].Revert.Run += "\u202e" }, "part 1 (a): revert: "},
	{"revert test", func(a *action.Action) { a.Parts[0].Revert.Test.Run += "\u202e" }, "part 1 (a): revert test: "},
}

// A saved action with a hidden character in a text that the approver reads
// is not kept active by a reload: it is not offered, reported like a YAML
// file that does not validate (field and U+XXXX, not the character), and it
// cannot be requested. This holds for approval: none, where nobody would read
// the text at all, and for approval: required.
func TestSavedHiddenCharacterIsRefusedWhenLoaded(t *testing.T) {
	for _, approval := range []string{action.ApprovalNone, action.ApprovalRequired} {
		for _, f := range hiddenSavedFields {
			t.Run(fmt.Sprintf("%s/%s", approval, f.name), func(t *testing.T) {
				en := newEnv(t, nil)
				en.storeHiddenVersion("bad", approval, f.set, true)
				en.storeHiddenVersion("good", approval, func(*action.Action) {}, true)
				c, err := en.e.Reload(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := c.Actions["bad"]; ok {
					t.Fatal("saved action with a hidden character is in the catalog")
				}
				msg := ""
				if err := loadedErr(c, "bad"); err != nil {
					msg = err.Error()
				}
				if want := f.at + "contains the invisible character U+202E (not allowed)"; !strings.Contains(msg, want) {
					t.Fatalf("message %q lacks %q", msg, want)
				}
				if strings.ContainsRune(msg, '\u202e') {
					t.Errorf("the message carries the character itself: %q", msg)
				}
				if c.Actions["good"] == nil || loadedErr(c, "good") != nil {
					t.Errorf("a clean saved action is affected: %v", loadedErr(c, "good"))
				}
				if c.Saved["bad"] == nil || c.Saved["bad"].State != store.SavedActive {
					t.Fatalf("the stored state is not changed: %+v", c.Saved["bad"])
				}
				if _, err := en.e.RequestFixed(t.Context(), bot, "bad", nil, "", "", false); err == nil {
					t.Fatal("the refused action can be requested")
				}
				if len(en.fake.Calls()) != 0 {
					t.Fatalf("something ran: %v", en.fake.Calls())
				}
				if n := en.countAudit("saved_action_refused"); n != 1 {
					t.Fatalf("saved_action_refused written %d times, want 1", n)
				}
			})
		}
	}
}

// A pending version with a hidden character is not approved (it would be
// active and not offered at once).
func TestSavedHiddenCharacterIsRefusedOnApprove(t *testing.T) {
	en := newEnv(t, nil)
	set := func(a *action.Action) { a.Parts[0].Code += "\u200b" }
	v := en.storeHiddenVersion("pending", action.ApprovalRequired, set, false)
	err := en.e.ApproveSubmission(t.Context(), v.ID, approver, "")
	if err == nil || !strings.Contains(err.Error(), "part 1 (a): code: contains the invisible character U+200B") {
		t.Fatalf("approve: %v", err)
	}
}

// A disabled version with a hidden character is not enabled again: the answer
// is the refusal, and the stored state stays disabled.
func TestSavedHiddenCharacterIsRefusedOnEnable(t *testing.T) {
	en := newEnv(t, nil)
	en.storeHiddenVersion("off", action.ApprovalRequired, func(a *action.Action) { a.Parts[0].Purpose += "\u2066" }, true)
	if err := en.st.SetSavedState(t.Context(), "off", store.SavedDisabled); err != nil {
		t.Fatal(err)
	}
	err := en.e.SetSavedState(t.Context(), "off", store.SavedActive, approver)
	if err == nil || !strings.Contains(err.Error(), "part 1 (a): purpose: contains the invisible character U+2066") {
		t.Fatalf("enable: %v", err)
	}
	h, err := en.st.SavedActionByID(t.Context(), "off")
	if err != nil || h.State != store.SavedDisabled {
		t.Fatalf("state after the refusal: %+v %v", h, err)
	}
}

// A stored version with a filler character is not offered; one with an emoji
// selector still is.
func TestSavedHiddenFillerIsRefusedAndEmojiSelectorStays(t *testing.T) {
	en := newEnv(t, nil)
	en.storeHiddenVersion("filler", action.ApprovalRequired, func(a *action.Action) { a.Parts[0].Code += "\u3164" }, true)
	en.storeHiddenVersion("emoji", action.ApprovalRequired, func(a *action.Action) { a.Parts[0].Code += " # \u2764\ufe0f" }, true)
	c, err := en.e.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Actions["filler"]; ok {
		t.Error("the action with U+3164 is offered")
	}
	if err := loadedErr(c, "filler"); err == nil || !strings.Contains(err.Error(), "U+3164") {
		t.Errorf("message: %v", err)
	}
	if c.Actions["emoji"] == nil || loadedErr(c, "emoji") != nil {
		t.Errorf("the action with U+FE0F is not offered: %v", loadedErr(c, "emoji"))
	}
}

func TestInvisibleCommentAndDecisionText(t *testing.T) {
	for _, r := range []rune{0x17B4, 0x180B, 0x2800, 0xFE00, 0xE0100, 0xE0080, 0x3164, 0x202E} {
		in := "a" + string(r) + "b"
		if got := clipComment(in); got != "ab" {
			t.Errorf("%U stays in a comment: %q", r, got)
		}
		if plainLine(in) {
			t.Errorf("%U is accepted in a decision", r)
		}
	}
	for _, r := range []rune{0x200C, 0x200D, 0xFE0E, 0xFE0F, 0x00A0} {
		in := "a" + string(r) + "b"
		if got := clipComment(in); got != in || !plainLine(in) {
			t.Errorf("%U: comment %q, accepted in a decision %v", r, got, plainLine(in))
		}
	}
	if got := clipComment("a\n\tb"); got != "a\n\tb" {
		t.Errorf("line break and tab: %q", got)
	}
}

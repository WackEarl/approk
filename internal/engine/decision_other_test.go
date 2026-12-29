package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

func allowOther(in *DecisionRequest) { in.AllowOther = true }

func (en *env) other(id, text string, keys ...string) (*store.Decision, error) {
	return en.e.AnswerDecision(context.Background(), id, DecisionAnswer{Other: true, Comment: text, Keys: keys}, "alice")
}

func TestDecisionOtherIsOffByDefault(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	d, err := en.ask(c, nil)
	if err != nil || d.AllowOther {
		t.Fatalf("asked: %+v, %v", d, err)
	}
	if _, err := en.other(d.ID, "something else"); !isValidation(err) {
		t.Errorf("other without allow_other: %v", err)
	}
	if _, err := en.pick(d.ID, ""); !isValidation(err) {
		t.Errorf("empty key: %v", err)
	}
	if _, err := en.pick(d.ID); !isValidation(err) {
		t.Errorf("no key: %v", err)
	}
	if got, _ := en.e.Decision(context.Background(), d.ID, ""); got.State != store.DecisionOpen {
		t.Errorf("state = %s", got.State)
	}
}

func TestDecisionOtherNeedsTheCommentField(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	for _, comment := range []bool{false, true} {
		_, err := en.ask(c, func(in *DecisionRequest) { in.AllowOther, in.AllowComment = true, &comment })
		if comment && err != nil {
			t.Errorf("with allow_comment true: %v", err)
		}
		if !comment && (!isValidation(err) || !strings.Contains(err.Error(), "allow_other needs the comment field (allow_comment must not be false)")) {
			t.Errorf("with allow_comment false: %v", err)
		}
	}
}

func TestDecisionOtherRefusals(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	single, err := en.ask(c, allowOther)
	if err != nil {
		t.Fatal(err)
	}
	multi, err := en.askMultiple(c, 2, 3, allowOther)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, text string
		keys       []string
		want       AnswerProblem
	}{
		{"empty", "", nil, AnswerTextMissing},
		{"blanks", " \t\r\n \u00a0", nil, AnswerTextMissing},
		{"removed characters", "\u200b\u202e\ufeff\x00\r", nil, AnswerTextMissing},
		{"joiners and selectors", "\u200d\u200c \ufe0f", nil, AnswerTextMissing},
		{"one too long", strings.Repeat("\u00fc", MaxCommentLength+1), nil, AnswerTextLong},
		{"with a key", "text", []string{"a"}, AnswerOtherPicked},
		{"with two keys", "text", []string{"a", "b"}, AnswerOtherPicked},
		{"with a key and no text", "", []string{"a"}, AnswerOtherPicked},
		{"with an empty key", "text", []string{""}, AnswerOtherPicked},
	} {
		for _, d := range []*store.Decision{single, multi} {
			_, err := en.other(d.ID, tt.text, tt.keys...)
			ae, ok := errors.AsType[*AnswerError](err)
			if !ok || !isValidation(err) || ae.Problem != tt.want {
				t.Errorf("%s, multiple %v: %v, want problem %d", tt.name, d.Multiple, err, tt.want)
			}
			if got, _ := en.e.Decision(context.Background(), d.ID, ""); got.State != store.DecisionOpen || got.AnswerNote != "" {
				t.Fatalf("%s: the decision is %s with %q", tt.name, got.State, got.AnswerNote)
			}
		}
	}
	// Neither a key nor other is still refused.
	if _, err := en.pick(single.ID); !isValidation(err) {
		t.Errorf("nothing: %v", err)
	}
}

// The longest text counts after cleaning, in characters, and is stored whole.
// min_choices does not apply.
func TestDecisionOtherStoresTheWholeText(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	single, _ := en.ask(c, allowOther)
	multi, _ := en.askMultiple(c, 2, 3, allowOther)
	tail := strings.Repeat("\u00fc", MaxCommentLength-4)
	for _, d := range []*store.Decision{single, multi} {
		got, err := en.other(d.ID, "  a\r\nb\r\n"+tail+" ")
		if err != nil {
			t.Fatal(err)
		}
		if want := "a\nb\n" + tail; got.State != store.DecisionAnswered || got.AnswerNote != want || !got.AnsweredOther() || len(got.AnswerKeys()) != 0 || got.AnsweredBy != "alice" {
			t.Errorf("multiple %v: state %s, key %q, %d characters", d.Multiple, got.State, got.AnswerKey, len([]rune(got.AnswerNote)))
		}
		if _, err := en.pick(d.ID, "a", "b"); d.Multiple && !errors.Is(err, ErrConflict) {
			t.Errorf("second answer: %v", err)
		}
	}
}

// The text with an option is a comment as before: optional, and cut.
func TestDecisionOtherKeepsTheCommentOfAnOption(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	for _, tt := range []struct{ in, want string }{{"", ""}, {strings.Repeat("x", MaxCommentLength+50), strings.Repeat("x", MaxCommentLength)}} {
		d, err := en.ask(c, allowOther)
		if err != nil {
			t.Fatal(err)
		}
		got, err := en.e.AnswerDecision(context.Background(), d.ID, DecisionAnswer{Keys: []string{"a"}, Comment: tt.in}, "alice")
		if err != nil || got.AnswerKey != "a" || got.AnswerNote != tt.want || got.AnsweredOther() {
			t.Errorf("%d characters: %+v, %v", len(tt.in), got, err)
		}
	}
}

func TestDecisionOtherAudit(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	d, _ := en.askMultiple(c, -1, -1, allowOther)
	if _, err := en.other(d.ID, "private words"); err != nil {
		t.Fatal(err)
	}
	for event, want := range map[string]string{
		"decision_asked":    "decision=" + d.ID + " options=4 document=- multiple=true other=true",
		"decision_answered": "decision=" + d.ID + " other=true comment_chars=13",
	} {
		if es := en.decisionAudit(event); len(es) != 1 || es[0].Details != want {
			t.Errorf("%s = %+v, want %q", event, es, want)
		}
	}
	all, err := en.st.SearchAudit(context.Background(), store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if strings.Contains(e.Details, "private") {
			t.Errorf("the text is in the audit log: %+v", e)
		}
	}
}

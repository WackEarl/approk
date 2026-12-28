package engine

import (
	"context"
	"testing"
)

// A question may hold zero-width joiners (emoji sequences, some scripts); the
// title of its context document takes none.
func TestDecisionDocumentText(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	for question, title := range map[string]string{
		"Ship it \U0001F469\u200d\U0001F4BB?": "Ship it \U0001F469\U0001F4BB?",
		"A\u200cB or not?":                    "AB or not?",
		"\u200d":                              "Decision",
	} {
		d, err := en.ask(c, func(in *DecisionRequest) { in.Question, in.Context = question, "## Draft" })
		if err != nil {
			t.Fatalf("%q: %v", question, err)
		}
		doc, err := en.st.DocumentByID(context.Background(), d.DocumentID)
		if err != nil {
			t.Fatal(err)
		}
		if d.Question != question || doc.Title != title {
			t.Errorf("question %q, title %q, want %q and %q", d.Question, doc.Title, question, title)
		}
	}
}

package engine

import (
	"strings"
	"testing"
)

// The limit of reason and ticket counts characters, not bytes.
func TestReasonLimitRunes(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(paramAction())
	fit, long := strings.Repeat("ä", 2000), strings.Repeat("ä", 2001)
	for _, c := range []struct {
		name, reason, ticket string
		ok                   bool
	}{
		{"reason fits", fit, "", true},
		{"reason too long", long, "", false},
		{"ticket fits", "r", fit, true},
		{"ticket too long", "r", long, false},
	} {
		_, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": 1, "token": "x", "dry": false}, c.reason, c.ticket, false)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// The note added to the reason of a repeated request counts characters too.
func TestReasonLimitRunesAgain(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addAction(paramAction())
	c, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": 1, "token": "x", "dry": false}, strings.Repeat("ü", 1100), "", false)
	if err != nil {
		t.Fatal(err)
	}
	old := staleRun(t, en, iso, c.Run.ID)
	got, err := en.e.RequestAgain(t.Context(), old.ID, approver)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Run.Reason, "requested again from run "+old.ID) {
		t.Errorf("the note is missing: %d bytes", len(got.Run.Reason))
	}
}

// The note added to the reason of a revert counts characters too.
func TestReasonLimitRunesRevert(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	orig := en.succeededRun()
	c, err := en.e.RequestRevert(t.Context(), RevertCaller{User: approver}, orig.ID, strings.Repeat("ö", 1100), "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(c.Run.Reason, "(revert of run "+orig.ID+")") {
		t.Errorf("the note is missing: %d bytes", len(c.Run.Reason))
	}
}

package server

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestReviewFormIsABlockCard: the form "Request review" of the approval page
// is a normal card. The class inline (form.inline { display: inline }) beats
// the block display of .card and tears the card apart: an empty shell above
// the label and a strip behind the button.
func TestReviewFormIsABlockCard(t *testing.T) {
	t.Parallel()
	en, _, _, _, apID := reviewSetup(t)
	_, view := webLogin(t, en, "alice").page("/approvals/" + apID)

	action := "/approvals/" + apID + "/reviews"
	tag := regexp.MustCompile(`<form[^>]*action="` + regexp.QuoteMeta(action) + `"[^>]*>`).FindString(view)
	if tag == "" {
		t.Fatalf("the approval page has no form with action %q", action)
	}
	m := regexp.MustCompile(`\bclass="([^"]*)"`).FindStringSubmatch(tag)
	if m == nil {
		t.Fatalf("review form %s has no class, want card", tag)
	}
	classes := strings.Fields(m[1])
	if slices.Contains(classes, "inline") {
		t.Errorf("review form has class %q, want it without inline: display: inline breaks the card", m[1])
	}
	if !slices.Contains(classes, "card") {
		t.Errorf("review form has class %q, want card", m[1])
	}
}

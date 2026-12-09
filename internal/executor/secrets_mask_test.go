package executor

import (
	"strings"
	"testing"
)

// Review stage 2, N1: a rotated token that starts with the old token is
// masked as a whole, not only its old part.
func TestSecretMaskPrefersTheLongerValue(t *testing.T) {
	s := newSecretSet()
	s.remember1("abcd1234")    // the old token
	s.remember1("abcd1234xyz") // the new token starts with the old one
	got := s.Replace("old abcd1234, new abcd1234xyz, end")
	if want := "old [secret], new [secret], end"; got != want {
		t.Fatalf("masked %q, want %q", got, want)
	}
	if strings.Contains(got, "xyz") {
		t.Fatalf("part of the new token is visible: %q", got)
	}
	// Order of arrival does not matter.
	s = newSecretSet()
	s.remember1("abcd1234xyz")
	s.remember1("abcd1234")
	if got := s.Replace("abcd1234xyz abcd1234"); got != "[secret] [secret]" {
		t.Fatalf("masked %q", got)
	}
}

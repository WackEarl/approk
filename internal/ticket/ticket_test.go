package ticket

import (
	"slices"
	"strings"
	"testing"
)

const base = "https://tracker.example.com/tasks/"

func TestTicketID(t *testing.T) {
	id64 := strings.Repeat("a", 64)
	for in, want := range map[string]string{
		"888": "888", "ABC-12": "ABC-12", "a_b": "a_b", "#888": "888", " #ABC-12\n": "ABC-12", "\t888 ": "888", id64: id64,
	} {
		if got := Normalize(in); got != want || !IsID(got) {
			t.Errorf("Normalize(%q) = %q, ID %v; want the ID %q", in, got, IsID(got), want)
		}
		if got := Link(base, want); got != base+want {
			t.Errorf("Link(%q) = %q", want, got)
		}
		if got := Link("", want); got != "" {
			t.Errorf("Link(%q) without a base = %q", want, got)
		}
	}
	for _, in := range []string{
		"", ".", "..", "../x", "a/b", "888?x", "888#x", "%2e%2e", "//evil.example", "javascript:alert(1)", "-1", "_1", "a.b", "a@b", "a b",
		"##888", "# 888", "#", "888\n1", id64 + "a", "88\u202e8", "\u0668",
	} {
		if IsID(in) || Normalize(in) != in {
			t.Errorf("%q: ID %v, normalized %q; want it left alone and no ID", in, IsID(in), Normalize(in))
		}
		if got := Link(base, in); got != "" {
			t.Errorf("Link(%q) = %q, want none", in, got)
		}
	}
	// The stored value is not normalized again.
	if got := Link(base, "#888"); got != "" {
		t.Errorf("Link(#888) = %q", got)
	}
}

func TestTicketURLIsALink(t *testing.T) {
	for _, in := range []string{base + "888", "https://other.example/1?a=b&c", base + "888#comment-5", "https://h.example:8443/x"} {
		for _, b := range []string{"", base} {
			if got := Link(b, in); got != in {
				t.Errorf("Link(%q, %q) = %q", b, in, got)
			}
		}
	}
	for _, in := range []string{
		"see the chat", "http://tracker.example.com/1", "HTTPS://tracker.example.com/1", "https:///x", "https://:443/x", "https://", "https:x",
		"https://u:p@tracker.example.com/1", "https://u@tracker.example.com/1", "https://tracker.example.com/a see chat",
		"https://tracker.example.com/a\nb", "https://tracker.example.com/a\u00a0b", "https://tracker.example.com/\u202e1", "https://tracker.example.com/\u200b",
		" https://tracker.example.com/1", "data:text/html,x", "//tracker.example.com/1", `https://evil.example\@tracker.example.com/`,
	} {
		for _, b := range []string{"", base} {
			if got := Link(b, in); got != "" {
				t.Errorf("Link(%q, %q) = %q, want none", b, in, got)
			}
		}
	}
}

func TestTicketForms(t *testing.T) {
	for _, c := range []struct {
		base, in string
		want     []string
	}{
		{base, "888", []string{"888", base + "888"}},
		{base, " #888 ", []string{"888", base + "888"}},
		{base, base + "888", []string{base + "888", "888"}},
		{base, base + "888#comment-5", []string{base + "888#comment-5"}},
		{base, base + "a/b", []string{base + "a/b"}},
		{base, base, []string{base}},
		{base, "https://other.example/888", []string{"https://other.example/888"}},
		{base, "see the chat", []string{"see the chat"}},
		{base, "  ", []string{"  "}},
		{"", "888", []string{"888"}},
		{"", base + "888", []string{base + "888"}},
	} {
		if got := Forms(c.base, c.in); !slices.Equal(got, c.want) {
			t.Errorf("Forms(%q, %q) = %q, want %q", c.base, c.in, got, c.want)
		}
	}
}

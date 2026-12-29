package config

import (
	"strings"
	"testing"
)

func TestTicketsBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                          "",
		"tickets: {}\n":             "",
		"tickets: {base_url: ''}\n": "",
		"tickets: {base_url: 'https://tracker.example.com/tasks/'}\n": "https://tracker.example.com/tasks/",
		"tickets: {base_url: 'https://tracker.example.com/tasks'}\n":  "https://tracker.example.com/tasks/",
		"tickets: {base_url: 'https://tracker.example.com'}\n":        "https://tracker.example.com/",
	} {
		if c, err := Parse([]byte(in)); err != nil || c.Tickets.BaseURL != want {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
	for _, bad := range []string{
		"http://tracker.example.com/", "tracker.example.com/tasks/", "https://", "https:///tasks/", "https://u:p@tracker.example.com/", "https://u@tracker.example.com/",
		"https://tracker.example.com/?id=", "https://tracker.example.com/?", "https://tracker.example.com/#", "https://tracker.example.com/#t",
		"https://tracker.example.com/a b/", " https://tracker.example.com/", `https://tracker.example.com/\u202e/`, `https://tracker.example.com/\u200b`, "javascript:alert(1)",
	} {
		if _, err := Parse([]byte(`tickets: {base_url: "` + bad + "\"}\n")); err == nil || !strings.Contains(err.Error(), "tickets.base_url must be an absolute https:// URL") {
			t.Errorf("%q: %v, want it refused with the name of the key", bad, err)
		}
	}
}

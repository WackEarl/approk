package config

import (
	"strings"
	"testing"
	"time"
)

func TestDecisionsDefaults(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if c.Decisions.DefaultTTL.D() != 24*time.Hour || c.Decisions.MaxTTL.D() != 168*time.Hour || c.Decisions.MaxOpenPerClient != 10 || c.Decisions.MaxPerClientPerHour != 60 || c.UndoWindow() != 10*time.Second {
		t.Errorf("decisions = %+v", c.Decisions)
	}
}

func TestDecisionsAreValidated(t *testing.T) {
	for in, want := range map[string]string{
		"decisions:\n  max_ttl: 30s\n":                   "decisions.max_ttl must be at least 1m0s",
		"decisions:\n  default_ttl: 30s\n":               "decisions.default_ttl must be between",
		"decisions:\n  default_ttl: 200h\n":              "decisions.default_ttl must be between",
		"decisions:\n  max_open_per_client: 1001\n":      "decisions.max_open_per_client must be between 1 and 1000",
		"decisions:\n  max_open_per_client: -1\n":        "decisions.max_open_per_client must be between 1 and 1000",
		"decisions:\n  max_per_client_per_hour: 10001\n": "decisions.max_per_client_per_hour must be between 1 and 10000",
		"decisions:\n  max_per_client_per_hour: -1\n":    "decisions.max_per_client_per_hour must be between 1 and 10000",
		"decisions:\n  undo_window: 61s\n":               "decisions.undo_window must be between 0 and 1m0s",
		"decisions:\n  undo_window: -1s\n":               `negative duration "-1s"`,
	} {
		if _, err := Parse([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q = %v, want %q", in, err, want)
		}
	}
	c, err := Parse([]byte("decisions:\n  default_ttl: 2h\n  max_ttl: 48h\n  max_open_per_client: 3\n  max_per_client_per_hour: 7\n"))
	if err != nil || c.Decisions.DefaultTTL.D() != 2*time.Hour || c.Decisions.MaxTTL.D() != 48*time.Hour || c.Decisions.MaxOpenPerClient != 3 || c.Decisions.MaxPerClientPerHour != 7 {
		t.Errorf("decisions = %+v, %v", c.Decisions, err)
	}
}

// 0 turns the undo off and is not the same as not set.
func TestDecisionsUndoWindow(t *testing.T) {
	for in, want := range map[string]time.Duration{"0": 0, "0s": 0, "5s": 5 * time.Second, "60s": time.Minute} {
		c, err := Parse([]byte("decisions:\n  undo_window: " + in + "\n"))
		if err != nil || c.UndoWindow() != want {
			t.Errorf("%s = %v, %v, want %s", in, c.Decisions.UndoWindow, err, want)
		}
	}
}

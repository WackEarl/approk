package config

import (
	"strings"
	"testing"
	"time"
)

// The hold is on by default, with 10 minutes; both keys can be set.
func TestReviewHoldDefaultsAndValues(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if !c.HoldReviews() || c.Review.HoldTimeout.D() != 10*time.Minute {
		t.Fatalf("defaults: hold %v, timeout %v; want true and 10m", c.HoldReviews(), c.Review.HoldTimeout.D())
	}

	c, err = Parse([]byte("review: { required_for: [adhoc], reviewers: [second], hold_until_answered: false, hold_timeout: 90s }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.HoldReviews() || c.Review.HoldTimeout.D() != 90*time.Second {
		t.Fatalf("hold %v, timeout %v; want false and 90s", c.HoldReviews(), c.Review.HoldTimeout.D())
	}
	c, err = Parse([]byte("review: { hold_until_answered: true, hold_timeout: 1h }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.HoldReviews() || c.Review.HoldTimeout.D() != time.Hour {
		t.Fatalf("hold %v, timeout %v; want true and 1h", c.HoldReviews(), c.Review.HoldTimeout.D())
	}
}

// The check is fail-closed like the other review keys: a value that is out of
// range or of the wrong type stops the start.
func TestReviewHoldErrors(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"too short":      {"review: { hold_timeout: 9s }", "review.hold_timeout must be between 10s and 1h"},
		"too long":       {"review: { hold_timeout: 61m }", "review.hold_timeout must be between 10s and 1h"},
		"negative":       {"review: { hold_timeout: -5m }", "negative duration"},
		"not a duration": {"review: { hold_timeout: soon }", "config"},
		"not a bool":     {"review: { hold_until_answered: sometimes }", "config"},
		"a typo":         {"review: { hold_until_answer: true }", "config"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one with %q", err, tc.want)
			}
		})
	}
}

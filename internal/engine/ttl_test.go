package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

func ttlEnv(t *testing.T) *env {
	t.Helper()
	en := newEnv(t, func(c *config.Config) { c.Approvals.TTL = action.Duration(24 * time.Hour) })
	en.addAction(action.Action{ID: "act", Title: "Act", Params: []action.Param{{Name: "n", Type: "string", Default: "0"}}, Parts: []action.Part{part("a", action.Reversible, "echo a")}})
	return en
}

func expiresIn(t *testing.T, en *env, runID string) time.Duration {
	t.Helper()
	ap, err := en.st.ApprovalByRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	return time.Until(ap.ExpiresAt)
}

// A request can ask for a shorter time to live of its approval.
func TestRequestCanShortenTheApprovalTTL(t *testing.T) {
	en := ttlEnv(t)
	req := bot
	req.ApprovalTTL = 15 * time.Minute
	c, err := en.e.RequestFixed(t.Context(), req, "act", nil, "because", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := expiresIn(t, en, c.Run.ID); got < 14*time.Minute || got > 15*time.Minute {
		t.Errorf("approval expires in %v, want about 15m", got)
	}
}

// Without the field approvals.ttl applies, as before.
func TestRequestWithoutTTLUsesTheConfiguredOne(t *testing.T) {
	en := ttlEnv(t)
	r := en.request("act", nil)
	if got := expiresIn(t, en, r.ID); got < 23*time.Hour+59*time.Minute || got > 24*time.Hour {
		t.Errorf("approval expires in %v, want about 24h (approvals.ttl)", got)
	}
}

// A longer approval_ttl is capped to approvals.ttl instead of refused, so a
// client can send its own deadline without knowing approk's configuration.
func TestLongerApprovalTTLIsCappedToTheConfiguredOne(t *testing.T) {
	en := ttlEnv(t)
	req := bot
	req.ApprovalTTL = 25 * time.Hour
	c, err := en.e.RequestFixed(t.Context(), req, "act", nil, "because", "", false)
	if err != nil {
		t.Fatalf("RequestFixed(ttl 25h) error = %v, want the run with approvals.ttl", err)
	}
	if got := expiresIn(t, en, c.Run.ID); got < 23*time.Hour+59*time.Minute || got > 24*time.Hour {
		t.Errorf("approval expires in %v, want about 24h (capped to approvals.ttl)", got)
	}
}

func TestApprovalTTLMustFit(t *testing.T) {
	for _, tc := range []struct {
		name string
		ttl  time.Duration
	}{
		{"below the minimum", 30 * time.Second},
		{"negative", -time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			en := ttlEnv(t)
			req := bot
			req.ApprovalTTL = tc.ttl
			_, err := en.e.RequestFixed(t.Context(), req, "act", nil, "because", "", false)
			if _, ok := errors.AsType[*action.ValidationError](err); !ok {
				t.Fatalf("RequestFixed(ttl %v) error = %v, want a validation error", tc.ttl, err)
			}
			if runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{}); len(runs) != 0 {
				t.Errorf("%d run(s) created for a refused request", len(runs))
			}
		})
	}
	t.Run("exactly the limits", func(t *testing.T) {
		en := ttlEnv(t)
		for i, ttl := range []time.Duration{MinApprovalTTL, 24 * time.Hour} {
			req := bot
			req.ApprovalTTL = ttl
			if _, err := en.e.RequestFixed(t.Context(), req, "act", map[string]any{"n": string(rune('a' + i))}, "because", "", false); err != nil {
				t.Errorf("ttl %v: %v", ttl, err)
			}
		}
	})
}

func TestAdhocSubmissionCanShortenTheApprovalTTL(t *testing.T) {
	en := newEnv(t, nil)
	sub := &action.Submission{Title: "x", Reason: "r", ApprovalTTL: "20m", Parts: []action.Part{part("a", action.Reversible, "echo hi")}}
	c, err := en.e.SubmitAdhoc(t.Context(), bot, sub)
	if err != nil {
		t.Fatal(err)
	}
	if got := expiresIn(t, en, c.Run.ID); got < 19*time.Minute || got > 20*time.Minute {
		t.Errorf("approval expires in %v, want about 20m", got)
	}
	sub = &action.Submission{Title: "y", Reason: "r", ApprovalTTL: "soon", Parts: []action.Part{part("a", action.Reversible, "echo hi")}}
	if _, err := en.e.SubmitAdhoc(t.Context(), bot, sub); err == nil {
		t.Error("SubmitAdhoc(approval_ttl \"soon\") = nil error, want a validation error")
	}
}

func TestParseApprovalTTL(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "15m": 15 * time.Minute, "2h": 2 * time.Hour, "90s": 90 * time.Second} {
		if got, err := ParseApprovalTTL(in); err != nil || got != want {
			t.Errorf("ParseApprovalTTL(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"soon", "15", "1d", " 5m"} {
		if _, err := ParseApprovalTTL(in); err == nil {
			t.Errorf("ParseApprovalTTL(%q) = nil error, want one", in)
		}
	}
}

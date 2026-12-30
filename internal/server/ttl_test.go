package server

import (
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

func approvalExpiresIn(t *testing.T, en *env, runID string) time.Duration {
	t.Helper()
	ap, err := en.st.ApprovalByRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	return time.Until(ap.ExpiresAt)
}

func TestRequestApprovalTTLOverAPI(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAdhoc: true}))

	var short, normal runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "risky", "approval_ttl": "15m"}, &short); st != 201 {
		t.Fatalf("with approval_ttl: %d", st)
	}
	if got := approvalExpiresIn(t, en, short.RunID); got < 14*time.Minute || got > 15*time.Minute {
		t.Errorf("approval expires in %v, want about 15m", got)
	}
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "usual", "params": map[string]any{"who": "moon"}}, &normal); st != 201 {
		t.Fatalf("without approval_ttl: %d", st)
	}
	if got := approvalExpiresIn(t, en, normal.RunID); got < 23*time.Hour {
		t.Errorf("approval expires in %v, want about 24h (approvals.ttl)", got)
	}

	// Refused: not a duration, shorter than a minute.
	for _, ttl := range []string{"soon", "10s"} {
		var e map[string]any
		if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x", "params": map[string]any{"who": "moon"}, "approval_ttl": ttl}, &e); st != 400 && st != 422 {
			t.Errorf("approval_ttl %q: status %d, want a validation error (%v)", ttl, st, e)
		}
	}

	// Longer than approvals.ttl: capped, not refused.
	en2 := newEnv(t, hello())
	bot2 := en2.bearer(en2.client("bot", store.Permissions{Actions: []string{"*"}}))
	var long map[string]any
	if st := bot2.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "long", "approval_ttl": "48h"}, &long); st != 201 {
		t.Fatalf("approval_ttl 48h: status %d, want 201 (capped): %+v", st, long)
	} else if got := approvalExpiresIn(t, en2, long["run_id"].(string)); got < 23*time.Hour || got > 24*time.Hour {
		t.Errorf("approval_ttl 48h: expires in %v, want about 24h (approvals.ttl)", got)
	}

	// The same for an ad-hoc script.
	sub := map[string]any{"title": "probe", "approval_ttl": "30m", "parts": []any{map[string]any{
		"id": "echo", "title": "echo", "purpose": "p", "category": "safe", "executor": "local",
		"language": "bash", "code": "# --- echo ---\necho probe"}}}
	var adhoc runResponse
	if st := bot.do("POST", "/api/v1/runs", sub, &adhoc); st != 201 {
		t.Fatalf("ad-hoc: %d", st)
	}
	if got := approvalExpiresIn(t, en, adhoc.RunID); got < 29*time.Minute || got > 30*time.Minute {
		t.Errorf("ad-hoc approval expires in %v, want about 30m", got)
	}
}

func TestRequestApprovalTTLOverMCP(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	cs := en.mcp(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	tools := toolNames(t, cs)
	for _, name := range []string{"approk_run_action", "action_hello"} {
		b, _ := tools[name].InputSchema.(map[string]any)["properties"].(map[string]any)["approval_ttl"]
		if b == nil {
			t.Errorf("tool %s has no approval_ttl property", name)
		}
	}
	out, isErr, text := call(t, cs, "action_hello", map[string]any{"reason": "risky", "approval_ttl": "10m"})
	if isErr {
		t.Fatalf("action_hello: %s", text)
	}
	if got := approvalExpiresIn(t, en, out["run_id"].(string)); got < 9*time.Minute || got > 10*time.Minute {
		t.Errorf("approval expires in %v, want about 10m", got)
	}
	if _, isErr, _ := call(t, cs, "approk_run_action", map[string]any{"action": "hello", "params": map[string]any{"who": "moon"}, "approval_ttl": "soon"}); !isErr {
		t.Error("approval_ttl \"soon\" accepted over MCP")
	}
}

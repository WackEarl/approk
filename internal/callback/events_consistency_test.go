package callback

import (
	"slices"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
)

// Every engine event that can reach a callback is a name that
// callbacks.clients.<name>.events accepts, and nothing else is.
func TestCallbackEventNamesMatchTheEngine(t *testing.T) {
	engineEvents := []string{
		engine.EventApprovalRequested, engine.EventApproved, engine.EventDenied, engine.EventExpired, engine.EventRunFinished,
		engine.EventSubmissionApproved, engine.EventSubmissionDenied, engine.EventSubmissionExpired,
		engine.EventReviewRequested,
		engine.EventDecisionAnswered, engine.EventDecisionExpired,
	}
	if !slices.Equal(config.CallbackEvents, engineEvents) {
		t.Errorf("config.CallbackEvents = %q, engine events %q", config.CallbackEvents, engineEvents)
	}
	if slices.Contains(config.CallbackEvents, engine.EventSubmissionRequested) {
		t.Error("action_submission_requested is only for local listeners")
	}
	if slices.Contains(config.CallbackEvents, engine.EventDecisionRequested) {
		t.Error("decision_requested is only for local listeners")
	}
}

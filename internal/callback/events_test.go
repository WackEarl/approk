package callback

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
)

// A client with an event filter only gets the events it lists.
func TestEventFilterLimitsTheCallbacks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []string
		event  string
		want   bool
	}{
		{"no filter", nil, engine.EventApproved, true},
		{"listed", []string{engine.EventRunFinished, engine.EventDenied}, engine.EventRunFinished, true},
		{"not listed", []string{engine.EventRunFinished, engine.EventDenied}, engine.EventApproved, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				got.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(srv.Close)
			en := newEnvWith(t, true, clientBearer("bot", config.CallbackClient{Events: tc.events}))
			en.client(t, srv.URL+"/hook")
			runID := en.run(t)
			en.d.Start(t.Context())
			en.d.Notify(engine.Event{Name: tc.event, RunID: runID})
			if tc.want {
				en.waitAudit(t, "callback_delivered")
				return
			}
			time.Sleep(300 * time.Millisecond)
			if n := got.Load(); n != 0 {
				t.Errorf("the receiver got %d requests for %s, want none with events %v", n, tc.event, tc.events)
			}
		})
	}
}

func TestEventFilterIsValidated(t *testing.T) {
	for _, tc := range []struct {
		events string
		want   string
	}{
		{"[run_finished, denied, expired]", ""},
		{"[]", "set at least one"},
		{"[run_finished, finished]", `unknown event "finished"`},
		{"[run_finished, run_finished]", `"run_finished" is listed twice`},
		{"[action_submission_requested]", `unknown event "action_submission_requested"`},
	} {
		_, err := config.Parse([]byte("server: { base_url: \"https://approk.example\" }\ncallbacks:\n  clients:\n    bot: { events: " + tc.events + " }\n"))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("events %s refused: %v", tc.events, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("events %s: err %v, want %q", tc.events, err, tc.want)
		}
	}
}

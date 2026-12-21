package callback

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/engine"
)

// A held approval (review.hold_until_answered) sends the client nothing: the
// local event "held" is not a callback, and the callback approval_requested
// follows when the hold ends, with the link.
func TestHeldApprovalIsAnnouncedWhenItIsReleased(t *testing.T) {
	en := newEnv(t, true)
	got := make(chan Payload, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var p Payload
		json.NewDecoder(r.Body).Decode(&p)
		got <- p
	}))
	defer srv.Close()
	en.client(t, srv.URL)
	run := en.run(t)
	en.d.Start(t.Context())

	en.d.Notify(engine.Event{Name: engine.EventApprovalHeld, RunID: run})
	en.d.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: run, Review: engine.HoldOK, Released: true})
	select {
	case p := <-got:
		if p.Event != engine.EventApprovalRequested || p.RunID != run || p.ApprovalURL != "https://approk.example/approvals/ap1" {
			t.Fatalf("first delivery %+v: the held event must send nothing, the release must send the link", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery")
	}
	select {
	case p := <-got:
		t.Fatalf("unexpected second delivery: %s", p.Event)
	case <-time.After(200 * time.Millisecond):
	}
}

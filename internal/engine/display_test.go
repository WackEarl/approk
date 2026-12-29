package engine

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

var portal = Requester{ClientID: "c1", Actor: "client:mcportal"}

// displayAction unlocks a server for a bot; the part can be reverted.
func displayAction() action.Action {
	return action.Action{ID: "unlock", Title: "Unlock a server",
		Params: []action.Param{{Name: "server", Type: "string"}, {Name: "bot", Type: "string"},
			{Name: "minutes", Type: "int", Default: 0}, {Name: "request", Type: "string"}},
		Display: &action.Display{Title: "Unlock ${server}", RequestedBy: "bot", Details: []string{"request"},
			Highlight: []action.Highlight{{Param: "minutes", Label: "Access", Values: map[string]string{"0": "one call"}, Suffix: " min"}}},
		Parts: []action.Part{part("a", action.Reversible, "exit 0")}}
}

func (en *env) requestedAudit(runID string) store.AuditEntry {
	en.t.Helper()
	es, err := en.st.SearchAudit(en.t.Context(), store.AuditFilter{RunID: runID, Event: "requested", Limit: 10})
	if err != nil || len(es) != 1 {
		en.t.Fatalf("requested entries of %s: %+v %v", runID, es, err)
	}
	return es[0]
}

// The display is computed once, from the resolved parameters (the default of
// minutes included), and the actor stays the client.
func TestDisplayIsStoredWithTheRun(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(displayAction())
	c, err := en.e.RequestFixed(t.Context(), portal, "unlock", map[string]any{"server": "uptime-kuma", "bot": "homey"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	d := c.Run.Display
	if c.Run.Title != "Unlock uptime-kuma" || d == nil || d.Requester != "homey (via mcportal)" ||
		len(d.Highlight) != 1 || d.Highlight[0].Value != "one call" {
		t.Fatalf("title %q, display %+v", c.Run.Title, d)
	}
	if e := en.requestedAudit(c.Run.ID); e.Actor != "client:mcportal" || !strings.HasSuffix(e.Details, " requested_by=homey") {
		t.Errorf("audit: %+v", e)
	}
	// A later change of the action does not change the run.
	b := displayAction()
	b.Display.Title = "Open ${server}"
	en.addAction(b)
	if r, _ := en.st.GetRun(t.Context(), c.Run.ID); r.Title != "Unlock uptime-kuma" {
		t.Errorf("title after a change of the action: %q", r.Title)
	}
}

// An invalid name or value never refuses a request.
func TestDisplayNeverRefusesARequest(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(displayAction())
	c, err := en.e.RequestFixed(t.Context(), portal, "unlock", map[string]any{"server": "up time", "bot": "ho mey"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.Title != "Unlock a server" || c.Run.Display.Requester != "client:mcportal" || c.Run.Display.RequestedBy != "" {
		t.Errorf("title %q, display %+v", c.Run.Title, c.Run.Display)
	}
	if e := en.requestedAudit(c.Run.ID); strings.Contains(e.Details, "requested_by") {
		t.Errorf("audit names an invalid requester: %+v", e)
	}
}

// A user asks in their own name, whatever the parameter says.
func TestDisplayOfARequestOfAUser(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(displayAction())
	c, err := en.e.RequestFixed(t.Context(), Requester{UserID: "u1", Actor: "user:alice"}, "unlock", map[string]any{"server": "s", "bot": "homey"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if d := c.Run.Display; d.Requester != "user:alice" || d.RequestedBy != "" {
		t.Errorf("display %+v", d)
	}
	if e := en.requestedAudit(c.Run.ID); strings.Contains(e.Details, "requested_by") {
		t.Errorf("audit: %+v", e)
	}
}

func TestDisplayRevertRunHasNone(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(displayAction())
	c, err := en.e.RequestFixed(t.Context(), portal, "unlock", map[string]any{"server": "s", "bot": "homey"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.approve(c.Run.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	if r := en.wait(c.Run.ID); r.State != store.StateSucceeded {
		t.Fatalf("run ended as %s: %s", r.State, r.Message)
	}
	rev, err := en.requestRevert(c.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Run.Kind != action.KindRevert || rev.Run.Display != nil || rev.Run.Title != "Revert: Unlock a server" {
		t.Errorf("revert run: kind %s, title %q, display %+v", rev.Run.Kind, rev.Run.Title, rev.Run.Display)
	}
}

func TestDisplayNoneWithoutTheBlock(t *testing.T) {
	en := newEnv(t, nil)
	a := displayAction()
	a.Display = nil
	en.addAction(a)
	c, err := en.e.RequestFixed(t.Context(), portal, "unlock", map[string]any{"server": "s", "bot": "homey"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.Display != nil || c.Run.Title != "Unlock a server" {
		t.Errorf("title %q, display %+v", c.Run.Title, c.Run.Display)
	}
	if e := en.requestedAudit(c.Run.ID); strings.Contains(e.Details, "requested_by") {
		t.Errorf("audit: %+v", e)
	}
}

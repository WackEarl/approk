package server

import (
	"net/http"
	"slices"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/engine"
)

// probeView is the live status of one probe as the pages show it.
type probeView struct {
	Key    string
	Label  string
	State  string // ok, failed, unknown, or pending (not probed yet)
	Text   string
	Detail string
	// Checked is the time of the result (RFC 3339), empty while pending.
	Checked string
}

var probeText = map[string]string{
	engine.ProbeOK:      "ok",
	engine.ProbeFailed:  "not ok",
	engine.ProbeUnknown: "unknown",
	"pending":           "checking…",
}

func (s *Server) probeView(key string) probeView {
	v := probeView{Key: key, Label: s.e.ProbeTitle(key), State: "pending", Text: probeText["pending"]}
	if r, ok := s.e.ProbeCached(key); ok {
		v.State, v.Text, v.Detail = r.State, probeText[r.State], r.Detail
		v.Checked = r.CheckedAt.UTC().Format(time.RFC3339)
	}
	return v
}

// probeViews returns the status probes of an action with their last
// results. The pages show them at once and a script fills in what is
// missing; nothing here waits for a target.
func (s *Server) probeViews(a *action.Action) []probeView {
	var out []probeView
	for _, k := range engine.ActionProbes(a) {
		out = append(out, s.probeView(k))
	}
	return out
}

// webProbe answers GET /probes/{alias}/{name}: the live status of one probe
// as JSON. It serves only probes that an action shows, uses the cache of
// the engine (refresh=1 asks for a newer result, but never within 5 s of
// the last run) and never takes parameters, so the caller cannot influence
// what is probed.
func (s *Server) webProbe(w http.ResponseWriter, r *http.Request, _ *principal) error {
	key := r.PathValue("alias") + "/" + r.PathValue("name")
	if !slices.Contains(s.e.ProbeKeys(), key) {
		return engine.ErrNotFound
	}
	res, err := s.e.Probe(r.Context(), key, r.URL.Query().Get("refresh") == "1")
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

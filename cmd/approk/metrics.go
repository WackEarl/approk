package main

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/metrics"
	"github.com/WackEarl/approk/internal/store"
)

// scrapeTimeout bounds the database queries of one scrape.
const scrapeTimeout = 2 * time.Second

// activeStates are the run states in which approk still has work to do.
var activeStates = []string{store.StateQueued, store.StateRunning, store.StateReverting, store.StateRestarting}

// approkMetrics are approk's metrics. Labels come from small, fixed sets
// (outcomes, results, route classes, status classes, the version); no user
// or client names, action names, run IDs, paths, addresses or secrets ever
// become a label or a sample.
type approkMetrics struct {
	reg         *metrics.Registry
	st          *store.Store
	decided     *metrics.Counter
	created     *metrics.Counter
	finished    *metrics.Counter
	logins      *metrics.Counter
	callbacks   *metrics.Counter
	submissions *metrics.Counter
	http        *metrics.Counter
}

func newApprokMetrics(version string, st *store.Store) *approkMetrics {
	reg := metrics.New()
	m := &approkMetrics{
		reg: reg,
		st:  st,
		created: reg.NewCounter("approk_approval_requests_created_total",
			"Approval requests created for runs since the start."),
		decided: reg.NewCounter("approk_approval_requests_decided_total",
			"Approval requests that were decided since the start, by outcome (approved, denied, expired, cancelled or stale).",
			"outcome"),
		finished: reg.NewCounter("approk_runs_finished_total",
			"Runs that reached a final state since the start, by state.",
			"state"),
		logins: reg.NewCounter("approk_logins_total",
			"Sign-in attempts by outcome (succeeded, failed or throttled).",
			"outcome"),
		submissions: reg.NewCounter("approk_action_submissions_total",
			"Submitted versions of saved actions by outcome (created, approved, denied or expired) since the start.",
			"outcome"),
		callbacks: reg.NewCounter("approk_callback_deliveries_total",
			"Callback deliveries by final result (delivered, failed after all attempts, or dropped because the queue was full).",
			"result"),
		http: reg.NewCounter("approk_http_requests_total",
			"HTTP requests on the main address by route class (api, mcp, web, static, probe, other) and status class (1xx to 5xx).",
			"route", "status"),
	}
	reg.NewGaugeFunc("approk_build_info", "Version of this approk; the value is always 1.",
		[]string{"version"}, func() []metrics.Sample { return []metrics.Sample{{Values: []string{version}, Value: 1}} })
	reg.NewGaugeFunc("approk_approval_requests_pending", "Approval requests of runs that wait for a decision now.",
		nil, func() []metrics.Sample {
			ctx, cancel := context.WithTimeout(context.Background(), scrapeTimeout)
			defer cancel()
			list, err := st.PendingApprovals(ctx)
			if err != nil {
				return nil
			}
			return []metrics.Sample{{Value: float64(len(list))}}
		})
	reg.NewGaugeFunc("approk_action_submissions_pending", "Submitted versions of saved actions that wait for a decision now.",
		nil, func() []metrics.Sample {
			ctx, cancel := context.WithTimeout(context.Background(), scrapeTimeout)
			defer cancel()
			list, err := st.PendingSavedVersions(ctx)
			if err != nil {
				return nil
			}
			return []metrics.Sample{{Value: float64(len(list))}}
		})
	reg.NewGaugeFunc("approk_runs_active", "Runs that are queued, running, reverting or waiting for approk to restart now.",
		nil, func() []metrics.Sample {
			ctx, cancel := context.WithTimeout(context.Background(), scrapeTimeout)
			defer cancel()
			n, err := st.CountRunsInStates(ctx, activeStates)
			if err != nil {
				return nil
			}
			return []metrics.Sample{{Value: float64(n)}}
		})
	return m
}

// onEvent counts engine events (engine.OnEvent). It does not block: the
// lookups it needs run in the background.
func (m *approkMetrics) onEvent(ev engine.Event) {
	switch ev.Name {
	case engine.EventApprovalRequested:
		if !ev.Released { // after a hold it was counted when it was held
			m.created.Inc()
		}
	case engine.EventApprovalHeld:
		m.created.Inc()
	case engine.EventApproved:
		m.decided.Inc("approved")
	case engine.EventDenied:
		m.decided.Inc("denied")
		m.finished.Inc(store.StateDenied)
	case engine.EventExpired:
		m.decided.Inc("expired")
		// Deny and expire end the run but do not emit EventRunFinished.
		m.finished.Inc(store.StateExpired)
	case engine.EventSubmissionRequested:
		m.submissions.Inc("created")
	case engine.EventSubmissionApproved:
		m.submissions.Inc("approved")
	case engine.EventSubmissionDenied:
		m.submissions.Inc("denied")
	case engine.EventSubmissionExpired:
		m.submissions.Inc("expired")
	case engine.EventRunFinished:
		// A lookup in the database; it must not hold up the engine.
		go m.runFinished(ev.RunID)
	}
}

// runFinished counts a finished run by its state. A run that ended as
// cancelled or stale while it waited for approval also closes its approval
// request, which gets no event of its own.
func (m *approkMetrics) runFinished(runID string) {
	ctx, cancel := context.WithTimeout(context.Background(), scrapeTimeout)
	defer cancel()
	r, err := m.st.GetRun(ctx, runID)
	if err != nil || !store.Final(r.State) {
		return
	}
	m.finished.Inc(r.State)
	if r.State != store.StateCancelled && r.State != store.StateStale {
		return
	}
	// A cancelled approval is closed as cancelled and the run ends as
	// cancelled (nobody denied it); a stale one closes both as stale. A run that was cancelled
	// after its approval has no approval that was closed by the cancel, but
	// an approval of it was decided earlier, so only a pending run that is
	// cancelled lands here with its approval closed at the same time.
	ap, err := m.st.ApprovalByRun(ctx, runID)
	if err != nil {
		return
	}
	if (r.State == store.StateCancelled && ap.State == store.ApprovalCancelled) || (r.State == store.StateStale && ap.State == store.StateStale) {
		m.decided.Inc(r.State)
	}
}

func (m *approkMetrics) onLogin(outcome string)   { m.logins.Inc(outcome) }
func (m *approkMetrics) onCallback(result string) { m.callbacks.Inc(result) }

// routeClass maps a request path to one of a few fixed classes. mcpPath is
// the configured MCP endpoint.
func routeClass(path, mcpPath string) string {
	switch {
	case path == "/livez" || path == "/healthz" || path == "/readyz" || path == "/version" || path == "/metrics":
		return "probe"
	case strings.HasPrefix(path, "/api/"):
		return "api"
	case mcpPath != "" && (path == mcpPath || strings.HasPrefix(path, strings.TrimSuffix(mcpPath, "/")+"/")):
		return "mcp"
	case strings.HasPrefix(path, "/static/") || path == "/manifest.webmanifest" || path == "/sw.js":
		return "static"
	}
	// Pages of the web interface; anything else is not a route of approk.
	for _, p := range []string{"/", "/login", "/logout", "/approvals", "/submissions", "/actions", "/runs", "/audit", "/admin", "/account", "/documents", "/probes", "/decisions", "/status", "/inbox", "/formatted"} {
		if path == p || (p != "/" && strings.HasPrefix(path, p+"/")) {
			return "web"
		}
	}
	return "other"
}

// statusWriter records the status code of a response. It does not wrap
// Write: a response written without WriteHeader has status 200, which is
// what status 0 means here.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach flushing and deadlines of the
// underlying writer (the live log streams events).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// handler wraps the server: it counts requests and, when main is set,
// serves /metrics on the main address. Without main, GET /metrics is 404,
// like any unknown path.
// srv is the server itself (server.Server.Serve), not its ServeHTTP, which
// leads back here.
func (m *approkMetrics) handler(srv http.Handler, mcpPath string, main http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		if main != nil && r.URL.Path == "/metrics" {
			main.ServeHTTP(sw, r)
		} else {
			srv.ServeHTTP(sw, r)
		}
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		m.http.Inc(routeClass(r.URL.Path, mcpPath), strconv.Itoa(status/100)+"xx")
	})
}

// newMetricsServer builds the HTTP server of the separate metrics address
// with the same timeouts as the main server, so that slow or idle clients
// cannot hold its connections open.
func newMetricsServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute}
}

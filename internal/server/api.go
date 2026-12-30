package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/WackEarl/approk/api"
	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

type apiHandler func(w http.ResponseWriter, r *http.Request, p *principal) error

// access levels for API routes.
const (
	anyCaller   = iota // client token or user session
	userOnly           // user session (any role)
	approverReq        // user session with approver or admin role
	adminReq           // user session with admin role
)

func (s *Server) api(level int, h apiHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := s.identify(r)
		if p == nil {
			writeError(w, errf(http.StatusUnauthorized, "unauthorized", "authentication required"))
			return
		}
		if !csrfOK(r, p) {
			writeError(w, errf(http.StatusForbidden, "csrf", "missing or invalid CSRF token"))
			return
		}
		switch {
		case level >= userOnly && p.user == nil:
			writeError(w, errf(http.StatusForbidden, "user_session_required", "this endpoint needs a user session; API tokens cannot use it"))
			return
		case level == approverReq && !p.canApprove(), level == adminReq && !p.isAdmin():
			writeError(w, errf(http.StatusForbidden, "forbidden", "your role does not allow this"))
			return
		}
		if err := h(w, r, p); err != nil {
			writeError(w, s.toAPIError(err))
		}
	}
}

func (s *Server) routesAPI() {
	m := s.mux
	live := func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	}
	m.HandleFunc("GET /livez", live)
	m.HandleFunc("GET /healthz", live) // deprecated alias of /livez
	m.HandleFunc("GET /readyz", s.readyz)
	m.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{"version": s.version})
	})
	m.HandleFunc("GET /api/v1/openapi.yaml", s.api(anyCaller, func(w http.ResponseWriter, _ *http.Request, _ *principal) error {
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(api.Spec) // the client may have gone away; nothing to do about it
		return nil
	}))

	m.HandleFunc("POST /api/v1/auth/login", s.apiLogin)
	m.HandleFunc("POST /api/v1/auth/logout", s.api(userOnly, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		s.logout(w, r, p)
		writeJSON(w, 200, map[string]string{"status": "logged out"})
		return nil
	}))
	m.HandleFunc("GET /api/v1/me", s.api(anyCaller, s.apiMe))

	m.HandleFunc("GET /api/v1/actions", s.api(anyCaller, s.apiActions))
	m.HandleFunc("GET /api/v1/actions/{id}", s.api(anyCaller, s.apiAction))
	m.HandleFunc("POST /api/v1/actions/{id}/runs", s.api(anyCaller, s.apiRequestRun))
	m.HandleFunc("POST /api/v1/actions/{id}/disable", s.api(approverReq, s.apiSavedState(store.SavedDisabled)))
	m.HandleFunc("POST /api/v1/actions/{id}/enable", s.api(approverReq, s.apiSavedState(store.SavedActive)))
	m.HandleFunc("DELETE /api/v1/actions/{id}", s.api(approverReq, s.apiSavedState(store.SavedDeleted)))
	m.HandleFunc("POST /api/v1/actions/{id}/standing/revoke", s.api(approverReq, s.apiStanding(true)))
	m.HandleFunc("POST /api/v1/actions/{id}/standing/restore", s.api(approverReq, s.apiStanding(false)))

	m.HandleFunc("POST /api/v1/action-submissions", s.api(anyCaller, s.apiSubmitAction))
	m.HandleFunc("GET /api/v1/action-submissions/{id}", s.api(anyCaller, s.apiSubmission))
	m.HandleFunc("POST /api/v1/action-submissions/{id}/approve", s.api(approverReq, s.apiSubmissionDecide(true)))
	m.HandleFunc("POST /api/v1/action-submissions/{id}/deny", s.api(approverReq, s.apiSubmissionDecide(false)))

	m.HandleFunc("POST /api/v1/runs", s.api(anyCaller, s.apiSubmitAdhoc))
	m.HandleFunc("GET /api/v1/runs", s.api(anyCaller, s.apiRuns))
	m.HandleFunc("GET /api/v1/runs/{id}", s.api(anyCaller, s.apiRun))
	m.HandleFunc("GET /api/v1/runs/{id}/logs", s.api(anyCaller, s.apiLogs))
	m.HandleFunc("POST /api/v1/runs/{id}/cancel", s.api(anyCaller, s.apiCancel))
	m.HandleFunc("POST /api/v1/runs/{id}/dry-run", s.api(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		if err := s.e.StartDryRun(r.Context(), r.PathValue("id"), p.user); err != nil {
			return err
		}
		writeJSON(w, 202, map[string]string{"status": "dry run started"})
		return nil
	}))
	m.HandleFunc("POST /api/v1/runs/{id}/request-again", s.api(approverReq, s.apiRequestAgain))
	m.HandleFunc("POST /api/v1/runs/{id}/revert", s.api(approverReq, s.apiRevert))
	m.HandleFunc("POST /api/v1/runs/{id}/request-revert", s.api(anyCaller, s.apiRequestRevert))
	m.HandleFunc("GET /api/v1/runs/{id}/target-status", s.api(userOnly, s.apiTargetStatus))
	m.HandleFunc("POST /api/v1/runs/{id}/release-locks", s.api(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		released, err := s.e.ReleaseLocks(r.Context(), r.PathValue("id"), p.user)
		if err != nil {
			return err
		}
		status := "locks released"
		if len(released) == 0 {
			status = "no locks to release"
		}
		writeJSON(w, 200, map[string]any{"status": status, "released": nonNil(released)})
		return nil
	}))

	m.HandleFunc("GET /api/v1/approvals", s.api(userOnly, func(w http.ResponseWriter, r *http.Request, _ *principal) error {
		items, err := s.inbox(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]any{"approvals": nonNil(items)})
		return nil
	}))
	m.HandleFunc("GET /api/v1/approvals/{id}", s.api(userOnly, s.apiApproval))
	m.HandleFunc("POST /api/v1/approvals/{id}/approve", s.api(approverReq, s.apiApprove))
	m.HandleFunc("POST /api/v1/approvals/{id}/deny", s.api(approverReq, s.apiDeny))

	m.HandleFunc("GET /api/v1/audit", s.api(anyCaller, s.apiAudit))

	m.HandleFunc("GET /api/v1/admin/users", s.api(adminReq, func(w http.ResponseWriter, r *http.Request, _ *principal) error {
		us, err := s.st.Users(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]any{"users": nonNil(us)})
		return nil
	}))
	m.HandleFunc("POST /api/v1/admin/users", s.api(adminReq, s.apiCreateUser))
	m.HandleFunc("DELETE /api/v1/admin/users/{id}", s.api(adminReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		if r.PathValue("id") == p.user.ID {
			return &action.ValidationError{Problems: []string{"you cannot disable yourself"}}
		}
		if err := admin.SetUserDisabled(r.Context(), s.st, p.actor(), r.PathValue("id"), true); err != nil {
			return err
		}
		writeJSON(w, 200, map[string]string{"status": "disabled"})
		return nil
	}))
	m.HandleFunc("GET /api/v1/admin/clients", s.api(adminReq, func(w http.ResponseWriter, r *http.Request, _ *principal) error {
		cs, err := s.st.Clients(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]any{"clients": nonNil(cs)})
		return nil
	}))
	m.HandleFunc("POST /api/v1/admin/clients", s.api(adminReq, s.apiCreateClient))
	m.HandleFunc("DELETE /api/v1/admin/clients/{id}", s.api(adminReq, s.apiRevokeClient))
	m.HandleFunc("POST /api/v1/admin/clients/{id}/rotate", s.api(adminReq, s.apiRotateClient))
	m.HandleFunc("POST /api/v1/admin/reload", s.api(adminReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		c, err := s.e.Reload(r.Context())
		if err != nil {
			return err
		}
		s.audit(r.Context(), p.actor(), "config_reloaded", "", "", "")
		writeJSON(w, 200, validationReport(c))
		return nil
	}))
	m.HandleFunc("GET /api/v1/admin/validation", s.api(adminReq, func(w http.ResponseWriter, _ *http.Request, _ *principal) error {
		writeJSON(w, 200, validationReport(s.e.Catalog()))
		return nil
	}))
}

func nonNil[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

type validationEntry struct {
	Path     string   `json:"path"`
	ActionID string   `json:"action_id,omitempty"`
	OK       bool     `json:"ok"`
	Error    string   `json:"error,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

func validationReport(c *engine.Catalog) map[string]any {
	var out []validationEntry
	for _, l := range c.Loaded {
		e := validationEntry{Path: l.Path, OK: l.Err == nil}
		if l.Action != nil {
			e.ActionID = l.Action.ID
		}
		if l.Err != nil {
			e.Error = l.Err.Error()
		}
		if l.Result != nil {
			e.Warnings = l.Result.Warnings
		}
		out = append(out, e)
	}
	return map[string]any{"loaded_at": c.At, "files": nonNil(out)}
}

func (s *Server) apiLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTP     string `json:"totp"` // authenticator or recovery code
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, s.toAPIError(err))
		return
	}
	u, csrf, err := s.login(w, r, in.Username, in.Password, in.TOTP)
	switch {
	case errors.Is(err, errNeedCode):
		writeError(w, errf(http.StatusUnauthorized, "totp_required", err.Error()))
	case errors.Is(err, errBadCode):
		writeError(w, errf(http.StatusUnauthorized, "bad_totp", err.Error()))
	case errors.Is(err, errThrottled):
		writeError(w, errf(http.StatusTooManyRequests, "throttled", err.Error()))
	case errors.Is(err, errBadLogin):
		writeError(w, errf(http.StatusUnauthorized, "bad_login", err.Error()))
	case err != nil:
		writeError(w, s.toAPIError(err))
	default:
		writeJSON(w, 200, map[string]any{"user": u, "csrf_token": csrf})
	}
}

func (s *Server) apiMe(w http.ResponseWriter, _ *http.Request, p *principal) error {
	if p.client != nil {
		writeJSON(w, 200, map[string]any{"client": p.client})
	} else {
		writeJSON(w, 200, map[string]any{"user": p.user, "csrf_token": p.session.CSRF})
	}
	return nil
}

func (s *Server) lookupAction(p *principal, id string) (*action.Action, *engine.Catalog, error) {
	c := s.e.Catalog()
	a, ok := c.Actions[id]
	if !ok || (p.client != nil && !engine.AllowedAction(p.client.Permissions.Actions, a)) {
		return nil, c, engine.ErrNotFound
	}
	return a, c, nil
}

func (s *Server) apiActions(w http.ResponseWriter, _ *http.Request, p *principal) error {
	c := s.e.Catalog()
	var out []actionSummary
	for _, a := range visibleActions(p, c) {
		out = append(out, summarize(a, c).forCaller(p))
	}
	writeJSON(w, 200, map[string]any{"actions": nonNil(out)})
	return nil
}

func (s *Server) apiAction(w http.ResponseWriter, r *http.Request, p *principal) error {
	a, c, err := s.lookupAction(p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"summary": summarize(a, c).forCaller(p), "definition": action.WithoutSecretDefaults(a), "code_hash": action.CodeHash(a)})
	return nil
}

// runResponse is the answer to a run request.
type runResponse struct {
	RunID       string   `json:"run_id"`
	State       string   `json:"state"`
	ApprovalURL string   `json:"approval_url,omitempty"`
	Warnings    []string `json:"warnings"`
	Deduped     bool     `json:"deduped,omitempty"`
	// ReviewHoldUntil is set while the approval is held for its reviews
	// (review.hold_until_answered): approvers are not told about it before
	// the reviews are answered or this time has passed.
	ReviewHoldUntil *time.Time `json:"review_hold_until,omitempty"`
}

// holdUntil is the end of the review hold of ap, or nil when it is not held.
func holdUntil(ap *store.Approval) *time.Time {
	if !ap.Held() {
		return nil
	}
	t := ap.HoldUntil
	return &t
}

func (s *Server) respondCreated(ctx context.Context, w http.ResponseWriter, c *engine.Created) {
	resp := runResponse{RunID: c.Run.ID, State: c.Run.State, Warnings: nonNil(c.Warnings), Deduped: c.Deduped}
	if r, err := s.st.GetRun(ctx, c.Run.ID); err == nil {
		resp.State = r.State
	}
	if ap, err := s.st.ApprovalByRun(ctx, c.Run.ID); err == nil {
		resp.ApprovalURL = strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/approvals/" + ap.ID
		resp.ReviewHoldUntil = holdUntil(ap)
	}
	status := http.StatusCreated
	if c.Deduped {
		status = http.StatusOK
	}
	writeJSON(w, status, resp)
}

func (s *Server) apiRequestRun(w http.ResponseWriter, r *http.Request, p *principal) error {
	if p.user != nil && !p.canApprove() {
		return errf(http.StatusForbidden, "forbidden", "viewers cannot start actions")
	}
	if _, _, err := s.lookupAction(p, r.PathValue("id")); err != nil {
		return err
	}
	var in struct {
		Params map[string]any `json:"params"`
		Reason string         `json:"reason"`
		Ticket string         `json:"ticket"`
		DryRun bool           `json:"dry_run"`
		// ApprovalTTL shortens the approval time to live, for example "15m".
		ApprovalTTL string `json:"approval_ttl"`
		// DocumentID names a shared document for the approver.
		DocumentID string `json:"document_id"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	req := p.requester()
	req.DocumentID = in.DocumentID
	var err error
	if req.ApprovalTTL, err = engine.ParseApprovalTTL(in.ApprovalTTL); err != nil {
		return err
	}
	c, err := s.e.RequestFixed(r.Context(), req, r.PathValue("id"), in.Params, in.Reason, in.Ticket, in.DryRun)
	if err != nil {
		return err
	}
	s.respondCreated(r.Context(), w, c)
	return nil
}

func (s *Server) apiSubmitAdhoc(w http.ResponseWriter, r *http.Request, p *principal) error {
	if p.client != nil && !p.client.Permissions.SubmitAdhoc {
		return errf(http.StatusForbidden, "forbidden", "client lacks the submit_adhoc right")
	}
	if p.user != nil && !p.canApprove() {
		return errf(http.StatusForbidden, "forbidden", "viewers cannot submit scripts")
	}
	var sub action.Submission
	if err := decodeJSON(r, &sub); err != nil {
		return err
	}
	c, err := s.e.SubmitAdhoc(r.Context(), p.requester(), &sub)
	if err != nil {
		return err
	}
	s.respondCreated(r.Context(), w, c)
	return nil
}

func (s *Server) apiSavedState(state string) apiHandler {
	return func(w http.ResponseWriter, r *http.Request, p *principal) error {
		if err := s.e.SetSavedState(r.Context(), r.PathValue("id"), state, p.user); err != nil {
			return err
		}
		writeJSON(w, 200, map[string]string{"id": r.PathValue("id"), "state": state})
		return nil
	}
}

// openRun is a run that waits (queued or restarting); the answer to a
// revocation names them, because the revocation does not stop them.
type openRun struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	ClientID  string    `json:"client_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// openRuns lists the open runs the answer of a revocation names, at most
// engine.OpenRunsLimit. The first bool says that there are more. The second
// says that the list could not be read: it is empty then, and more is true,
// so that a client does not take it for "none are open".
func openRuns(o engine.OpenRuns) (runs []openRun, more, unknown bool) {
	runs = make([]openRun, 0, len(o.Runs))
	for _, r := range o.Runs {
		runs = append(runs, openRun{ID: r.ID, State: r.State, ClientID: r.ClientID, CreatedAt: r.CreatedAt})
	}
	return runs, o.More || o.Unknown, o.Unknown
}

// apiStanding ends (revoke) or takes back (restore) the standing approval of
// an action with approval: none. Users only; a client never can. Restore
// takes an optional {"version": ...}: the version the caller saw.
func (s *Server) apiStanding(revoke bool) apiHandler {
	return func(w http.ResponseWriter, r *http.Request, p *principal) error {
		id := r.PathValue("id")
		out := map[string]any{}
		if revoke {
			open, err := s.e.RevokeStanding(r.Context(), id, p.user)
			if err != nil {
				return err
			}
			out["open_runs"], out["open_runs_more"], out["open_runs_unknown"] = openRuns(open)
		} else {
			var in struct {
				Version string `json:"version"`
			}
			if r.ContentLength != 0 {
				if err := decodeJSON(r, &in); err != nil {
					return err
				}
			}
			if err := s.e.RestoreStanding(r.Context(), id, p.user, in.Version); err != nil {
				return err
			}
		}
		c := s.e.Catalog()
		out["summary"] = summarize(c.Actions[id], c)
		writeJSON(w, 200, out)
		return nil
	}
}

func (s *Server) apiSubmitAction(w http.ResponseWriter, r *http.Request, p *principal) error {
	if p.client == nil || !p.client.Permissions.SubmitAction {
		return errf(http.StatusForbidden, "forbidden", "needs a client with the submit_action right")
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return errf(http.StatusRequestEntityTooLarge, "too_large", "request body too large")
	}
	v, dedup, err := s.e.SubmitAction(r.Context(), p.requester(), body)
	if err != nil {
		return err
	}
	status := http.StatusCreated
	if dedup {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"submission_id": v.ID, "action_id": v.ActionID, "state": v.State,
		"version_no": v.VersionNo, "warnings": nonNil(v.Warnings), "deduped": dedup,
		"approval_url": strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/submissions/" + v.ID})
	return nil
}

func (s *Server) apiSubmission(w http.ResponseWriter, r *http.Request, p *principal) error {
	v, err := s.st.SavedVersionByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if p.client != nil && v.ClientID != p.client.ID {
		return engine.ErrNotFound
	}
	out := map[string]any{"submission": v}
	s.addSubmissionVotes(r.Context(), out, v)
	if p.user != nil {
		if a, err := engine.SubmissionAction(v); err == nil {
			out["definition"] = action.WithoutSecretDefaults(a)
		}
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) apiSubmissionDecide(approve bool) apiHandler {
	return func(w http.ResponseWriter, r *http.Request, p *principal) error {
		id := r.PathValue("id")
		var in struct {
			Comment string `json:"comment"`
			// Reason is the old name of comment (deny only).
			Reason string `json:"reason"`
		}
		// Approving needed no body before the comment: an empty one is fine.
		if r.ContentLength != 0 {
			if err := decodeJSON(r, &in); err != nil {
				return err
			}
		}
		if approve {
			if err := s.e.ApproveSubmission(r.Context(), id, p.user, in.Comment); err != nil {
				return err
			}
		} else {
			if err := s.e.DenySubmission(r.Context(), id, p.user, decisionText(in.Comment, in.Reason)); err != nil {
				return err
			}
		}
		v, err := s.st.SavedVersionByID(r.Context(), id)
		if err != nil {
			return err
		}
		out := map[string]any{"submission": v}
		s.addSubmissionVotes(r.Context(), out, v)
		writeJSON(w, 200, out)
		return nil
	}
}

// addSubmissionVotes adds the approvals a storage review has and needs
// (approvals.min_approvals) to an API answer. While the review is open only
// the votes of active approvers count (a vote has counts: false when its
// user is none any more), like on the page and in the inbox.
func (s *Server) addSubmissionVotes(ctx context.Context, out map[string]any, sv *store.SavedVersion) {
	votes, err := s.st.SubmissionVotes(ctx, sv.ID)
	if err != nil {
		s.log.Warn("submission votes", "submission", sv.ID, "error", err)
		return
	}
	given := 0
	for _, v := range votes {
		if v.Decision == "approve" && (v.Counts || sv.State != store.VersionPending) {
			given++
		}
	}
	out["approvals_given"], out["approvals_required"], out["votes"] = given, s.e.RequiredApprovals(), votes
}

func (s *Server) apiRuns(w http.ResponseWriter, r *http.Request, p *principal) error {
	f := store.RunFilter{ActionID: r.URL.Query().Get("action"), Limit: atoi(r.URL.Query().Get("limit"), 100)}
	if st := r.URL.Query().Get("state"); st != "" {
		f.States = strings.Split(st, ",")
	}
	if p.client != nil && !p.client.Permissions.ReadAllRuns {
		f.ClientID = p.client.ID
	}
	runs, err := s.st.ListRuns(r.Context(), f)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"runs": nonNil(runs)})
	return nil
}

func atoi(s string, d int) int {
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return min(n, 1000)
	}
	return d
}

func (s *Server) visibleRun(ctx context.Context, p *principal, id string) (*store.Run, error) {
	run, err := s.st.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if !canSeeRun(p, run) {
		return nil, engine.ErrNotFound
	}
	return run, nil
}

func (s *Server) apiRun(w http.ResponseWriter, r *http.Request, p *principal) error {
	run, err := s.visibleRun(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	out := map[string]any{"run": run}
	if plan := s.e.RemainingRevert(run); len(plan.Parts) > 0 {
		out["remaining_revert"] = plan
	}
	if v := s.revertRunView(r.Context(), run, nil); v.Offered() {
		if run.State == store.StateSucceeded && run.RevertOf == "" {
			out["revert_plan"] = v.Plan
		}
		var reverts []revertRef
		for _, rr := range v.Reverts {
			if canSeeRun(p, rr) {
				reverts = append(reverts, revertRef{RunID: rr.ID, State: rr.State, CreatedAt: rr.CreatedAt})
			}
		}
		if len(reverts) > 0 {
			out["revert_runs"] = reverts
		}
	}
	if ap, err := s.st.ApprovalByRun(r.Context(), run.ID); err == nil {
		ap.Required = s.e.RequiredApprovals()
		out["approval"] = ap
		out["approval_url"] = strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/approvals/" + ap.ID
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) apiLogs(w http.ResponseWriter, r *http.Request, p *principal) error {
	run, err := s.visibleRun(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	a, _ := engine.LoadArchivedAction(run)
	q := r.URL.Query()
	text, truncated, err := readLog(run, a, q.Get("part"), atoi(q.Get("max_lines"), 500), q.Get("dry_run") == "true")
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"run_id": run.ID, "part": q.Get("part"), "log": text, "truncated": truncated})
	return nil
}

func (s *Server) apiCancel(w http.ResponseWriter, r *http.Request, p *principal) error {
	run, err := s.visibleRun(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	switch {
	case p.client != nil && (!p.client.Permissions.Cancel || run.ClientID != p.client.ID):
		return errf(http.StatusForbidden, "forbidden", "client may only cancel its own runs with the cancel right")
	case p.user != nil && !p.canApprove():
		return errf(http.StatusForbidden, "forbidden", "viewers cannot cancel runs")
	}
	if err := s.e.Cancel(r.Context(), run.ID, p.actor()); err != nil {
		return err
	}
	writeJSON(w, 202, map[string]string{"status": "cancel requested"})
	return nil
}

func (s *Server) apiTargetStatus(w http.ResponseWriter, r *http.Request, _ *principal) error {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	st, err := s.e.TargetStatus(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	locks, _ := s.st.LocksOf(ctx, r.PathValue("id"))
	writeJSON(w, 200, map[string]any{"executors": st, "locks": nonNil(locks)})
	return nil
}

// approvalDetail is everything a human needs to decide.
type approvalDetail struct {
	Approval *store.Approval `json:"approval"`
	Run      *store.Run      `json:"run"`
	Action   *action.Action  `json:"action"`
	// Blocked is set while the approval is still pending in the database but
	// cannot be decided: its isolation changed and closing it as stale failed.
	// Every attempt to decide it is refused until that is resolved.
	Blocked string `json:"blocked,omitempty"`
	// Reviews are the opinions of other clients about the run. They are a
	// hint; a failed one needs one more confirmation to approve.
	Reviews []reviewEntry `json:"reviews,omitempty"`
}

func (s *Server) approvalDetail(ctx context.Context, id string) (*approvalDetail, error) {
	// Closes a pending approval as stale if its isolation changed. Closing
	// it as stale is the normal outcome and is not logged; other failures
	// are. The approval itself is still shown and approving rechecks.
	blocked := ""
	if err := s.e.CheckApproval(ctx, id); err != nil {
		if errors.Is(err, engine.ErrConflict) {
			blocked = strings.TrimPrefix(err.Error(), engine.ErrConflict.Error()+": ")
		} else if !errors.Is(err, engine.ErrNotFound) && !errors.Is(err, store.ErrNotFound) {
			s.log.Warn("approval check failed", "approval", id, "error", err)
		}
	}
	ap, err := s.st.GetApproval(ctx, id)
	if err != nil {
		return nil, err
	}
	run, err := s.st.GetRun(ctx, ap.RunID)
	if err != nil {
		return nil, err
	}
	a, err := engine.LoadArchivedAction(run)
	if err != nil {
		return nil, err
	}
	if ap.State != "pending" {
		blocked = "" // closed (for example as stale): the page shows its state
	}
	reviews, err := s.reviewEntries(ctx, run)
	if err != nil {
		return nil, err
	}
	ap.Required = s.e.RequiredApprovals()
	return &approvalDetail{Approval: ap, Run: run, Action: a, Blocked: blocked, Reviews: reviews}, nil
}

func (s *Server) apiApproval(w http.ResponseWriter, r *http.Request, _ *principal) error {
	d, err := s.approvalDetail(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	d.Action = action.WithoutSecretDefaults(d.Action)
	writeJSON(w, 200, d)
	return nil
}

func (s *Server) apiApprove(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Categories    map[string]action.Category `json:"categories"`
		Backup        bool                       `json:"backup"`
		DoubleConfirm bool                       `json:"double_confirm"`
		// ConfirmFailedReview approves although a review of the run failed.
		ConfirmFailedReview bool `json:"confirm_failed_review"`
		// Comment is an optional text for the requester, up to 2000 characters.
		Comment string `json:"comment"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	if err := s.e.CheckApproval(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	if err := s.e.Approve(r.Context(), r.PathValue("id"), p.user, engine.ApprovalInput{Categories: in.Categories, BackupEnabled: in.Backup, DoubleConfirm: in.DoubleConfirm, ConfirmFailedReview: in.ConfirmFailedReview, Comment: in.Comment}); err != nil {
		return err
	}
	ap, _ := s.st.GetApproval(r.Context(), r.PathValue("id"))
	if ap != nil {
		ap.Required = s.e.RequiredApprovals()
	}
	writeJSON(w, 200, map[string]any{"approval": ap})
	return nil
}

// decisionText is the comment of a decision: comment, or its old name reason.
func decisionText(comment, reason string) string {
	if comment != "" {
		return comment
	}
	return reason
}

func (s *Server) apiDeny(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Comment string `json:"comment"`
		// Reason is the old name of comment.
		Reason string `json:"reason"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	if err := s.e.Deny(r.Context(), r.PathValue("id"), p.user, decisionText(in.Comment, in.Reason)); err != nil {
		return err
	}
	ap, _ := s.st.GetApproval(r.Context(), r.PathValue("id"))
	if ap != nil {
		ap.Required = s.e.RequiredApprovals()
	}
	writeJSON(w, 200, map[string]any{"approval": ap})
	return nil
}

func auditFilter(r *http.Request) (store.AuditFilter, error) {
	q := r.URL.Query()
	f := store.AuditFilter{Query: q.Get("q"), Actor: q.Get("actor"), Event: q.Get("event"), RunID: q.Get("run"),
		ActionID: q.Get("action"), Limit: atoi(q.Get("limit"), 200)}
	parse := func(name string) (time.Time, error) {
		v := q.Get(name)
		if v == "" {
			return time.Time{}, nil
		}
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02"} {
			if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
				return t, nil
			}
		}
		return time.Time{}, errf(http.StatusBadRequest, "bad_request", name+" is not a valid time: use RFC 3339, YYYY-MM-DDTHH:MM or YYYY-MM-DD")
	}
	var err error
	if f.From, err = parse("from"); err != nil {
		return f, err
	}
	if f.To, err = parse("to"); err != nil {
		return f, err
	}
	if !f.To.IsZero() && len(q.Get("to")) == len("2006-01-02") {
		f.To = f.To.Add(24*time.Hour - time.Nanosecond)
	}
	return f, nil
}

func (s *Server) apiAudit(w http.ResponseWriter, r *http.Request, p *principal) error {
	if p.client != nil && !p.client.Permissions.ReadAudit {
		return errf(http.StatusForbidden, "forbidden", "client lacks the read_audit right")
	}
	f, err := auditFilter(r)
	if err != nil {
		return err
	}
	es, err := s.st.SearchAudit(r.Context(), f)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"entries": nonNil(es)})
	return nil
}

func (s *Server) apiCreateUser(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
		confirmation
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	if err := admin.CheckNewUser(r.Context(), s.st, in.Username, in.Password, in.Role); err != nil {
		return err
	}
	if err := s.confirmAdmin(r.Context(), p, "create_user", in.confirmation); err != nil {
		return err
	}
	u, err := admin.CreateUser(r.Context(), s.st, p.actor(), in.Username, in.Password, in.Role)
	if err != nil {
		return err
	}
	writeJSON(w, 201, map[string]any{"user": u})
	return nil
}

func (s *Server) apiCreateClient(w http.ResponseWriter, r *http.Request, p *principal) error {
	// ask_decision is on unless the request says false (#548): a key that is
	// missing keeps the value that the struct has before it is decoded.
	in := struct {
		Name        string            `json:"name"`
		Permissions store.Permissions `json:"permissions"`
		confirmation
	}{Permissions: store.Permissions{AskDecision: true}}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	if err := admin.CheckNewClient(r.Context(), s.st, in.Name, in.Permissions); err != nil {
		return err
	}
	if err := s.confirmAdmin(r.Context(), p, "create_client", in.confirmation); err != nil {
		return err
	}
	c, tok, err := admin.CreateClient(r.Context(), s.st, p.actor(), in.Name, in.Permissions)
	if err != nil {
		return err
	}
	writeJSON(w, 201, map[string]any{"client": c, "token": tok})
	return nil
}

// readyTimeout bounds the database ping of the readiness probe.
const readyTimeout = 2 * time.Second

// readyz is the readiness probe: 200 only when startup finished and the
// database answers a ping in time, otherwise 503 without details.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.databaseReady(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not ready"})
}

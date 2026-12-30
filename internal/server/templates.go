package server

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"strings"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// Ad-hoc scripts as templates (docs/api.md, "Ad-hoc scripts as templates").
// The hint about similar earlier approvals and the form "Save as template"
// are for approvers; neither decides anything.

func (s *Server) routesTemplates() {
	m := s.mux
	m.HandleFunc("GET /api/v1/runs/{id}/similar", s.api(approverReq, s.apiSimilar))
	m.HandleFunc("POST /api/v1/runs/{id}/template", s.api(approverReq, s.apiSaveTemplate))
	m.HandleFunc("POST /runs/{id}/template", s.web(approverReq, s.webSaveTemplate))
}

// apiSimilar shows what resembles a run that was approved before: the number
// of similar approvals, the closest one and a diff against it. "similar" is
// null when there is nothing to show; "note" then says why if the run cannot
// be compared at all: its archive is gone (retention.archive) or does not
// match its code hash. That is an expected state, not a server error.
func (s *Server) apiSimilar(w http.ResponseWriter, r *http.Request, _ *principal) error {
	run, err := s.st.GetRun(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	a, err := engine.LoadArchivedAction(run)
	if err != nil {
		// Only these two are expected states. Anything else (permissions,
		// broken JSON) is a failure that the operator has to see.
		var note string
		switch {
		case errors.Is(err, fs.ErrNotExist):
			note = "The archive of this run is gone (retention.archive), so it cannot be compared."
		case errors.Is(err, engine.ErrArchiveMismatch):
			s.log.Warn("similar: archive of the run", "run", run.ID, "error", err)
			note = "The archive of this run does not match its code hash, so it cannot be compared."
		default:
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"similar": nil, "note": note})
		return nil
	}
	sim, err := s.e.SimilarApprovals(r.Context(), run, a)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"similar": sim})
	return nil
}

// inboxSimilar is the number of similar earlier approvals of the ad-hoc runs of
// the inbox page, by run ID. Like the hint on the approval page it is for
// approvers. It is not part of inbox(), which also feeds the API and the
// counter of every page. A card whose run cannot be compared has no number.
func (s *Server) inboxSimilar(ctx context.Context, p *principal, items []approvalItem) map[string]int {
	if !p.canApprove() {
		return nil
	}
	var ids []string
	for _, it := range items {
		if it.Type == "run" && it.Kind == action.KindAdhoc {
			ids = append(ids, it.RunID)
		}
	}
	counts, err := s.e.SimilarCounts(ctx, ids)
	if err != nil {
		s.log.Warn("inbox: similar approvals", "error", err)
	}
	return counts
}

// templateRequest is the body of POST /runs/{id}/template.
type templateRequest struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// apiSaveTemplate creates the storage review of a template from an approved
// ad-hoc run. It answers like POST /action-submissions.
func (s *Server) apiSaveTemplate(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in templateRequest
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	v, dedup, err := s.e.SaveRunAsAction(r.Context(), p.user, r.PathValue("id"), engine.TemplateInput(in))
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

// suggestTemplateID turns the title of a run into a proposal for the ID of
// its template: lower-case letters and digits, every run of anything else
// becomes one hyphen. It is empty when nothing usable is left.
func suggestTemplateID(title string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(title) {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			gap = true
			continue
		}
		if gap && b.Len() > 0 {
			b.WriteByte('-')
		}
		gap = false
		b.WriteRune(r)
	}
	id := b.String()
	if len(id) > 64 {
		id = strings.TrimRight(id[:64], "-")
	}
	return id
}

// suggestFreeTemplateID is suggestTemplateID, or empty when the ID already
// belongs to an action (the form would be refused) or cannot be looked up.
func (s *Server) suggestFreeTemplateID(ctx context.Context, title string) string {
	id := suggestTemplateID(title)
	if id == "" || s.e.Catalog().Actions[id] != nil {
		return ""
	}
	if _, err := s.st.SavedActionByID(ctx, id); !errors.Is(err, store.ErrNotFound) {
		return ""
	}
	return id
}

// webSaveTemplate is the form "Save as template" of the run page. It leads to
// the storage review, where a person reads the whole definition.
func (s *Server) webSaveTemplate(w http.ResponseWriter, r *http.Request, p *principal) error {
	in := engine.TemplateInput{ID: strings.TrimSpace(r.PostFormValue("id")), Title: strings.TrimSpace(r.PostFormValue("title")),
		Description: strings.TrimSpace(r.PostFormValue("description"))}
	v, dedup, err := s.e.SaveRunAsAction(r.Context(), p.user, r.PathValue("id"), in)
	if err != nil {
		return err
	}
	msg, kind := "Storage review created. Nothing is saved before you approve it.", ""
	if dedup {
		msg, kind = "This template is already waiting for its storage review.", kindNote
	}
	redirectKind(w, r, "/submissions/"+v.ID, kind, msg)
	return nil
}

// originView is where a storage review came from, for its page.
type originView struct {
	RunID     string
	CreatedBy string
}

// originOf returns the origin of a storage review, nil for one that a
// client submitted.
func (s *Server) originOf(r *http.Request, versionID string) (*originView, error) {
	o, err := s.st.OriginOfVersion(r.Context(), versionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &originView{RunID: o.RunID, CreatedBy: o.CreatedBy}, nil
}

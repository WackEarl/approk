package server

import "net/http"

// webRequestAgain is the button "Request again" of a stale run: a new
// request for the same action and parameters under the current
// configuration. The new run waits for its own approval.
func (s *Server) webRequestAgain(w http.ResponseWriter, r *http.Request, p *principal) error {
	c, err := s.e.RequestAgain(r.Context(), r.PathValue("id"), p.user)
	if err != nil {
		return err
	}
	msg := "Requested again. The new request needs an approval."
	if c.Deduped {
		msg = "An open request for this already exists."
	}
	if ap, err := s.st.ApprovalByRun(r.Context(), c.Run.ID); err == nil {
		redirect(w, r, "/approvals/"+ap.ID, msg)
		return nil
	}
	redirect(w, r, "/runs/"+c.Run.ID, msg)
	return nil
}

// apiRequestAgain does the same for the API (user session of an approver
// or admin). The answer is the one of a new run request.
func (s *Server) apiRequestAgain(w http.ResponseWriter, r *http.Request, p *principal) error {
	c, err := s.e.RequestAgain(r.Context(), r.PathValue("id"), p.user)
	if err != nil {
		return err
	}
	s.respondCreated(r.Context(), w, c)
	return nil
}

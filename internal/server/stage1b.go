package server

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/callback"
	"github.com/WackEarl/approk/internal/docs"
	"github.com/WackEarl/approk/internal/store"
)

const recoveryCodeCount = 10

func (s *Server) routesStage1b() {
	m := s.mux
	m.Handle(s.cfg.Server.MCPPath, s.mcpHandler())
	m.HandleFunc("GET /api/v1/runs/{id}/stream", s.api(anyCaller, s.apiStream))

	m.HandleFunc("POST /api/v1/me/totp", s.api(userOnly, s.apiTOTPSetup))
	m.HandleFunc("POST /api/v1/me/totp/confirm", s.api(userOnly, s.apiTOTPConfirm))
	m.HandleFunc("DELETE /api/v1/me/totp", s.api(userOnly, s.apiTOTPDisable))

	m.HandleFunc("PUT /api/v1/admin/clients/{id}/callback", s.api(adminReq, s.apiSetCallback))
	m.HandleFunc("DELETE /api/v1/admin/clients/{id}/callback", s.api(adminReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		c, err := s.st.ClientByID(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := s.st.SetClientCallback(r.Context(), c.ID, "", ""); err != nil {
			return err
		}
		s.audit(r.Context(), p.actor(), "callback_removed", "", "", "client="+c.Name)
		writeJSON(w, 200, map[string]string{"status": "callback removed"})
		return nil
	}))

	m.HandleFunc("POST /api/v1/documents", s.api(anyCaller, s.apiShareDocument))
	m.HandleFunc("GET /api/v1/documents", s.api(userOnly, func(w http.ResponseWriter, r *http.Request, _ *principal) error {
		ds, err := s.st.Documents(r.Context(), 200)
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]any{"documents": ds})
		return nil
	}))
	m.HandleFunc("GET /api/v1/documents/{id}", s.api(userOnly, func(w http.ResponseWriter, r *http.Request, _ *principal) error {
		d, err := s.st.DocumentByID(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		out := map[string]any{"document": d, "view_url": s.docURL(d.ID)}
		if d.Format != docs.FormatImage {
			b, err := s.docs.Content(d)
			if err != nil {
				return err
			}
			out["content"] = string(b)
		}
		writeJSON(w, 200, out)
		return nil
	}))

	m.HandleFunc("GET /documents", s.web(userOnly, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		ds, err := s.st.Documents(r.Context(), 200)
		if err != nil {
			return err
		}
		s.render(w, r, p, 200, "documents", "Documents", map[string]any{"Docs": ds, "Clients": s.clientNames(r.Context())})
		return nil
	}))
	m.HandleFunc("GET /documents/{id}", s.web(userOnly, s.webDocument))
	m.HandleFunc("GET /documents/{id}/raw", s.web(userOnly, s.webDocumentRaw))
	m.HandleFunc("GET /documents/{id}/files/{name}", s.web(userOnly, s.webDocumentFile))

	m.HandleFunc("GET /status", s.web(userOnly, s.webStatus))
	m.HandleFunc("GET /account", s.web(userOnly, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		return s.renderAccount(w, r, p, nil)
	}))
	m.HandleFunc("POST /account/totp", s.web(userOnly, s.webTOTPSetup))
	m.HandleFunc("POST /account/totp/confirm", s.web(userOnly, s.webTOTPConfirm))
	m.HandleFunc("POST /account/totp/disable", s.web(userOnly, s.webTOTPDisable))
	m.HandleFunc("POST /admin/clients/{id}/callback", s.web(adminReq, s.webSetCallback))
}

// ---- second factor ----

// secondFactor checks the TOTP or recovery code of a user whose password
// was correct. Users without TOTP pass.
func (s *Server) secondFactor(ctx context.Context, u *store.User, code string) error {
	if !u.TOTPEnabled {
		return nil
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return errNeedCode
	}
	ok, err := s.checkCode(ctx, u, code)
	if err != nil {
		return err
	}
	if !ok {
		return errBadCode
	}
	return nil
}

// maxCodeLen is the longest second-factor code that is looked at. A TOTP
// code has 6 digits and a recovery code 16 characters with dashes (19
// bytes); a longer string is a wrong code and is not hashed or looked up.
const maxCodeLen = 64

// checkCode accepts a current TOTP code (each time step once) or an unused
// recovery code.
func (s *Server) checkCode(ctx context.Context, u *store.User, code string) (bool, error) {
	if len(code) > maxCodeLen {
		return false, nil
	}
	t, err := s.st.UserTOTP(ctx, u.ID)
	if err != nil {
		return false, err
	}
	if !t.Enabled {
		return false, nil
	}
	if len(code) == 6 {
		secret, err := s.box.Open(t.Sealed)
		if err != nil {
			return false, fmt.Errorf("open TOTP secret: %w", err)
		}
		step, ok := auth.CheckTOTP(string(secret), code, time.Now())
		if !ok {
			return false, nil
		}
		return s.st.AdvanceTOTPStep(ctx, u.ID, step)
	}
	ok, err := s.st.UseRecoveryCode(ctx, u.ID, auth.RecoveryHash(code))
	if ok {
		left, _ := s.st.RecoveryCodesLeft(ctx, u.ID)
		s.audit(ctx, "user:"+u.Username, "recovery_code_used", "", "", fmt.Sprintf("%d left", left))
	}
	return ok, err
}

type totpSetup struct {
	Secret string `json:"secret"`
	URI    string `json:"otpauth_uri"`
	QR     string `json:"qr_png"`
}

func (s *Server) startTOTP(ctx context.Context, u *store.User) (*totpSetup, error) {
	if u.TOTPEnabled {
		return nil, errf(http.StatusConflict, "conflict", "TOTP is already enabled; disable it first")
	}
	if s.box == nil {
		return nil, errf(http.StatusConflict, "no_secret_key", "TOTP needs APPROK_SECRET_KEY on the server")
	}
	secret, uri, qr, err := auth.NewTOTP("approk", u.Username)
	if err != nil {
		return nil, err
	}
	sealed, err := s.box.Seal([]byte(secret))
	if err != nil {
		return nil, err
	}
	if err := s.st.SetTOTPPending(ctx, u.ID, sealed); err != nil {
		return nil, err
	}
	return &totpSetup{Secret: secret, URI: uri, QR: qr}, nil
}

// totpGuard throttles guesses of the password or code when TOTP is changed
// with a valid session. It uses its own key, so these attempts do not lock
// the user's login. An attempt is counted here, before anything is checked;
// the caller resets the key on success and releases it when it ends without
// having checked a password or code.
func (s *Server) totpGuard(ctx context.Context, u *store.User) (string, error) {
	key := "totp:" + u.ID
	if !s.limiter.Reserve(key) {
		s.audit(ctx, "user:"+u.Username, "totp_change_throttled", "", "", "")
		return key, errf(http.StatusTooManyRequests, "throttled", errThrottled.Error())
	}
	return key, nil
}

func (s *Server) confirmTOTP(ctx context.Context, u *store.User, code string) ([]string, error) {
	key, err := s.totpGuard(ctx, u)
	if err != nil {
		return nil, err
	}
	t, err := s.st.UserTOTP(ctx, u.ID)
	if err != nil {
		s.limiter.Release(key)
		return nil, err
	}
	if t.Enabled || t.Sealed == "" {
		s.limiter.Release(key)
		return nil, errf(http.StatusConflict, "conflict", "no TOTP setup in progress")
	}
	secret, err := s.box.Open(t.Sealed)
	if err != nil {
		s.limiter.Release(key)
		return nil, err
	}
	step, ok := auth.CheckTOTP(string(secret), code, time.Now())
	if !ok {
		return nil, errf(http.StatusBadRequest, "bad_totp", "the code does not match; check the device clock and try again")
	}
	s.limiter.Reset(key)
	codes, hashes := auth.NewRecoveryCodes(recoveryCodeCount)
	if err := s.st.EnableTOTP(ctx, u.ID, step, hashes); err != nil {
		return nil, err
	}
	s.audit(ctx, "user:"+u.Username, "totp_enabled", "", "", "")
	return codes, nil
}

func (s *Server) disableTOTP(ctx context.Context, u *store.User, password, code string) error {
	if !u.TOTPEnabled {
		return errf(http.StatusConflict, "conflict", "TOTP is not enabled")
	}
	key, err := s.totpGuard(ctx, u)
	if err != nil {
		return err
	}
	if len(password) > auth.MaxPasswordLen || !auth.CheckPassword(u.PasswordHash, password) {
		return errf(http.StatusForbidden, "bad_login", "wrong password")
	}
	ok, err := s.checkCode(ctx, u, strings.TrimSpace(code))
	if err != nil {
		s.limiter.Release(key)
		return err
	}
	if !ok {
		return errf(http.StatusForbidden, "bad_totp", errBadCode.Error())
	}
	s.limiter.Reset(key)
	if err := s.st.DisableTOTP(ctx, u.ID); err != nil {
		return err
	}
	s.audit(ctx, "user:"+u.Username, "totp_disabled", "", "", "")
	return nil
}

func (s *Server) apiTOTPSetup(w http.ResponseWriter, r *http.Request, p *principal) error {
	ctx := r.Context()
	setup, err := s.startTOTP(ctx, p.user)
	if err != nil {
		return err
	}
	writeJSON(w, 200, setup)
	return nil
}

func (s *Server) apiTOTPConfirm(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	codes, err := s.confirmTOTP(r.Context(), p.user, in.Code)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"status": "enabled", "recovery_codes": codes})
	return nil
}

func (s *Server) apiTOTPDisable(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	if err := s.disableTOTP(r.Context(), p.user, in.Password, in.Code); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]string{"status": "disabled"})
	return nil
}

func (s *Server) renderAccount(w http.ResponseWriter, r *http.Request, p *principal, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	u, err := s.st.UserByID(r.Context(), p.user.ID)
	if err != nil {
		return err
	}
	data["Enabled"] = u.TOTPEnabled
	if u.TOTPEnabled {
		data["Left"], _ = s.st.RecoveryCodesLeft(r.Context(), u.ID)
	}
	data["NoKey"] = s.box == nil
	ps, err := s.pushStateOf(r.Context(), p)
	if err != nil {
		return err
	}
	data["Push"] = ps
	s.render(w, r, p, 200, "account", "Account", data)
	return nil
}

func (s *Server) webTOTPSetup(w http.ResponseWriter, r *http.Request, p *principal) error {
	setup, err := s.startTOTP(r.Context(), p.user)
	if err != nil {
		return err
	}
	return s.renderAccount(w, r, p, map[string]any{"Setup": setup})
}

func (s *Server) webTOTPConfirm(w http.ResponseWriter, r *http.Request, p *principal) error {
	codes, err := s.confirmTOTP(r.Context(), p.user, strings.TrimSpace(r.PostFormValue("code")))
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.code == "bad_totp" {
			redirect(w, r, "/account", ae.msg+" Start the setup again.")
			return nil
		}
		return err
	}
	p.user.TOTPEnabled = true
	return s.renderAccount(w, r, p, map[string]any{"Codes": codes})
}

func (s *Server) webTOTPDisable(w http.ResponseWriter, r *http.Request, p *principal) error {
	if err := s.disableTOTP(r.Context(), p.user, r.PostFormValue("password"), r.PostFormValue("code")); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.status == http.StatusForbidden {
			redirect(w, r, "/account", ae.msg)
			return nil
		}
		return err
	}
	redirect(w, r, "/account", "TOTP disabled")
	return nil
}

// ---- callbacks ----

// setCallback stores a callback URL with a fresh signing secret and returns
// the secret (shown once).
func (s *Server) setCallback(ctx context.Context, actor, clientID, rawURL string) (string, error) {
	c, err := s.st.ClientByID(ctx, clientID)
	if err != nil {
		return "", err
	}
	if err := callback.ValidateURL(rawURL); err != nil {
		return "", errf(http.StatusBadRequest, "bad_request", err.Error())
	}
	if s.box == nil {
		return "", errf(http.StatusConflict, "no_secret_key", "callbacks need APPROK_SECRET_KEY on the server")
	}
	secret := callback.NewSecret()
	sealed, err := s.box.Seal([]byte(secret))
	if err != nil {
		return "", err
	}
	if err := s.st.SetClientCallback(ctx, c.ID, rawURL, sealed); err != nil {
		return "", err
	}
	s.audit(ctx, actor, "callback_set", "", "", "client="+c.Name)
	if callback.BearerOverPlainHTTP(s.cfg, c.Name, rawURL) {
		s.log.Warn(callback.BearerOverHTTPWarning, "client", c.Name)
	}
	return secret, nil
}

func (s *Server) apiSetCallback(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	secret, err := s.setCallback(r.Context(), p.actor(), r.PathValue("id"), in.URL)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]string{"url": in.URL, "secret": secret,
		"note": "the secret is shown only once; verify " + callback.HeaderSignature + " with it"})
	return nil
}

func (s *Server) webSetCallback(w http.ResponseWriter, r *http.Request, p *principal) error {
	u := strings.TrimSpace(r.PostFormValue("url"))
	if u == "" {
		c, err := s.st.ClientByID(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := s.st.SetClientCallback(r.Context(), c.ID, "", ""); err != nil {
			return err
		}
		s.audit(r.Context(), p.actor(), "callback_removed", "", "", "client="+c.Name)
		redirect(w, r, "/admin", "callback removed")
		return nil
	}
	secret, err := s.setCallback(r.Context(), p.actor(), r.PathValue("id"), u)
	if err != nil {
		return err
	}
	return s.renderAdmin(w, r, p, "Callback signing secret (shown once): "+secret)
}

// ---- documents ----

func (s *Server) docURL(id string) string {
	return strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/documents/" + id
}

// shareDocument stores a document for a client and audits it.
func (s *Server) shareDocument(ctx context.Context, c *store.Client, in docs.Input) (*store.Document, error) {
	if !c.Permissions.ShareDocument {
		return nil, errf(http.StatusForbidden, "forbidden", "client lacks the share_document right")
	}
	d, err := s.docs.CreateAs(ctx, c.ID, c.Name, in)
	if errors.Is(err, docs.ErrInvalid) {
		code, status := "bad_request", http.StatusBadRequest
		if errors.Is(err, docs.ErrTooLarge) {
			code, status = "too_large", http.StatusRequestEntityTooLarge
		}
		return nil, errf(status, code, err.Error())
	}
	if err != nil {
		return nil, err
	}
	s.audit(ctx, "client:"+c.Name, "document_shared", "", "", docs.AuditDetails(d, in))
	return d, nil
}

func (s *Server) apiShareDocument(w http.ResponseWriter, r *http.Request, p *principal) error {
	if p.client == nil {
		return errf(http.StatusForbidden, "forbidden", "documents are shared by API clients")
	}
	var in docs.Input
	if err := decodeJSON(r, &in); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) || strings.Contains(fmt.Sprint(err), "too large") {
			return errf(http.StatusRequestEntityTooLarge, "too_large", "request body too large")
		}
		return err
	}
	d, err := s.shareDocument(r.Context(), p.client, in)
	if err != nil {
		return err
	}
	writeJSON(w, 201, map[string]any{"document_id": d.ID, "view_url": s.docURL(d.ID)})
	return nil
}

func (s *Server) clientNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	if cs, err := s.st.Clients(ctx); err == nil {
		for _, c := range cs {
			out[c.ID] = c.Name
		}
	}
	return out
}

func (s *Server) webDocument(w http.ResponseWriter, r *http.Request, p *principal) error {
	d, err := s.st.DocumentByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	data, err := s.documentView(r.Context(), d)
	if err != nil {
		return err
	}
	// Opening the page is what "read" means for the inbox (not /raw, not a
	// file of the document). The page still works when this fails.
	if err := s.st.MarkDocumentSeen(r.Context(), p.user.ID, d.ID); err != nil {
		s.log.Warn("mark document seen", "document", d.ID, "error", err)
	}
	s.render(w, r, p, 200, "document", d.Title, data)
	return nil
}

// documentView prepares a document for its page and for the preview in an
// approval: rendered Markdown (sanitised), plain text or an image.
func (s *Server) documentView(ctx context.Context, d *store.Document) (map[string]any, error) {
	data := map[string]any{"Doc": d, "Client": s.clientNames(ctx)[d.ClientID]}
	switch d.Format {
	case docs.FormatMarkdown:
		b, err := s.docs.Content(d)
		if err != nil {
			return nil, err
		}
		h, err := docs.RenderMarkdown(b, d.Files, func(n string) string { return "/documents/" + d.ID + "/files/" + n })
		if err != nil {
			return nil, err
		}
		data["HTML"] = h
	case docs.FormatText:
		b, err := s.docs.Content(d)
		if err != nil {
			return nil, err
		}
		data["Text"] = string(b)
	}
	return data, nil
}

// serveBytes sends stored document bytes so the browser never treats them
// as an active page.
func serveBytes(w http.ResponseWriter, mime string, b []byte) {
	h := w.Header()
	h.Set("Content-Type", mime)
	h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; sandbox")
	h.Set("Content-Disposition", "inline")
	h.Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(b) //nolint:gosec // G705: served with CSP sandbox and a stored type, never as an active page; the client may have gone away
}

func (s *Server) webDocumentRaw(w http.ResponseWriter, r *http.Request, _ *principal) error {
	d, err := s.st.DocumentByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	b, err := s.docs.Content(d)
	if err != nil {
		return err
	}
	mime := "text/plain; charset=utf-8"
	if d.Format == docs.FormatImage {
		mime = d.Mime
	}
	serveBytes(w, mime, b)
	return nil
}

func (s *Server) webDocumentFile(w http.ResponseWriter, r *http.Request, _ *principal) error {
	d, err := s.st.DocumentByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	b, mime, err := s.docs.File(d, r.PathValue("name"))
	if err != nil {
		return err
	}
	serveBytes(w, mime, b)
	return nil
}

// PruneDocuments removes documents older than the retention period.
func (s *Server) PruneDocuments(ctx context.Context) (int, error) {
	old, err := s.st.DocumentsBefore(ctx, time.Now().Add(-s.cfg.Documents.Retention.D()))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, d := range old {
		if err := s.docs.Remove(ctx, d); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ---- live log (SSE) ----

// apiStream sends the combined run log as Server-Sent Events while the run
// is active: "log" events carry complete lines (id = byte offset, so a
// reconnect with Last-Event-ID resumes), "state" events the run state, and
// a final "end" event when the run is finished and the log fully sent.
func (s *Server) apiStream(w http.ResponseWriter, r *http.Request, p *principal) error {
	run, err := s.visibleRun(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	var off int64
	if v, err := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64); err == nil && v > 0 {
		off = v
	}
	logPath := filepath.Join(run.ArchivePath, "run.log")
	state := ""
	poll := time.NewTicker(s.StreamPoll)
	defer poll.Stop()
	lastWrite := time.Now()
	send := func(format string, args ...any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second)) // best effort; the write below reports failures
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		lastWrite = time.Now()
		return rc.Flush() == nil
	}
	for {
		cur, err := s.st.GetRun(r.Context(), run.ID)
		if err != nil {
			return nil
		}
		final := store.Final(cur.State)
		if cur.State != state {
			state = cur.State
			if !send("event: state\ndata: %s\n\n", state) {
				return nil
			}
		}
		chunk, n := readFrom(logPath, off, final)
		if n > 0 {
			off += n
			var b strings.Builder
			b.WriteString("event: log\nid: " + strconv.FormatInt(off, 10) + "\n")
			for line := range strings.SplitSeq(strings.TrimSuffix(chunk, "\n"), "\n") {
				b.WriteString("data: " + line + "\n")
			}
			b.WriteString("\n")
			if !send("%s", b.String()) {
				return nil
			}
		}
		if final && n == 0 {
			send("event: end\ndata: %s\n\n", state)
			return nil
		}
		if time.Since(lastWrite) > 15*time.Second && !send(": keep-alive\n\n") {
			return nil
		}
		select {
		case <-r.Context().Done():
			return nil
		case <-s.closing:
			return nil
		case <-poll.C:
		}
	}
}

// readFrom returns complete lines from off (everything when final), capped
// at 256 KiB per call. Carriage returns are dropped so a line cannot break
// the event framing.
func readFrom(path string, off int64, final bool) (string, int64) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return "", 0
	}
	b, _ := io.ReadAll(io.LimitReader(bufio.NewReader(f), 256<<10))
	if !final {
		i := bytes.LastIndexByte(b, '\n')
		if i < 0 {
			return "", 0
		}
		b = b[:i+1]
	}
	n := int64(len(b))
	return strings.ReplaceAll(string(b), "\r", ""), n
}

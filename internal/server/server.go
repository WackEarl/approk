// Package server serves the REST API (/api/v1) and the web UI.
package server

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/docs"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/highlight"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
)

const (
	sessionCookie = "approk_session"
	maxBodyBytes  = 4 << 20
	// maxSessionsPerUser is the most sessions one user keeps. A sign-in
	// beyond it ends the user's oldest session (and says so in the audit
	// log), so a sign-in loop cannot pile up sessions until they expire.
	maxSessionsPerUser = 20
)

// Server is the HTTP front end of approk.
type Server struct {
	e       *engine.Engine
	st      *store.Store
	cfg     *config.Config
	log     *slog.Logger
	limiter *auth.Limiter // per username and client address together
	// userLimit counts the attempts for one username from every address. It
	// is looser than limiter, so one address cannot lock the account for
	// everybody, but a guess spread over many addresses still stops.
	userLimit *auth.Limiter
	ipLimit   *auth.Limiter // per client address; looser, a proxy may hide many users
	loginMu   sync.Mutex    // makes the throttle check and count of a login one step
	xffWarn   sync.Once     // X-Forwarded-For seen without trusted proxies
	version   string
	build     Build
	started   time.Time
	update    *updateChecker // nil: the update hint is off
	box       *secretbox.Box
	docs      *docs.Store
	pusher    Pusher // nil: Web Push is off
	mux       *routeMux

	// StreamPoll is how often the live log checks for new output.
	StreamPoll time.Duration
	// MCPWaitPoll is how often an MCP call with wait_seconds re-checks a
	// run. Like StreamPoll it is read by request goroutines without
	// locking, so change it only before the server serves.
	MCPWaitPoll time.Duration
	// codeBudget is the time for the colours and the formatted versions of all
	// scripts of one page (codeview.go).
	codeBudget time.Duration
	pages      *pages

	// closing is closed by BeginShutdown; long-lived responses (the live
	// log, MCP calls that wait for a run) end when it is.
	closing   chan struct{}
	closeOnce sync.Once

	// metrics is the root handler when metrics are on: it counts the
	// requests and serves /metrics on the main address when asked to.
	metrics http.Handler
	// loginObserver, if set, hears the outcome of every sign-in attempt:
	// "succeeded", "failed" or "throttled".
	loginObserver func(outcome string)
}

// New builds the HTTP handler.
func New(e *engine.Engine, version string, log *slog.Logger) (*Server, error) {
	s := &Server{
		e: e, st: e.Store(), cfg: e.Config(), log: log, version: version,
		build: Build{Version: version}, started: time.Now(),
		limiter:   auth.NewLimiter(5, 15*time.Minute),
		userLimit: auth.NewLimiter(50, 15*time.Minute),
		ipLimit:   auth.NewLimiter(50, 15*time.Minute),
		mux:       &routeMux{ServeMux: http.NewServeMux()},
		closing:   make(chan struct{}),
		box:       e.Box(),
		docs:      docs.New(e.Store(), filepath.Join(e.Config().Paths.Archive, "documents"), e.Config().Documents.MaxBytes).WithImages(e.Config().Documents.MaxImageBytes, e.Config().Documents.MaxImages, e.Config().Documents.ImportDir),

		StreamPoll:  250 * time.Millisecond,
		MCPWaitPoll: 500 * time.Millisecond,
		codeBudget:  500 * time.Millisecond,
	}
	if err := highlight.Load(); err != nil {
		return nil, fmt.Errorf("code colours: %w", err)
	}
	p, err := loadPages(e.Plan)
	if err != nil {
		return nil, err
	}
	s.pages = p
	s.routesAPI()
	s.routesWeb()
	s.routesStage1b()
	s.routesClientRights()
	s.routesPush()
	s.routesReviews()
	s.routesDecisions()
	s.routesTemplates()
	return s, nil
}

// BeginShutdown ends the long-lived responses: live-log streams finish and
// MCP calls that wait for a run answer with the current state. http.Server
// waits for open responses on Shutdown, so call this first. It is safe to
// call more than once.
func (s *Server) BeginShutdown() { s.closeOnce.Do(func() { close(s.closing) }) }

// routeMux is the router of the server. It also remembers every pattern that
// is registered, so that a test can compare the routes with the OpenAPI
// description in api/openapi.yaml.
type routeMux struct {
	*http.ServeMux
	patterns []string
}

func (m *routeMux) Handle(pattern string, h http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.Handle(pattern, h)
}

func (m *routeMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.HandleFunc(pattern, h)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.metrics != nil {
		s.metrics.ServeHTTP(w, r)
		return
	}
	s.serve(w, r)
}

// SetMetrics makes h the root handler of the server: h counts requests and
// calls the server itself (Server.Serve) or serves /metrics. Call it before
// the server serves.
func (s *Server) SetMetrics(h http.Handler) { s.metrics = h }

// SetLoginObserver sets the function that hears the outcome of every
// sign-in attempt ("succeeded", "failed" or "throttled"). Call it before
// the server serves.
func (s *Server) SetLoginObserver(f func(outcome string)) { s.loginObserver = f }

func (s *Server) loginResult(outcome string) {
	if s.loginObserver != nil {
		s.loginObserver(outcome)
	}
}

// Serve handles one request with the security headers of approk.
func (s *Server) Serve(w http.ResponseWriter, r *http.Request) { s.serve(w, r) }

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; "+
		"connect-src 'self'; manifest-src 'self'; worker-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	if s.cfg.SecureCookies() {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	s.mux.ServeHTTP(w, r)
}

// principal is the authenticated caller: a web user or an API client.
type principal struct {
	user    *store.User
	session *store.Session
	client  *store.Client
}

func (p *principal) actor() string {
	if p.client != nil {
		return "client:" + p.client.Name
	}
	return "user:" + p.user.Username
}

func (p *principal) requester() engine.Requester {
	if p.client != nil {
		return engine.Requester{ClientID: p.client.ID, Actor: p.actor()}
	}
	return engine.Requester{UserID: p.user.ID, Actor: p.actor()}
}

func (p *principal) canApprove() bool {
	return p.user != nil && auth.CanApprove(p.user.Role)
}

func (p *principal) isAdmin() bool { return p.user != nil && p.user.Role == auth.RoleAdmin }

// identify resolves the caller from a bearer token or the session cookie.
func (s *Server) identify(r *http.Request) *principal {
	if h := r.Header.Get("Authorization"); h != "" {
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok {
			return nil
		}
		prefix, err := auth.TokenPrefix(tok)
		if err != nil {
			return nil
		}
		c, err := s.st.ClientByPrefix(r.Context(), prefix)
		if err != nil || !c.RevokedAt.IsZero() || !auth.TokenMatches(tok, c.TokenHash) {
			return nil
		}
		s.st.TouchClient(r.Context(), c.ID)
		return &principal{client: c}
	}
	ck, err := r.Cookie(sessionCookie)
	if err != nil || ck.Value == "" {
		return nil
	}
	se, u, err := s.st.SessionByHash(r.Context(), auth.SHA256(ck.Value))
	if err != nil {
		return nil
	}
	return &principal{user: u, session: se}
}

// csrfOK checks the CSRF token of state-changing requests that use the
// session cookie. Bearer requests carry no ambient credentials.
func csrfOK(r *http.Request, p *principal) bool {
	if p.session == nil {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	got := r.Header.Get("X-CSRF-Token")
	if got == "" {
		got = r.PostFormValue("csrf")
	}
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(p.session.CSRF)) == 1
}

// secureCookie reports whether the cookies set in response to r get the Secure
// flag: base_url is https://, the request came in over TLS, or a trusted proxy
// (server.trusted_proxies) says the client used https. The last entry of
// X-Forwarded-Proto is the one the nearest proxy wrote; the header of a peer
// that is not a trusted proxy is ignored, because anybody could send it.
func (s *Server) secureCookie(r *http.Request) bool {
	return s.cfg.SecureCookies() || r.TLS != nil || s.viaTrustedHTTPSProxy(r)
}

// viaTrustedHTTPSProxy reports whether the peer of r is in
// server.trusted_proxies and the last entry of its X-Forwarded-Proto is https.
// The answer is computed from the request, never a fixed value, so a static
// analysis can see that the Secure flag follows the connection.
func (s *Server) viaTrustedHTTPSProxy(r *http.Request) bool {
	peer, ok := parseHostAddr(r.RemoteAddr)
	proto := strings.Split(strings.Join(r.Header.Values("X-Forwarded-Proto"), ","), ",")
	last := strings.TrimSpace(proto[len(proto)-1])
	return ok && inPrefixes(peer, s.cfg.TrustedProxyNets) && strings.EqualFold(last, "https")
}

// resolveClient is the address of the client of r: the TCP peer, or, when the
// peer is a trusted proxy, the rightmost X-Forwarded-For entry that is not a
// trusted proxy itself. Entries left of it were written by the client and
// are never used. It reports false when the peer address cannot be parsed.
func resolveClient(r *http.Request, trusted []netip.Prefix) (netip.Addr, bool) {
	peer, ok := parseHostAddr(r.RemoteAddr)
	if !ok || !inPrefixes(peer, trusted) {
		return peer, ok
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	client := peer
	for _, hop := range slices.Backward(hops) {
		a, ok := parseHostAddr(strings.TrimSpace(hop))
		if !ok {
			break
		}
		client = a
		if !inPrefixes(a, trusted) {
			break
		}
	}
	return client, true
}

// clientIP is the key of the per-address login throttle for r (see
// resolveClient and throttleKey).
func clientIP(r *http.Request, trusted []netip.Prefix) string {
	a, ok := resolveClient(r, trusted)
	if !ok {
		return r.RemoteAddr
	}
	return throttleKey(a)
}

// clientAddr is the client address for the audit log: like clientIP, but the
// address itself, not the /64 of an IPv6 client.
func (s *Server) clientAddr(r *http.Request) string {
	a, ok := resolveClient(r, s.cfg.TrustedProxyNets)
	if !ok {
		return r.RemoteAddr
	}
	return a.String()
}

// throttleKey is the per-address key of the login throttle. An IPv6 client
// usually controls a whole /64, so IPv6 addresses are masked to their /64
// and rotating within it does not reset the count. IPv4 addresses,
// IPv4-mapped ones included, stay as they are.
func throttleKey(a netip.Addr) string {
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

// parseHostAddr parses "ip", "ip:port" or "[ip]:port".
func parseHostAddr(s string) (netip.Addr, bool) {
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}

func inPrefixes(a netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// loginIP returns the throttling key address of a login request. Without
// trusted proxies it warns once when requests carry X-Forwarded-For, because
// then every client behind the proxy shares the proxy's address.
func (s *Server) loginIP(r *http.Request) string {
	if len(s.cfg.TrustedProxyNets) == 0 && r.Header.Get("X-Forwarded-For") != "" {
		s.xffWarn.Do(func() {
			s.log.Warn("login requests carry X-Forwarded-For but server.trusted_proxies is empty: the per-address login throttle counts all clients behind the proxy together; set server.trusted_proxies to the proxy address")
		})
	}
	return clientIP(r, s.cfg.TrustedProxyNets)
}

// reserveLogin counts a login attempt before the password is checked and
// reports whether it may proceed. It counts against the username together
// with the client address (5 failures), the username from all addresses (50)
// and the client address (50). All checks and counts happen under loginMu, so
// parallel requests cannot all see "allowed" before any of them is counted.
//
// Keying the strict limit by username and address means that somebody who
// does not know the password cannot lock the real user out from the user's
// own address by guessing from another one. The limit per username alone
// still stops a guess that is spread over many addresses.
//
// An attempt that is refused only because the pair is locked still counts
// against the address, or a client could hammer one account after the other
// and never reach the address limit. A locked key is not counted again, so a
// client that goes on cannot keep it (and, behind a proxy that is not listed
// in server.trusted_proxies, everybody) locked for longer.
func (s *Server) reserveLogin(keyUser, keyIP string) bool {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	keyPair := keyUser + "|" + keyIP
	pairOK, userOK, ipOK := s.limiter.Allowed(keyPair), s.userLimit.Allowed(keyUser), s.ipLimit.Allowed(keyIP)
	if !pairOK || !userOK || !ipOK {
		if ipOK {
			s.ipLimit.Reserve(keyIP)
		}
		return false
	}
	s.limiter.Reserve(keyPair)
	s.userLimit.Reserve(keyUser)
	s.ipLimit.Reserve(keyIP)
	return true
}

// releaseLogin takes back what reserveLogin counted for an attempt that did
// not fail: otherwise every login of a user counts as one attempt, and the
// 50th login within a day from one address (a proxy, an office) or for one
// name would lock it for 15 minutes. It returns the attempt's own slot only,
// never the failures of other attempts (a user who signs in cannot clear what
// guesses against that name or from that address have built up). After a
// complete login the pair is cleared as before (it holds only this user's own
// attempts from this address); when the second factor is still missing it
// gives back its slot like the others.
func (s *Server) releaseLogin(keyUser, keyIP string, done bool) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if done {
		s.limiter.Reset(keyUser + "|" + keyIP)
	} else {
		s.limiter.Release(keyUser + "|" + keyIP)
	}
	s.userLimit.Release(keyUser)
	s.ipLimit.Release(keyIP)
}

// invalidNameKey is the user key of every login name that cannot belong to a
// user. A valid name starts with a letter or a digit (admin.ValidName), so no
// real user can have the key: with "user:invalid" the name "invalid" would
// share the limit that attempts with names of all kinds fill.
const invalidNameKey = "user:!invalid"

// auditName shortens a user name from a login request for the audit log and
// masks what is not printable (maskControl). A real name has at most 64
// characters and only letters, digits, dot, dash and underscore; a longer one
// is cut and marked.
func auditName(name string) string {
	const limit = 64
	if len(name) <= limit {
		return maskControl(name)
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}
	return maskControl(name[:cut]) + "... (" + strconv.Itoa(len(name)) + " bytes)"
}

// maskControl writes every character that is not printable (newline, ESC,
// NUL, bidi marks, bytes that are not UTF-8) and every backslash as an
// escape (for example \n, \x1b, \u0085, \\). The audit log is read as text, by people and
// by bots (the MCP tool read_audit), so a name must not be able to start a
// line or end a quote of its own there.
func maskControl(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, "\\x%02x", s[i])
		case r == '\\' || !unicode.IsPrint(r):
			q := strconv.QuoteRuneToASCII(r)
			b.WriteString(q[1 : len(q)-1])
		default:
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// login checks credentials with throttling and creates a session. Every
// audit entry it writes names the resolved client address.
func (s *Server) login(w http.ResponseWriter, r *http.Request, username, password, code string) (*store.User, string, error) {
	// The name is chosen by somebody who is not signed in. One that cannot
	// belong to a user shares one limiter key and is written to the audit
	// log in a short form, so it cannot fill the log or the limiter.
	validName := admin.ValidName(username)
	keyUser, keyIP := invalidNameKey, "ip:"+s.loginIP(r)
	if validName {
		keyUser = "user:" + strings.ToLower(username)
	}
	actor := "user:" + auditName(username)
	client := "client=" + s.clientAddr(r)
	if !s.reserveLogin(keyUser, keyIP) {
		s.audit(r.Context(), actor, "login_throttled", "", "", client)
		s.loginResult("throttled")
		return nil, "", errThrottled
	}
	if len(password) > auth.MaxPasswordLen {
		// Too long to be a password: refused without hashing it.
		s.audit(r.Context(), actor, "login_failed", "", "", "password too long; "+client)
		s.loginResult("failed")
		return nil, "", errBadLogin
	}
	var u *store.User
	err := errBadLogin
	if validName {
		u, err = s.st.UserByName(r.Context(), username)
	}
	if err != nil && !errors.Is(err, errBadLogin) && !errors.Is(err, store.ErrNotFound) {
		// The store failed: nothing was checked, so this is not a failed login.
		s.releaseLogin(keyUser, keyIP, false)
		s.log.Error("login: read user", "error", err)
		return nil, "", err
	}
	if err != nil || u.Disabled || u.Deleted {
		auth.DummyCheck(password)
		s.audit(r.Context(), actor, "login_failed", "", "", client)
		s.loginResult("failed")
		return nil, "", errBadLogin
	}
	if !auth.CheckPassword(u.PasswordHash, password) {
		s.audit(r.Context(), actor, "login_failed", "", "", client)
		s.loginResult("failed")
		return nil, "", errBadLogin
	}
	if err := s.secondFactor(r.Context(), u, code); err != nil {
		if errors.Is(err, errBadCode) {
			s.limiter.Fail(keyUser + "|" + keyIP)
			s.userLimit.Fail(keyUser)
			s.ipLimit.Fail(keyIP)
			s.audit(r.Context(), "user:"+u.Username, "login_failed", "", "", "invalid second factor; "+client)
			s.loginResult("failed")
		} else {
			// No code (the password was right) or a store error: not a failed
			// guess. The pair is not cleared: it also holds the wrong codes of
			// earlier attempts.
			s.releaseLogin(keyUser, keyIP, false)
			if !errors.Is(err, errNeedCode) {
				s.log.Error("login: check second factor", "error", err)
			}
		}
		return nil, "", err
	}
	s.releaseLogin(keyUser, keyIP, true)
	tok, csrf := auth.NewSessionToken()
	exp := time.Now().Add(s.cfg.Auth.SessionTTL.D())
	ended, err := s.st.StartSession(r.Context(), &store.Session{TokenHash: auth.SHA256(tok), UserID: u.ID, CSRF: csrf, ExpiresAt: exp}, maxSessionsPerUser)
	if err != nil {
		return nil, "", err
	}
	if ended > 0 {
		s.audit(r.Context(), "user:"+u.Username, "sessions_ended", "", "", fmt.Sprintf("%d oldest sessions ended (limit %d per user); %s", ended, maxSessionsPerUser, client))
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: tok, Path: "/", Expires: exp, //nolint:gosec // G124: Secure follows the connection (secureCookie) so plain-HTTP LAN setups keep working
		HttpOnly: true, Secure: s.secureCookie(r), SameSite: http.SameSiteLaxMode})
	s.audit(r.Context(), "user:"+u.Username, "login", "", "", client)
	s.loginResult("succeeded")
	return u, csrf, nil
}

// audit records an event. A failing audit write is logged and does not fail
// the request: the action it describes has already happened.
// audit records an audit entry. The write is detached from ctx: it records
// a change that is already made or a refused attempt (failed logins), and a
// client that goes away must not drop that entry.
func (s *Server) audit(ctx context.Context, actor, event, runID, actionID, details string) {
	if err := s.st.Audit(context.WithoutCancel(ctx), actor, event, runID, actionID, details); err != nil {
		s.log.Error("audit write failed", "event", event, "error", err)
	}
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, p *principal) {
	ctx := r.Context()
	if p != nil && p.session != nil {
		if err := s.st.DeleteSession(ctx, p.session.TokenHash); err != nil {
			s.log.Warn("delete session", "error", err)
		}
		s.audit(ctx, p.actor(), "logout", "", "", "")
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, //nolint:gosec // G124: Secure follows the connection (secureCookie) so plain-HTTP LAN setups keep working
		HttpOnly: true, Secure: s.secureCookie(r), SameSite: http.SameSiteLaxMode})
}

var (
	errBadLogin  = errors.New("invalid username or password")
	errThrottled = errors.New("too many failed logins, try again later")
	errNeedCode  = errors.New("authenticator code required")
	errBadCode   = errors.New("invalid authenticator or recovery code")
)

// ---- JSON helpers ----

type apiError struct {
	status  int
	code    string
	msg     string
	details any
	cause   error
}

func (e *apiError) Error() string { return e.msg }

func (e *apiError) Unwrap() error { return e.cause }

func errf(status int, code, msg string) *apiError {
	return &apiError{status: status, code: code, msg: msg}
}

// statusClientClosed is the status for a request that the client abandoned
// (the nginx convention), so it does not show up as a server error.
const statusClientClosed = 499

// toAPIError maps engine errors to HTTP errors.
func (s *Server) toAPIError(err error) *apiError {
	var ae *apiError
	var ve *action.ValidationError
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.As(err, &ve):
		return &apiError{status: http.StatusBadRequest, code: "validation_failed", msg: "validation failed", details: ve.Problems}
	case errors.Is(err, engine.ErrNotFound), errors.Is(err, store.ErrNotFound):
		return errf(http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, engine.ErrForbidden):
		return errf(http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, engine.ErrRateLimited):
		return errf(http.StatusTooManyRequests, "rate_limited", err.Error())
	case errors.Is(err, engine.ErrConflict), errors.Is(err, store.ErrClientRevoked):
		return errf(http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, context.Canceled):
		// The client went away and its request context stopped the work.
		// This is not a server failure and nobody reads the answer.
		return errf(statusClientClosed, "canceled", "request canceled")
	}
	s.log.Error("request failed", "err", err)
	return errf(http.StatusInternalServerError, "internal", "internal error")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v) // the client may have gone away; nothing to do about it
}

func writeError(w http.ResponseWriter, e *apiError) {
	body := map[string]any{"error": e.msg, "code": e.code}
	if e.details != nil {
		body["details"] = e.details
	}
	writeJSON(w, e.status, body)
}

// decodeOptionalJSON is decodeJSON for a body that may be left out. The
// length of a chunked body is unknown, so it looks for the first byte.
func decodeOptionalJSON(r *http.Request, v any) error {
	br := bufio.NewReader(r.Body)
	if _, err := br.Peek(1); errors.Is(err, io.EOF) {
		return nil
	}
	r.Body = io.NopCloser(br)
	return decodeJSON(r, v)
}

func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	dec.UseNumber() // a float64 would round large integers in parameter values
	if err := dec.Decode(v); err != nil {
		return &apiError{status: http.StatusBadRequest, code: "bad_request", msg: "invalid JSON body", details: err.Error(), cause: err}
	}
	return nil
}

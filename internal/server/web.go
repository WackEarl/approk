package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

type pages struct{ t map[string]*template.Template }

var funcs = template.FuncMap{
	"digest": action.DescribeWarnings,
	"when": func(t time.Time) string {
		if t.IsZero() {
			return "–"
		}
		return t.Local().Format("2006-01-02 15:04:05 MST")
	},
	"short": func(s string) string {
		if len(s) > 12 {
			return s[:12]
		}
		return s
	},
	"join": strings.Join,
	// initial is the first character of a user name, for the round mark.
	"initial": initial,
	// people turns "user:ben,user:cleo" (who decided an approval) into
	// "ben, cleo".
	"people": func(s string) string {
		names := strings.Split(s, ",")
		for i, n := range names {
			names[i] = strings.TrimPrefix(strings.TrimSpace(n), "user:")
		}
		return strings.Join(names, ", ")
	},
	// breaks escapes s and adds a line break opportunity (<wbr>) after each
	// ":", "_", "-" and "=", so identifiers wrap at these boundaries
	// instead of inside a word. A <wbr> is ignored when the text is copied.
	"breaks": func(s string) template.HTML {
		var b strings.Builder
		for _, r := range s {
			b.WriteString(template.HTMLEscapeString(string(r)))
			if r == ':' || r == '_' || r == '-' || r == '=' {
				b.WriteString("<wbr>")
			}
		}
		return template.HTML(b.String()) //nolint:gosec // G203: every part is escaped above; only <wbr> is added
	},
	// dataURL marks a generated PNG data URL (TOTP QR code) as safe.
	"dataURL": func(s string) template.URL {
		if strings.HasPrefix(s, "data:image/png;base64,") {
			return template.URL(s) //nolint:gosec // G203: only generated data:image/png URLs (TOTP QR code) pass the prefix check
		}
		return ""
	},
	"str": func(v any) string { return fmt.Sprint(v) },
	// paramview prepares the parameters of a run (argview.go).
	"paramview":  runParamView,
	"longreason": longReason,
	// clip60 cuts a text for the inbox.
	"clip60": func(s string) string {
		if r := []rune(s); len(r) > 60 {
			return string(r[:60]) + "…"
		}
		return s
	},
	// fileview and paramdefault prepare the definition of an action
	// (definition.go).
	"fileview":     newFileView,
	"paramdefault": newDefaultView,
	// vis writes the invisible and direction-changing characters of a text as
	// <U+XXXX> (visibleControls), for every text that a client chose.
	"vis": visibleControls,
	"deref": func(v any) string {
		switch x := v.(type) {
		case *int:
			if x != nil {
				return strconv.Itoa(*x)
			}
		case *bool:
			if x != nil {
				return strconv.FormatBool(*x)
			}
		case *float64:
			if x != nil {
				return strconv.FormatFloat(*x, 'f', -1, 64)
			}
		}
		return ""
	},
	// dict builds the argument of a template call that needs several values.
	"dict": func(kv ...any) (map[string]any, error) {
		if len(kv)%2 != 0 {
			return nil, errors.New("dict: odd number of arguments")
		}
		m := make(map[string]any, len(kv)/2)
		for i := 0; i < len(kv); i += 2 {
			k, ok := kv[i].(string)
			if !ok {
				return nil, fmt.Errorf("dict: key %v is not a string", kv[i])
			}
			m[k] = kv[i+1]
		}
		return m, nil
	},
	"inc": func(i int) int { return i + 1 },
	// count formats n with the singular or plural form of a noun.
	"count": func(n int, singular, plural string) string {
		if n == 1 {
			return "1 " + singular
		}
		return strconv.Itoa(n) + " " + plural
	},
	// lines counts the lines of a script.
	"lines": func(s string) int { return strings.Count(strings.TrimRight(s, "\n"), "\n") + 1 },
	// left describes the time until a deadline.
	"left": untilText,
	// holdleft describes the time until the end of a review hold. Unlike left
	// it does not say "expired" for a time that has passed: the sweeper ends
	// a hold up to one sweep after its time, and the deadline of the approval
	// is another time that may still be far away.
	"holdleft": func(t time.Time) string {
		if !t.IsZero() && time.Until(t) <= 0 {
			return "that time is over, it is announced at the next check"
		}
		return untilText(t)
	},
	"categories": func() []string {
		return []string{string(action.Safe), string(action.Reversible), string(action.Irreversible)}
	},
	"final": store.Final,
}

// longReason reports whether a reason can take more than four lines on a narrow
// phone (about 32 characters each); the run page folds it then. On a wider
// screen the same text can fit: the button does nothing there, and app.js hides
// it.
func longReason(s string) bool {
	lines := 0
	for l := range strings.SplitSeq(s, "\n") {
		lines += 1 + utf8.RuneCountInString(l)/33
	}
	return lines > 4
}

// untilText describes the time until a deadline.
func untilText(t time.Time) string {
	d := time.Until(t)
	switch {
	case t.IsZero():
		return "no deadline"
	case d <= 0:
		return "expired"
	case d < time.Minute:
		return "in under a minute"
	case d < time.Hour:
		return fmt.Sprintf("in %d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("in %d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("in %d days", int(d.Hours()/24))
}

// loadPages parses every page. plan describes declarative executor code for
// the part cards (engine.Plan); nil shows no description.
func loadPages(plan func(alias, code string) []string) (*pages, error) {
	if plan == nil {
		plan = func(string, string) []string { return nil }
	}
	fm := maps.Clone(funcs)
	fm["plan"] = plan
	p := &pages{t: map[string]*template.Template{}}
	names, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		base := strings.TrimSuffix(strings.TrimPrefix(n, "templates/"), ".html")
		if base == "layout" {
			continue
		}
		t, err := template.New("layout.html").Funcs(fm).ParseFS(templateFS, "templates/layout.html", n)
		if err != nil {
			return nil, err
		}
		p.t[base] = t
	}
	return p, nil
}

// view is the data passed to every page.
type view struct {
	Title   string
	User    *store.User
	CSRF    string
	Admin   bool
	Approve bool
	Inbox   int
	// Decisions is the number of open decisions (the counter in the header).
	Decisions int
	Flash     string
	// Kind is what the flash message says: "denied", "note" or "" for done.
	Kind  string
	Error string
	Data  any
	// Undo are the answers to decisions that the user can take back now, for
	// the notice at the bottom of the inbox and the pages of decisions.
	Undo []undoRow
	// Section is the part of the site the page belongs to ("inbox", "runs",
	// ...); the header marks its link with aria-current.
	Section string
}

// initial returns the first character of s in upper case.
func initial(s string) string {
	for _, c := range s {
		return string(unicode.ToUpper(c))
	}
	return ""
}

// navSection maps a request path to the header link that stands for it. The
// sign-in page and unknown paths belong to no link.
func navSection(path string) string {
	if path == "/" || strings.HasPrefix(path, "/approvals/") || strings.HasPrefix(path, "/submissions/") {
		return "inbox"
	}
	for _, sec := range []string{"actions", "runs", "documents", "decisions", "audit", "account", "admin", "status"} {
		if path == "/"+sec || strings.HasPrefix(path, "/"+sec+"/") {
			return sec
		}
	}
	return ""
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, p *principal, status int, page, title string, data any) {
	v := view{Title: title, Data: data, Flash: r.URL.Query().Get("msg"), Section: navSection(r.URL.Path)}
	// Only the two constants reach the page, never the value from the address.
	switch r.URL.Query().Get("kind") {
	case kindDenied:
		v.Kind = kindDenied
	case kindNote:
		v.Kind = kindNote
	}
	if p != nil && p.user != nil {
		v.User, v.CSRF, v.Admin, v.Approve = p.user, p.session.CSRF, p.isAdmin(), p.canApprove()
		// The inbox counter is everything that waits for an answer: approvals
		// and open decisions. Unread documents need no answer and do not count.
		if items, err := s.inbox(r.Context()); err == nil {
			v.Inbox = len(items)
		}
		if ds, err := s.e.UserDecisions(r.Context(), store.DecisionOpen); err == nil {
			v.Decisions = len(ds)
			v.Inbox += len(ds)
		}
		if page == "decision" || page == "decisions" || page == "inbox" {
			v.Undo = s.undoRows(r.Context(), p)
		}
		if len(v.Undo) > 0 && v.Flash == answeredFlash {
			v.Flash = "" // the notice says it, and which answer
		}
	}
	if e, ok := data.(error); ok {
		// Only the error page gets an error as data; its heading names the status.
		v.Error, v.Data, v.Title = e.Error(), nil, http.StatusText(status)
	}
	t := s.pages.t[page]
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := t.Execute(w, v); err != nil {
		s.log.Error("render", "page", page, "err", err)
	}
}

type webHandler func(w http.ResponseWriter, r *http.Request, p *principal) error

// web wraps a UI handler: login required, CSRF check on POST, error page.
func (s *Server) web(level int, h webHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := s.identify(r)
		if p == nil || p.user == nil {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			} else {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			}
			return
		}
		if !csrfOK(r, p) {
			s.render(w, r, p, http.StatusForbidden, "error", "Error", errors.New("the form expired, please reload the page"))
			return
		}
		if (level == approverReq && !p.canApprove()) || (level == adminReq && !p.isAdmin()) {
			s.render(w, r, p, http.StatusForbidden, "error", "Error", errors.New("your role does not allow this"))
			return
		}
		if err := h(w, r, p); err != nil {
			ae := s.toAPIError(err)
			msg := ae.msg
			if list, ok := ae.details.([]string); ok {
				msg += ": " + strings.Join(list, "; ")
			}
			s.render(w, r, p, ae.status, "error", "Error", errors.New(msg))
		}
	}
}

func redirect(w http.ResponseWriter, r *http.Request, to, msg string) {
	redirectKind(w, r, to, "", msg)
}

// The kinds of a message that is not "done".
const (
	kindDenied = "denied" // the user said no
	kindNote   = "note"   // nothing happened, or not what was asked for
)

// redirectKind is redirect with the kind of the message.
func redirectKind(w http.ResponseWriter, r *http.Request, to, kind, msg string) {
	if msg != "" {
		sep := "?"
		if strings.Contains(to, "?") {
			sep = "&"
		}
		to += sep + "msg=" + url.QueryEscape(msg)
		if kind != "" {
			to += "&kind=" + kind
		}
	}
	http.Redirect(w, r, to, http.StatusSeeOther) //nolint:gosec // G710: target is a local path (safeNext / fixed paths), never an external URL
}

// staticFiles serves the embedded UI files. The font files get their type
// explicitly (the table of Go's mime package depends on the system's
// /etc/mime.types) and may be cached for a day; the service worker keeps
// its own copy under a versioned cache name.
func staticFiles(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".woff2") {
			w.Header().Set("Content-Type", "font/woff2")
			w.Header().Set("Cache-Control", "public, max-age=86400")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) routesWeb() {
	m := s.mux
	static, _ := fs.Sub(staticFS, "static")
	m.Handle("GET /static/", http.StripPrefix("/static/", staticFiles(http.FileServerFS(static))))
	m.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, static, "manifest.webmanifest")
	})
	// The cache name of the worker is derived from the UI files, once.
	swSource := sync.OnceValues(func() ([]byte, error) { return serviceWorkerSource(static) })
	m.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		body, err := swSource()
		if err != nil {
			http.Error(w, "service worker unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, "sw.js", time.Time{}, bytes.NewReader(body))
	})

	m.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, nil, 200, "login", "Sign in", map[string]string{"Next": safeNext(r.URL.Query().Get("next"))})
	})
	m.HandleFunc("POST /login", s.webLogin)
	m.HandleFunc("POST /logout", s.web(userOnly, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		s.logout(w, r, p)
		redirect(w, r, "/login", "")
		return nil
	}))

	m.HandleFunc("GET /{$}", s.web(userOnly, s.webInbox))
	m.HandleFunc("POST /inbox/documents/seen", s.web(userOnly, s.webInboxDocumentsSeen))
	m.HandleFunc("GET /approvals/{id}", s.web(userOnly, s.webApproval))
	m.HandleFunc("POST /approvals/{id}/approve", s.web(approverReq, s.webApprove))
	m.HandleFunc("POST /approvals/{id}/deny", s.web(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		if err := s.e.Deny(r.Context(), r.PathValue("id"), p.user, decisionText(r.PostFormValue("comment"), r.PostFormValue("reason"))); err != nil {
			return err
		}
		redirectKind(w, r, "/", kindDenied, "The request was denied.")
		return nil
	}))
	m.HandleFunc("GET /submissions/{id}", s.web(userOnly, s.webSubmission))
	m.HandleFunc("POST /submissions/{id}/approve", s.web(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		if err := s.e.ApproveSubmission(r.Context(), r.PathValue("id"), p.user, r.PostFormValue("comment")); err != nil {
			return err
		}
		if v, err := s.st.SavedVersionByID(r.Context(), r.PathValue("id")); err == nil && v.State == store.VersionPending {
			redirect(w, r, "/submissions/"+v.ID, "Your approval is recorded. The action is saved when the others have approved.")
			return nil
		}
		redirect(w, r, "/", "Action saved.")
		return nil
	}))
	m.HandleFunc("POST /submissions/{id}/deny", s.web(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		if err := s.e.DenySubmission(r.Context(), r.PathValue("id"), p.user, decisionText(r.PostFormValue("comment"), r.PostFormValue("reason"))); err != nil {
			return err
		}
		redirectKind(w, r, "/", kindDenied, "The submission was denied.")
		return nil
	}))

	m.HandleFunc("GET /actions", s.web(userOnly, s.webActions))
	m.HandleFunc("GET /actions/{id}", s.web(userOnly, s.webAction))
	m.HandleFunc("GET /probes/{alias}", s.web(userOnly, s.webProbes))
	m.HandleFunc("GET /probes/{alias}/{name}", s.web(userOnly, s.webProbe))
	m.HandleFunc("POST /actions/{id}/run", s.web(approverReq, s.webRunAction))
	m.HandleFunc("POST /actions/{id}/standing", s.web(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		id := r.PathValue("id")
		msg := "Standing approval restored."
		switch r.PostFormValue("op") {
		case "revoke":
			open, err := s.e.RevokeStanding(r.Context(), id, p.user)
			if err != nil {
				return err
			}
			msg = "Standing approval revoked: requests need an approval now."
			switch {
			case open.Unknown:
				msg += " The runs of this action that are queued or restarting could not be listed: look in the run list for runs that were created before and cancel them if they should not run."
			case open.More:
				msg += fmt.Sprintf(" More than %d runs of this action are queued or restarting and were created before: the newest are listed below, cancel the others in the run list if they should not run.", engine.OpenRunsLimit)
			case len(open.Runs) > 0:
				msg += fmt.Sprintf(" %d run(s) of this action are queued or restarting and were created before: cancel them below if they should not run.", len(open.Runs))
			}
		case "restore":
			if err := s.e.RestoreStanding(r.Context(), id, p.user, r.PostFormValue("version")); err != nil {
				return err
			}
		default:
			return &action.ValidationError{Problems: []string{"unknown operation"}}
		}
		redirect(w, r, "/actions/"+id, msg)
		return nil
	}))
	m.HandleFunc("POST /actions/{id}/state", s.web(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		state := r.PostFormValue("state")
		switch state {
		case store.SavedActive, store.SavedDisabled, store.SavedDeleted:
		default:
			return &action.ValidationError{Problems: []string{"unknown state"}}
		}
		if err := s.e.SetSavedState(r.Context(), r.PathValue("id"), state, p.user); err != nil {
			return err
		}
		if state == store.SavedDeleted {
			redirect(w, r, "/actions", "Action deleted.")
		} else {
			redirect(w, r, "/actions/"+r.PathValue("id"), "Action "+state+".")
		}
		return nil
	}))

	m.HandleFunc("GET /runs", s.web(userOnly, s.webRuns))
	m.HandleFunc("GET /runs/{id}", s.web(userOnly, s.webRun))
	m.HandleFunc("POST /runs/{id}/cancel", s.web(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		if err := s.e.Cancel(r.Context(), r.PathValue("id"), p.actor()); err != nil {
			return err
		}
		redirect(w, r, "/runs/"+r.PathValue("id"), "Cancel requested.")
		return nil
	}))
	m.HandleFunc("POST /runs/{id}/dry-run", s.web(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		if err := s.e.StartDryRun(r.Context(), r.PathValue("id"), p.user); err != nil {
			return err
		}
		ap, err := s.st.ApprovalByRun(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		redirect(w, r, "/approvals/"+ap.ID, "Dry run started.")
		return nil
	}))
	m.HandleFunc("POST /runs/{id}/request-again", s.web(approverReq, s.webRequestAgain))
	m.HandleFunc("POST /runs/{id}/revert", s.web(approverReq, s.webRevert))
	m.HandleFunc("POST /runs/{id}/request-revert", s.web(approverReq, s.webRequestRevert))
	m.HandleFunc("POST /runs/{id}/release-locks", s.web(approverReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		released, err := s.e.ReleaseLocks(r.Context(), r.PathValue("id"), p.user)
		if err != nil {
			return err
		}
		msg, kind := "Locks released.", ""
		if len(released) == 0 {
			msg, kind = "No locks to release.", kindNote
		}
		redirectKind(w, r, "/runs/"+r.PathValue("id"), kind, msg)
		return nil
	}))

	m.HandleFunc("POST /formatted", s.web(userOnly, s.webFormatted))

	s.routesDecisionsWeb()
	m.HandleFunc("GET /audit", s.web(userOnly, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		f, err := auditFilter(r)
		if err != nil {
			return err
		}
		es, err := s.st.SearchAudit(r.Context(), f)
		if err != nil {
			return err
		}
		s.render(w, r, p, 200, "audit", "Audit", map[string]any{"Entries": es, "Q": r.URL.Query()})
		return nil
	}))

	m.HandleFunc("GET /admin", s.web(adminReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		return s.renderAdmin(w, r, p, "")
	}))
	m.HandleFunc("POST /admin/users", s.web(adminReq, s.webCreateUser))
	m.HandleFunc("POST /admin/users/{id}/disabled", s.web(adminReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		disable := r.PostFormValue("disabled") == "true"
		if disable && r.PathValue("id") == p.user.ID {
			return &action.ValidationError{Problems: []string{"you cannot disable yourself"}}
		}
		if err := admin.SetUserDisabled(r.Context(), s.st, p.actor(), r.PathValue("id"), disable); err != nil {
			return err
		}
		redirect(w, r, "/admin", "User updated.")
		return nil
	}))
	m.HandleFunc("GET /admin/users/{id}/delete", s.web(adminReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		u, err := s.deletableUser(r, p)
		if err != nil {
			return err
		}
		s.render(w, r, p, 200, "userdelete", "Delete user", map[string]any{"U": u})
		return nil
	}))
	m.HandleFunc("POST /admin/users/{id}/delete", s.web(adminReq, s.webDeleteUser))
	m.HandleFunc("POST /admin/clients", s.web(adminReq, s.webCreateClient))
	m.HandleFunc("GET /admin/clients/{id}/rotate", s.web(adminReq, s.webClientConfirm("clientrotate", "Rotate token")))
	m.HandleFunc("POST /admin/clients/{id}/rotate", s.web(adminReq, s.webRotateClient))
	m.HandleFunc("GET /admin/clients/{id}/revoke", s.web(adminReq, s.webClientConfirm("clientrevoke", "Revoke client")))
	m.HandleFunc("POST /admin/clients/{id}/revoke", s.web(adminReq, s.webRevokeClient))
	m.HandleFunc("POST /admin/reload", s.web(adminReq, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		if _, err := s.e.Reload(r.Context()); err != nil {
			return err
		}
		s.audit(r.Context(), p.actor(), "config_reloaded", "", "", "")
		redirect(w, r, "/admin", "Actions reloaded.")
		return nil
	}))
}

// safeNext only allows local redirect targets: an absolute path on this
// host. Browsers strip tabs and line breaks from URLs and treat a backslash
// like a slash, so any control or white space character, any backslash, a
// leading "//" and any scheme or host make the target unsafe.
func safeNext(n string) string {
	if !strings.HasPrefix(n, "/") || strings.HasPrefix(n, "//") {
		return "/"
	}
	// A second slash or backslash after the first one makes the target
	// protocol-relative ("/\host" and "//host" both are for browsers).
	if len(n) > 1 && (n[1] == '/' || n[1] == '\\') {
		return "/"
	}
	for _, r := range n {
		if r == '\\' || unicode.IsControl(r) || unicode.IsSpace(r) {
			return "/"
		}
	}
	u, err := url.Parse(n)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") {
		return "/"
	}
	return n
}

func (s *Server) webLogin(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.PostFormValue("next"))
	_, _, err := s.login(w, r, r.PostFormValue("username"), r.PostFormValue("password"), r.PostFormValue("totp"))
	if err != nil {
		status := http.StatusUnauthorized
		if errors.Is(err, errThrottled) {
			status = http.StatusTooManyRequests
		} else if !errors.Is(err, errBadLogin) && !errors.Is(err, errNeedCode) && !errors.Is(err, errBadCode) {
			status, err = http.StatusInternalServerError, errors.New("login failed")
		}
		s.render(w, r, nil, status, "login", "Sign in", map[string]string{"Next": next, "Error": err.Error(), "Username": r.PostFormValue("username")})
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther) //nolint:gosec // G710: target is a local path (safeNext / fixed paths), never an external URL
}

func (s *Server) webInbox(w http.ResponseWriter, r *http.Request, p *principal) error {
	items, err := s.inbox(r.Context())
	if err != nil {
		return err
	}
	active, err := s.st.ListRuns(r.Context(), store.RunFilter{States: []string{store.StateQueued, store.StateRunning, store.StateReverting, store.StateRestarting}, Limit: 50})
	if err != nil {
		return err
	}
	open, err := s.openDecisionsInOrder(r.Context())
	if err != nil {
		return err
	}
	names := s.clientNames(r.Context())
	var decisions []decisionRow
	for _, d := range open {
		decisions = append(decisions, decisionRow{Decision: d, Requester: requesterOf(names, d.ClientID)})
	}
	fresh, err := s.st.UnseenDocuments(r.Context(), p.user.ID, time.Now().Add(-inboxDocumentWindow), inboxDocumentLimit)
	if err != nil {
		return err
	}
	var documents []documentRow
	for _, d := range fresh {
		documents = append(documents, documentRow{Document: d, Client: requesterOf(names, d.ClientID)})
	}
	s.render(w, r, p, 200, "inbox", "Inbox", map[string]any{"Items": items, "Decisions": decisions, "Documents": documents, "Active": active,
		"ReviewStatus": s.inboxReviews(r.Context(), items), "Similar": s.inboxSimilar(r.Context(), p, items)})
	return nil
}

const (
	// inboxDocumentWindow and inboxDocumentLimit bound the list of new
	// documents in the inbox: the last 7 days, at most 20.
	inboxDocumentWindow = 7 * 24 * time.Hour
	inboxDocumentLimit  = 20
)

// documentRow is a card of a new document in the inbox.
type documentRow struct {
	*store.Document
	Client string
}

// webInboxDocumentsSeen marks every new document of the inbox as read for the
// signed-in user (each user has their own state, a viewer too).
func (s *Server) webInboxDocumentsSeen(w http.ResponseWriter, r *http.Request, p *principal) error {
	if err := s.st.MarkDocumentsSeen(r.Context(), p.user.ID, time.Now().Add(-inboxDocumentWindow)); err != nil {
		return err
	}
	redirect(w, r, "/", "")
	return nil
}

// partView pairs an archived part with its run state. Category is the
// effective category: the archived one until an approver confirms another.
// Enforced is what the part's executor will enforce on this host, shown
// before the part has run.
type partView struct {
	action.Part
	Run      *store.RunPart
	Enforced string
}

func partViews(a *action.Action, r *store.Run) []partView {
	var out []partView
	for i, p := range a.Parts {
		pv := partView{Part: p}
		for _, rp := range r.Parts {
			if rp.Idx == i {
				pv.Run = rp
			}
		}
		out = append(out, pv)
	}
	return out
}

// runPartViews is partViews with the categories the approver confirmed: once
// the approval is approved, run_parts holds them (the store writes them in
// the approval transaction). Before the decision, and after a denial or
// expiry, the archived categories stay.
func (s *Server) runPartViews(ctx context.Context, a *action.Action, r *store.Run) []partView {
	out := partViews(a, r)
	approved := false
	if ap, err := s.st.ApprovalByRun(ctx, r.ID); err == nil && ap.State == "approved" {
		approved = true
	}
	for i := range out {
		rp := out[i].Run
		if rp == nil {
			continue
		}
		if approved && rp.Category != "" {
			out[i].Category = action.Category(rp.Category)
		}
		if rp.Sandbox == "" {
			out[i].Enforced = s.e.EnforcedIsolation(rp.Executor)
		}
	}
	return out
}

// overallRisk is the strictest effective category of the parts, or fallback
// when there are no parts.
func overallRisk(parts []partView, fallback string) string {
	if len(parts) == 0 {
		return fallback
	}
	cs := make([]action.Category, len(parts))
	for i, p := range parts {
		cs[i] = p.Category
	}
	return string(action.Strictest(cs...))
}

func hasIrreversible(a *action.Action) bool {
	for _, p := range a.Parts {
		if p.Category == action.Irreversible {
			return true
		}
	}
	return false
}

func hasBackup(a *action.Action) bool {
	for _, p := range a.Parts {
		if p.Backup != nil {
			return true
		}
	}
	return false
}

func (s *Server) webApproval(w http.ResponseWriter, r *http.Request, p *principal) error {
	d, err := s.approvalDetail(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	dryLog, _, _ := readLog(d.Run, d.Action, "", 300, true)
	parts := s.runPartViews(r.Context(), d.Action, d.Run)
	var reviewers []*store.Client
	if d.Approval.State == "pending" && d.Blocked == "" && p.canApprove() {
		if reviewers, err = s.e.Reviewers(r.Context(), d.Run); err != nil {
			return err
		}
	}
	var sim *engine.Similar
	// The hint is for approvers (SPEC 3.3, docs/api.md); a viewer sees the
	// approval but not what was approved before.
	if d.Approval.State == "pending" && d.Blocked == "" && p.canApprove() {
		if sim, err = s.e.SimilarApprovals(r.Context(), d.Run, d.Action); err != nil {
			s.log.Warn("similar approvals", "run", d.Run.ID, "error", err) // a hint: the page works without it
			sim = nil
		}
	}
	// The document that the requester attached. It may have been removed by
	// the retention since; the approval then says so.
	var docView map[string]any
	docGone := false
	if id := d.Run.DocumentID; id != "" {
		doc, err := s.st.DocumentByID(r.Context(), id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			docGone = true
		case err != nil:
			return err
		default:
			if docView, err = s.documentView(r.Context(), doc); err != nil {
				s.log.Warn("document preview", "document", id, "error", err) // the link still works
				docView = map[string]any{"Doc": doc, "Client": s.clientNames(r.Context())[doc.ClientID]}
			}
		}
	}
	d.Approval.Required = s.e.RequiredApprovals()
	voted, own := false, false
	if p.user != nil {
		for _, v := range d.Approval.Votes {
			voted = voted || (v.UserID == p.user.ID && v.Decision == "approve")
		}
		// With several approvals needed the requester's own vote is refused.
		own = d.Approval.Required > 1 && d.Run.UserID != "" && d.Run.UserID == p.user.ID
	}
	s.render(w, r, p, 200, "approval", "Approval", map[string]any{
		"Document": docView, "DocumentGone": docGone, "Voted": voted, "Own": own, "Reviews": d.Reviews, "ReviewStatus": newReviewStatus(d.Reviews), "Reviewers": reviewers, "Similar": sim,
		"D": d, "Parts": parts, "Risk": overallRisk(parts, string(d.Action.Category())), "Requester": s.runRequester(r.Context(), d.Run), "Ticket": s.newTicketView(d.Run.Ticket, false),
		"HasBackup": hasBackup(d.Action), "DryRunLog": dryLog, "DryRunnable": d.Action.AnyDryRun(), "CodeHash": d.Run.CodeHash,
		"Pending": d.Approval.State == "pending", "Blocked": d.Blocked, "Scripts": s.newCodeView(r, d.Action),
	})
	return nil
}

func approvalInput(r *http.Request, a *action.Action) engine.ApprovalInput {
	in := engine.ApprovalInput{Categories: map[string]action.Category{}, BackupEnabled: r.PostFormValue("backup") == "on",
		Comment: r.PostFormValue("comment")}
	for _, p := range a.Parts {
		if v := r.PostFormValue("cat_" + p.ID); v != "" {
			in.Categories[p.ID] = action.Category(v)
		}
	}
	return in
}

// webApprove approves; irreversible runs need a second confirmation step.
func (s *Server) webApprove(w http.ResponseWriter, r *http.Request, p *principal) error {
	if err := s.e.CheckApproval(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	d, err := s.approvalDetail(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	in := approvalInput(r, d.Action)
	// A failed review needs its own confirmation, before the one for
	// irreversible parts. The engine enforces it too (API: confirm_failed_review).
	failed, err := s.e.FailedReviews(r.Context(), d.Run)
	if err != nil {
		return err
	}
	// The confirmation is bound to the failed reviews that were shown: when
	// another one arrives after the page was read, the page comes again.
	token := reviewToken(failed)
	reviewConfirmed := len(failed) > 0 && r.PostFormValue("confirm_review") == token
	if len(failed) > 0 && !reviewConfirmed {
		s.render(w, r, p, 200, "reviewconfirm", "Failed review", map[string]any{"D": d, "In": in, "Failed": failed, "Token": token})
		return nil
	}
	in.ConfirmFailedReview = reviewConfirmed
	preview := in
	preview.DoubleConfirm = true
	dec, binding, notes, err := s.e.Decide(d.Run, d.Action, preview)
	if err != nil {
		return err
	}
	irreversible := false
	for _, c := range dec.Categories {
		irreversible = irreversible || c == action.Irreversible
	}
	if irreversible && r.PostFormValue("confirm") != "irreversible" {
		var ids []string
		for id, c := range dec.Categories {
			if c == action.Irreversible {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		s.render(w, r, p, 200, "confirm", "Confirm", map[string]any{"D": d, "In": in, "Binding": binding,
			"Notes": notes, "Irreversible": ids, "Backup": dec.BackupEnabled, "ReviewConfirmed": reviewConfirmed, "Token": token})
		return nil
	}
	in.DoubleConfirm = irreversible
	if err := s.e.Approve(r.Context(), d.Approval.ID, p.user, in); err != nil {
		return err
	}
	if ap, err := s.st.GetApproval(r.Context(), d.Approval.ID); err == nil && ap.State == "pending" {
		// One approval of several: nothing runs yet.
		redirect(w, r, "/approvals/"+ap.ID, fmt.Sprintf("Your approval is recorded (%d of %d). The run starts when the others have approved.", ap.Given, s.e.RequiredApprovals()))
		return nil
	}
	redirect(w, r, "/runs/"+d.Run.ID, "Approved.")
	return nil
}

func (s *Server) webSubmission(w http.ResponseWriter, r *http.Request, p *principal) error {
	v, err := s.st.SavedVersionByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	a, err := engine.SubmissionAction(v)
	if err != nil {
		return err
	}
	var active *action.Action
	if cur := s.e.Catalog().Actions[v.ActionID]; cur != nil && cur.Source == action.SourceSaved {
		active = cur
	}
	origin, err := s.originOf(r, v.ID)
	if err != nil {
		return err
	}
	votes, err := s.st.SubmissionVotes(r.Context(), v.ID)
	if err != nil {
		return err
	}
	required, given, voted := s.e.RequiredApprovals(), 0, false
	for _, vt := range votes {
		if vt.Decision == "approve" {
			// Of an open review only the votes of active approvers count.
			if vt.Counts || v.State != store.VersionPending {
				given++
			}
			voted = voted || (p.user != nil && vt.UserID == p.user.ID)
		}
	}
	// With several approvals needed the person who saved the run as a
	// template cannot approve it.
	own := required > 1 && p.user != nil && origin != nil && origin.CreatedBy == "user:"+p.user.Username
	s.render(w, r, p, 200, "submission", "Storage review", map[string]any{
		"Votes": votes, "Given": given, "Required": required, "Voted": voted, "Own": own, "Origin": origin, "V": v, "A": a, "Active": active, "Requester": s.requesterName(r.Context(), v.ClientID, ""),
		"Pending": v.State == store.VersionPending, "NoApproval": a.Approval == action.ApprovalNone,
		"Irreversible": hasIrreversible(a), "Scripts": s.newCodeView(r, a),
	})
	return nil
}

func (s *Server) webActions(w http.ResponseWriter, r *http.Request, p *principal) error {
	c := s.e.Catalog()
	type group struct {
		Name    string
		Actions []actionSummary
	}
	probes := map[string][]probeView{}
	var groups []*group
	idx := map[string]*group{}
	for _, a := range visibleActions(p, c) {
		g := idx[a.Group]
		if g == nil {
			g = &group{Name: a.Group}
			idx[a.Group] = g
			groups = append(groups, g)
		}
		g.Actions = append(g.Actions, summarize(a, c))
		probes[a.ID] = s.probeViews(a)
	}
	var broken int
	for _, l := range c.Loaded {
		if l.Err != nil {
			broken++
		}
	}
	s.render(w, r, p, 200, "actions", "Actions", map[string]any{"Groups": groups, "Broken": broken, "Probes": probes})
	return nil
}

func (s *Server) webAction(w http.ResponseWriter, r *http.Request, p *principal) error {
	id := r.PathValue("id")
	c := s.e.Catalog()
	a, ok := c.Actions[id]
	data := map[string]any{"ID": id}
	if ok {
		data["A"], data["S"], data["CodeHash"] = a, summarize(a, c), action.CodeHash(a)
		data["DryRunnable"] = a.AnyDryRun()
		data["Scripts"] = s.newCodeView(r, a)
		data["TicketIDs"] = s.cfg.Tickets.BaseURL != ""
		data["Warnings"] = action.DefinitionWarnings(a)
		data["Probes"] = s.probeViews(a)
		data["IsSaved"] = c.Saved[id] != nil
		if n := s.e.RequiredApprovals(); n > 1 {
			data["FourEyes"] = n // one person cannot restore a standing approval
		}
		if c.StandingState(a, time.Now()) == engine.StandingRevoked {
			// A revocation does not stop runs that were queued before it.
			data["OpenRuns"] = s.e.OpenRunsOf(r.Context(), id)
		}
	} else {
		sa, err := s.st.SavedActionByID(r.Context(), id)
		if err != nil || sa.State == store.SavedDeleted {
			return engine.ErrNotFound
		}
		data["Saved"] = sa
	}
	if info := c.Saved[id]; info != nil || data["Saved"] != nil {
		versions, _ := s.st.SavedVersionsOf(r.Context(), id)
		data["Versions"] = versions
	}
	s.render(w, r, p, 200, "action", "Action", data)
	return nil
}

func (s *Server) webRunAction(w http.ResponseWriter, r *http.Request, p *principal) error {
	a, ok := s.e.Catalog().Actions[r.PathValue("id")]
	if !ok {
		return engine.ErrNotFound
	}
	raw := map[string]any{}
	for _, d := range a.Params {
		v := r.PostFormValue("p_" + d.Name)
		if v == "" && d.Secret && d.Default != nil {
			continue // the page does not show this default, so empty means: use it
		}
		switch d.Type {
		case "bool":
			raw[d.Name] = v == "on" || v == "true"
		case "int", "number":
			if v == "" {
				continue
			}
			raw[d.Name] = v
		default:
			if v == "" && !d.Required {
				continue
			}
			raw[d.Name] = v
		}
	}
	c, err := s.e.RequestFixed(r.Context(), p.requester(), a.ID, raw, r.PostFormValue("reason"), r.PostFormValue("ticket"), r.PostFormValue("dry_run") == "on")
	if err != nil {
		return err
	}
	if ap, err := s.st.ApprovalByRun(r.Context(), c.Run.ID); err == nil {
		redirect(w, r, "/approvals/"+ap.ID, "Run requested.")
	} else {
		redirect(w, r, "/runs/"+c.Run.ID, "Run started.")
	}
	return nil
}

func (s *Server) webRuns(w http.ResponseWriter, r *http.Request, p *principal) error {
	f := store.RunFilter{ActionID: r.URL.Query().Get("action"), Limit: atoi(r.URL.Query().Get("limit"), 100)}
	if st := r.URL.Query().Get("state"); st != "" {
		f.States = []string{st}
	}
	runs, err := s.st.ListRuns(r.Context(), f)
	if err != nil {
		return err
	}
	s.render(w, r, p, 200, "runs", "Runs", map[string]any{"Runs": runs, "Q": r.URL.Query(), "States": []string{
		store.StatePendingApproval, store.StateDryRun, store.StateQueued, store.StateRunning, store.StateRestarting, store.StateReverting, store.StateSucceeded,
		store.StateReverted, store.StateHalted, store.StateHaltedReverted, store.StateDenied, store.StateExpired, store.StateStale, store.StateQueuedTimeout,
		store.StateInterrupted, store.StateCancelled}})
	return nil
}

func (s *Server) webRun(w http.ResponseWriter, r *http.Request, p *principal) error {
	run, err := s.st.GetRun(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	a, aerr := engine.LoadArchivedAction(run)
	data := map[string]any{"R": run, "Risk": run.Category, "Requester": s.runRequester(r.Context(), run)}
	if aerr != nil {
		data["ArchiveError"] = aerr.Error()
	} else {
		parts := s.runPartViews(r.Context(), a, run)
		data["Parts"] = parts
		data["Scripts"] = s.newCodeView(r, a)
		data["Risk"] = overallRisk(parts, run.Category)
		part := r.URL.Query().Get("part")
		log, truncated, err := readLog(run, a, part, 1000, false)
		if err == nil {
			data["Log"], data["Truncated"], data["Part"] = log, truncated, part
		}
	}
	if ap, err := s.st.ApprovalByRun(r.Context(), run.ID); err == nil {
		data["Approval"] = ap
		// An approved ad-hoc run can become a template (a storage review).
		canTemplate := ap.State == "approved" && run.Kind == action.KindAdhoc && aerr == nil
		data["CanTemplate"] = canTemplate
		if a != nil {
			data["TemplateTitle"] = a.Title
			if canTemplate && p.canApprove() {
				data["TemplateID"] = s.suggestFreeTemplateID(r.Context(), a.Title)
			}
		}
	}
	if locks, err := s.st.LocksOf(r.Context(), run.ID); err == nil {
		data["Locks"] = locks
	}
	// A revert that runs goes to its end; one that still waits can be cancelled.
	data["RevertRuns"] = run.State == store.StateReverting && !s.e.RevertWaits(run.ID)
	if run.State == store.StateHalted {
		data["Revert"] = s.revertView(run, a)
	}
	if v := s.revertRunView(r.Context(), run, a); v.Offered() {
		data["RevertRun"] = v
	}
	if r.URL.Query().Get("status") == "1" {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		st, err := s.e.TargetStatus(ctx, run.ID)
		if err != nil {
			data["StatusError"] = err.Error()
		}
		data["Status"] = st
	}
	data["Ticket"] = s.newTicketView(run.Ticket, false)
	s.render(w, r, p, 200, "run", "Run", data)
	return nil
}

// adminPage is what the admin page shows besides the lists.
type adminPage struct {
	Token string // a new token or signing secret, shown once
	// The forms, filled in and with the reason, after a refused confirmation.
	NewUser   userForm
	NewClient *clientForm // nil: a new form
}

func (s *Server) renderAdmin(w http.ResponseWriter, r *http.Request, p *principal, token string) error {
	return s.renderAdminPage(w, r, p, http.StatusOK, adminPage{Token: token})
}

func (s *Server) renderAdminPage(w http.ResponseWriter, r *http.Request, p *principal, status int, page adminPage) error {
	us, err := s.st.Users(r.Context())
	if err != nil {
		return err
	}
	cs, err := s.st.Clients(r.Context())
	if err != nil {
		return err
	}
	if page.NewClient == nil {
		// ask_decision is on for a new client (#548).
		page.NewClient = &clientForm{Rights: map[string]bool{"ask_decision": true}}
	}
	s.render(w, r, p, status, "admin", "Admin", map[string]any{"Users": us, "Clients": cs, "Token": page.Token,
		"NewUser": page.NewUser, "NewClient": page.NewClient, "Validation": validationReport(s.e.Catalog())})
	return nil
}

// deletableUser returns the user of the {id} path value for the delete
// confirmation page and the deletion itself, or the reason why the acting
// admin may not delete it.
func (s *Server) deletableUser(r *http.Request, p *principal) (*store.User, error) {
	u, err := s.st.CheckUserDeletable(r.Context(), r.PathValue("id"), p.user.ID)
	if err != nil {
		return nil, deleteUserError(err)
	}
	return u, nil
}

// deleteUserError turns the refusals of store.DeleteUser into a message for
// the admin.
func deleteUserError(err error) error {
	switch {
	case errors.Is(err, store.ErrUserSelf):
		return &action.ValidationError{Problems: []string{"you cannot delete yourself"}}
	case errors.Is(err, store.ErrLastAdmin):
		return &action.ValidationError{Problems: []string{"the last active admin cannot be deleted"}}
	}
	return err
}

// reviewToken identifies the failed reviews that an approver was shown, by
// their IDs and the time of their answer (an answer that is changed gets a new
// time). It is the value of the hidden field confirm_review, so a confirmation
// only covers what was on the page. It is no secret, and the engine does not
// look at it: the engine asks for confirm_failed_review.
func reviewToken(failed []*store.Review) string {
	if len(failed) == 0 {
		return ""
	}
	h := sha256.New()
	for _, v := range failed {
		fmt.Fprintf(h, "%s|%d\n", v.ID, v.DecidedAt.UnixNano())
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

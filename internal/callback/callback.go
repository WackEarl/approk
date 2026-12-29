// Package callback delivers signed webhook notifications to API clients.
package callback

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/netguard"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// Header names.
const (
	HeaderSignature = "X-Approk-Signature"
	HeaderDelivery  = "X-Approk-Delivery"
	HeaderEvent     = "X-Approk-Event"
)

// NewSecret returns a random signing secret.
func NewSecret() string {
	b := make([]byte, 32)
	rand.Read(b) // never fails since Go 1.24
	return "whsec_" + hex.EncodeToString(b)
}

// Sign returns the signature header value for a body.
func Sign(secret string, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

// Verify checks a signature header (for receivers and tests). Signatures
// older than maxAge are rejected.
func Verify(secret, header string, body []byte, now time.Time, maxAge time.Duration) bool {
	var ts, sig string
	for p := range strings.SplitSeq(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sig = v
		}
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || sig == "" {
		return false
	}
	if d := now.Sub(time.Unix(n, 0)); d > maxAge || d < -maxAge {
		return false
	}
	want := Sign(secret, time.Unix(n, 0), body)
	return hmac.Equal([]byte(want), []byte("t="+ts+",v1="+sig))
}

// ValidateURL checks a callback URL before it is stored: https anywhere,
// http only for private (LAN) addresses, no credentials in the URL.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return errors.New("callback URL must be an absolute http(s) URL")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return errors.New("callback URL must use https (or http inside the LAN)")
	}
	if u.User != nil {
		return errors.New("callback URL must not contain credentials")
	}
	if u.Fragment != "" {
		return errors.New("callback URL must not contain a fragment")
	}
	return nil
}

// Part is the per-part result in a run payload.
type Part struct {
	ID         string `json:"id"`
	Category   string `json:"category"`
	State      string `json:"state"`
	ExitCode   *int   `json:"exit_code"`
	TestPassed *bool  `json:"test_passed"`
	Reverted   bool   `json:"reverted"`
}

// Payload is the JSON body of a callback. It never contains code,
// parameter values or secrets.
type Payload struct {
	Source       string `json:"source"`
	Event        string `json:"event"`
	DeliveryID   string `json:"delivery_id"`
	RunID        string `json:"run_id,omitempty"`
	SubmissionID string `json:"submission_id,omitempty"`
	Action       string `json:"action"`
	Kind         string `json:"kind,omitempty"`
	Title        string `json:"title,omitempty"`
	Ticket       string `json:"ticket,omitempty"`
	Reason       string `json:"reason,omitempty"`
	// Comment is the optional text of the person who decided, for the events
	// approved and denied and for the action submissions.
	Comment   string     `json:"comment,omitempty"`
	VersionNo int        `json:"version_no,omitempty"`
	State     string     `json:"state"`
	Started   *time.Time `json:"started,omitempty"`
	Finished  *time.Time `json:"finished,omitempty"`
	Parts     []Part     `json:"parts,omitempty"`
	// LogTail is the end of the run log (secrets are masked when the log is
	// written), only for clients with callbacks.clients.<name>.log_lines.
	// LogTruncated says that the log has more lines before them.
	LogTail      []string `json:"log_tail,omitempty"`
	LogTruncated bool     `json:"log_truncated,omitempty"`
	RunURL       string   `json:"run_url,omitempty"`
	ApprovalURL  string   `json:"approval_url,omitempty"`
	// ReviewID, ReviewURL, CodeHash and ParamsHash are set for the event
	// review_requested, which goes to the client that is asked for the
	// review. The hashes are the ones to send back with the answer.
	ReviewID   string `json:"review_id,omitempty"`
	ReviewURL  string `json:"review_url,omitempty"`
	CodeHash   string `json:"code_hash,omitempty"`
	ParamsHash string `json:"params_hash,omitempty"`
	// DecisionID, Answer and DecisionURL are set for the events
	// decision_answered and decision_expired, which go to the client that
	// asked. Title is the question and State is answered or expired; Answer
	// is the key of the option (of several the keys, separated by commas),
	// Answers the list of the keys and Comment the text of the person.
	// Other says that the person picked none of the options: Comment is the
	// answer then, and Answer and Answers are missing. The context of the
	// decision is not part of the payload.
	DecisionID  string   `json:"decision_id,omitempty"`
	Answer      string   `json:"answer,omitempty"`
	Answers     []string `json:"answers,omitempty"`
	Other       bool     `json:"other,omitempty"`
	DecisionURL string   `json:"decision_url,omitempty"`
}

func tp(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// Limits of the delivery. A slot is held for one attempt only, never while a
// retry waits.
const (
	maxInFlight  = 8    // attempts at the same time
	maxPerClient = 2    // ... to one client
	maxPending   = 2000 // deliveries that run or wait for a slot or a retry
)

// Dispatcher queues engine events and delivers them to client callbacks.
type Dispatcher struct {
	st      *store.Store
	cfg     *config.Config
	box     *secretbox.Box
	log     *slog.Logger
	version string
	bearer  map[string]bearerSource // by client name, from callbacks.clients
	warned  sync.Map                // client names already warned about a bearer token over http
	// onResult, if set, is told the final outcome of every callback
	// delivery: "delivered", "failed" or "dropped" (the queue was full).
	// It is set with SetResultObserver before Start.
	onResult func(outcome string)

	queue  chan engine.Event
	global chan struct{}   // attempt slots of all clients
	ctx    context.Context // lifetime of the delivery goroutines, owned by the dispatcher
	stop   context.CancelFunc
	wg     sync.WaitGroup

	mu         sync.Mutex // guards pending and clients
	pending    int        // deliveries that run or wait for a slot or a retry
	maxPending int        // limit of pending; tests lower it
	clients    map[string]*clientSlots

	// Sleep waits between attempts; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// New creates a dispatcher. It fails when the bearer token of a client in
// callbacks.clients cannot be read. Call Start before events arrive.
func New(st *store.Store, cfg *config.Config, box *secretbox.Box, log *slog.Logger, version string) (*Dispatcher, error) {
	bearer, err := loadBearers(cfg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Dispatcher{st: st, cfg: cfg, box: box, log: log, version: version, bearer: bearer,
		queue: make(chan engine.Event, 1000), global: make(chan struct{}, maxInFlight), maxPending: maxPending, clients: map[string]*clientSlots{}, ctx: ctx, stop: cancel,
		Sleep: func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}, nil
}

// SetResultObserver sets the function that hears the final outcome of every
// callback delivery (see Dispatcher.onResult). Call it before Start.
func (d *Dispatcher) SetResultObserver(f func(outcome string)) { d.onResult = f }

func (d *Dispatcher) result(outcome string) {
	if d.onResult != nil {
		d.onResult(outcome)
	}
}

// Notify queues an event without blocking. It is an engine listener.
func (d *Dispatcher) Notify(ev engine.Event) {
	select {
	case d.queue <- ev:
	default:
		d.log.Error("callback queue full, event dropped", "event", ev.Name, "run", ev.RunID)
		d.result("dropped")
	}
}

// Start runs the delivery loop. Cancelling ctx (the service lifetime)
// ends it like Stop, without waiting for deliveries.
func (d *Dispatcher) Start(ctx context.Context) {
	context.AfterFunc(ctx, d.stop)
	// Lookups and audit entries use a context that Stop does not cancel, so
	// a delivery cut short by a shutdown still records its outcome. The
	// network calls use d.ctx and stop at once.
	bk := context.WithoutCancel(d.ctx)
	d.wg.Go(func() {
		for {
			select {
			case <-d.ctx.Done():
				return
			case ev := <-d.queue:
				d.handle(bk, ev)
			}
		}
	})
}

// Stop ends pending retries and waits up to timeout for deliveries.
func (d *Dispatcher) Stop(timeout time.Duration) {
	d.stop()
	done := make(chan struct{})
	go func() { d.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

// audit records a delivery outcome; a failing audit write is logged, it must
// not stop deliveries.
func (d *Dispatcher) audit(ctx context.Context, event, runID, actionID, details string) {
	if err := d.st.Audit(ctx, "system", event, runID, actionID, details); err != nil {
		d.log.Error("audit write failed", "error", err)
	}
}

func (d *Dispatcher) base() string { return strings.TrimRight(d.cfg.Server.BaseURL, "/") }

// build turns an event into the target client and payload.
func (d *Dispatcher) build(ctx context.Context, ev engine.Event) (string, *Payload, *store.Run, error) {
	p := &Payload{Source: "approk", Event: ev.Name, DeliveryID: ulid.New()}
	if ev.DecisionID != "" {
		dc, err := d.st.DecisionByID(ctx, ev.DecisionID)
		if err != nil {
			return "", nil, nil, err
		}
		p.DecisionID, p.Title, p.State = dc.ID, dc.Question, dc.State
		p.DecisionURL = d.base() + "/decisions/" + dc.ID
		if dc.State == store.DecisionAnswered {
			p.Answer, p.Answers, p.Comment = dc.AnswerKey, dc.AnswerKeys(), dc.AnswerNote
			p.Other = dc.AnsweredOther()
		}
		return dc.ClientID, p, nil, nil
	}
	if ev.SubmissionID != "" {
		v, err := d.st.SavedVersionByID(ctx, ev.SubmissionID)
		if err != nil {
			return "", nil, nil, err
		}
		p.SubmissionID, p.Action, p.VersionNo, p.State = v.ID, v.ActionID, v.VersionNo, v.State
		p.ApprovalURL = d.base() + "/submissions/" + v.ID
		if ev.Name == engine.EventSubmissionApproved || ev.Name == engine.EventSubmissionDenied {
			p.Comment = v.Comment
		}
		return v.ClientID, p, nil, nil
	}
	r, err := d.st.GetRun(ctx, ev.RunID)
	if err != nil {
		return "", nil, nil, err
	}
	p.RunID, p.Action, p.Kind, p.State = r.ID, r.ActionID, r.Kind, r.State
	p.Title, p.Ticket, p.Reason = r.Title, r.Ticket, r.Reason
	p.Started, p.Finished = tp(r.StartedAt), tp(r.FinishedAt)
	p.RunURL = d.base() + "/runs/" + r.ID
	if ev.Name == engine.EventApprovalRequested {
		if ap, err := d.st.ApprovalByRun(ctx, r.ID); err == nil {
			p.ApprovalURL = d.base() + "/approvals/" + ap.ID
		}
	}
	if ev.Name == engine.EventApproved || ev.Name == engine.EventDenied {
		if ap, err := d.st.ApprovalByRun(ctx, r.ID); err == nil {
			p.Comment = ap.Comment
		}
	}
	if ev.Name == engine.EventReviewRequested {
		// The reviewer is asked, not the client that requested the run, and
		// it gets neither the log nor the approval link: it reads the run
		// through the review.
		v, err := d.st.ReviewByID(ctx, ev.ReviewID)
		if err != nil {
			return "", nil, nil, err
		}
		p.ReviewID, p.ReviewURL = v.ID, d.base()+"/api/v1/reviews/"+v.ID
		p.CodeHash, p.ParamsHash = v.CodeHash, v.ParamsHash
		p.RunURL = ""
		return v.ReviewerClientID, p, nil, nil
	}
	for _, rp := range r.Parts {
		p.Parts = append(p.Parts, Part{ID: rp.PartID, Category: rp.Category, State: rp.State,
			ExitCode: rp.ExitCode, TestPassed: rp.TestPassed, Reverted: rp.Reverted})
	}
	return r.ClientID, p, r, nil
}

func (d *Dispatcher) handle(ctx context.Context, ev engine.Event) {
	if ev.Name == engine.EventSubmissionRequested || ev.Name == engine.EventApprovalVoted || ev.Name == engine.EventSubmissionVoted || ev.Name == engine.EventApprovalHeld || ev.Name == engine.EventDecisionRequested || ev.Name == engine.EventDecisionCancelled {
		return // for local listeners; the callback events are documented in docs/callbacks.md
	}
	clientID, p, r, err := d.build(ctx, ev)
	if err != nil || clientID == "" {
		return
	}
	c, err := d.st.ClientByID(ctx, clientID)
	if err != nil || c.CallbackURL == "" || !c.RevokedAt.IsZero() {
		return
	}
	if events := d.cfg.Callbacks.Clients[c.Name].Events; len(events) > 0 && !slices.Contains(events, ev.Name) {
		return
	}
	if n := d.cfg.Callbacks.Clients[c.Name].LogLines; n > 0 && r != nil {
		p.LogTail, p.LogTruncated = logTail(r.ArchivePath, n)
	}
	sealed, err := d.st.ClientCallbackSecret(ctx, clientID)
	if err != nil {
		return
	}
	secret, err := d.box.Open(sealed)
	if err != nil {
		d.audit(ctx, "callback_failed", p.RunID, p.Action, "cannot open callback secret: "+err.Error())
		d.result("failed")
		return
	}
	if d.ctx.Err() != nil {
		return
	}
	d.mu.Lock()
	if d.pending >= d.maxPending {
		d.mu.Unlock()
		d.log.Error("callback: too many deliveries waiting, event dropped", "client", c.Name, "event", ev.Name, "run", ev.RunID)
		d.result("dropped")
		return
	}
	d.pending++
	d.mu.Unlock()
	// The delivery runs on its own, so a slow target never holds up the loop.
	d.wg.Go(func() {
		defer func() {
			d.mu.Lock()
			d.pending--
			d.mu.Unlock()
		}()
		d.deliver(ctx, c, string(secret), p)
	})
}

// clientSlots limits the attempts to one client. refs counts the deliveries
// that use it, so the map does not grow with the clients that are gone.
type clientSlots struct {
	slots chan struct{}
	refs  int
}

// acquire waits for an attempt slot of the client (and a global one) and
// returns the function that frees them. It fails when the dispatcher stops.
// A slot is held for one attempt only, never while a retry waits.
func (d *Dispatcher) acquire(clientID string) (func(), error) {
	d.mu.Lock()
	c := d.clients[clientID]
	if c == nil {
		c = &clientSlots{slots: make(chan struct{}, maxPerClient)}
		d.clients[clientID] = c
	}
	c.refs++
	d.mu.Unlock()
	forget := func() {
		d.mu.Lock()
		if c.refs--; c.refs == 0 {
			delete(d.clients, clientID)
		}
		d.mu.Unlock()
	}
	select {
	case c.slots <- struct{}{}:
	case <-d.ctx.Done():
		forget()
		return nil, d.ctx.Err()
	}
	select {
	case d.global <- struct{}{}:
	case <-d.ctx.Done():
		<-c.slots
		forget()
		return nil, d.ctx.Err()
	}
	return func() {
		<-d.global
		<-c.slots
		forget()
	}, nil
}

// deliver posts the payload with retries and exponential backoff.
func (d *Dispatcher) deliver(ctx context.Context, c *store.Client, secret string, p *Payload) {
	body, _ := json.Marshal(p)
	u, err := url.Parse(c.CallbackURL)
	if err != nil {
		return
	}
	client := netguard.NewHTTPClient(d.cfg.Callbacks.Timeout.D(), u.Scheme == "http", d.cfg.Callbacks.AllowLoopback)
	defer client.CloseIdleConnections()
	delay := d.cfg.Callbacks.Backoff.D()
	var bearer *bearerSource
	if src, ok := d.bearer[c.Name]; ok {
		bearer = &src
		d.warnBearerOverHTTP(c.Name, u)
	}
	var last string
	for attempt := 1; attempt <= d.cfg.Callbacks.Attempts; attempt++ {
		release, err := d.acquire(c.ID)
		if err != nil {
			if last == "" {
				last = err.Error()
			}
			break // the dispatcher stops
		}
		status, err := d.post(client, c.CallbackURL, secret, bearer, p, body)
		release() // the slot is for the attempt, not for the backoff
		if err == nil && status >= 200 && status < 300 {
			d.audit(ctx, "callback_delivered", p.RunID, p.Action,
				fmt.Sprintf("client=%s event=%s delivery=%s attempts=%d status=%d", c.Name, p.Event, p.DeliveryID, attempt, status))
			d.result("delivered")
			return
		}
		if err != nil {
			last = err.Error()
		} else {
			last = "HTTP " + strconv.Itoa(status)
		}
		if err == nil && !retryable(status) {
			break // the receiver answered and will not change its mind
		}
		if attempt < d.cfg.Callbacks.Attempts {
			if d.Sleep(d.ctx, delay) != nil {
				break
			}
			delay *= 2
		}
	}
	d.audit(ctx, "callback_failed", p.RunID, p.Action,
		fmt.Sprintf("client=%s event=%s delivery=%s: %s", c.Name, p.Event, p.DeliveryID, last))
	d.result("failed")
}

// BearerOverPlainHTTP reports whether a bearer token is configured for the
// client and rawURL is a plain http target that is not on the local machine:
// anybody on the path can read the token there.
func BearerOverPlainHTTP(cfg *config.Config, client, rawURL string) bool {
	cc, ok := cfg.Callbacks.Clients[client]
	if !ok || (cc.BearerTokenEnv == "" && cc.BearerTokenFile == "") {
		return false
	}
	u, err := url.Parse(rawURL)
	return err == nil && plainRemoteHTTP(u)
}

func plainRemoteHTTP(u *url.URL) bool {
	return u.Scheme == "http" && !loopbackHost(u.Hostname())
}

// BearerOverHTTPWarning is the warning for a client whose bearer token goes
// over plain http; delivery, the command line and start-up use the same words.
const BearerOverHTTPWarning = "callback bearer token is sent over plain http: use an https callback URL, or anybody on the path can read the token"

// warnBearerOverHTTP logs, once per client, that a bearer token goes to a
// plain http target that is not on the local machine. Delivery still happens;
// https is the answer.
func (d *Dispatcher) warnBearerOverHTTP(client string, u *url.URL) {
	if !plainRemoteHTTP(u) {
		return
	}
	if _, seen := d.warned.LoadOrStore(client, true); seen {
		return
	}
	d.log.Warn(BearerOverHTTPWarning, "client", client, "host", u.Hostname())
}

// PlainHTTPBearerClients lists the clients whose callback URL is a plain http
// target that is not local and that have a bearer token configured, for a
// warning at start-up.
func (d *Dispatcher) PlainHTTPBearerClients(ctx context.Context) ([]string, error) {
	cs, err := d.st.Clients(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range cs {
		if c.CallbackURL != "" && c.RevokedAt.IsZero() && BearerOverPlainHTTP(d.cfg, c.Name, c.CallbackURL) {
			out = append(out, c.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// retryable reports whether a failed delivery with this HTTP status is worth
// repeating: server errors, timeouts and rate limiting are, other 3xx and 4xx
// answers are permanent.
func retryable(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

// quotedRE matches a text that an error quotes.
var quotedRE = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// withoutURL returns the cause of a failed request without the callback URL,
// which can hold a secret in its path or query. *url.Error names the URL, and
// causes that quote the answer (a redirect address, a line that is not HTTP)
// can repeat it.
func withoutURL(err error) string {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	return quotedRE.ReplaceAllString(err.Error(), "[not shown]")
}

// post sends one attempt. A configured bearer token is read for the attempt
// and sent in addition to the signature; when it cannot be read nothing is
// sent. Errors name only the scheme, host and port of the target.
func (d *Dispatcher) post(client *http.Client, target, secret string, bearer *bearerSource, p *Payload, body []byte) (int, error) {
	ctx, cancel := context.WithTimeout(d.ctx, d.cfg.Callbacks.Timeout.D())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("no request can be made for the callback URL") // the cause quotes the URL
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "approk/"+d.version)
	req.Header.Set(HeaderSignature, Sign(secret, time.Now(), body))
	req.Header.Set(HeaderDelivery, p.DeliveryID)
	req.Header.Set(HeaderEvent, p.Event)
	var token string
	if bearer != nil {
		var err error
		if token, err = bearer.read(); err != nil {
			return 0, fmt.Errorf("bearer token: %w", err)
		}
		req.Header.Set(HeaderAuthorization, "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%s://%s: %s", req.URL.Scheme, req.URL.Host, redact(withoutURL(err), token))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // drain a bounded amount so the connection can be reused
	return resp.StatusCode, nil
}

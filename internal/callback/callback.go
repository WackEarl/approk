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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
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

var cgnat = mustCIDR("100.64.0.0/10")

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// checkIP enforces the SSRF rules for one resolved address.
func checkIP(ip net.IP, plainHTTP, allowLoopback bool) error {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	switch {
	case ip.IsLoopback():
		if !allowLoopback {
			return fmt.Errorf("callback target %s is a loopback address", ip)
		}
		return nil
	case ip.IsUnspecified(), ip.IsMulticast(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast():
		return fmt.Errorf("callback target %s is not allowed", ip)
	case ip.To4() != nil && ip[0] == 0:
		return fmt.Errorf("callback target %s is not allowed", ip)
	}
	if plainHTTP && !ip.IsPrivate() && !cgnat.Contains(ip) {
		return fmt.Errorf("plain http callbacks are only allowed to private addresses, not %s", ip)
	}
	return nil
}

// newHTTPClient returns a client that checks every dialed address (also
// after DNS resolution, so rebinding cannot bypass it), ignores proxy
// settings and never follows redirects.
func newHTTPClient(timeout time.Duration, plainHTTP, allowLoopback bool) *http.Client {
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("unexpected address %q", address)
			}
			return checkIP(ip, plainHTTP, allowLoopback)
		},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   timeout,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          4,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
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
	Source       string     `json:"source"`
	Event        string     `json:"event"`
	DeliveryID   string     `json:"delivery_id"`
	RunID        string     `json:"run_id,omitempty"`
	SubmissionID string     `json:"submission_id,omitempty"`
	Action       string     `json:"action"`
	Kind         string     `json:"kind,omitempty"`
	VersionNo    int        `json:"version_no,omitempty"`
	State        string     `json:"state"`
	Started      *time.Time `json:"started,omitempty"`
	Finished     *time.Time `json:"finished,omitempty"`
	Parts        []Part     `json:"parts,omitempty"`
	RunURL       string     `json:"run_url,omitempty"`
	ApprovalURL  string     `json:"approval_url,omitempty"`
}

func tp(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// Dispatcher queues engine events and delivers them to client callbacks.
type Dispatcher struct {
	st      *store.Store
	cfg     *config.Config
	box     *secretbox.Box
	log     *slog.Logger
	version string

	queue chan engine.Event
	sem   chan struct{}
	ctx   context.Context
	stop  context.CancelFunc
	wg    sync.WaitGroup

	// Sleep waits between attempts; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// New creates a dispatcher. Call Start before events arrive.
func New(st *store.Store, cfg *config.Config, box *secretbox.Box, log *slog.Logger, version string) *Dispatcher {
	ctx, cancel := context.WithCancel(context.Background())
	return &Dispatcher{st: st, cfg: cfg, box: box, log: log, version: version,
		queue: make(chan engine.Event, 1000), sem: make(chan struct{}, 8), ctx: ctx, stop: cancel,
		Sleep: func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
}

// Notify queues an event without blocking. It is an engine listener.
func (d *Dispatcher) Notify(ev engine.Event) {
	select {
	case d.queue <- ev:
	default:
		d.log.Error("callback queue full, event dropped", "event", ev.Name, "run", ev.RunID)
	}
}

// Start runs the delivery loop.
func (d *Dispatcher) Start() {
	d.wg.Go(func() {
		for {
			select {
			case <-d.ctx.Done():
				return
			case ev := <-d.queue:
				d.handle(ev)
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
func (d *Dispatcher) audit(event, runID, actionID, details string) {
	if err := d.st.Audit("system", event, runID, actionID, details); err != nil {
		d.log.Error("audit write failed", "error", err)
	}
}

func (d *Dispatcher) base() string { return strings.TrimRight(d.cfg.Server.BaseURL, "/") }

// build turns an event into the target client and payload.
func (d *Dispatcher) build(ev engine.Event) (string, *Payload, error) {
	p := &Payload{Source: "approk", Event: ev.Name, DeliveryID: ulid.New()}
	if ev.SubmissionID != "" {
		v, err := d.st.SavedVersionByID(ev.SubmissionID)
		if err != nil {
			return "", nil, err
		}
		p.SubmissionID, p.Action, p.VersionNo, p.State = v.ID, v.ActionID, v.VersionNo, v.State
		p.ApprovalURL = d.base() + "/submissions/" + v.ID
		return v.ClientID, p, nil
	}
	r, err := d.st.GetRun(ev.RunID)
	if err != nil {
		return "", nil, err
	}
	p.RunID, p.Action, p.Kind, p.State = r.ID, r.ActionID, r.Kind, r.State
	p.Started, p.Finished = tp(r.StartedAt), tp(r.FinishedAt)
	p.RunURL = d.base() + "/runs/" + r.ID
	if ev.Name == engine.EventApprovalRequested {
		if ap, err := d.st.ApprovalByRun(r.ID); err == nil {
			p.ApprovalURL = d.base() + "/approvals/" + ap.ID
		}
	}
	for _, rp := range r.Parts {
		p.Parts = append(p.Parts, Part{ID: rp.PartID, Category: rp.Category, State: rp.State,
			ExitCode: rp.ExitCode, TestPassed: rp.TestPassed, Reverted: rp.Reverted})
	}
	return r.ClientID, p, nil
}

func (d *Dispatcher) handle(ev engine.Event) {
	clientID, p, err := d.build(ev)
	if err != nil || clientID == "" {
		return
	}
	c, err := d.st.ClientByID(clientID)
	if err != nil || c.CallbackURL == "" || !c.RevokedAt.IsZero() {
		return
	}
	sealed, err := d.st.ClientCallbackSecret(clientID)
	if err != nil {
		return
	}
	secret, err := d.box.Open(sealed)
	if err != nil {
		d.audit("callback_failed", p.RunID, p.Action, "cannot open callback secret: "+err.Error())
		return
	}
	select {
	case d.sem <- struct{}{}:
	case <-d.ctx.Done():
		return
	}
	d.wg.Go(func() {
		defer func() { <-d.sem }()
		d.deliver(c, string(secret), p)
	})
}

// deliver posts the payload with retries and exponential backoff.
func (d *Dispatcher) deliver(c *store.Client, secret string, p *Payload) {
	body, _ := json.Marshal(p)
	u, err := url.Parse(c.CallbackURL)
	if err != nil {
		return
	}
	client := newHTTPClient(d.cfg.Callbacks.Timeout.D(), u.Scheme == "http", d.cfg.Callbacks.AllowLoopback)
	defer client.CloseIdleConnections()
	delay := d.cfg.Callbacks.Backoff.D()
	var last string
	for attempt := 1; attempt <= d.cfg.Callbacks.Attempts; attempt++ {
		status, err := d.post(client, c.CallbackURL, secret, p, body)
		if err == nil && status >= 200 && status < 300 {
			d.audit("callback_delivered", p.RunID, p.Action,
				fmt.Sprintf("client=%s event=%s delivery=%s attempts=%d status=%d", c.Name, p.Event, p.DeliveryID, attempt, status))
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
	d.audit("callback_failed", p.RunID, p.Action,
		fmt.Sprintf("client=%s event=%s delivery=%s: %s", c.Name, p.Event, p.DeliveryID, last))
}

// retryable reports whether a failed delivery with this HTTP status is worth
// repeating: server errors, timeouts and rate limiting are, other 3xx and 4xx
// answers are permanent.
func retryable(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func (d *Dispatcher) post(client *http.Client, target, secret string, p *Payload, body []byte) (int, error) {
	ctx, cancel := context.WithTimeout(d.ctx, d.cfg.Callbacks.Timeout.D())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "approk/"+d.version)
	req.Header.Set(HeaderSignature, Sign(secret, time.Now(), body))
	req.Header.Set(HeaderDelivery, p.DeliveryID)
	req.Header.Set(HeaderEvent, p.Event)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // drain a bounded amount so the connection can be reused
	return resp.StatusCode, nil
}

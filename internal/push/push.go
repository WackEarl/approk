// Package push sends Web Push notifications (RFC 8030) with VAPID
// (RFC 8292) and encrypted payloads (RFC 8291) to the browsers of
// approvers, so that a pending approval does not wait for someone to open
// the page. The payload is a title, the action name and a path to open; it
// never contains code or secrets, and of the parameters only what the author
// of the action put into the title and the requester of its display block.
// Approving always happens on the approval page behind the login.
//
// A notification about an open approval or review is withdrawn once it is
// decided: the service sends a close message with the same tag and the same
// Topic header, which replaces a message the push service has not delivered
// yet, and the service worker closes the notification that is on screen. An
// approval is also checked again before every delivery attempt, so a retry or
// a late delivery never announces something that is already decided.
package push

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SherClockHolmes/webpush-go"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/netguard"
	"github.com/WackEarl/approk/internal/store"
)

// Errors of SendTest.
var (
	ErrNoDevice    = errors.New("no registered device")
	ErrRateLimited = errors.New("a test notification was sent a moment ago")
	ErrBusy        = errors.New("the notification queue is full")
)

// Notification kinds, also the tag prefix that collapses repeats.
const (
	KindApproval = "approval"
	KindReview   = "review"
	KindDecision = "decision"
	KindHalted   = "halted"
	KindFailed   = "failed"
	KindTest     = "test"
)

const (
	maxActionRunes = 100
	maxInFlight    = 16   // requests to push services at the same time
	maxPerHost     = 4    // ... to one push service
	maxPending     = 2000 // deliveries waiting for a slot or a retry; more are dropped
	maxRetryAfter  = time.Minute
	testInterval   = 10 * time.Second
	runEventTTL    = 6 * time.Hour
	testTTL        = time.Minute
)

// Message is the JSON payload the service worker receives. It is the whole
// content of a notification.
type Message struct {
	Title string `json:"title"`
	Body  string `json:"body"`            // the action name, or title and requester of a run with a display (see runName)
	URL   string `json:"url"`             // local path, opened on click
	Doc   string `json:"doc,omitempty"`   // local path of the document attached to the request, offered as a second action
	Tag   string `json:"tag"`             // a newer notification with the same tag replaces the older one
	Kind  string `json:"kind"`            // see the Kind constants
	Close bool   `json:"close,omitempty"` // withdraw the notification with this tag instead of announcing something
	TS    int64  `json:"ts,omitempty"`    // Unix seconds
	Lang  string `json:"lang,omitempty"`  // reserved
}

// Options configure a Service.
type Options struct {
	Keys     *Keys
	Subject  string        // mailto: or https:// contact for the push services
	Timeout  time.Duration // per attempt
	Attempts int           // per notification and device
	Backoff  time.Duration // first retry delay, quadrupled each time
	// ApprovalTTL is how long a push service keeps an undelivered
	// approval notification (the approval TTL; a device that is offline
	// longer would only get a stale one).
	ApprovalTTL time.Duration
	// DecisionTTL is the same for the close message of a decision, which
	// must outlive the longest decision (decisions.max_ttl). Default 7 days.
	DecisionTTL time.Duration
	// Client sends the requests; the default reaches public addresses
	// only, because the endpoint comes from the user.
	Client webpush.HTTPClient
}

// Service queues notifications and delivers them without ever blocking the
// caller.
type Service struct {
	st  *store.Store
	log *slog.Logger
	o   Options

	queue chan func()
	ctx   context.Context // lifetime of the delivery goroutines, owned by the service
	stop  context.CancelFunc
	wg    sync.WaitGroup

	mu       sync.Mutex
	lastTest map[string]time.Time
	global   chan struct{} // slots for requests in flight
	hosts    map[string]*hostSlots
	topics   map[string]*topicLock
	pending  int

	// Sleep waits between attempts and Now tells the time; tests replace them.
	Sleep func(ctx context.Context, d time.Duration) error
	Now   func() time.Time
}

// New creates a service. Call Start before events arrive.
func New(st *store.Store, log *slog.Logger, o Options) (*Service, error) {
	if o.Keys == nil {
		return nil, errors.New("push: no VAPID keys")
	}
	if !strings.HasPrefix(o.Subject, "mailto:") && !strings.HasPrefix(o.Subject, "https://") {
		return nil, errors.New("push: the subject must start with mailto: or https://")
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	if o.Attempts < 1 {
		o.Attempts = 4
	}
	if o.Backoff <= 0 {
		o.Backoff = 2 * time.Second
	}
	if o.ApprovalTTL <= 0 {
		o.ApprovalTTL = 24 * time.Hour
	}
	if o.DecisionTTL <= 0 {
		o.DecisionTTL = 7 * 24 * time.Hour
	}
	if o.Client == nil {
		o.Client = netguard.NewPublicHTTPClient(o.Timeout)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{st: st, log: log, o: o,
		queue: make(chan func(), 1000), ctx: ctx, stop: cancel,
		lastTest: map[string]time.Time{}, global: make(chan struct{}, maxInFlight), hosts: map[string]*hostSlots{}, topics: map[string]*topicLock{},
		Now: time.Now,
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

// PublicKey is the applicationServerKey for pushManager.subscribe.
func (s *Service) PublicKey() string { return s.o.Keys.PublicKey() }

// Start runs the delivery loop. Cancelling ctx (the service lifetime)
// ends it like Stop, without waiting for deliveries.
func (s *Service) Start(ctx context.Context) {
	context.AfterFunc(ctx, s.stop)
	s.wg.Go(func() {
		for {
			select {
			case <-s.ctx.Done():
				return
			case f := <-s.queue:
				f()
			}
		}
	})
}

// Stop ends pending retries and waits up to timeout for deliveries.
func (s *Service) Stop(timeout time.Duration) {
	s.stop()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

// detached is the context for store reads and writes of deliveries. Stop
// does not cancel it, so a delivery cut short by a shutdown still records
// its outcome; the network calls use s.ctx and stop at once.
func (s *Service) detached() context.Context { return context.WithoutCancel(s.ctx) }

func (s *Service) enqueue(f func()) bool {
	select {
	case s.queue <- f:
		return true
	default:
		return false
	}
}

// Notify queues an engine event without blocking. It is an engine listener;
// events that do not concern approvers are ignored.
func (s *Service) Notify(ev engine.Event) {
	switch ev.Name {
	case engine.EventApprovalRequested, engine.EventSubmissionRequested, engine.EventRunFinished,
		engine.EventApprovalVoted, engine.EventSubmissionVoted, engine.EventApproved, engine.EventDenied, engine.EventExpired,
		engine.EventSubmissionApproved, engine.EventSubmissionDenied, engine.EventSubmissionExpired,
		engine.EventDecisionRequested, engine.EventDecisionAnswered, engine.EventDecisionExpired, engine.EventDecisionCancelled:
	default:
		return
	}
	if !s.enqueue(func() { s.handle(s.detached(), ev) }) {
		s.log.Error("push queue full, event dropped", "event", ev.Name, "run", ev.RunID)
	}
}

func clip(s string) string {
	if utf8.RuneCountInString(s) <= maxActionRunes {
		return s
	}
	return string([]rune(s)[:maxActionRunes-1]) + "…"
}

// runName names a run in a notification: its action, or for an action with a
// display block the title of the run and who asked for it. Nothing else of the
// display goes into a notification.
func runName(r *store.Run) string {
	if r.Display == nil {
		return clip(r.ActionID)
	}
	return clip(r.Title + " · " + r.Display.Requester)
}

// outgoing is a message with the way it is delivered.
type outgoing struct {
	msg     *Message
	ttl     time.Duration
	urgency webpush.Urgency
	// topic is the Topic header (RFC 8030, section 5.4): a message with the
	// same topic replaces one that the push service still holds for the
	// device. It is empty for messages that must not replace each other.
	topic string
	// current, when set, is asked before every delivery attempt, the first
	// one and each retry; a message that is no longer current is dropped.
	current func(context.Context) bool
}

// topicFor is the Topic header for a tag: the first 24 bytes of its SHA-256
// in unpadded URL-safe base64, which are the 32 characters that RFC 8030
// allows at most. The tag of a notification and of the message that closes it
// are the same, so are their topics.
func topicFor(tag string) string {
	sum := sha256.Sum256([]byte(tag))
	return base64.RawURLEncoding.EncodeToString(sum[:24])
}

// errSuperseded ends a delivery whose message is no longer current.
var errSuperseded = errors.New("message is no longer current")

// approvalPending reports whether the approval still waits for a decision. A
// failed lookup counts as pending: a notification that may be needed is
// better delivered than lost.
func (s *Service) approvalPending(id string) func(context.Context) bool {
	return func(ctx context.Context) bool {
		ap, err := s.st.GetApproval(ctx, id)
		switch {
		case err == nil:
			return ap.State == "pending"
		case errors.Is(err, store.ErrNotFound):
			return false
		}
		s.log.Warn("push: check approval", "approval", id, "error", err)
		return true
	}
}

// reviewPending is approvalPending for a submitted action version.
func (s *Service) reviewPending(id string) func(context.Context) bool {
	return func(ctx context.Context) bool {
		v, err := s.st.SavedVersionByID(ctx, id)
		switch {
		case err == nil:
			return v.State == store.VersionPending
		case errors.Is(err, store.ErrNotFound):
			return false
		}
		s.log.Warn("push: check review", "submission", id, "error", err)
		return true
	}
}

// decisionOpen is approvalPending for a decision: it is open until it is
// answered (also while the answer can still be taken back) or withdrawn or its
// time has passed.
func (s *Service) decisionOpen(id string) func(context.Context) bool {
	return func(ctx context.Context) bool {
		d, err := s.st.DecisionByID(ctx, id)
		switch {
		case err == nil:
			return d.State == store.DecisionOpen && !d.Provisional() && s.Now().Before(d.ExpiresAt)
		case errors.Is(err, store.ErrNotFound):
			return false
		}
		s.log.Warn("push: check decision", "decision", id, "error", err)
		return true
	}
}

// reviewNote is the line of a notification about the reviews of an approval
// that was held until they were answered; empty when it was not held.
func reviewNote(result string) string {
	switch result {
	case engine.HoldOK:
		return "Review ok"
	case engine.HoldFailed:
		return "Review failed"
	case engine.HoldTimeout:
		return "Review not answered (timeout)"
	}
	return ""
}

// message turns an event into a notification, or nil when nobody needs to
// hear about it (already decided, or a run that ended well).
func (s *Service) message(ctx context.Context, ev engine.Event) *outgoing {
	ts := s.Now().Unix()
	switch ev.Name {
	case engine.EventSubmissionRequested, engine.EventSubmissionVoted:
		v, err := s.st.SavedVersionByID(ctx, ev.SubmissionID)
		if err != nil || v.State != store.VersionPending {
			return nil
		}
		title := "Action review needed"
		if ev.Name == engine.EventSubmissionVoted {
			title = "Another approval of the action review needed"
		}
		m := &Message{Title: title, Body: clip(v.ActionID), URL: "/submissions/" + v.ID,
			Tag: KindReview + ":" + v.ID, Kind: KindReview, TS: ts}
		return &outgoing{msg: m, ttl: s.o.ApprovalTTL, urgency: webpush.UrgencyHigh, topic: topicFor(m.Tag), current: s.reviewPending(v.ID)}
	case engine.EventApprovalRequested, engine.EventApprovalVoted:
		r, err := s.st.GetRun(ctx, ev.RunID)
		if err != nil {
			return nil
		}
		ap, err := s.st.ApprovalByRun(ctx, r.ID)
		if err != nil || ap.State != "pending" || ap.Held() {
			return nil // a held approval is announced when its hold ends
		}
		// After a vote the same tag replaces the first notification on the
		// devices that already show it.
		title := "Approval needed"
		if ev.Name == engine.EventApprovalVoted {
			title = "Another approval needed"
		}
		m := &Message{Title: title, Body: runName(r), URL: "/approvals/" + ap.ID,
			Tag: KindApproval + ":" + ap.ID, Kind: KindApproval, TS: ts}
		if note := reviewNote(ev.Review); note != "" {
			m.Body += "\n" + note
		}
		if r.DocumentID != "" {
			m.Doc = "/documents/" + r.DocumentID
		}
		return &outgoing{msg: m, ttl: s.o.ApprovalTTL, urgency: webpush.UrgencyHigh, topic: topicFor(m.Tag), current: s.approvalPending(ap.ID)}
	case engine.EventDecisionRequested:
		d, err := s.st.DecisionByID(ctx, ev.DecisionID)
		if err != nil || d.State != store.DecisionOpen || d.Provisional() {
			return nil
		}
		// The question is the content of the notification and shows on the
		// lock screen, like the name of an action; it is cut like that.
		ttl := d.ExpiresAt.Sub(s.Now())
		if ttl <= 0 {
			return nil
		}
		m := &Message{Title: "Decision needed", Body: clip(d.Question), URL: "/decisions/" + d.ID,
			Tag: KindDecision + ":" + d.ID, Kind: KindDecision, TS: ts}
		if d.DocumentID != "" {
			m.Doc = "/documents/" + d.DocumentID
		}
		return &outgoing{msg: m, ttl: ttl, urgency: webpush.UrgencyHigh, topic: topicFor(m.Tag), current: s.decisionOpen(d.ID)}
	case engine.EventRunFinished:
		r, err := s.st.GetRun(ctx, ev.RunID)
		if err != nil {
			return nil
		}
		kind, title := "", ""
		switch r.State {
		case store.StateHalted:
			kind, title = KindHalted, "Run halted"
		case store.StateHaltedReverted:
			kind, title = KindHalted, "Run halted, the rest was reverted"
		case store.StateReverted, store.StateInterrupted, store.StateQueuedTimeout:
			kind, title = KindFailed, "Run failed"
		default:
			return nil
		}
		m := &Message{Title: title, Body: runName(r), URL: "/runs/" + r.ID,
			Tag: kind + ":" + r.ID, Kind: kind, TS: ts}
		return &outgoing{msg: m, ttl: runEventTTL, urgency: webpush.UrgencyHigh, topic: topicFor(m.Tag)}
	}
	return nil
}

// closing returns the message that withdraws the notification of an approval
// or a review that is not open anymore, or nil when the event is no decision
// or the item is still open. It is sent for every way a notification can
// become obsolete: approved, denied, expired, cancelled and stale (the
// run_finished event of a cancelled or stale run), for reviews approved,
// denied and expired.
func (s *Service) closing(ctx context.Context, ev engine.Event) *outgoing {
	ts := s.Now().Unix()
	var m *Message
	switch ev.Name {
	case engine.EventApproved, engine.EventDenied, engine.EventExpired, engine.EventRunFinished:
		r, err := s.st.GetRun(ctx, ev.RunID)
		if err != nil {
			return nil
		}
		ap, err := s.st.ApprovalByRun(ctx, r.ID)
		if err != nil || ap.State == "pending" || ap.Unannounced() {
			return nil // a held approval was never announced, so nothing is withdrawn
		}
		// A finished run only withdraws a notification that nothing else
		// has withdrawn: approvals that were approved, denied or expired
		// did that with their own event.
		if ev.Name == engine.EventRunFinished && ap.State != store.StateDenied && ap.State != store.ApprovalCancelled && ap.State != store.StateStale {
			return nil
		}
		m = &Message{Title: "Approval closed", Body: runName(r), URL: "/approvals/" + ap.ID,
			Tag: KindApproval + ":" + ap.ID, Kind: KindApproval, TS: ts, Close: true}
	case engine.EventSubmissionApproved, engine.EventSubmissionDenied, engine.EventSubmissionExpired:
		v, err := s.st.SavedVersionByID(ctx, ev.SubmissionID)
		if err != nil || v.State == store.VersionPending {
			return nil
		}
		m = &Message{Title: "Action review closed", Body: clip(v.ActionID), URL: "/submissions/" + v.ID,
			Tag: KindReview + ":" + v.ID, Kind: KindReview, TS: ts, Close: true}
	case engine.EventDecisionAnswered, engine.EventDecisionExpired, engine.EventDecisionCancelled:
		d, err := s.st.DecisionByID(ctx, ev.DecisionID)
		if err != nil || d.State == store.DecisionOpen {
			return nil
		}
		m = &Message{Title: "Decision closed", Body: clip(d.Question), URL: "/decisions/" + d.ID,
			Tag: KindDecision + ":" + d.ID, Kind: KindDecision, TS: ts, Close: true}
		return &outgoing{msg: m, ttl: s.o.DecisionTTL, urgency: webpush.UrgencyNormal, topic: topicFor(m.Tag)}
	default:
		return nil
	}
	// The same TTL as the notification it withdraws, so that it outlives a
	// message the device has not received yet. It is not urgent: a device
	// that is asleep does not need to wake up to remove a notification.
	return &outgoing{msg: m, ttl: s.o.ApprovalTTL, urgency: webpush.UrgencyNormal, topic: topicFor(m.Tag)}
}

// wants reports whether a user with these choices gets a notification of
// this kind. New approvals and reviews always notify approvers.
func wants(kind string, p store.PushPrefs) bool {
	switch kind {
	case KindHalted:
		return p.OnHalted
	case KindFailed:
		return p.OnFailed
	}
	return true
}

func (s *Service) handle(ctx context.Context, ev engine.Event) {
	var list []*outgoing
	for _, o := range []*outgoing{s.closing(ctx, ev), s.message(ctx, ev)} {
		if o != nil {
			list = append(list, o)
		}
	}
	if len(list) == 0 {
		return
	}
	targets, err := s.st.PushTargets(ctx)
	if err != nil {
		s.log.Error("push: list devices", "error", err)
		return
	}
	for _, o := range list {
		for _, t := range targets {
			if wants(o.msg.Kind, t.Prefs) && !slices.Contains(ev.Except, t.Sub.UserID) {
				s.dispatch(t.Sub, o)
			}
		}
	}
}

// dispatch starts one delivery. It never waits: the delivery waits for its
// own slot, so a push service that hangs holds up only its own devices and
// never the delivery loop or the events behind it.
func (s *Service) dispatch(sub *store.PushSubscription, o *outgoing) {
	body, err := json.Marshal(o.msg)
	if err != nil {
		s.log.Error("push: encode message", "error", err)
		return
	}
	s.mu.Lock()
	if s.pending >= maxPending {
		s.mu.Unlock()
		s.log.Error("push: too many deliveries waiting, notification dropped", "device", sub.ID, "host", EndpointHost(sub.Endpoint))
		return
	}
	s.pending++
	s.mu.Unlock()
	s.wg.Go(func() {
		defer func() {
			s.mu.Lock()
			s.pending--
			s.mu.Unlock()
		}()
		s.deliver(s.detached(), sub, o, body)
	})
}

// hostSlots limits the requests to one push service.
type hostSlots struct {
	slots chan struct{}
	refs  int
}

// acquire waits for a request slot for the host (and a global one) and
// returns the function that frees them. It fails when the service stops.
// A slot is held for one request only, never while waiting to retry.
func (s *Service) acquire(host string) (func(), error) {
	s.mu.Lock()
	h := s.hosts[host]
	if h == nil {
		h = &hostSlots{slots: make(chan struct{}, maxPerHost)}
		s.hosts[host] = h
	}
	h.refs++
	s.mu.Unlock()
	forget := func() {
		s.mu.Lock()
		if h.refs--; h.refs == 0 {
			delete(s.hosts, host)
		}
		s.mu.Unlock()
	}
	select {
	case h.slots <- struct{}{}:
	case <-s.ctx.Done():
		forget()
		return nil, s.ctx.Err()
	}
	select {
	case s.global <- struct{}{}:
	case <-s.ctx.Done():
		<-h.slots
		forget()
		return nil, s.ctx.Err()
	}
	return func() {
		<-s.global
		<-h.slots
		forget()
	}, nil
}

// SendTest queues a test notification to one device of the user (endpoint
// set) or to all of them. It returns how many devices will get it. It does
// not wait for the delivery.
func (s *Service) SendTest(ctx context.Context, userID, endpoint string) (int, error) {
	var subs []*store.PushSubscription
	if endpoint != "" {
		sub, err := s.st.PushSubscriptionByEndpoint(ctx, userID, endpoint)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return 0, ErrNoDevice
			}
			return 0, err
		}
		subs = append(subs, sub)
	} else {
		var err error
		if subs, err = s.st.PushSubscriptions(ctx, userID); err != nil {
			return 0, err
		}
	}
	if len(subs) == 0 {
		return 0, ErrNoDevice
	}
	s.mu.Lock()
	now := s.Now()
	if last, ok := s.lastTest[userID]; ok && now.Sub(last) < testInterval {
		s.mu.Unlock()
		return 0, ErrRateLimited
	}
	s.lastTest[userID] = now
	s.mu.Unlock()
	msg := &Message{Title: "Test notification", Body: "Notifications work on this device.", URL: "/account",
		Tag: KindTest, Kind: KindTest, TS: now.Unix()}
	if !s.enqueue(func() {
		for _, sub := range subs {
			s.dispatch(sub, &outgoing{msg: msg, ttl: testTTL, urgency: webpush.UrgencyHigh})
		}
	}) {
		return 0, ErrBusy
	}
	return len(subs), nil
}

// deliver sends one notification with retries on server errors, timeouts
// and rate limiting, and removes the device when the push service says the
// subscription is gone.
func (s *Service) deliver(ctx context.Context, sub *store.PushSubscription, o *outgoing, body []byte) {
	host := EndpointHost(sub.Endpoint)
	delay := s.o.Backoff
	var last string
	for attempt := 1; attempt <= s.o.Attempts; attempt++ {
		status, retryAfter, err := s.attempt(ctx, sub, o, body, host)
		switch {
		case errors.Is(err, errSuperseded):
			s.log.Debug("push: dropped, no longer current", "device", sub.ID, "kind", o.msg.Kind, "attempt", attempt)
			return
		case err != nil:
			last = err.Error()
		case status >= 200 && status < 300:
			if err := s.st.TouchPushSubscription(ctx, sub.ID); err != nil {
				s.log.Warn("push: record delivery", "error", err)
			}
			return
		case status == http.StatusNotFound || status == http.StatusGone:
			if ok, err := s.st.DeleteGonePushSubscription(ctx, sub.ID, sub.Endpoint); err != nil {
				s.log.Error("push: remove dead device", "error", err)
			} else if ok {
				s.audit(ctx, "push_device_removed", fmt.Sprintf("device=%s user=%s host=%s reason=HTTP %d", sub.ID, sub.UserID, host, status))
			}
			return
		default:
			last = "HTTP " + strconv.Itoa(status)
			if !retryable(status) {
				s.log.Warn("push: delivery refused", "device", sub.ID, "host", host, "status", status)
				return
			}
		}
		if attempt < s.o.Attempts {
			wait := delay
			if retryAfter > wait {
				wait = min(retryAfter, maxRetryAfter)
			}
			if s.Sleep(s.ctx, wait) != nil {
				return
			}
			delay *= 4
		}
	}
	s.log.Warn("push: delivery failed", "device", sub.ID, "host", host, "error", last)
}

// attempt makes one request while it holds the slots of its push service.
// Before it, it asks whether the message is still current. Messages with the
// same topic for a device go one after the other and the check belongs to the
// turn: a close message therefore never overtakes an attempt that is on its
// way, and an announcement that comes after a close message sees the decision
// and is dropped (errSuperseded).
func (s *Service) attempt(ctx context.Context, sub *store.PushSubscription, o *outgoing, body []byte, host string) (int, time.Duration, error) {
	if o.topic != "" {
		defer s.lockTopic(sub.ID + "\x00" + o.topic)()
	}
	if o.current != nil && !o.current(ctx) {
		return 0, 0, errSuperseded
	}
	release, err := s.acquire(host)
	if err != nil {
		return 0, 0, err
	}
	defer release()
	return s.send(sub, o, body)
}

// topicLock orders the attempts for one device and topic.
type topicLock struct {
	mu   sync.Mutex
	refs int
}

// lockTopic waits for its turn and returns the function that ends it.
func (s *Service) lockTopic(key string) func() {
	s.mu.Lock()
	l := s.topics[key]
	if l == nil {
		l = &topicLock{}
		s.topics[key] = l
	}
	l.refs++
	s.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(s.topics, key)
		}
		s.mu.Unlock()
	}
}

func retryable(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func (s *Service) send(sub *store.PushSubscription, o *outgoing, body []byte) (int, time.Duration, error) {
	ctx, cancel := context.WithTimeout(s.ctx, s.o.Timeout)
	defer cancel()
	subject := strings.TrimPrefix(s.o.Subject, "mailto:") // the library adds the scheme itself
	if strings.HasPrefix(s.o.Subject, "https://") {
		subject = s.o.Subject
	}
	resp, err := webpush.SendNotificationWithContext(ctx, body,
		&webpush.Subscription{Endpoint: sub.Endpoint, Keys: webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth}},
		&webpush.Options{
			HTTPClient: s.o.Client, Subscriber: subject, TTL: int(o.ttl.Seconds()), Urgency: o.urgency, Topic: o.topic,
			VAPIDPublicKey: s.o.Keys.public, VAPIDPrivateKey: s.o.Keys.private,
		})
	if err != nil {
		return 0, 0, redact(err, sub.Endpoint)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, parseRetryAfter(resp.Header.Get("Retry-After"), s.Now()), nil
}

// redact keeps the endpoint (its path is a bearer secret of the
// subscription) out of error text that ends up in logs.
func redact(err error, endpoint string) error {
	return errors.New(strings.ReplaceAll(err.Error(), endpoint, EndpointHost(endpoint)))
}

// EndpointHost is the host of a push endpoint. The rest of the endpoint is a
// secret of the subscription and stays out of logs and the audit log.
func EndpointHost(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		return u.Host
	}
	return "unknown"
}

func parseRetryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

func (s *Service) audit(ctx context.Context, event, details string) {
	if err := s.st.Audit(ctx, "system", event, "", "", details); err != nil {
		s.log.Error("audit write failed", "error", err)
	}
}

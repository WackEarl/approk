package callback

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
)

func TestSignVerify(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"a":1}`)
	h := Sign("s3cret", now, body)
	if !strings.HasPrefix(h, "t=1800000000,v1=") {
		t.Fatal(h)
	}
	if !Verify("s3cret", h, body, now.Add(time.Minute), 5*time.Minute) {
		t.Fatal("valid signature rejected")
	}
	for name, ok := range map[string]bool{
		"tampered body": Verify("s3cret", h, []byte(`{"a":2}`), now, time.Minute),
		"wrong secret":  Verify("other", h, body, now, time.Minute),
		"too old":       Verify("s3cret", h, body, now.Add(time.Hour), 5*time.Minute),
		"garbage":       Verify("s3cret", "v1=abc", body, now, time.Minute),
	} {
		if ok {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestValidateURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://hooks.example.com/approk": true,
		"http://10.20.30.40:8080/hook":     true,
		"ftp://example.com/":               false,
		"https://user:pw@example.com/":     false,
		"/relative":                        false,
		"https://example.com/#frag":        false,
		"":                                 false,
	} {
		if err := ValidateURL(raw); (err == nil) != ok {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

type env struct {
	st     *store.Store
	cfg    *config.Config
	box    *secretbox.Box
	d      *Dispatcher
	sleeps []time.Duration
	mu     sync.Mutex
}

func newEnv(t *testing.T, allowLoopback bool) *env {
	t.Helper()
	return newEnvWith(t, allowLoopback, nil)
}

// newEnvWith is newEnv with a hook that edits the configuration before the
// dispatcher is created.
func newEnvWith(t *testing.T, allowLoopback bool, edit func(*config.Config)) *env {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Parse([]byte("server: { base_url: \"https://approk.example\" }\n"))
	cfg.Callbacks.AllowLoopback = allowLoopback
	cfg.Callbacks.Attempts = 3
	cfg.Callbacks.Backoff = action.Duration(time.Second)
	cfg.Callbacks.Timeout = action.Duration(2 * time.Second)
	if edit != nil {
		edit(cfg)
	}
	en := &env{st: st, cfg: cfg, box: secretbox.New("k")}
	if en.d, err = New(st, cfg, en.box, slog.New(slog.DiscardHandler), "test"); err != nil {
		t.Fatal(err)
	}
	en.d.Sleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { en.d.Stop(5 * time.Second); st.Close() })
	return en
}

func (en *env) client(t *testing.T, url string) string {
	t.Helper()
	c := &store.Client{ID: "c1", Name: "bot", TokenPrefix: "00000000", TokenHash: "h"}
	if err := en.st.CreateClient(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	sec := NewSecret()
	sealed, _ := en.box.Seal([]byte(sec))
	if err := en.st.SetClientCallback(t.Context(), "c1", url, sealed); err != nil {
		t.Fatal(err)
	}
	return sec
}

func (en *env) run(t *testing.T) string {
	t.Helper()
	return en.runWith(t, nil)
}

// runWith is run with a hook that edits the run before it is stored.
func (en *env) runWith(t *testing.T, edit func(*store.Run)) string {
	t.Helper()
	exit := 0
	r := &store.Run{ID: "r1", ActionID: "hello", Kind: "fixed", Title: "Hello", Category: "safe", ClientID: "c1",
		Params: map[string]string{"token": "***", "who": "secret-value"}, State: store.StatePendingApproval, CodeHash: "x", ArchivePath: t.TempDir(),
		Parts: []*store.RunPart{{Idx: 0, PartID: "greet", Category: "safe", Executor: "local", State: "pending", ExitCode: &exit}}}
	if edit != nil {
		edit(r)
	}
	if err := en.st.CreateRun(t.Context(), r, &store.Approval{ID: "ap1", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func (en *env) waitAudit(t *testing.T, event string) store.AuditEntry {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: event, Limit: 10})
		if len(es) > 0 {
			return es[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %s audit entry", event)
	return store.AuditEntry{}
}

func TestDeliveryWithRetries(t *testing.T) {
	en := newEnv(t, true)
	var calls atomic.Int32
	var got struct {
		sig, delivery, event string
		body                 []byte
	}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got.sig, got.delivery, got.event, got.body = r.Header.Get(HeaderSignature), r.Header.Get(HeaderDelivery), r.Header.Get(HeaderEvent), b
		mu.Unlock()
		if n < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	secret := en.client(t, srv.URL+"/hook")
	runID := en.run(t)
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: runID})
	a := en.waitAudit(t, "callback_delivered")
	if !strings.Contains(a.Details, "attempts=3") || calls.Load() != 3 {
		t.Fatalf("%s calls=%d", a.Details, calls.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if !Verify(secret, got.sig, got.body, time.Now(), time.Minute) {
		t.Fatal("signature does not verify")
	}
	var p Payload
	json.Unmarshal(got.body, &p)
	if got.event != "approval_requested" || got.delivery == "" || p.DeliveryID != got.delivery ||
		p.RunURL != "https://approk.example/runs/r1" || p.ApprovalURL != "https://approk.example/approvals/ap1" || len(p.Parts) != 1 {
		t.Fatalf("%+v %s", p, got.event)
	}
	if strings.Contains(string(got.body), "secret-value") || strings.Contains(string(got.body), "params") {
		t.Fatal("payload leaks parameters")
	}
}

func TestBackoffAndFailure(t *testing.T) {
	en := newEnv(t, true)
	en.d.Sleep = func(_ context.Context, d time.Duration) error {
		en.mu.Lock()
		en.sleeps = append(en.sleeps, d)
		en.mu.Unlock()
		return nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	en.client(t, srv.URL)
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventRunFinished, RunID: en.run(t)})
	a := en.waitAudit(t, "callback_failed")
	if !strings.Contains(a.Details, "HTTP 500") {
		t.Fatal(a.Details)
	}
	en.mu.Lock()
	defer en.mu.Unlock()
	if len(en.sleeps) != 2 || en.sleeps[0] != time.Second || en.sleeps[1] != 2*time.Second {
		t.Fatalf("backoff %v", en.sleeps)
	}
}

func TestPermanentClientErrorsAreNotRetried(t *testing.T) {
	for _, tc := range []struct {
		status int
		calls  int32
	}{{400, 1}, {401, 1}, {404, 1}, {410, 1}, {408, 3}, {429, 3}, {503, 3}} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			en := newEnv(t, true)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			en.client(t, srv.URL)
			en.d.Start(t.Context())
			en.d.Notify(engine.Event{Name: engine.EventRunFinished, RunID: en.run(t)})
			a := en.waitAudit(t, "callback_failed")
			if !strings.Contains(a.Details, "HTTP "+strconv.Itoa(tc.status)) || calls.Load() != tc.calls {
				t.Fatalf("%s calls=%d, want %d", a.Details, calls.Load(), tc.calls)
			}
		})
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	en := newEnv(t, true)
	var hit atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { hit.Store(true) }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	en.client(t, srv.URL)
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventRunFinished, RunID: en.run(t)})
	a := en.waitAudit(t, "callback_failed")
	if hit.Load() || !strings.Contains(a.Details, "HTTP 307") {
		t.Fatalf("redirect followed: %s", a.Details)
	}
}

func TestLoopbackBlockedByDefault(t *testing.T) {
	en := newEnv(t, false)
	var hit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { hit.Store(true) }))
	defer srv.Close()
	en.client(t, srv.URL)
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventRunFinished, RunID: en.run(t)})
	a := en.waitAudit(t, "callback_failed")
	if hit.Load() || !strings.Contains(a.Details, "loopback") {
		t.Fatalf("loopback reached: %s", a.Details)
	}
}

func TestSubmissionEventAndNoCallbackURL(t *testing.T) {
	en := newEnv(t, true)
	got := make(chan Payload, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var p Payload
		json.NewDecoder(r.Body).Decode(&p)
		got <- p
	}))
	defer srv.Close()
	en.client(t, srv.URL)
	v := &store.SavedVersion{ID: "s1", ActionID: "saved", Definition: "{}", CodeHash: "c", Version: "v", ClientID: "c1", ExpiresAt: time.Now().Add(time.Hour)}
	en.st.CreateSavedVersion(t.Context(), v)
	en.d.Start(t.Context())
	// Local-only event: it must not reach the client, and the next event must.
	en.d.Notify(engine.Event{Name: engine.EventSubmissionRequested, SubmissionID: "s1"})
	en.d.Notify(engine.Event{Name: engine.EventSubmissionDenied, SubmissionID: "s1"})
	select {
	case p := <-got:
		if p.SubmissionID != "s1" || p.Action != "saved" || p.VersionNo != 1 || p.ApprovalURL != "https://approk.example/submissions/s1" {
			t.Fatalf("%+v", p)
		}
		if p.Event != engine.EventSubmissionDenied {
			t.Fatalf("event %s was delivered first, the local-only event leaked", p.Event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery")
	}
	select {
	case p := <-got:
		t.Fatalf("unexpected second delivery: %s", p.Event)
	case <-time.After(200 * time.Millisecond):
	}
	// Runs requested by users (no client) produce no callback.
	en.st.SetClientCallback(t.Context(), "c1", "", "")
	en.d.Notify(engine.Event{Name: engine.EventRunFinished, RunID: en.run(t)})
	time.Sleep(100 * time.Millisecond)
	if es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "callback_failed", Limit: 1}); len(es) != 0 {
		t.Fatal("callback attempted without URL")
	}
}

// review_requested goes to the client that is asked for the review, signed
// with its secret, and not to the client that requested the run. It carries
// the hashes the answer has to repeat and no log, run link or parameters.
func TestReviewRequestedGoesToTheReviewer(t *testing.T) {
	en := newEnv(t, true)
	type delivery struct {
		p    Payload
		sig  string
		body []byte
	}
	requester, reviewer := make(chan delivery, 4), make(chan delivery, 4)
	hook := func(ch chan delivery) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			var p Payload
			json.Unmarshal(b, &p)
			ch <- delivery{p, r.Header.Get(HeaderSignature), b}
			w.WriteHeader(http.StatusNoContent)
		}))
	}
	srvA, srvB := hook(requester), hook(reviewer)
	defer srvA.Close()
	defer srvB.Close()
	en.client(t, srvA.URL)
	c2 := &store.Client{ID: "c2", Name: "second", TokenPrefix: "11111111", TokenHash: "h2", Permissions: store.Permissions{Review: true}}
	if err := en.st.CreateClient(t.Context(), c2); err != nil {
		t.Fatal(err)
	}
	secret := NewSecret()
	sealed, _ := en.box.Seal([]byte(secret))
	if err := en.st.SetClientCallback(t.Context(), "c2", srvB.URL, sealed); err != nil {
		t.Fatal(err)
	}
	runID := en.runWith(t, func(r *store.Run) { r.CodeHash, r.ParamsHash = "code1", "params1" })
	v := &store.Review{ID: "v1", RunID: runID, ReviewerClientID: "c2", CodeHash: "code1", ParamsHash: "params1", RequestedBy: "user:alice"}
	if err := en.st.CreateReview(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventReviewRequested, RunID: runID, ReviewID: "v1"})

	select {
	case d := <-reviewer:
		if d.p.Event != engine.EventReviewRequested || d.p.ReviewID != "v1" || d.p.ReviewURL != "https://approk.example/api/v1/reviews/v1" ||
			d.p.CodeHash != "code1" || d.p.ParamsHash != "params1" || d.p.RunID != runID {
			t.Fatalf("%+v", d.p)
		}
		if d.p.RunURL != "" || d.p.ApprovalURL != "" || len(d.p.Parts) != 0 || d.p.LogTail != nil {
			t.Fatalf("the reviewer got more than the review link: %+v", d.p)
		}
		if !Verify(secret, d.sig, d.body, time.Now(), time.Minute) {
			t.Fatal("signature does not verify with the reviewer's secret")
		}
		if strings.Contains(string(d.body), "secret-value") {
			t.Fatal("payload leaks parameters")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reviewer got no callback")
	}
	select {
	case d := <-requester:
		t.Fatalf("the requesting client got %s", d.p.Event)
	case <-time.After(200 * time.Millisecond):
	}
}

// The comment of the decision goes to the requester with approved and denied,
// the same text for both (it is the denial reason of earlier versions).
func TestDecisionCommentIsDelivered(t *testing.T) {
	en := newEnv(t, true)
	got := make(chan Payload, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var p Payload
		json.NewDecoder(r.Body).Decode(&p)
		got <- p
	}))
	defer srv.Close()
	en.client(t, srv.URL)
	en.d.Start(t.Context())
	next := func() Payload {
		select {
		case p := <-got:
			return p
		case <-time.After(5 * time.Second):
			t.Fatal("no delivery")
			return Payload{}
		}
	}

	runID := en.run(t)
	ap, err := en.st.GetApproval(t.Context(), "ap1")
	if err != nil {
		t.Fatal(err)
	}
	ap.BindingHash, ap.DecidedBy, ap.Comment = "b", "user:alice", "take draft B"
	if err := en.st.Approve(t.Context(), ap); err != nil {
		t.Fatal(err)
	}
	en.d.Notify(engine.Event{Name: engine.EventApproved, RunID: runID})
	if p := next(); p.Event != engine.EventApproved || p.Comment != "take draft B" {
		t.Fatalf("approved: %+v", p)
	}

	v := &store.SavedVersion{ID: "s1", ActionID: "saved", Definition: "{}", CodeHash: "c", Version: "v", ClientID: "c1", ExpiresAt: time.Now().Add(time.Hour)}
	en.st.CreateSavedVersion(t.Context(), v)
	if err := en.st.CloseSavedVersion(t.Context(), "s1", store.VersionDenied, "user:alice", "not this one"); err != nil {
		t.Fatal(err)
	}
	en.d.Notify(engine.Event{Name: engine.EventSubmissionDenied, SubmissionID: "s1"})
	if p := next(); p.Event != engine.EventSubmissionDenied || p.Comment != "not this one" {
		t.Fatalf("submission denied: %+v", p)
	}
}

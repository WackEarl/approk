package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/push/pushtest"
	"github.com/WackEarl/approk/internal/store"
)

// received is a decrypted message as the service worker sees it.
type received struct {
	path    string
	msg     Message
	raw     string
	header  http.Header
	bodyLen int
}

func wait(t *testing.T, f *pushtest.Server) received {
	t.Helper()
	r := f.Wait(t)
	var m Message
	if err := json.Unmarshal(r.Raw, &m); err != nil {
		t.Fatalf("payload is not JSON: %v: %s", err, r.Raw)
	}
	return received{path: r.Path, msg: m, raw: string(r.Raw), header: r.Header, bodyLen: r.BodyLen}
}

// ---- the service under test ----

type env struct {
	st     *store.Store
	vapid  *Keys
	fake   *pushtest.Server
	svc    *Service
	logs   *bytes.Buffer
	sleeps []time.Duration
	mu     sync.Mutex
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	vapid, _, err := LoadOrCreateKey(filepath.Join(t.TempDir(), "vapid.pem"))
	if err != nil {
		t.Fatal(err)
	}
	en := &env{st: st, vapid: vapid, logs: &bytes.Buffer{}}
	en.fake = pushtest.NewServer(t)
	svc, err := New(st, slog.New(slog.NewTextHandler(&syncWriter{w: en.logs, mu: &en.mu}, nil)), Options{
		Keys: vapid, Subject: "mailto:ops@example.org", Attempts: 4, Backoff: 2 * time.Second, ApprovalTTL: 24 * time.Hour,
		Client: en.fake.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.Sleep = func(_ context.Context, d time.Duration) error {
		en.mu.Lock()
		en.sleeps = append(en.sleeps, d)
		en.mu.Unlock()
		return nil
	}
	en.svc = svc
	svc.Start(t.Context())
	t.Cleanup(func() { svc.Stop(5 * time.Second) })
	for _, u := range []*store.User{
		{ID: "ua", Username: "alice", PasswordHash: "h", Role: "approver"},
		{ID: "ub", Username: "bob", PasswordHash: "h", Role: "viewer"},
	} {
		if err := st.CreateUser(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	return en
}

type syncWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (en *env) logText() string {
	en.mu.Lock()
	defer en.mu.Unlock()
	return en.logs.String()
}

func (en *env) sleepList() []time.Duration {
	en.mu.Lock()
	defer en.mu.Unlock()
	return append([]time.Duration(nil), en.sleeps...)
}

func (en *env) subscribe(t *testing.T, user, path string) (*pushtest.Device, *store.PushSubscription) {
	t.Helper()
	d, ep := en.fake.Add(path)
	sub, _, err := en.st.SavePushSubscription(t.Context(), user, ep, d.P256dh(), d.Auth(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return d, sub
}

func (en *env) run(t *testing.T, id, actionID, state string, approval bool) {
	t.Helper()
	r := &store.Run{ID: id, ActionID: actionID, Kind: "fixed", Title: "T", Category: "safe", ClientID: "",
		Params: map[string]string{"token": "hunter2-secret", "who": "secret-value"}, State: state, CodeHash: "x", ArchivePath: t.TempDir(),
		Parts: []*store.RunPart{{Idx: 0, PartID: "p", Category: "safe", Executor: "local", State: "pending"}}}
	var ap *store.Approval
	if approval {
		ap = &store.Approval{ID: "ap-" + id, State: "pending", ExpiresAt: time.Now().Add(time.Hour)}
	}
	if err := en.st.CreateRun(t.Context(), r, ap); err != nil {
		t.Fatal(err)
	}
}

func (en *env) waitDevice(t *testing.T, id string, gone bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, err := en.st.PushSubscriptionByID(t.Context(), "ua", id)
		if (err != nil) == gone {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("device %s gone=%v not reached", id, gone)
}

// ---- tests ----

func TestApprovalNotificationIsEncryptedMinimalAndSigned(t *testing.T) {
	en := newEnv(t)
	_, sub := en.subscribe(t, "ua", "/push/alice-phone")
	en.subscribe(t, "ub", "/push/bob-phone") // a viewer cannot approve: no notification
	en.run(t, "r1", "deploy-app", store.StatePendingApproval, true)

	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	got := wait(t, en.fake)

	if got.path != "/push/alice-phone" {
		t.Fatalf("delivered to %s", got.path)
	}
	want := Message{Title: "Approval needed", Body: "deploy-app", URL: "/approvals/ap-r1", Tag: "approval:ap-r1", Kind: "approval"}
	got.msg.TS = 0
	if got.msg != want {
		t.Fatalf("payload %+v, want %+v", got.msg, want)
	}
	for _, secret := range []string{"hunter2", "secret-value", "token", "who"} {
		if strings.Contains(got.raw, secret) {
			t.Fatalf("the payload leaks %q: %s", secret, got.raw)
		}
	}
	if got.bodyLen != 4096 {
		t.Errorf("records are padded to 4096 bytes so the length says nothing, got %d", got.bodyLen)
	}
	h := got.header
	if h.Get("Content-Encoding") != "aes128gcm" || h.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("encoding headers: %v", h)
	}
	if h.Get("TTL") != "86400" || h.Get("Urgency") != "high" {
		t.Errorf("TTL %q urgency %q", h.Get("TTL"), h.Get("Urgency"))
	}
	// VAPID (RFC 8292): "vapid t=<jwt>, k=<public key>", ES256, aud = push service origin
	auth := h.Get("Authorization")
	tok, key, ok := strings.Cut(strings.TrimPrefix(auth, "vapid t="), ", k=")
	if !strings.HasPrefix(auth, "vapid t=") || !ok || key != en.vapid.PublicKey() {
		t.Fatalf("Authorization: %q", auth)
	}
	pubBytes, _ := base64.RawURLEncoding.DecodeString(key)
	vapidPub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubBytes)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := jwt.Parse(tok, func(*jwt.Token) (any, error) { return vapidPub, nil },
		jwt.WithValidMethods([]string{"ES256"}), jwt.WithAudience(en.fake.URL()), jwt.WithSubject("mailto:ops@example.org"), jwt.WithExpirationRequired())
	if err != nil || !parsed.Valid {
		t.Fatalf("VAPID token invalid: %v", err)
	}
	en.waitDevice(t, sub.ID, false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s, _ := en.st.PushSubscriptionByID(t.Context(), "ua", sub.ID); !s.LastSuccessAt.IsZero() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("last_success_at not recorded")
}

// After a first vote of several (approvals.min_approvals) the other
// approvers are told again; the voter and the requester are not.
func TestVoteNotifiesTheOtherApprovers(t *testing.T) {
	en := newEnv(t)
	if err := en.st.CreateUser(t.Context(), &store.User{ID: "uc", Username: "carol", PasswordHash: "h", Role: "approver"}); err != nil {
		t.Fatal(err)
	}
	en.subscribe(t, "ua", "/push/alice-phone")
	en.subscribe(t, "uc", "/push/carol-phone")
	en.run(t, "r1", "deploy-app", store.StatePendingApproval, true)

	en.svc.Notify(engine.Event{Name: engine.EventApprovalVoted, RunID: "r1", Except: []string{"ua"}})
	got := wait(t, en.fake)
	if got.path != "/push/carol-phone" {
		t.Fatalf("delivered to %s", got.path)
	}
	want := Message{Title: "Another approval needed", Body: "deploy-app", URL: "/approvals/ap-r1", Tag: "approval:ap-r1", Kind: "approval"}
	got.msg.TS = 0
	if got.msg != want {
		t.Fatalf("payload %+v, want %+v", got.msg, want)
	}
	en.fake.ExpectNone(t)

	// A request that was decided in the meantime is not announced.
	if err := en.st.CloseApproval(t.Context(), "ap-r1", "denied", "user:carol", "", store.StateDenied, ""); err != nil {
		t.Fatal(err)
	}
	en.svc.Notify(engine.Event{Name: engine.EventApprovalVoted, RunID: "r1", Except: []string{"ua"}})
	en.fake.ExpectNone(t)
}

func TestHTTPSSubjectAndLongActionName(t *testing.T) {
	en := newEnv(t)
	en.svc.o.Subject = "https://approk.example.org"
	en.subscribe(t, "ua", "/push/p")
	en.run(t, "r1", strings.Repeat("ä", 500), store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	got := wait(t, en.fake)
	if n := len([]rune(got.msg.Body)); n != maxActionRunes || !strings.HasSuffix(got.msg.Body, "…") {
		t.Fatalf("action name not clipped: %d runes", n)
	}
	tok, _, _ := strings.Cut(strings.TrimPrefix(got.header.Get("Authorization"), "vapid t="), ", k=")
	parsed, _, err := jwt.NewParser().ParseUnverified(tok, jwt.MapClaims{})
	if err != nil || parsed.Claims.(jwt.MapClaims)["sub"] != "https://approk.example.org" {
		t.Fatalf("subject claim: %v %v", parsed, err)
	}
}

func TestSubmissionReviewNotification(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	v := &store.SavedVersion{ID: "s1", ActionID: "new-action", Definition: "{}", CodeHash: "c", Version: "v", ExpiresAt: time.Now().Add(time.Hour)}
	if err := en.st.CreateSavedVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	en.svc.Notify(engine.Event{Name: engine.EventSubmissionRequested, SubmissionID: "s1"})
	got := wait(t, en.fake)
	if got.msg.Title != "Action review needed" || got.msg.Body != "new-action" || got.msg.URL != "/submissions/s1" || got.msg.Kind != "review" {
		t.Fatalf("%+v", got.msg)
	}
}

func TestRunEventsFollowThePreferences(t *testing.T) {
	en := newEnv(t)
	_, _ = en.subscribe(t, "ua", "/push/alice")
	en.run(t, "halted", "act", store.StateHalted, false)
	en.run(t, "reverted", "act", store.StateReverted, false)
	en.run(t, "ok", "act", store.StateSucceeded, false)
	en.run(t, "cancelled", "act", store.StateCancelled, false)
	fin := func(id string) { en.svc.Notify(engine.Event{Name: engine.EventRunFinished, RunID: id}) }

	for _, id := range []string{"halted", "reverted", "ok", "cancelled"} {
		fin(id) // everything off by default
	}
	en.fake.ExpectNone(t)

	if err := en.st.SetPushPrefs(t.Context(), "ua", store.PushPrefs{OnHalted: true}); err != nil {
		t.Fatal(err)
	}
	fin("reverted")
	en.fake.ExpectNone(t)
	fin("halted")
	got := wait(t, en.fake)
	if got.msg.Title != "Run halted" || got.msg.URL != "/runs/halted" || got.msg.Kind != "halted" || got.header.Get("TTL") != "21600" {
		t.Fatalf("%+v ttl %s", got.msg, got.header.Get("TTL"))
	}

	if err := en.st.SetPushPrefs(t.Context(), "ua", store.PushPrefs{OnFailed: true}); err != nil {
		t.Fatal(err)
	}
	fin("halted")
	en.fake.ExpectNone(t)
	fin("reverted")
	if got := wait(t, en.fake); got.msg.Title != "Run failed" || got.msg.Kind != "failed" {
		t.Fatalf("%+v", got.msg)
	}
	fin("ok")
	fin("cancelled")
	en.fake.ExpectNone(t)
}

// A run that ended "halted, rest reverted" still needs a human (an irreversible part stays changed), so
// it counts as halted for the preferences, with a title that says what happened.
func TestHaltedRevertedRunNotifiesLikeAHaltedRun(t *testing.T) {
	en := newEnv(t)
	_, _ = en.subscribe(t, "ua", "/push/alice")
	en.run(t, "hr", "act", store.StateHaltedReverted, false)
	fin := func() { en.svc.Notify(engine.Event{Name: engine.EventRunFinished, RunID: "hr"}) }
	fin()
	en.fake.ExpectNone(t) // off by default
	if err := en.st.SetPushPrefs(t.Context(), "ua", store.PushPrefs{OnFailed: true}); err != nil {
		t.Fatal(err)
	}
	fin()
	en.fake.ExpectNone(t)
	if err := en.st.SetPushPrefs(t.Context(), "ua", store.PushPrefs{OnHalted: true}); err != nil {
		t.Fatal(err)
	}
	fin()
	if got := wait(t, en.fake); got.msg.Title != "Run halted, the rest was reverted" || got.msg.Kind != "halted" || got.msg.URL != "/runs/hr" {
		t.Fatalf("%+v", got.msg)
	}
}

func TestNoNotificationForAnApprovalThatIsAlreadyDecided(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	if err := en.st.CloseApproval(t.Context(), "ap-r1", store.StateDenied, "user:alice", "no", store.StateDenied, "no"); err != nil {
		t.Fatal(err)
	}
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "missing"})
	en.fake.ExpectNone(t)
}

func TestRetriesBackOffAndHonorRetryAfter(t *testing.T) {
	en := newEnv(t)
	_, sub := en.subscribe(t, "ua", "/push/p")
	en.fake.Status = func(_ string, n int) (int, string) {
		switch n {
		case 1:
			return http.StatusServiceUnavailable, ""
		case 2:
			return http.StatusTooManyRequests, "20"
		}
		return http.StatusCreated, ""
	}
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	wait(t, en.fake)
	if got := en.fake.Hits.Load(); got != 3 {
		t.Fatalf("%d requests", got)
	}
	// 503 waits the backoff (2s), 429 with Retry-After: 20 waits 20s (longer than the 8s backoff)
	if got := fmt.Sprint(en.sleepList()); got != "[2s 20s]" {
		t.Fatalf("waits %s", got)
	}
	en.waitDevice(t, sub.ID, false)
}

func TestBackoffGrowsAndGivesUpWithoutRemovingTheDevice(t *testing.T) {
	en := newEnv(t)
	_, sub := en.subscribe(t, "ua", "/push/secret-token-path")
	en.fake.Status = func(string, int) (int, string) { return http.StatusBadGateway, "9999" }
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	deadline := time.Now().Add(5 * time.Second)
	for en.fake.Hits.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if got := en.fake.Hits.Load(); got != 4 {
		t.Fatalf("%d attempts, want 4", got)
	}
	// Retry-After is capped at a minute and never shortens the backoff
	if got := fmt.Sprint(en.sleepList()); got != "[1m0s 1m0s 1m0s]" {
		t.Fatalf("waits %s", got)
	}
	if _, err := en.st.PushSubscriptionByID(t.Context(), "ua", sub.ID); err != nil {
		t.Fatal("a device that only had server errors must stay")
	}
	logs := en.logText()
	if !strings.Contains(logs, "delivery failed") || strings.Contains(logs, "secret-token-path") {
		t.Fatalf("log must report the failure without the endpoint path:\n%s", logs)
	}
}

func TestPlainBackoffSequence(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.fake.Status = func(string, int) (int, string) { return http.StatusInternalServerError, "" }
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	deadline := time.Now().Add(5 * time.Second)
	for len(en.sleepList()) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := fmt.Sprint(en.sleepList()); got != "[2s 8s 32s]" {
		t.Fatalf("waits %s", got)
	}
}

func TestPermanentRefusalIsNotRetried(t *testing.T) {
	en := newEnv(t)
	_, sub := en.subscribe(t, "ua", "/push/p")
	en.fake.Status = func(string, int) (int, string) { return http.StatusForbidden, "" }
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	time.Sleep(300 * time.Millisecond)
	if got := en.fake.Hits.Load(); got != 1 {
		t.Fatalf("%d attempts for a 403", got)
	}
	if _, err := en.st.PushSubscriptionByID(t.Context(), "ua", sub.ID); err != nil {
		t.Fatal("a 403 must not remove the device (the keys may have changed; the user re-enables)")
	}
}

func TestDeadSubscriptionsAreRemoved(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			en := newEnv(t)
			_, dead := en.subscribe(t, "ua", "/push/dead")
			_, live := en.subscribe(t, "ua", "/push/live")
			en.fake.Status = func(path string, _ int) (int, string) {
				if path == "/push/dead" {
					return code, ""
				}
				return http.StatusCreated, ""
			}
			en.run(t, "r1", "act", store.StatePendingApproval, true)
			en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
			if got := wait(t, en.fake); got.path != "/push/live" {
				t.Fatalf("delivered to %s", got.path)
			}
			en.waitDevice(t, dead.ID, true)
			en.waitDevice(t, live.ID, false)
			if got := en.fake.Hits.Load(); got != 2 {
				t.Fatalf("%d requests, a dead device must not be retried", got)
			}
			// The audit entry is written after the device is deleted.
			es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "push_device_removed", Limit: 5})
			for deadline := time.Now().Add(5 * time.Second); len(es) == 0 && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
				es, _ = en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "push_device_removed", Limit: 5})
			}
			if len(es) != 1 || !strings.Contains(es[0].Details, "device="+dead.ID) || !strings.Contains(es[0].Details, fmt.Sprintf("HTTP %d", code)) ||
				strings.Contains(es[0].Details, "/push/dead") {
				t.Fatalf("audit: %+v", es)
			}
		})
	}
}

func TestSendTest(t *testing.T) {
	en := newEnv(t)
	// A delivery goroutine reads the clock while the test moves it forward.
	var clock atomic.Int64
	clock.Store(time.Unix(1_800_000_000, 0).UnixNano())
	en.svc.Now = func() time.Time { return time.Unix(0, clock.Load()) }
	if _, err := en.svc.SendTest(t.Context(), "ua", ""); !errors.Is(err, ErrNoDevice) {
		t.Fatalf("no device: %v", err)
	}
	d1, sub1 := en.subscribe(t, "ua", "/push/one")
	en.subscribe(t, "ua", "/push/two")
	en.subscribe(t, "ub", "/push/bobs")
	_ = d1

	if _, err := en.svc.SendTest(t.Context(), "ua", sub1.Endpoint+"x"); !errors.Is(err, ErrNoDevice) {
		t.Fatalf("unknown endpoint: %v", err)
	}
	bob, _ := en.st.PushSubscriptions(t.Context(), "ub")
	if _, err := en.svc.SendTest(t.Context(), "ua", bob[0].Endpoint); !errors.Is(err, ErrNoDevice) {
		t.Fatalf("another user's endpoint: %v", err)
	}
	if n, err := en.svc.SendTest(t.Context(), "ua", sub1.Endpoint); err != nil || n != 1 {
		t.Fatalf("one device: %d %v", n, err)
	}
	got := wait(t, en.fake)
	if got.path != "/push/one" || got.msg.Title != "Test notification" || got.msg.URL != "/account" || got.msg.Kind != "test" || got.header.Get("TTL") != "60" {
		t.Fatalf("%+v ttl %s", got.msg, got.header.Get("TTL"))
	}
	if _, err := en.svc.SendTest(t.Context(), "ua", ""); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("second test within the interval: %v", err)
	}
	en.fake.ExpectNone(t)
	clock.Add(int64(testInterval))
	if n, err := en.svc.SendTest(t.Context(), "ua", ""); err != nil || n != 2 {
		t.Fatalf("all devices: %d %v", n, err)
	}
	paths := []string{wait(t, en.fake).path, wait(t, en.fake).path}
	if paths[0] == paths[1] {
		t.Fatalf("both devices must get one: %v", paths)
	}
}

func TestSendingNeverBlocksTheCaller(t *testing.T) {
	st, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	vapid, _, _ := LoadOrCreateKey(filepath.Join(t.TempDir(), "k.pem"))
	svc, err := New(st, slog.New(slog.DiscardHandler), Options{Keys: vapid, Subject: "mailto:a@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	// The delivery loop is not running: the queue fills up, and the caller still returns at once.
	done := make(chan struct{})
	go func() {
		for range 3000 {
			svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Notify blocked on a full queue")
	}
	if err := st.CreateUser(t.Context(), &store.User{ID: "u", Username: "u", PasswordHash: "h", Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SavePushSubscription(t.Context(), "u", "https://push.example/x", "k", "a", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendTest(t.Context(), "u", ""); !errors.Is(err, ErrBusy) {
		t.Fatalf("a full queue must be reported, not waited for: %v", err)
	}
}

func TestSlowPushServiceDoesNotStallOtherDevices(t *testing.T) {
	en := newEnv(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	en.subscribe(t, "ua", "/push/slow")
	en.subscribe(t, "ua", "/push/fast")
	en.fake.Status = func(path string, _ int) (int, string) {
		if path == "/push/slow" {
			<-release
			return http.StatusServiceUnavailable, ""
		}
		return http.StatusCreated, ""
	}
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	if got := wait(t, en.fake); got.path != "/push/fast" {
		t.Fatalf("delivered to %s", got.path)
	}
}

// A push service that hangs must not delay later events, not
// even when more of its devices hang than the delivery pool is wide. The
// events after it still reach the devices of other push services at once.
func TestHangingPushServiceDoesNotDelayLaterEvents(t *testing.T) {
	en := newEnv(t)
	other := pushtest.NewServer(t)
	pool := x509.NewCertPool()
	pool.AddCert(en.fake.Certificate())
	pool.AddCert(other.Certificate())
	en.svc.o.Client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	en.fake.Status = func(string, int) (int, string) {
		<-release
		return http.StatusServiceUnavailable, ""
	}
	for i := range 9 { // more than the delivery pool is wide
		en.subscribe(t, "ua", fmt.Sprintf("/push/hang%d", i))
	}
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	for en.fake.Hits.Load() < 4 {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // the delivery loop has handed everything on

	d, ep := other.Add("/push/fast")
	if _, _, err := en.st.SavePushSubscription(t.Context(), "ua", ep, d.P256dh(), d.Auth(), "fast"); err != nil {
		t.Fatal(err)
	}
	en.run(t, "r2", "act2", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r2"})
	got := other.Wait(t)
	if got.Path != "/push/fast" || !strings.Contains(string(got.Raw), "act2") {
		t.Fatalf("delivered %s %s", got.Path, got.Raw)
	}
}

func TestEndpointsOnPrivateAddressesAreNeverContacted(t *testing.T) {
	st, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var hit atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	vapid, _, _ := LoadOrCreateKey(filepath.Join(t.TempDir(), "k.pem"))
	var logs bytes.Buffer
	var mu sync.Mutex
	svc, err := New(st, slog.New(slog.NewTextHandler(&syncWriter{w: &logs, mu: &mu}, nil)),
		Options{Keys: vapid, Subject: "mailto:a@example.org", Attempts: 1}) // default client: public addresses only
	if err != nil {
		t.Fatal(err)
	}
	svc.Start(t.Context())
	defer svc.Stop(5 * time.Second)
	st.CreateUser(t.Context(), &store.User{ID: "u", Username: "u", PasswordHash: "h", Role: "admin"})
	d := pushtest.NewDevice(t, "/x")
	if _, _, err := st.SavePushSubscription(t.Context(), "u", srv.URL+"/internal-secret", d.P256dh(), d.Auth(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendTest(t.Context(), "u", ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		l := logs.String()
		mu.Unlock()
		if strings.Contains(l, "delivery failed") {
			if hit.Load() || strings.Contains(l, "internal-secret") {
				t.Fatalf("contacted %v, log:\n%s", hit.Load(), l)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no failure logged")
}

func TestKeysAreNeverLogged(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/p")
	en.fake.Status = func(string, int) (int, string) { return http.StatusInternalServerError, "" }
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(en.logText(), "delivery failed") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	for _, s := range []string{en.logText(), fmt.Sprintf("%v %+v %#v %s", en.vapid, en.vapid, en.vapid, en.vapid)} {
		if strings.Contains(s, en.vapid.private) {
			t.Fatalf("private key in output: %s", s)
		}
	}
}

func TestNewValidatesOptions(t *testing.T) {
	st, _ := store.Open(t.Context(), ":memory:")
	defer st.Close()
	k, _, _ := LoadOrCreateKey(filepath.Join(t.TempDir(), "k.pem"))
	for name, o := range map[string]Options{
		"no keys":      {Subject: "mailto:a@example.org"},
		"no subject":   {Keys: k},
		"bare address": {Keys: k, Subject: "a@example.org"},
		"http subject": {Keys: k, Subject: "http://example.org"},
	} {
		if _, err := New(st, slog.New(slog.DiscardHandler), o); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// ---- keys ----

func TestKeyIsCreatedOnceWithOwnerOnlyPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vapid.pem")
	k1, created, err := LoadOrCreateKey(path)
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if raw, _ := base64.RawURLEncoding.DecodeString(k1.PublicKey()); len(raw) != 65 || raw[0] != 4 {
		t.Fatalf("public key is not an uncompressed P-256 point: %d bytes", len(raw))
	}
	k2, created, err := LoadOrCreateKey(path)
	if err != nil || created || k2.PublicKey() != k1.PublicKey() {
		t.Fatalf("second start must reuse the key: %v %v", created, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".vapid-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
	// our own file with loose permissions is tightened
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreateKey(path); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode after load %v", fi.Mode().Perm())
	}
}

func TestConcurrentFirstStartsAgreeOnOneKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vapid.pem")
	var wg sync.WaitGroup
	keys := make([]string, 8)
	for i := range keys {
		wg.Go(func() {
			k, _, err := LoadOrCreateKey(path)
			if err != nil {
				t.Error(err)
				return
			}
			keys[i] = k.PublicKey()
		})
	}
	wg.Wait()
	for _, k := range keys {
		if k != keys[0] || k == "" {
			t.Fatalf("different keys: %v", keys)
		}
	}
}

func TestLoadKeyFormatsAndErrors(t *testing.T) {
	dir := t.TempDir()
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	sec1, _ := x509.MarshalECPrivateKey(priv)
	pkcs8, _ := x509.MarshalPKCS8PrivateKey(priv)
	write := func(name string, b *pem.Block, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(b), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, _, err := LoadKey(write("sec1.pem", &pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1}, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	b, loose, err := LoadKey(write("pkcs8.pem", &pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}, 0o644))
	if err != nil || a.PublicKey() != b.PublicKey() || !loose {
		t.Fatalf("formats must agree and loose permissions be reported: %v %v", err, loose)
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der384, _ := x509.MarshalPKCS8PrivateKey(p384)
	for name, p := range map[string]string{
		"wrong curve": write("p384.pem", &pem.Block{Type: "PRIVATE KEY", Bytes: der384}, 0o600),
		"wrong block": write("cert.pem", &pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")}, 0o600),
		"garbage":     write("bad.pem", &pem.Block{Type: "PRIVATE KEY", Bytes: []byte("nope")}, 0o600),
	} {
		if _, _, err := LoadKey(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, _, err := LoadKey(filepath.Join(dir, "missing.pem")); !os.IsNotExist(err) {
		t.Errorf("missing file: %v", err)
	}
	// a key file that is not PEM must not be overwritten by LoadOrCreateKey
	notPEM := filepath.Join(dir, "notpem")
	os.WriteFile(notPEM, []byte("hello"), 0o600)
	if _, _, err := LoadOrCreateKey(notPEM); err == nil {
		t.Error("an unreadable key file must be an error, not replaced")
	}
	if got, _ := os.ReadFile(notPEM); string(got) != "hello" {
		t.Error("the file was overwritten")
	}
}

func TestKeysStringHidesThePrivateKey(t *testing.T) {
	k, _, _ := LoadOrCreateKey(filepath.Join(t.TempDir(), "k.pem"))
	if s := k.String(); strings.Contains(s, k.private) || !strings.Contains(s, k.PublicKey()) {
		t.Fatal(s)
	}
}

func TestValidateSubscription(t *testing.T) {
	d := pushtest.NewDevice(t, "/x")
	ok := "https://fcm.googleapis.com/fcm/send/abc"
	if p, a, err := ValidateSubscription(ok, d.P256dh()+"==", d.Auth()+"=="); err != nil || p != d.P256dh() || a != d.Auth() {
		t.Fatalf("valid subscription (padding stripped): %v", err)
	}
	cases := map[string][3]string{
		"http endpoint": {"http://push.example/x", d.P256dh(), d.Auth()},
		"no host":       {"https:///x", d.P256dh(), d.Auth()},
		"credentials":   {"https://user:pw@push.example/x", d.P256dh(), d.Auth()},
		"fragment":      {"https://push.example/x#f", d.P256dh(), d.Auth()},
		"not a url":     {"::", d.P256dh(), d.Auth()},
		"too long":      {"https://push.example/" + strings.Repeat("a", 3000), d.P256dh(), d.Auth()},
		"bad p256dh":    {ok, "AAAA", d.Auth()},
		"not base64":    {ok, "***", d.Auth()},
		"not on curve":  {ok, base64.RawURLEncoding.EncodeToString(append([]byte{4}, make([]byte, 64)...)), d.Auth()},
		"short auth":    {ok, d.P256dh(), "AAAA"},
		"auth not b64":  {ok, d.P256dh(), "***"},
		"empty":         {"", "", ""},
	}
	for name, c := range cases {
		if _, _, err := ValidateSubscription(c[0], c[1], c[2]); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{
		"": 0, "5": 5 * time.Second, "-3": 0, "abc": 0,
		now.Add(90 * time.Second).Format(http.TimeFormat): 90 * time.Second,
		now.Add(-time.Hour).Format(http.TimeFormat):       0,
	} {
		if got := parseRetryAfter(in, now); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

// A device whose browser replaced its subscription (pushsubscriptionchange) keeps its entry. A
// notification that is already on its way to the old endpoint, and gets "gone" from the push
// service, must not remove the entry that now holds the new endpoint.
func TestGoneAnswerForAReplacedEndpointKeepsTheDevice(t *testing.T) {
	en := newEnv(t)
	_, dev := en.subscribe(t, "ua", "/push/old")
	newDev, newEndpoint := en.fake.Add("/push/new")
	entered, release := make(chan struct{}), make(chan struct{})
	en.fake.Status = func(path string, _ int) (int, string) {
		if path == "/push/old" {
			close(entered)
			<-release
			return http.StatusGone, ""
		}
		return http.StatusCreated, ""
	}
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	en.run(t, "r1", "act", store.StatePendingApproval, true)
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the delivery to the old endpoint did not start")
	}
	// The browser re-subscribes while the request is in flight.
	if _, err := en.st.ReplacePushEndpoint(t.Context(), "ua", dev.Endpoint, newEndpoint, newDev.P256dh(), newDev.Auth()); err != nil {
		t.Fatal(err)
	}
	close(release)
	time.Sleep(300 * time.Millisecond) // the delivery has seen the answer
	got, err := en.st.PushSubscriptionByID(t.Context(), "ua", dev.ID)
	if err != nil || got.Endpoint != newEndpoint {
		t.Fatalf("the device with the new endpoint was removed: %+v %v", got, err)
	}
	if es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "push_device_removed", Limit: 5}); len(es) != 0 {
		t.Fatalf("audit: %+v", es)
	}
}

// A request that names a document says so in the notification: a second
// button opens it. Nothing else of the document leaves the server.
func TestApprovalNotificationCarriesTheDocumentLink(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/alice-phone")
	r := &store.Run{ID: "r2", ActionID: "deploy-app", Kind: "fixed", Title: "T", Category: "safe", State: store.StatePendingApproval,
		CodeHash: "x", ArchivePath: t.TempDir(), DocumentID: "doc-1", Params: map[string]string{},
		Parts: []*store.RunPart{{Idx: 0, PartID: "p", Category: "safe", Executor: "local", State: "pending"}}}
	if err := en.st.CreateRun(t.Context(), r, &store.Approval{ID: "ap-r2", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r2"})
	got := wait(t, en.fake)
	if got.msg.Doc != "/documents/doc-1" || got.msg.URL != "/approvals/ap-r2" {
		t.Fatalf("payload %+v", got.msg)
	}
}

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"log/slog"

	"gopkg.in/yaml.v3"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/push"
	"github.com/WackEarl/approk/internal/push/pushtest"
	"github.com/WackEarl/approk/internal/store"
)

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type pushEnv struct {
	cfg  *config.Config
	st   *store.Store
	e    *engine.Engine
	logs *lockedBuf
	log  *slog.Logger
	dir  string
}

func newPushEnv(t *testing.T, extra string) *pushEnv {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Parse([]byte("server: { base_url: \"https://approk.example\" }\nexecutors:\n  local: { type: script, work_dir: " + dir + "/work }\n" + extra))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Paths.Data, cfg.Paths.Actions, cfg.Paths.Archive = dir+"/data", dir+"/actions", dir+"/archive"
	os.MkdirAll(cfg.Paths.Actions, 0o700)
	st, err := openStore(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	logs := &lockedBuf{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	e, err := buildEngine(cfg, st, log)
	if err != nil {
		t.Fatal(err)
	}
	e.SweepInterval, e.ReloadPoll = time.Hour, time.Hour
	return &pushEnv{cfg: cfg, st: st, e: e, logs: logs, log: log, dir: dir}
}

func TestStartPushIsOffWithoutContactOrWhenDisabled(t *testing.T) {
	en := newPushEnv(t, "")
	en.cfg.Server.BaseURL = "http://approk.lan:8080"
	svc, err := startPush(t.Context(), en.cfg, en.st, en.e, en.log)
	if err != nil || svc != nil {
		t.Fatalf("plain http without push.subject: %v %v", svc, err)
	}
	if !strings.Contains(en.logs.String(), "push: off; set push.subject") {
		t.Fatalf("the reason must be logged:\n%s", en.logs.String())
	}
	if _, err := os.Stat(filepath.Join(en.cfg.Paths.Data, vapidFile)); err == nil {
		t.Fatal("no key must be created while push is off")
	}

	en = newPushEnv(t, "")
	en.cfg.Push.Disabled = true
	if svc, err := startPush(t.Context(), en.cfg, en.st, en.e, en.log); err != nil || svc != nil {
		t.Fatalf("disabled: %v %v", svc, err)
	}
	if _, err := os.Stat(filepath.Join(en.cfg.Paths.Data, vapidFile)); err == nil {
		t.Fatal("no key must be created while push is disabled")
	}

	// An explicit subject turns it on even for an http base_url.
	en = newPushEnv(t, "")
	en.cfg.Server.BaseURL = "http://approk.lan:8080"
	en.cfg.Push.Subject = "mailto:ops@example.org"
	svc, err = startPush(t.Context(), en.cfg, en.st, en.e, en.log)
	if err != nil || svc == nil {
		t.Fatalf("subject: %v %v", svc, err)
	}
	svc.Stop(time.Second)
}

func TestStartPushCreatesTheKeyOnceAndNeverLogsIt(t *testing.T) {
	en := newPushEnv(t, "")
	svc, err := startPush(t.Context(), en.cfg, en.st, en.e, en.log)
	if err != nil || svc == nil {
		t.Fatalf("%v %v", svc, err)
	}
	svc.Stop(time.Second)
	path := filepath.Join(en.cfg.Paths.Data, vapidFile)
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", fi, err)
	}
	pem, _ := os.ReadFile(path)
	first := svc.PublicKey()
	again, err := startPush(t.Context(), en.cfg, en.st, en.e, en.log)
	if err != nil {
		t.Fatal(err)
	}
	again.Stop(time.Second)
	if again.PublicKey() != first {
		t.Fatal("a restart must keep the key, or every subscription breaks")
	}
	logs := en.logs.String()
	if !strings.Contains(logs, "created a VAPID key") || strings.Count(logs, "created a VAPID key") != 1 {
		t.Fatalf("creation is logged once:\n%s", logs)
	}
	body := strings.Trim(strings.ReplaceAll(strings.SplitN(string(pem), "-----", 3)[2], "\n", ""), " ")
	if strings.Contains(logs, "PRIVATE KEY") || (len(body) > 20 && strings.Contains(logs, body[:20])) {
		t.Fatalf("key material in the log:\n%s", logs)
	}
}

func TestStartPushUsesTheConfiguredKeyFile(t *testing.T) {
	en := newPushEnv(t, "")
	good := filepath.Join(en.dir, "vapid-given.pem")
	if _, _, err := push.LoadOrCreateKey(good); err != nil {
		t.Fatal(err)
	}
	want, _, _ := push.LoadKey(good)
	en.cfg.Push.VAPIDKeyFile = good
	svc, err := startPush(t.Context(), en.cfg, en.st, en.e, en.log)
	if err != nil || svc == nil {
		t.Fatalf("%v %v", svc, err)
	}
	svc.Stop(time.Second)
	if svc.PublicKey() != want.PublicKey() {
		t.Fatal("the configured key is not used")
	}
	if _, err := os.Stat(filepath.Join(en.cfg.Paths.Data, vapidFile)); err == nil {
		t.Fatal("no second key must appear in the data directory")
	}
	if strings.Contains(en.logs.String(), "readable by other users") {
		t.Fatalf("unexpected permission warning:\n%s", en.logs.String())
	}

	// Readable by others: works, with a warning that names the file and not the key.
	if err := os.Chmod(good, 0o644); err != nil {
		t.Fatal(err)
	}
	svc, err = startPush(t.Context(), en.cfg, en.st, en.e, en.log)
	if err != nil {
		t.Fatal(err)
	}
	svc.Stop(time.Second)
	if !strings.Contains(en.logs.String(), "readable by other users") || !strings.Contains(en.logs.String(), good) {
		t.Fatalf("no warning:\n%s", en.logs.String())
	}
	if fi, _ := os.Stat(good); fi.Mode().Perm() != 0o644 {
		t.Fatal("a file the operator provided is never changed")
	}

	// Missing or broken: the start fails instead of silently using another key.
	for name, path := range map[string]string{"missing": filepath.Join(en.dir, "nope.pem")} {
		en.cfg.Push.VAPIDKeyFile = path
		if svc, err := startPush(t.Context(), en.cfg, en.st, en.e, en.log); err == nil || !strings.Contains(err.Error(), "push.vapid_key_file") || svc != nil {
			t.Errorf("%s: %v %v", name, svc, err)
		}
	}
	bad := filepath.Join(en.dir, "bad.pem")
	os.WriteFile(bad, []byte("not a key"), 0o600)
	en.cfg.Push.VAPIDKeyFile = bad
	if _, err := startPush(t.Context(), en.cfg, en.st, en.e, en.log); err == nil || !strings.Contains(err.Error(), "push.vapid_key_file") {
		t.Errorf("garbage: %v", err)
	}
}

// The service is subscribed to the engine: a new action review reaches the
// push service. The default client only reaches public addresses, so a
// subscription on a loopback address is refused and logged, which is what
// shows that the event arrived.
func TestStartPushListensToEngineEvents(t *testing.T) {
	en := newPushEnv(t, "")
	en.cfg.Push.Attempts = 1 // no waiting between attempts
	svc, err := startPush(t.Context(), en.cfg, en.st, en.e, en.log)
	if err != nil || svc == nil {
		t.Fatalf("%v %v", svc, err)
	}
	defer svc.Stop(time.Second)
	if err := en.st.CreateUser(t.Context(), &store.User{ID: "ua", Username: "alice", PasswordHash: "h", Role: "approver"}); err != nil {
		t.Fatal(err)
	}
	fake := pushtest.NewServer(t)
	d, ep := fake.Add("/p")
	if _, _, err := en.st.SavePushSubscription(t.Context(), "ua", ep, d.P256dh(), d.Auth(), "t"); err != nil {
		t.Fatal(err)
	}
	if err := en.e.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer en.e.Shutdown(5 * time.Second)
	script := &action.Script{Run: "true", Retries: 1, Interval: action.Duration(10 * time.Millisecond), Timeout: action.Duration(5 * time.Second)}
	b, _ := yaml.Marshal(action.Action{ID: "pushed", Title: "t", Parts: []action.Part{{ID: "a", Title: "a", Purpose: "p", Category: action.Safe,
		Executor: "local", Language: "bash", Code: "# --- a ---\necho hi", Test: script, Timeout: action.Duration(5 * time.Second)}}})
	if _, _, err := en.e.SubmitAction(t.Context(), engine.Requester{Actor: "client:bot"}, b); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(en.logs.String(), "delivery failed") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(en.logs.String(), "delivery failed") {
		t.Fatalf("the engine event did not reach the push service:\n%s", en.logs.String())
	}
	if fake.Hits.Load() != 0 {
		t.Fatal("a loopback push endpoint must never be contacted")
	}
}

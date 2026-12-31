package engine

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/store/storetest"
	"gopkg.in/yaml.v3"
)

type env struct {
	execs map[string]executor.Executor
	t     *testing.T
	e     *Engine
	st    *store.Store
	fake  *fakeExec
	cfg   *config.Config
	dbDir string
	log   *slog.Logger // engine logger, discarded when nil
	// opened lists every engine and store this env opened, including ones a
	// simulated crash replaced, so the cleanup can stop all of them.
	opened []openedEngine
	// sweep is the interval of the background sweeper of an opened engine;
	// zero means an hour, so that no sweep runs during a test.
	sweep time.Duration
}

type openedEngine struct {
	e  *Engine
	st *store.Store
}

var approver = &store.User{ID: "u1", Username: "alice", Role: "approver"}
var viewer = &store.User{ID: "u2", Username: "bob", Role: "viewer"}
var bot = Requester{ClientID: "c1", Actor: "client:bot"}

func newEnv(t *testing.T, tweak func(c *config.Config)) *env {
	t.Helper()
	return newEnvSweep(t, 0, tweak)
}

// newEnvSweep is newEnv with the interval of the background sweeper of the
// engine (zero: an hour, no sweep during a test).
func newEnvSweep(t *testing.T, sweep time.Duration, tweak func(c *config.Config)) *env {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Parse([]byte(`
executors:
  fake: { type: fake, allow_adhoc: true }
  noadhoc: { type: fake }
`))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Paths.Data, cfg.Paths.Actions, cfg.Paths.Archive = dir+"/data", dir+"/actions", dir+"/archive"
	cfg.Locks.WaitTimeout = action.Duration(300 * time.Millisecond)
	cfg.Limits.KillGrace = action.Duration(100 * time.Millisecond)
	cfg.Decisions.UndoWindow = new(config.Duration) // an answer is final at once; the tests of the undo set it
	if tweak != nil {
		tweak(cfg)
	}
	os.MkdirAll(cfg.Paths.Data, 0o700)
	en := &env{t: t, cfg: cfg, fake: newFake(), dbDir: cfg.Paths.Data, sweep: sweep}
	en.open()
	return en
}

func (en *env) open() {
	// The first open starts from the migrated template, a reopen keeps the data.
	var st *store.Store
	if path := filepath.Join(en.dbDir, "approk.db"); len(en.opened) == 0 {
		st = storetest.Open(en.t, path)
	} else {
		var err error
		if st, err = store.Open(context.Background(), path); err != nil {
			en.t.Fatal(err)
		}
	}
	en.st = st
	// The users of the tests exist as rows: a vote only counts while its user
	// is an active approver (store.voterActive). The rows survive a reopen.
	for _, u := range []*store.User{approver, viewer, carol, dave} {
		_ = st.CreateUser(context.Background(), &store.User{ID: u.ID, Username: u.Username, PasswordHash: "h", Role: u.Role})
	}
	execs := map[string]executor.Executor{"fake": en.fake, "noadhoc": en.fake}
	if en.execs != nil {
		execs = en.execs
	}
	log := en.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	en.e = New(en.cfg, st, execs, nil, secretbox.New("test-key"), log)
	en.e.LockPoll = 20 * time.Millisecond
	en.e.SweepInterval = time.Hour
	if en.sweep > 0 {
		en.e.SweepInterval = en.sweep
	}
	en.e.ReloadPoll = time.Hour
	if err := en.e.Start(context.Background()); err != nil {
		en.t.Fatal(err)
	}
	en.opened = append(en.opened, openedEngine{e: en.e, st: st})
	en.t.Cleanup(en.stopOpened)
}

// stopOpened stops every engine the env opened and waits for its run
// goroutines, then closes its store. A test that simulates a crash replaces
// the engine without shutting it down; without this, its run goroutines
// would outlive the test and race with later tests.
func (en *env) stopOpened() {
	for _, o := range en.opened {
		o.e.cancelActive()
		o.e.Shutdown(5 * time.Second)
		done := make(chan struct{})
		go func() { o.e.Wait(); close(done) }()
		select {
		case <-done:
			_ = o.st.Close()
		case <-time.After(10 * time.Second):
			// Leave the store open: closing it under a running goroutine
			// would be a race of its own.
			en.t.Errorf("run goroutines of an engine opened by this test are still running")
		}
	}
	en.opened = nil
	en.e = nil
}

// cancelActive cancels the context of every active run, like Cancel does,
// without touching the store (it may already be closed).
func (e *Engine) cancelActive() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, w := range e.active {
		w.cancel(nil)
	}
}

func (en *env) close() {
	if en.e != nil {
		en.e.Shutdown(5 * time.Second)
		en.st.Close()
		en.e = nil
	}
}

func script(run string) *action.Script {
	return &action.Script{Run: run, Retries: 1, Interval: action.Duration(10 * time.Millisecond), Timeout: action.Duration(5 * time.Second)}
}

func part(id string, cat action.Category, code string) action.Part {
	p := action.Part{ID: id, Title: id, Purpose: "test " + id, Category: cat, Executor: "fake", Language: "bash",
		Code: "# --- " + id + " ---\n" + code, Test: script("exit 0"), Timeout: action.Duration(5 * time.Second)}
	if cat == action.Reversible {
		p.Revert = &action.Step{Run: "exit 0", Test: script("exit 0")}
	}
	return p
}

// dryPart is a part that takes part in dry runs.
func dryPart(id string, cat action.Category, code string) action.Part {
	p := part(id, cat, code)
	p.DryRun = new(true)
	return p
}

func (en *env) addAction(a action.Action) {
	en.t.Helper()
	b, err := yaml.Marshal(a)
	if err != nil {
		en.t.Fatal(err)
	}
	os.MkdirAll(en.cfg.Paths.Actions, 0o700)
	if err := os.WriteFile(filepath.Join(en.cfg.Paths.Actions, a.ID+".yaml"), b, 0o600); err != nil {
		en.t.Fatal(err)
	}
	c, err := en.e.Reload(context.Background())
	if err != nil {
		en.t.Fatal(err)
	}
	for _, l := range c.Loaded {
		if l.Action != nil && l.Action.ID == a.ID && l.Err != nil {
			en.t.Fatalf("action %s invalid: %v", a.ID, l.Err)
		}
	}
}

func (en *env) wait(runID string) *store.Run {
	en.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, err := en.st.GetRun(context.Background(), runID)
		if err != nil {
			en.t.Fatal(err)
		}
		if store.Final(r.State) {
			en.e.Wait()
			r, _ = en.st.GetRun(context.Background(), runID)
			return r
		}
		if time.Now().After(deadline) {
			en.t.Fatalf("run %s stuck in %s", runID, r.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (en *env) waitState(runID, state string) *store.Run {
	en.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, _ := en.st.GetRun(context.Background(), runID)
		if r.State == state && r.DryRunState != "running" {
			return r
		}
		if time.Now().After(deadline) {
			en.t.Fatalf("run %s: state %s (dry run %s), want %s", runID, r.State, r.DryRunState, state)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (en *env) approve(runID string, in ApprovalInput) error {
	ap, err := en.st.ApprovalByRun(context.Background(), runID)
	if err != nil {
		en.t.Fatal(err)
	}
	return en.e.Approve(context.Background(), ap.ID, approver, in)
}

func (en *env) request(id string, params map[string]any) *store.Run {
	en.t.Helper()
	c, err := en.e.RequestFixed(context.Background(), bot, id, params, "because", "", false)
	if err != nil {
		en.t.Fatal(err)
	}
	return c.Run
}

func partStates(r *store.Run) []string {
	var out []string
	for _, p := range r.Parts {
		out = append(out, p.PartID+"="+p.State)
	}
	return out
}

func (en *env) auditEvents(runID string) []string {
	es, _ := en.st.SearchAudit(context.Background(), store.AuditFilter{RunID: runID, Limit: 1000})
	var out []string
	for _, e := range slices.Backward(es) {
		out = append(out, e.Event)
	}
	return out
}

// TestLifecycle covers execution, revert order, halting and skipping.
func TestLifecycle(t *testing.T) {
	failTest := func(p action.Part) action.Part { p.Test = script("exit 1"); return p }
	withPrecheck := func(p action.Part, pre string) action.Part { p.Precheck = pre; return p }
	failRevert := func(p action.Part) action.Part { p.Revert.Test = script("exit 1"); return p }
	cases := []struct {
		name      string
		parts     []action.Part
		state     string
		parts2    []string
		calls     []string
		msgSubstr string
	}{
		{
			name:   "all ok",
			parts:  []action.Part{part("a", action.Reversible, "exit 0"), part("b", action.Safe, "exit 0")},
			state:  store.StateSucceeded,
			parts2: []string{"a=ok", "b=ok"},
			calls:  []string{"a.run", "a.test", "b.run", "b.test"},
		},
		{
			name:   "safe part fails, earlier reversible part is reverted",
			parts:  []action.Part{part("a", action.Reversible, "exit 0"), part("b", action.Safe, "exit 3")},
			state:  store.StateReverted,
			parts2: []string{"a=reverted", "b=failed"},
			calls:  []string{"a.run", "a.test", "b.run", "a.revert", "a.revert-test"},
		},
		{
			name:   "failed reversible part reverts itself first, then backwards",
			parts:  []action.Part{part("a", action.Reversible, "exit 0"), part("b", action.Reversible, "exit 0"), failTest(part("c", action.Reversible, "exit 0"))},
			state:  store.StateReverted,
			parts2: []string{"a=reverted", "b=reverted", "c=reverted"},
			calls:  []string{"a.run", "a.test", "b.run", "b.test", "c.run", "c.test", "c.revert", "c.revert-test", "b.revert", "b.revert-test", "a.revert", "a.revert-test"},
		},
		{
			name:      "irreversible part stops the way back",
			parts:     []action.Part{part("a", action.Reversible, "exit 0"), part("b", action.Irreversible, "exit 0"), part("c", action.Safe, "exit 1")},
			state:     store.StateHalted,
			parts2:    []string{"a=not_reverted", "b=ok", "c=failed"},
			calls:     []string{"a.run", "a.test", "b.run", "b.test", "c.run"},
			msgSubstr: "stopped at irreversible part b",
		},
		{
			name:      "failed revert halts",
			parts:     []action.Part{failRevert(part("a", action.Reversible, "exit 0")), part("b", action.Safe, "exit 1")},
			state:     store.StateHalted,
			parts2:    []string{"a=revert_failed", "b=failed"},
			calls:     []string{"a.run", "a.test", "b.run", "a.revert", "a.revert-test"},
			msgSubstr: "revert of part a failed",
		},
		{
			name:   "precheck skips the part",
			parts:  []action.Part{withPrecheck(part("a", action.Reversible, "exit 0"), "exit 0"), part("b", action.Safe, "exit 0")},
			state:  store.StateSucceeded,
			parts2: []string{"a=skipped", "b=ok"},
			calls:  []string{"a.precheck", "a.test", "b.run", "b.test"},
		},
		{
			name:      "skipped part with failing test is not reverted, run halts",
			parts:     []action.Part{part("a", action.Reversible, "exit 0"), failTest(withPrecheck(part("b", action.Reversible, "exit 0"), "exit 0"))},
			state:     store.StateHalted,
			parts2:    []string{"a=reverted", "b=skipped"},
			calls:     []string{"a.run", "a.test", "b.precheck", "b.test", "a.revert", "a.revert-test"},
			msgSubstr: "precheck reported the target as reached",
		},
		{
			name:   "precheck not met runs the code",
			parts:  []action.Part{withPrecheck(part("a", action.Reversible, "exit 0"), "exit 1")},
			state:  store.StateSucceeded,
			parts2: []string{"a=ok"},
			calls:  []string{"a.precheck", "a.run", "a.test"},
		},
		{
			name:   "only safe parts fail: reverted without any revert",
			parts:  []action.Part{part("a", action.Safe, "exit 0"), part("b", action.Safe, "exit 1")},
			state:  store.StateReverted,
			parts2: []string{"a=ok", "b=failed"},
			calls:  []string{"a.run", "a.test", "b.run"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			en := newEnv(t, nil)
			en.addAction(action.Action{ID: "act", Title: "t", Parts: c.parts})
			r := en.request("act", nil)
			if r.State != store.StatePendingApproval {
				t.Fatalf("state %s", r.State)
			}
			irr := false
			for _, p := range c.parts {
				irr = irr || p.Category == action.Irreversible
			}
			if err := en.approve(r.ID, ApprovalInput{DoubleConfirm: irr}); err != nil {
				t.Fatal(err)
			}
			r = en.wait(r.ID)
			if r.State != c.state {
				t.Fatalf("state %s (%s), want %s", r.State, r.Message, c.state)
			}
			if got := partStates(r); !slices.Equal(got, c.parts2) {
				t.Errorf("parts %v, want %v", got, c.parts2)
			}
			if got := en.fake.Calls(); !slices.Equal(got, c.calls) {
				t.Errorf("calls %v, want %v", got, c.calls)
			}
			if c.msgSubstr != "" && !strings.Contains(r.Message, c.msgSubstr) {
				t.Errorf("message %q lacks %q", r.Message, c.msgSubstr)
			}
			if l, _ := en.st.LocksOf(t.Context(), r.ID); len(l) != 0 {
				t.Errorf("locks left: %v", l)
			}
			if _, err := os.Stat(filepath.Join(r.ArchivePath, "run.json")); err != nil {
				t.Errorf("archive: %v", err)
			}
		})
	}
}

func TestTestRetriesAndTimeout(t *testing.T) {
	en := newEnv(t, nil)
	p := part("a", action.Safe, "exit 0")
	p.Test = &action.Script{Run: "failfirst 2", Retries: 3, Interval: action.Duration(10 * time.Millisecond), Timeout: action.Duration(5 * time.Second)}
	slow := part("b", action.Reversible, "sleep 10s")
	slow.Timeout = action.Duration(100 * time.Millisecond)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p, slow}})
	r := en.request("act", nil)
	en.approve(r.ID, ApprovalInput{})
	r = en.wait(r.ID)
	if r.Parts[0].TestAttempts != 3 || r.Parts[0].State != "ok" {
		t.Fatalf("retries: %+v", r.Parts[0])
	}
	if r.State != store.StateReverted || r.Parts[1].State != "reverted" {
		t.Fatalf("timeout: %s %v", r.State, partStates(r))
	}
}

func TestOutputsFlowToLaterPartsAndRevert(t *testing.T) {
	en := newEnv(t, nil)
	a := part("a", action.Reversible, "out old_value 41")
	a.Outputs = []string{"old_value"}
	a.Revert = &action.Step{Run: "readin old_value", Test: script("exit 0")}
	b := part("b", action.Safe, "readin old_value\nexit 1")
	b.Inputs = []string{"a.old_value"}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{a, b}})
	r := en.request("act", nil)
	en.approve(r.ID, ApprovalInput{})
	r = en.wait(r.ID)
	if r.State != store.StateReverted {
		t.Fatal(r.State, r.Message)
	}
	for _, f := range []string{"parts/02-b/run.log", "parts/01-a/revert.log"} {
		b, _ := os.ReadFile(filepath.Join(r.ArchivePath, f))
		if !strings.Contains(string(b), "in old_value=41") {
			t.Errorf("%s: %q", f, b)
		}
	}
	if env := en.fake.Env("b.run"); !strings.HasSuffix(env["APPROK_IN_OLD_VALUE"], "/in/old_value") || env["APPROK_DRY_RUN"] != "0" || env["APPROK_PART"] != "b" {
		t.Errorf("env %v", env)
	}
}

func TestBackup(t *testing.T) {
	mk := func() action.Part {
		p := part("a", action.Irreversible, "exit 0")
		p.Backup = &action.Step{Run: "exit 0", Test: script("exit 0")}
		return p
	}
	t.Run("enabled runs before the code", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{mk()}})
		r := en.request("act", nil)
		if err := en.approve(r.ID, ApprovalInput{BackupEnabled: true}); err == nil {
			t.Fatal("irreversible approved without double confirmation")
		}
		if err := en.approve(r.ID, ApprovalInput{BackupEnabled: true, DoubleConfirm: true}); err != nil {
			t.Fatal(err)
		}
		en.wait(r.ID)
		if got := en.fake.Calls(); !slices.Equal(got, []string{"a.backup", "a.backup-test", "a.run", "a.test"}) {
			t.Fatal(got)
		}
	})
	t.Run("deselected by the human", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{mk()}})
		r := en.request("act", nil)
		en.approve(r.ID, ApprovalInput{BackupEnabled: false, DoubleConfirm: true})
		r = en.wait(r.ID)
		if got := en.fake.Calls(); !slices.Equal(got, []string{"a.run", "a.test"}) || r.BackupEnabled {
			t.Fatal(got)
		}
	})
	t.Run("failed backup does not start the part", func(t *testing.T) {
		en := newEnv(t, nil)
		p := mk()
		p.Backup.Test = script("exit 1")
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("z", action.Reversible, "exit 0"), p}})
		r := en.request("act", nil)
		en.approve(r.ID, ApprovalInput{BackupEnabled: true, DoubleConfirm: true})
		r = en.wait(r.ID)
		if r.State != store.StateReverted || slices.Contains(en.fake.Calls(), "a.run") {
			t.Fatalf("%s %v", r.State, en.fake.Calls())
		}
	})
}

func TestApprovalRulesAndBinding(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Reversible, "exit 1"), part("b", action.Safe, "exit 0")}})
	r := en.request("act", nil)
	ap, _ := en.st.ApprovalByRun(t.Context(), r.ID)
	if err := en.e.Approve(t.Context(), ap.ID, viewer, ApprovalInput{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer approved: %v", err)
	}
	if err := en.e.Approve(t.Context(), ap.ID, nil, ApprovalInput{}); !errors.Is(err, ErrForbidden) {
		t.Fatal("nil user approved")
	}
	if err := en.approve(r.ID, ApprovalInput{Categories: map[string]action.Category{"b": action.Reversible}}); err == nil {
		t.Fatal("upgrade to reversible without revert accepted")
	}
	if err := en.approve(r.ID, ApprovalInput{Categories: map[string]action.Category{"zzz": action.Safe}}); err == nil {
		t.Fatal("unknown part accepted")
	}
	if err := en.approve(r.ID, ApprovalInput{Categories: map[string]action.Category{"b": action.Irreversible}}); err == nil {
		t.Fatal("upgrade to irreversible without double confirmation accepted")
	}

	// Binding hash changes with the downgrade.
	arch, _ := LoadArchivedAction(r)
	_, h1, _, _ := en.e.Decide(r, arch, ApprovalInput{})
	_, h2, notes, _ := en.e.Decide(r, arch, ApprovalInput{Categories: map[string]action.Category{"a": action.Safe}})
	if h1 == h2 || len(notes) != 1 || !strings.Contains(notes[0], "downgraded") {
		t.Fatalf("binding %s %s notes %v", h1, h2, notes)
	}
	// Downgrade a -> safe: its revert is removed from the flow.
	if err := en.approve(r.ID, ApprovalInput{Categories: map[string]action.Category{"a": action.Safe}}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State != store.StateReverted || slices.Contains(en.fake.Calls(), "a.revert") {
		t.Fatalf("%s %v", r.State, en.fake.Calls())
	}
	if r.BindingHash != h2 || r.Parts[0].Category != "safe" {
		t.Fatalf("binding %s, part %+v", r.BindingHash, r.Parts[0])
	}
	if ev := en.auditEvents(r.ID); !slices.Contains(ev, "category_changed") || !slices.Contains(ev, "approved") {
		t.Fatal(ev)
	}
	if err := en.approve(r.ID, ApprovalInput{}); err == nil {
		t.Fatal("approved twice")
	}
}

func TestTamperedArchiveDoesNotRun(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Limits.MaxParallelRuns = 1 })
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	en.addAction(action.Action{ID: "block", Title: "t", Parts: []action.Part{part("x", action.Safe, "sleep 300ms")}})
	blocker := en.request("block", nil)
	en.approve(blocker.ID, ApprovalInput{})
	r := en.request("act", nil)
	en.approve(r.ID, ApprovalInput{}) // queued behind the blocker (one slot)
	p := filepath.Join(r.ArchivePath, "action.json")
	os.Chmod(p, 0o600)
	b, _ := os.ReadFile(p)
	os.WriteFile(p, []byte(strings.Replace(string(b), "exit 0", "exit 7", 1)), 0o600)
	r = en.wait(r.ID)
	if r.State != store.StateHalted || !strings.Contains(r.Message, "code hash mismatch") || slices.Contains(en.fake.Calls(), "a.run") {
		t.Fatalf("%s %q %v", r.State, r.Message, en.fake.Calls())
	}
}

// The code hash does not cover env or language: those are bound through the
// action version, which must be recomputed from the archived definition.
func TestTamperedArchiveEnvAndLanguageDoNotRun(t *testing.T) {
	for _, tc := range []struct{ name, old, new string }{
		{"language", `"language": "bash"`, `"language": "python"`},
		{"env", `"title": "t"`, `"title": "t",` + "\n" + `"env": {"X": "1"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, func(c *config.Config) { c.Limits.MaxParallelRuns = 1 })
			en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
			en.addAction(action.Action{ID: "block", Title: "t", Parts: []action.Part{part("x", action.Safe, "sleep 300ms")}})
			blocker := en.request("block", nil)
			en.approve(blocker.ID, ApprovalInput{})
			r := en.request("act", nil)
			en.approve(r.ID, ApprovalInput{}) // queued behind the blocker (one slot)
			p := filepath.Join(r.ArchivePath, "action.json")
			os.Chmod(p, 0o600)
			b, _ := os.ReadFile(p)
			if !strings.Contains(string(b), tc.old) {
				t.Fatalf("test setup: %q not found in action.json", tc.old)
			}
			os.WriteFile(p, []byte(strings.Replace(string(b), tc.old, tc.new, 1)), 0o600)
			r = en.wait(r.ID)
			if r.State != store.StateHalted || slices.Contains(en.fake.Calls(), "a.run") {
				t.Fatalf("%s %q %v", r.State, r.Message, en.fake.Calls())
			}
		})
	}
}

func TestVerifyDetectsChangedDecisions(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Reversible, "exit 0")}})
	r := en.request("act", nil)
	en.approve(r.ID, ApprovalInput{})
	r = en.wait(r.ID)
	rc, err := en.e.prepareRun(t.Context(), r, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.runFile.Close()
	if err := rc.verify(); err != nil {
		t.Fatalf("unchanged: %v", err)
	}
	rc.cats["a"] = action.Safe
	if err := rc.verify(); err == nil {
		t.Fatal("changed category not detected")
	}
	rc.cats["a"] = action.Reversible
	rc.backup = !rc.backup
	if err := rc.verify(); err == nil {
		t.Fatal("changed backup choice not detected")
	}
}

func TestDenyExpireCancel(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}}, Parts: []action.Part{part("a", action.Safe, "sleep 10s")}})
	r1 := en.request("act", map[string]any{"n": "1"})
	ap, _ := en.st.ApprovalByRun(t.Context(), r1.ID)
	if err := en.e.Deny(t.Context(), ap.ID, approver, "no"); err != nil {
		t.Fatal(err)
	}
	if got, _ := en.st.GetRun(t.Context(), r1.ID); got.State != store.StateDenied || got.Message != "no" {
		t.Fatalf("%+v", got)
	}

	r2 := en.request("act", map[string]any{"n": "2"})
	en.st.Audit(t.Context(), "x", "x", "", "", "")
	ap2, _ := en.st.ApprovalByRun(t.Context(), r2.ID)
	_ = ap2
	en.cfg.Approvals.TTL = action.Duration(time.Millisecond)
	r3 := en.request("act", map[string]any{"n": "3"})
	time.Sleep(5 * time.Millisecond)
	en.e.ExpireApprovals(t.Context())
	if got, _ := en.st.GetRun(t.Context(), r3.ID); got.State != store.StateExpired {
		t.Fatalf("r3 %s", got.State)
	}
	if err := en.approve(r3.ID, ApprovalInput{}); err == nil {
		t.Fatal("expired approval accepted")
	}

	if err := en.e.Cancel(t.Context(), r2.ID, "client:bot"); err != nil {
		t.Fatal(err)
	}
	if got, _ := en.st.GetRun(t.Context(), r2.ID); got.State != store.StateCancelled {
		t.Fatalf("r2 %s", got.State)
	}

	en.cfg.Approvals.TTL = action.Duration(time.Hour)
	r4 := en.request("act", map[string]any{"n": "4"})
	en.approve(r4.ID, ApprovalInput{})
	en.waitState(r4.ID, store.StateRunning)
	time.Sleep(50 * time.Millisecond)
	if err := en.e.Cancel(t.Context(), r4.ID, "user:alice"); err != nil {
		t.Fatal(err)
	}
	got := en.wait(r4.ID)
	if got.State != store.StateReverted || got.Parts[0].Message != "cancelled" {
		t.Fatalf("r4 %s %v %q", got.State, partStates(got), got.Parts[0].Message)
	}
	if err := en.e.Cancel(t.Context(), r4.ID, "x"); !errors.Is(err, ErrConflict) {
		t.Fatal("cancel of finished run")
	}
}

func TestDedupRateLimitCooldown(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
		RateLimit: &action.RateLimit{Max: 2, Per: action.Duration(time.Hour)}, Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	c1, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "x"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "x"}, "", "", false)
	if err != nil || !c2.Deduped || c2.Run.ID != c1.Run.ID {
		t.Fatalf("dedup: %v %+v", err, c2)
	}
	other := Requester{ClientID: "c2", Actor: "client:other"}
	if c3, _ := en.e.RequestFixed(t.Context(), other, "act", map[string]any{"n": "x"}, "", "", false); c3.Deduped {
		t.Fatal("dedup across clients")
	}
	if _, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "y"}, "", "", false); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("global rate limit: %v", err)
	}

	en.addAction(action.Action{ID: "cool", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}}, Cooldown: action.Duration(time.Hour), Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	en.e.RequestFixed(t.Context(), bot, "cool", map[string]any{"n": "1"}, "", "", false)
	if _, err := en.e.RequestFixed(t.Context(), bot, "cool", map[string]any{"n": "2"}, "", "", false); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("cooldown: %v", err)
	}
	if ev := en.auditEvents(""); !slices.Contains(ev, "rate_limited") {
		t.Fatal(ev)
	}
}

func TestMaxPendingPerClient(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Limits.MaxPendingPerClient = 1 })
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}}, Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	en.request("act", map[string]any{"n": "1"})
	if _, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "2"}, "", "", false); !errors.Is(err, ErrRateLimited) {
		t.Fatal(err)
	}
}

func TestLocks(t *testing.T) {
	en := newEnv(t, nil)
	slow := part("a", action.Safe, "sleep 1s")
	slow.Targets = []string{"container:web"}
	en.addAction(action.Action{ID: "slow", Title: "t", Parts: []action.Part{slow}})
	fast := part("b", action.Safe, "exit 0")
	fast.Targets = []string{"container:${name}"}
	en.addAction(action.Action{ID: "fast", Title: "t", Params: []action.Param{{Name: "name", Type: "string"}}, Parts: []action.Part{fast}})
	r1 := en.request("slow", nil)
	en.approve(r1.ID, ApprovalInput{})
	en.waitState(r1.ID, store.StateRunning)
	r2 := en.request("fast", map[string]any{"name": "web"})
	en.approve(r2.ID, ApprovalInput{})
	r3 := en.request("fast", map[string]any{"name": "db"})
	en.approve(r3.ID, ApprovalInput{})
	got2 := en.wait(r2.ID)
	if got2.State != store.StateQueuedTimeout || !strings.Contains(got2.Message, r1.ID) {
		t.Fatalf("r2 %s %q", got2.State, got2.Message)
	}
	if got3 := en.wait(r3.ID); got3.State != store.StateSucceeded {
		t.Fatalf("other target blocked: %s", got3.State)
	}
	en.wait(r1.ID)
}

func TestApprovalNoneRunsWithoutHuman(t *testing.T) {
	en := newEnv(t, nil)
	irr := part("b", action.Irreversible, "exit 0")
	irr.Backup = &action.Step{Run: "exit 0", Test: script("exit 0")}
	en.addAction(action.Action{ID: "auto", Title: "t", Approval: action.ApprovalNone,
		Params: []action.Param{{Name: "level", Type: "choice", Values: []string{"a", "b"}}},
		Parts:  []action.Part{part("a", action.Reversible, "exit 0"), irr}})
	c, err := en.e.RequestFixed(t.Context(), bot, "auto", map[string]any{"level": "a"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	r := en.wait(c.Run.ID)
	if r.State != store.StateSucceeded {
		t.Fatal(r.State, r.Message)
	}
	if _, err := en.st.ApprovalByRun(t.Context(), r.ID); err == nil {
		t.Fatal("approval created")
	}
	if !slices.Contains(en.fake.Calls(), "b.backup") {
		t.Fatal("defined backup must run without approval")
	}
	if ev := en.auditEvents(r.ID); !slices.Contains(ev, "run_without_approval") {
		t.Fatal(ev)
	}
}

func TestDryRun(t *testing.T) {
	t.Run("automatic for fixed actions", func(t *testing.T) {
		en := newEnv(t, nil)
		nodry := part("b", action.Safe, "echo real")
		f := false
		nodry.DryRun = &f
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Reversible, "expectenv APPROK_DRY_RUN 1\necho plan-a"), nodry}})
		c, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "", "", true)
		if err != nil {
			t.Fatal(err)
		}
		r := en.waitState(c.Run.ID, store.StatePendingApproval)
		if r.DryRunState != "done" || !strings.Contains(r.DryRunResult, "plan-a") || !strings.Contains(r.DryRunResult, "not executed in dry run") {
			t.Fatalf("%s %q", r.DryRunState, r.DryRunResult)
		}
		if got := en.fake.Calls(); !slices.Equal(got, []string{"a.dryrun"}) {
			t.Fatalf("dry run must not run tests, backup or revert: %v", got)
		}
	})
	t.Run("never automatic for ad-hoc, only by button", func(t *testing.T) {
		en := newEnv(t, nil)
		sub := &action.Submission{Title: "x", Reason: "r", DryRun: true, Parts: []action.Part{dryPart("a", action.Reversible, "echo hi")}}
		c, err := en.e.SubmitAdhoc(t.Context(), bot, sub)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if len(en.fake.Calls()) != 0 || c.Run.State != store.StatePendingApproval || c.Run.DryRunState != "" {
			t.Fatalf("ad-hoc code ran before review: %v %+v", en.fake.Calls(), c.Run)
		}
		if err := en.e.StartDryRun(t.Context(), c.Run.ID, viewer); !errors.Is(err, ErrForbidden) {
			t.Fatal("viewer started dry run")
		}
		if err := en.e.StartDryRun(t.Context(), c.Run.ID, approver); err != nil {
			t.Fatal(err)
		}
		r := en.waitState(c.Run.ID, store.StatePendingApproval)
		if r.DryRunState != "done" || !slices.Equal(en.fake.Calls(), []string{"a.dryrun"}) {
			t.Fatalf("%s %v", r.DryRunState, en.fake.Calls())
		}
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatal(err)
		}
		if r = en.wait(r.ID); r.State != store.StateSucceeded {
			t.Fatal(r.State)
		}
	})
	t.Run("ad-hoc dedup and executor permission", func(t *testing.T) {
		en := newEnv(t, nil)
		sub := &action.Submission{Title: "x", Parts: []action.Part{part("a", action.Safe, "echo hi")}}
		c1, _ := en.e.SubmitAdhoc(t.Context(), bot, sub)
		c2, err := en.e.SubmitAdhoc(t.Context(), bot, sub)
		if err != nil || !c2.Deduped || c1.Run.ID != c2.Run.ID {
			t.Fatalf("%v %+v", err, c2)
		}
		bad := &action.Submission{Title: "x", Parts: []action.Part{part("a", action.Safe, "echo hi")}}
		bad.Parts[0].Executor = "noadhoc"
		if _, err := en.e.SubmitAdhoc(t.Context(), bot, bad); err == nil {
			t.Fatal("ad-hoc on a non-ad-hoc executor accepted")
		}
	})
}

func TestSecretParams(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "token", Type: "string", Secret: true}},
		Parts: []action.Part{part("a", action.Safe, "echoenv APPROK_PARAM_TOKEN")}})
	r := en.request("act", map[string]any{"token": "s3cr3t-value"})
	if r.Params["token"] != "***" || r.ParamsSealed == "" {
		t.Fatalf("%+v", r.Params)
	}
	en.approve(r.ID, ApprovalInput{})
	r = en.wait(r.ID)
	if r.State != store.StateSucceeded {
		t.Fatal(r.State, r.Message)
	}
	if en.fake.Env("a.run")["APPROK_PARAM_TOKEN"] != "s3cr3t-value" {
		t.Fatal("secret not passed to the part")
	}
	if b, _ := os.ReadFile(filepath.Join(r.ArchivePath, "parts/01-a/run.log")); !strings.Contains(string(b), "***") {
		t.Fatalf("masked output missing: %q", b)
	}
	filepath.WalkDir(r.ArchivePath, func(p string, d os.DirEntry, _ error) error {
		if d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), "s3cr3t-value") {
			t.Errorf("secret in %s", p)
		}
		return nil
	})

	// Without a key, secret parameters are refused.
	en.e.box = nil
	if _, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"token": "x"}, "", "", false); err == nil {
		t.Fatal("secret accepted without key")
	}
}

// A multi-line secret (a private key, for example) is printed line by line, so
// masking the whole value is not enough: no single line may leak either.
func TestSecretParamsMultiline(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "key", Type: "string", Secret: true}},
		Parts: []action.Part{part("a", action.Safe, "echoenv APPROK_PARAM_KEY")}})
	secret := "-----BEGIN TEST KEY-----\nQUJDREVGR0hJSktMTU5PUA\nWFlaMDEyMzQ1Njc4OWFiYw\r\nab\n-----END TEST KEY-----"
	r := en.request("act", map[string]any{"key": secret})
	en.approve(r.ID, ApprovalInput{})
	r = en.wait(r.ID)
	if r.State != store.StateSucceeded {
		t.Fatal(r.State, r.Message)
	}
	leaks := []string{"QUJDREVGR0hJSktMTU5PUA", "WFlaMDEyMzQ1Njc4OWFiYw", "BEGIN TEST KEY", "END TEST KEY"}
	n := 0
	filepath.WalkDir(r.ArchivePath, func(p string, d os.DirEntry, _ error) error {
		if d.IsDir() {
			return nil
		}
		n++
		b, _ := os.ReadFile(p)
		for _, l := range leaks {
			if strings.Contains(string(b), l) {
				t.Errorf("secret fragment %q in %s", l, p)
			}
		}
		return nil
	})
	if n == 0 {
		t.Fatal("no archive files inspected")
	}
	b, _ := os.ReadFile(filepath.Join(r.ArchivePath, "parts/01-a/run.log"))
	if strings.Count(string(b), "***") < 4 {
		t.Fatalf("masked output missing: %q", b)
	}
}

func TestSecretMasker(t *testing.T) {
	if newMasker(nil) != nil || newMasker([]string{""}) != nil {
		t.Fatal("no secrets must give no masker")
	}
	m := newMasker([]string{"a\nb\nlonger-line\nlonger-line-with-more"})
	got := m.Replace("a|b|longer-line|longer-line-with-more|x")
	if got != "a|b|***|***|x" {
		t.Fatalf("short fragments stay, long ones are masked: %q", got)
	}
	if got := m.Replace("a\nb\nlonger-line\nlonger-line-with-more"); got != "***" {
		t.Fatalf("whole value: %q", got)
	}
}

func TestRestartMarksInterruptedAndKeepsApprovals(t *testing.T) {
	en := newEnv(t, nil)
	p := part("a", action.Safe, "sleep 5s")
	p.Targets = []string{"file:/x"}
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}}, Parts: []action.Part{p}})
	running := en.request("act", map[string]any{"n": "1"})
	en.approve(running.ID, ApprovalInput{})
	en.waitState(running.ID, store.StateRunning)
	pending := en.request("act", map[string]any{"n": "2"})

	// Simulate a crash: the store is reopened while the run is "running".
	en.e.stop()
	en.st.Close()
	en.e = nil
	en.fake.mu.Lock()
	en.fake.running[running.ID] = true
	en.fake.mu.Unlock()
	en.open()

	r, _ := en.st.GetRun(t.Context(), running.ID)
	if r.State != store.StateInterrupted {
		t.Fatalf("state %s", r.State)
	}
	if l, _ := en.st.LocksOf(t.Context(), running.ID); len(l) != 1 {
		t.Fatal("locks of interrupted run must be kept")
	}
	st, _ := en.e.TargetStatus(t.Context(), running.ID)
	if !strings.HasPrefix(st["fake"], "running") {
		t.Fatalf("status %v", st)
	}
	if released, err := en.e.ReleaseLocks(t.Context(), running.ID, approver); err != nil || len(released) != 1 {
		t.Fatalf("released %v, err %v, want the one lock", released, err)
	}
	if l, _ := en.st.LocksOf(t.Context(), running.ID); len(l) != 0 {
		t.Fatal("locks not released")
	}
	if p2, _ := en.st.GetRun(t.Context(), pending.ID); p2.State != store.StatePendingApproval {
		t.Fatalf("pending approval lost: %s", p2.State)
	}
}

func TestAllowedAction(t *testing.T) {
	a := &action.Action{ID: "set-log", Group: "maint"}
	cases := map[string]bool{"set-log": true, "set-*": true, "*": true, "other": false, "group:maint": true, "group:m*": true, "group:x": false}
	for p, want := range cases {
		if got := AllowedAction([]string{p}, a); got != want {
			t.Errorf("%s: %v", p, got)
		}
	}
	if AllowedAction([]string{"group:*"}, &action.Action{ID: "x"}) {
		t.Error("empty group matched")
	}
}

// A large set of secrets is masked completely, longest first.
func TestNewMaskerHandlesManySecrets(t *testing.T) {
	var secrets []string
	for i := range 500 {
		secrets = append(secrets, "secret-value-"+strconv.Itoa(1000+i))
	}
	m := newMasker(secrets)
	if m == nil {
		t.Fatal("no masker")
	}
	if got := m.Replace("a secret-value-1000 b secret-value-1499 c"); got != "a *** b *** c" {
		t.Errorf("masked = %q", got)
	}
}

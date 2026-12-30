// Package engine runs the life cycle of runs: request, dry run, approval,
// locking, execution with tests, revert and backup, and archiving.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/docs"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ticket"
	"github.com/WackEarl/approk/internal/ulid"
)

// Errors returned to API callers.
var (
	ErrNotFound    = errors.New("not found")
	ErrForbidden   = errors.New("forbidden")
	ErrRateLimited = errors.New("rate limit exceeded")
	ErrConflict    = errors.New("conflict")
)

// Requester identifies who asks for a run.
type Requester struct {
	ClientID string // API client, or
	UserID   string // web user
	Actor    string // "client:<name>" or "user:<name>", for the audit log
	// ApprovalTTL is an optional shorter time to live for the approval of
	// this one request (see ParseApprovalTTL). Zero means approvals.ttl.
	ApprovalTTL time.Duration
	// DocumentID optionally names a shared document that the approver reads
	// with the approval (see create). It is only a pointer.
	DocumentID string
}

// MaxCommentLength is the longest comment of an approval or a denial, in
// characters; a longer one is cut.
const MaxCommentLength = 2000

// invisibleFormat reports the characters that are removed from a comment and
// refused in a decision: those of action.IsHiddenControl, because the text of
// an approver is shown to the bot and to other approvers and must read as it is
// written. Two groups are left out: control characters (category Cc), which the
// callers check themselves, and the zero-width non-joiner and joiner (U+200C,
// U+200D), which emoji sequences and several scripts need.
func invisibleFormat(r rune) bool {
	if r == 0x200C || r == 0x200D || unicode.IsControl(r) {
		return false
	}
	return action.IsHiddenControl(r)
}

// cleanComment trims a comment, drops control characters except new lines and
// tabs (a NUL or a CR must not reach the log, a callback or a terminal)
// and drops invisible direction and zero-width characters (invisibleFormat).
func cleanComment(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		if invisibleFormat(r) {
			return -1
		}
		return r
	}, s))
}

// clipComment is cleanComment cut to MaxCommentLength characters.
func clipComment(s string) string {
	s = cleanComment(s)
	if r := []rune(s); len(r) > MaxCommentLength {
		return string(r[:MaxCommentLength])
	}
	return s
}

// MinApprovalTTL is the shortest time to live a request can ask for.
const MinApprovalTTL = time.Minute

// ParseApprovalTTL parses the optional approval_ttl of a request, a Go
// duration such as "15m" or "2h". Empty means none (approvals.ttl applies).
// Whether the value fits is checked when the run is created.
func ParseApprovalTTL(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, &action.ValidationError{Problems: []string{fmt.Sprintf("approval_ttl %q is not a duration such as 15m or 2h", s)}}
	}
	return d, nil
}

// approvalTTL is the time to live of the approval of a request: the one it
// asked for, capped to approvals.ttl, or approvals.ttl. A client that knows
// its own deadline (for example a gateway whose request expires) can send it
// without knowing approk's configuration; it can never lengthen an approval.
func (e *Engine) approvalTTL(req Requester) (time.Duration, error) {
	limit := e.cfg.Approvals.TTL.D()
	if req.ApprovalTTL == 0 {
		return limit, nil
	}
	if req.ApprovalTTL < MinApprovalTTL {
		return 0, &action.ValidationError{Problems: []string{fmt.Sprintf("approval_ttl must be at least %s", MinApprovalTTL)}}
	}
	return min(req.ApprovalTTL, limit), nil
}

// Catalog is the current set of fixed actions from both sources.
type Catalog struct {
	Actions map[string]*action.Action
	Loaded  []action.Loaded // YAML files and saved actions (Path "saved:<id>")
	Saved   map[string]*SavedInfo
	// Revoked are the standing approvals (approval: none) that a person
	// ended, by action ID, the newest first. A revocation only counts for the
	// version it names (see Revocation).
	Revoked map[string][]*store.Revocation
	At      time.Time
}

// Standing states of an action with approval: none (see StandingState).
const (
	StandingActive  = "active"
	StandingExpired = "expired"
	StandingRevoked = "revoked"
)

// StandingState tells whether the standing approval of an action (approval:
// none) is in force at t: "active", "expired" (approval_until has passed) or
// "revoked" (a person ended it). It is "" for an action with another approval
// mode. Expired and revoked mean that a request needs an approval again.
func (c *Catalog) StandingState(a *action.Action, t time.Time) string {
	switch {
	case a.Approval != action.ApprovalNone:
		return ""
	case !a.NoApprovalAt(t):
		return StandingExpired
	}
	if c.Revocation(a) != nil {
		return StandingRevoked
	}
	return StandingActive
}

// Revocation is the revocation of the current version of a, or nil.
func (c *Catalog) Revocation(a *action.Action) *store.Revocation {
	for _, r := range c.Revoked[a.ID] {
		if r.Version == a.Version {
			return r
		}
	}
	return nil
}

// EarlierRevocation is the newest revocation of another version of a, when
// the current version is not revoked: the definition changed since a person
// ended the standing approval, so it does not apply to this version. Nil if
// there is none.
func (c *Catalog) EarlierRevocation(a *action.Action) *store.Revocation {
	if c.Revocation(a) != nil {
		return nil
	}
	if l := c.Revoked[a.ID]; len(l) > 0 {
		return l[0]
	}
	return nil
}

// NoApproval reports whether a request for a at t runs without an approval.
func (c *Catalog) NoApproval(a *action.Action, t time.Time) bool {
	return c.StandingState(a, t) == StandingActive
}

// SavedInfo is the state of a saved action.
type SavedInfo struct {
	State   string              // active or disabled
	Pending *store.SavedVersion // open review of a new version, if any
}

// Engine is the core service.
type Engine struct {
	cfg   *config.Config
	store *store.Store
	execs map[string]executor.Executor
	opts  action.Options
	box   *secretbox.Box
	log   *slog.Logger
	cat   atomic.Pointer[Catalog]
	sem   chan struct{}
	// ctx is the engine's lifetime, owned by the engine (cancelled by stop
	// on Shutdown or when the context passed to Start ends). It is the one
	// context kept in a struct: background jobs, dry runs and waiting runs
	// derive from it, request contexts are never stored.
	ctx     context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup // runs and dry runs
	bg      sync.WaitGroup // background loop and the janitor it starts
	mu      sync.Mutex
	active  map[string]*activeWork // running work by run ID, guarded by mu
	closing bool                   // Shutdown has begun, guarded by mu
	// resuming counts the runs that continue after a restart and have no slot
	// yet; resumed is closed when there is none left, nil then. Guarded by mu.
	resuming int
	resumed  chan struct{}
	dirSig   string          // guarded by catMu
	started  atomic.Bool     // Start finished and Shutdown has not begun
	yaml     []action.Loaded // last YAML load, before merging saved actions
	listen   []func(Event)
	lmu      sync.RWMutex
	catMu    sync.Mutex
	probes   *probes
	docs     *docs.Store // the context of decisions

	// beforeSubmitInsert is a hook for tests: submitParsed calls it after its
	// early checks and before it records the version, the moment at which a
	// competing submission can overtake it. Nil in production.
	beforeSubmitInsert func()

	// beforeStartRun is a hook for tests: execute calls it after it checked
	// that the action is available and before the run is set to running,
	// the moment at which a human can disable the action. Nil in production.
	beforeStartRun func(runID string)

	// Tunables (tests shorten them). They are read by run and background
	// goroutines without locking, so change them only while none is active.
	LockPoll      time.Duration
	SweepInterval time.Duration
	ReloadPoll    time.Duration
	UnlockPauses  []time.Duration // waits between the attempts to release a run's locks
}

// New creates an engine. execs maps executor aliases to executors.
func New(cfg *config.Config, st *store.Store, execs map[string]executor.Executor, linter action.Linter, box *secretbox.Box, log *slog.Logger) *Engine {
	if log == nil {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	// Whatever stops the engine is a shutdown: work that hangs off e.ctx (dry
	// runs, probes) learns it from the cause and stops fast.
	ctx, cancel := context.WithCancelCause(context.Background())
	stop := func() { cancel(ErrShutdown) }
	e := &Engine{
		cfg: cfg, store: st, execs: execs, opts: cfg.ValidateOptions(linter), box: box, log: log,
		sem: make(chan struct{}, cfg.Limits.MaxParallelRuns), ctx: ctx, stop: stop,
		active: map[string]*activeWork{}, probes: newProbes(),
		docs:     docs.New(st, filepath.Join(cfg.Paths.Archive, "documents"), cfg.Documents.MaxBytes).WithImages(cfg.Documents.MaxImageBytes, cfg.Documents.MaxImages, cfg.Documents.ImportDir),
		LockPoll: 500 * time.Millisecond, SweepInterval: 30 * time.Second, ReloadPoll: 5 * time.Second,
		UnlockPauses: []time.Duration{100 * time.Millisecond, time.Second},
	}
	for alias, ex := range execs {
		if sr, ok := ex.(executor.SelfRestarter); ok && sr.CanRestartApprok() {
			info := e.opts.Executors[alias]
			info.CanRestartApprok = true
			e.opts.Executors[alias] = info
		}
		if d, ok := ex.(executor.Declarative); ok {
			info := e.opts.Executors[alias]
			info.Language, info.Plan = d.Language(), d.Plan
			if pu, ok := ex.(executor.ParamUser); ok {
				info.Params = pu.Params
			}
			if cu, ok := ex.(executor.ContainerUser); ok {
				info.TouchedContainers = cu.TouchedContainers
			}
			e.opts.Executors[alias] = info
		}
	}
	e.cat.Store(&Catalog{Actions: map[string]*action.Action{}})
	return e
}

// Plan describes what code does on an executor with a declarative language
// (executor.Declarative). It returns nil for script executors; code that
// no longer validates (the configuration changed) yields one explaining line.
func (e *Engine) Plan(alias, code string) []string {
	d, ok := e.execs[alias].(executor.Declarative)
	if !ok || code == "" {
		return nil
	}
	lines, err := d.Plan(code)
	if err != nil {
		return []string{"cannot describe: " + err.Error()}
	}
	return lines
}

// Store returns the underlying store.
func (e *Engine) Store() *store.Store { return e.store }

// Box returns the secret box used for sealed values.
func (e *Engine) Box() *secretbox.Box { return e.box }

// Config returns the configuration.
func (e *Engine) Config() *config.Config { return e.cfg }

// Catalog returns the current fixed actions.
func (e *Engine) Catalog() *Catalog { return e.cat.Load() }

// Reload loads and validates the action directory. Broken files are
// reported but never block the others.
func (e *Engine) Reload(ctx context.Context) (*Catalog, error) {
	if err := os.MkdirAll(e.cfg.Paths.Actions, 0o755); err != nil { //nolint:gosec // G301: mode kept so existing installations are unchanged; the directory holds action definitions only
		return nil, err
	}
	sig := dirSignature(e.cfg.Paths.Actions)
	loaded, err := action.LoadDir(e.cfg.Paths.Actions, e.opts)
	if err != nil {
		return nil, err
	}
	for _, l := range loaded {
		if l.Err == nil {
			l.Action.Source = action.SourceYAML
		}
	}
	e.catMu.Lock()
	e.yaml = loaded
	e.dirSig = sig
	e.catMu.Unlock()
	// The new load is stored and its signature is remembered, so the catalog
	// must be rebuilt now: a cancelled ctx would leave the old catalog in
	// place and the poll would not notice, the directory did not change.
	return e.rebuildCatalog(context.WithoutCancel(ctx))
}

// reloadIfChanged reloads the action directory when its signature differs
// from the one of the last load. The stored signature is only read and
// written under catMu.
func (e *Engine) reloadIfChanged(ctx context.Context) (bool, error) {
	sig := dirSignature(e.cfg.Paths.Actions)
	e.catMu.Lock()
	same := sig == e.dirSig
	e.catMu.Unlock()
	if same {
		return false, nil
	}
	_, err := e.Reload(ctx)
	return true, err
}

func dirSignature(dir string) string {
	h := sha256.New()
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil //nolint:nilerr // best-effort fingerprint: unreadable entries are skipped, the next poll retries
		}
		if fi, err := d.Info(); err == nil {
			fmt.Fprintf(h, "%s|%d|%d\n", p, fi.Size(), fi.ModTime().UnixNano())
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))
}

// dryRunInterruptedMsg is the result of a dry run that was running when
// approk stopped.
const dryRunInterruptedMsg = "dry run interrupted by a restart"

// Start recovers state after a restart and starts background jobs. ctx
// bounds the recovery and is the parent of the engine's lifetime: when it is
// cancelled, background jobs, dry runs and runs waiting for a slot or locks
// stop as on Shutdown (call Shutdown anyway to wait for them). Started runs
// are not cancelled by it; Shutdown stops them (see ErrShutdown).
func (e *Engine) Start(ctx context.Context) error {
	context.AfterFunc(ctx, e.stop)
	if _, err := e.Reload(ctx); err != nil {
		return err
	}
	if err := e.recoverRestarts(ctx); err != nil {
		return err
	}
	e.warnReviewers(ctx)
	e.warnApprovers(ctx)
	// The work directories of what was interrupted are kept as long as those of
	// a run that failed; the janitor removes them then.
	cleanup := time.Now().Add(e.cfg.Retention.Workdir.D())
	ids, err := e.store.MarkInterrupted(ctx, cleanup)
	if err != nil {
		return err
	}
	for _, id := range ids {
		e.audit(ctx, "system", "interrupted", id, "", "approk restarted while the run was active; locks kept until released")
		e.emit(Event{Name: EventRunFinished, RunID: id})
	}
	// Before the queued runs: those wait until each of these has its slot.
	if err := e.resumeRestarting(ctx); err != nil {
		return err
	}
	// Runs that were waiting for a dry run or for locks continue.
	open, err := e.store.ListRuns(ctx, store.RunFilter{States: []string{store.StateDryRun, store.StateQueued}, Limit: 1000})
	if err != nil {
		return err
	}
	for _, r := range open {
		if r.State == store.StateQueued {
			e.goExecute(r.ID)
			continue
		}
		// Before afterDryRun, which may start the run: its end sets its own time.
		e.logStoreErr("store work directory cleanup time", r.ID, e.store.SetWorkdirCleanup(ctx, r.ID, cleanup))
		e.logStoreErr("store dry run result", r.ID, e.store.SetDryRun(ctx, r.ID, "failed", dryRunInterruptedMsg))
		e.afterDryRun(ctx, r.ID)
	}
	// A dry run that a person started leaves its run in pending_approval. It
	// does not start again by itself, but the request can be decided again.
	if err := e.store.FailPendingDryRuns(ctx, dryRunInterruptedMsg, cleanup); err != nil {
		return err
	}
	e.staleApprovals(ctx, "")
	// A hold that ended while approk was down (or whose reviews were answered)
	// is released now, not at the first sweep.
	e.releaseHolds(ctx)
	if err := e.resumeAnswers(ctx); err != nil {
		return err
	}
	e.bg.Add(1)
	go e.background(e.ctx)
	e.started.Store(true)
	return nil
}

// Started reports whether Start finished and Shutdown has not begun.
func (e *Engine) Started() bool { return e.started.Load() }

// ErrShutdown is the cancellation cause of runs that are stopped because
// approk shuts down. Such a run is not cancelled and not reverted: it ends
// as interrupted and keeps its locks, like a run that was active when
// approk died, so that a person decides what happens next.
var ErrShutdown = executor.ErrShutdown

// Shutdown stops background jobs, dry runs and runs that wait for a slot
// or locks, and stops the runs that are executing: their scripts get the
// termination signal, and the runs are recorded as interrupted with their
// locks kept. It waits up to timeout for all of that together. A run that is
// still active afterwards is marked interrupted on the next start; a janitor
// that still hangs on a target is left behind, the next start repeats its work.
func (e *Engine) Shutdown(timeout time.Duration) {
	e.started.Store(false)
	e.stop()
	e.mu.Lock()
	e.closing = true
	for _, w := range e.active {
		w.cancel(ErrShutdown)
	}
	e.mu.Unlock()
	jobs, runs := waitChan(&e.bg), waitChan(&e.wg)
	over := time.After(timeout)
	for jobs != nil || runs != nil {
		select {
		case <-jobs:
			jobs = nil
		case <-runs:
			runs = nil
		case <-over:
			if jobs != nil {
				e.log.Warn("shutdown: background jobs still active (a cleanup may hang on a target), not waiting for them")
			}
			if runs != nil {
				e.log.Warn("shutdown: runs still active, they will be marked interrupted on the next start")
			}
			return
		}
	}
}

// waitChan returns a channel that is closed when wg is done.
func waitChan(wg *sync.WaitGroup) <-chan struct{} {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	return done
}

// workPhase says what a cancel can still do to active work.
type workPhase int

const (
	phaseCancellable workPhase = iota // waits or runs parts
	phaseReverting                    // a revert runs, it goes to its end
	phaseFinishing                    // the outcome is known and being stored
)

// activeWork is a run, a remaining revert or a dry run that a goroutine works
// on. It belongs to that goroutine: the entry of Engine.active for a run can
// be replaced by its successor (a dry run by the run, a halted run by its
// remaining revert) before the goroutine has returned, so its phase is
// changed here and never looked up by the ID.
type activeWork struct {
	runID  string
	dryRun bool
	cancel context.CancelCauseFunc
	phase  workPhase // guarded by Engine.mu
}

// register records w as the active work of its run. It fails with ErrConflict
// when the engine is shutting down, or when the run is still being worked on:
// the work must not start then. A dry run, and work that is only storing its
// outcome, give way to their successor.
func (e *Engine) register(w *activeWork) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping() {
		return errShuttingDown
	}
	if cur := e.active[w.runID]; cur != nil && !cur.dryRun && cur.phase != phaseFinishing {
		return fmt.Errorf("%w: the run is active already", ErrConflict)
	}
	e.active[w.runID] = w
	return nil
}

// unregister removes w, unless a successor has taken its place.
func (e *Engine) unregister(w *activeWork) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active[w.runID] == w {
		delete(e.active, w.runID)
	}
}

// setPhase moves w to a later phase.
func (e *Engine) setPhase(w *activeWork, p workPhase) {
	e.mu.Lock()
	defer e.mu.Unlock()
	w.phase = p
}

// errShuttingDown refuses work and cancels while approk is being stopped.
var errShuttingDown = fmt.Errorf("%w: approk is shutting down", ErrConflict)

// stopping reports whether approk is being stopped. The caller holds e.mu.
func (e *Engine) stopping() bool { return e.closing || e.ctx.Err() != nil }

// cancelledError is the cancellation cause of work that Cancel stopped.
type cancelledError struct{ by string }

func (c *cancelledError) Error() string { return "cancelled by " + c.by }
func (c *cancelledError) Unwrap() error { return context.Canceled }

// requestCancel cancels the active work of a run for actor. It reports false
// when there is none, and an error when the work cannot be cancelled. The
// check and the cancel are one step under e.mu, and stopCause reads under it
// too: a cancel that was accepted is always seen by the work, also when a
// shutdown begins right after it.
func (e *Engine) requestCancel(runID, actor string) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping() {
		return false, errShuttingDown
	}
	w := e.active[runID]
	if w == nil || w.dryRun { // a dry run that is about to return is not the run
		return false, nil
	}
	switch w.phase {
	case phaseReverting:
		return false, fmt.Errorf("%w: the revert runs to its end and cannot be cancelled", ErrConflict)
	case phaseFinishing:
		return false, fmt.Errorf("%w: the run is already finishing", ErrConflict)
	}
	w.cancel(&cancelledError{by: actor})
	return true, nil
}

// RevertWaits reports whether the remaining revert of a run still waits for its
// slot or its locks. A run in reverting can only be cancelled then (see
// requestCancel); without active work it is false.
func (e *Engine) RevertWaits(runID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	w := e.active[runID]
	return w != nil && !w.dryRun && w.phase == phaseCancellable
}

// stopCause says why work that waits must not go on: the cause of its cancel,
// ErrShutdown when approk is being stopped, or nil. A cancel wins over a
// shutdown that came after it. ctx is the context of the work.
func (e *Engine) stopCause(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopCauseLocked(ctx)
}

func (e *Engine) stopCauseLocked(ctx context.Context) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if e.stopping() {
		return ErrShutdown
	}
	return nil
}

// beginRevert moves a remaining revert to phaseReverting, from which it can
// no longer be cancelled. When it was stopped before, it stays as it is and
// the cause is returned: no script may start.
func (e *Engine) beginRevert(ctx context.Context, w *activeWork) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.stopCauseLocked(ctx); err != nil {
		return err
	}
	w.phase = phaseReverting
	return nil
}

// leave is for work that returns without having ended its run: from here on
// it accepts no cancel, and the caller gets the cancel that was accepted
// before (nil if none), which it has to carry out.
func (e *Engine) leave(ctx context.Context, w *activeWork) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	w.phase = phaseFinishing
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, ErrShutdown) {
		return cause
	}
	return nil
}

// errWaitedTooLong ends the wait for a slot when its time is over.
var errWaitedTooLong = errors.New("waited too long for a slot")

// slot is the claim of a goroutine on one of the limits.max_parallel_runs
// slots. It belongs to that goroutine.
type slot struct {
	e        *Engine
	notAfter time.Time // a wait ends then with errWaitedTooLong; zero: never
	resuming bool      // counted in Engine.resuming until it leaves that queue
	held     bool
}

// take waits until fewer than limits.max_parallel_runs runs are active and,
// unless it is for a run that continues after a restart, until all of those
// have their slot. The error is the one of stopCause or errWaitedTooLong, in
// this order and also when a slot was free: select picks any of the channels
// that are ready.
func (s *slot) take(ctx context.Context) error {
	e := s.e
	var late <-chan time.Time
	if !s.notAfter.IsZero() {
		t := time.NewTimer(time.Until(s.notAfter))
		defer t.Stop()
		late = t.C
	}
	sem := e.sem
	var resumed <-chan struct{}
	if !s.resuming {
		if resumed = e.resumedRuns(); resumed != nil {
			sem = nil
		}
	}
	for waiting := true; waiting && !s.held; {
		select {
		case <-resumed:
			resumed, sem = nil, e.sem
		case sem <- struct{}{}:
			s.held = true
		case <-late:
			waiting = false
		case <-ctx.Done():
			waiting = false
		case <-e.ctx.Done():
			waiting = false
		}
	}
	err := e.stopCause(ctx)
	if err == nil && !s.notAfter.IsZero() && !time.Now().Before(s.notAfter) {
		err = errWaitedTooLong
	}
	if err != nil {
		s.free()
		return err
	}
	s.leaveQueue()
	return nil
}

// free gives the slot back, if it is held.
func (s *slot) free() {
	if s.held {
		s.held = false
		<-s.e.sem
	}
}

// queueResuming announces n runs that continue after a restart. Until each of
// them has left the queue (slot.leaveQueue) no other run gets a slot: they
// hold locks, and limits.restart_wait runs for them.
func (e *Engine) queueResuming(n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if n > 0 {
		e.resuming, e.resumed = n, make(chan struct{})
	}
}

// resumedRuns is closed when no run that continues after a restart waits for
// its slot any more. It is nil when that is so already.
func (e *Engine) resumedRuns() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.resumed
}

// leaveQueue lets the other runs go on without waiting for this one: it has
// its slot, or it does not need one. Only the first call counts.
func (s *slot) leaveQueue() {
	if !s.resuming {
		return
	}
	s.resuming = false
	e := s.e
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.resuming--; e.resuming == 0 {
		close(e.resumed)
		e.resumed = nil
	}
}

// errRunEnded is the cancellation cause of a dry run whose run was
// cancelled, denied, expired or stale while the dry run was still running.
var errRunEnded = errors.New("the run ended during its dry run")

// stopDryRun stops the script of a dry run that is running for runID, if
// there is one. It is called after the run was ended in the store: only a
// run in pending_approval or dry_run has a dry run, and such a run is not
// executing.
func (e *Engine) stopDryRun(runID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if w := e.active[runID]; w != nil && w.dryRun {
		w.cancel(errRunEnded)
	}
}

// shuttingDown reports whether ctx was cancelled because of Shutdown.
func shuttingDown(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrShutdown)
}

// Wait blocks until no run or dry run is active (used by tests and CLI).
func (e *Engine) Wait() { e.wg.Wait() }

// background runs the periodic jobs until ctx, the engine's lifetime
// context, is cancelled. The jobs use ctx too: a shutdown may abort them,
// they are idempotent and the next start repeats them. The janitor asks
// targets, which may not answer, so it runs beside the loop, one at a time.
func (e *Engine) background(ctx context.Context) {
	defer e.bg.Done()
	sweep := time.NewTicker(e.SweepInterval)
	reload := time.NewTicker(e.ReloadPoll)
	defer sweep.Stop()
	defer reload.Stop()
	lastJanitor := time.Time{} // when it ended
	cleaning, cleaned := false, make(chan struct{}, 1)
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			e.ExpireApprovals(ctx)
			e.finishAnswers() // what a timer missed, for example after the clock was set back
			e.ExpireDecisions(ctx)
			e.releaseHolds(ctx)
			if !cleaning && time.Since(lastJanitor) > time.Hour {
				cleaning = true
				e.bg.Go(func() {
					e.Janitor(ctx)
					cleaned <- struct{}{}
				})
			}
		case <-cleaned:
			cleaning, lastJanitor = false, time.Now()
		case <-reload.C:
			switch changed, err := e.reloadIfChanged(ctx); {
			case err != nil:
				e.log.Error("reload failed", "error", err)
			case changed:
				e.log.Info("actions reloaded")
			}
		}
	}
}

// Event names passed to listeners (used for callbacks).
const (
	EventApprovalRequested = "approval_requested"
	EventApproved          = "approved"
	EventDenied            = "denied"
	EventExpired           = "expired"
	EventRunFinished       = "run_finished"
	// EventApprovalVoted: one user approved and more approvals are needed
	// (approvals.min_approvals). For local listeners (push) only; it is not
	// sent as a callback, the callback event is approved.
	EventApprovalVoted = "approval_voted"
	// EventApprovalHeld: an approval that asked for reviews is held back from
	// the approvers (review.hold_until_answered). For local listeners (metrics)
	// only: nobody is told about the approval yet, so push and callbacks send
	// nothing. The announcement is EventApprovalRequested with Released set,
	// when the hold ends.
	EventApprovalHeld = "approval_held"
	// EventReviewRequested asks a client for a review of a run. The callback
	// goes to the reviewer client, not to the client that requested the run.
	EventReviewRequested = "review_requested"
	// EventDecisionRequested and EventDecisionCancelled (the client that asked
	// withdrew it) are for local listeners (push) only; they are not sent as
	// a callback. The other two go to the client that asked.
	EventDecisionRequested = "decision_requested"
	EventDecisionAnswered  = "decision_answered"
	EventDecisionExpired   = "decision_expired"
	EventDecisionCancelled = "decision_cancelled"
	// EventSubmissionRequested is for local listeners (push) only; it is
	// not sent as a callback.
	EventSubmissionRequested = "action_submission_requested"
	EventSubmissionApproved  = "action_submission_approved"
	EventSubmissionDenied    = "action_submission_denied"
	EventSubmissionExpired   = "action_submission_expired"
	// EventSubmissionVoted is EventApprovalVoted for a storage review.
	EventSubmissionVoted = "action_submission_voted"
)

// Event tells listeners that a run or a storage review changed.
type Event struct {
	Name         string
	RunID        string
	SubmissionID string
	ReviewID     string // review_requested
	DecisionID   string // decision_requested, decision_answered, decision_expired, decision_cancelled
	// Review is the result of the reviews for an approval_requested that was
	// held until they were answered (review.hold_until_answered): HoldOK,
	// HoldFailed or HoldTimeout. Empty when the approval was not held or
	// had no valid review. Local listeners (push) use it; callbacks do not
	// carry it.
	Review string
	// Released marks an approval_requested that ends a hold: the approval
	// was counted when it was held (EventApprovalHeld).
	Released bool
	// Except lists IDs of users who must not be notified about the event
	// (approval_voted: the voter and the requester).
	Except []string
}

// OnEvent registers a listener. Register before Start to see events from
// the restart recovery. Listeners must not block; they are called
// synchronously from the engine.
func (e *Engine) OnEvent(f func(Event)) {
	e.lmu.Lock()
	defer e.lmu.Unlock()
	e.listen = append(e.listen, f)
}

func (e *Engine) emit(ev Event) {
	e.lmu.RLock()
	defer e.lmu.RUnlock()
	for _, f := range e.listen {
		f(ev)
	}
}

// logStoreErr logs a failed store write that the caller cannot undo, so it
// does not vanish without a trace.
func (e *Engine) logStoreErr(op, runID string, err error) {
	if err != nil {
		e.log.Error(op+" failed", "run", runID, "error", err)
	}
}

// releaseRunLocks frees the locks of a run that ends without a new state of
// its own (finishRun releases them together with the state). Locks that are
// marked as kept stay, and so do those of the targets in keep. A failure (e.g. a
// busy database) is retried; locks that stay held are logged and audited,
// so an operator can release them by hand instead of later runs on the same
// targets timing out without a visible cause.
func (e *Engine) releaseRunLocks(ctx context.Context, runID, actionID string, keep ...string) {
	var err error
	for i := 0; ; i++ {
		if err = e.store.Unlock(ctx, runID, keep...); err == nil {
			return
		}
		if i == len(e.UnlockPauses) {
			break
		}
		e.log.Warn("release locks failed, retrying", "run", runID, "error", err)
		e.pause(e.UnlockPauses[i])
	}
	e.locksStillHeld(ctx, runID, actionID, err)
}

// Parts of the message of a remaining revert, which haltedBefore takes apart
// again: the start of one that ran something, and what precedes the message
// from before it.
const (
	remainingDetail  = "remaining revert: "
	haltedBeforeMark = " (halted before: "
)

// runEnd describes the work whose end finishRun records.
type runEnd struct {
	work *activeWork
	run  *store.Run
	from []string // the states the run can be in
	// remaining is set for a remaining revert, earlier is then what its
	// message keeps of the one from when the run halted (haltedBefore).
	remaining bool
	earlier   string
	rc        *runCtx // nil when no script of the run can have run
}

// keptNote is what the final message msg has to add about locks that the run
// keeps because a command may still run on their targets.
func (e *Engine) keptNote(ctx context.Context, end runEnd, msg string) string {
	if end.rc != nil && len(end.rc.mayRunIn) > 0 {
		return "; " + mayRunNote(end.rc.mayRunIn)
	}
	// The command can be from before a restart of approk or, for a remaining
	// revert, from before the run halted.
	kept, err := e.store.HasKeptLocks(ctx, end.run.ID)
	e.logStoreErr("look for kept locks", end.run.ID, err)
	if !kept || strings.Contains(msg+end.earlier, locksKept) {
		return ""
	}
	return "; an earlier command may still run; " + locksKept
}

// finishRun ends a run: it stores the final state and releases the locks
// (not those of an interrupted run, nor those that are kept because a command
// may still run on their target), and only when that is done it writes the
// audit entries and run.json and tells the listeners. It is the one place
// where a run that was worked on ends, except for abandonRestart.
func (e *Engine) finishRun(bk context.Context, end runEnd, state, msg string) {
	e.setPhase(end.work, phaseFinishing)
	r, detail := end.run, ""
	msg += e.keptNote(bk, end, msg)
	var keep []string
	if end.rc != nil {
		keep = end.rc.unmarked
	}
	if end.remaining {
		detail = remainingDetail
		if end.earlier != "" {
			msg += haltedBeforeMark + end.earlier + ")"
		}
		e.logStoreErr("store work directory cleanup time", r.ID, e.store.SetWorkdirCleanup(bk, r.ID, time.Now().Add(e.cfg.Retention.Workdir.D())))
	}
	ok, err := e.storeEnd(bk, r, end.from, state, msg, keep...)
	if err != nil {
		return // logged; the next start marks the run interrupted
	}
	if ok {
		e.audit(bk, "system", "run_finished", r.ID, r.ActionID, detail+state+": "+msg)
		if r.RevertOf != "" && !end.remaining { // the original run's history shows how its revert ended
			e.audit(bk, "system", "revert_finished", r.RevertOf, r.ActionID, "revert run "+r.ID+": "+state)
		}
	}
	e.writeRunJSON(bk, r.ID)
	if ok {
		e.emit(Event{Name: EventRunFinished, RunID: r.ID})
	}
}

// storeEnd stores the final state of a run together with the release of its
// locks; an interrupted run keeps them, because it is unclear whether its
// processes on the target are gone, and every run keeps those that are marked as
// kept and those of the targets in keep, which it marks. A failure is retried. It reports whether
// it changed the state (false without an error: someone else ended the run),
// and returns an error, which it has logged, when the state is not stored.
func (e *Engine) storeEnd(ctx context.Context, r *store.Run, from []string, state, msg string, keep ...string) (bool, error) {
	write := func() (bool, error) { return e.store.FinishRun(ctx, r.ID, from, state, msg, keep...) }
	if state == store.StateInterrupted {
		write = func() (bool, error) { return e.store.SetRunState(ctx, r.ID, from, state, msg) }
	}
	var ok bool
	var err error
	for i := 0; ; i++ {
		if ok, err = write(); err == nil {
			if !ok && state != store.StateInterrupted {
				e.releaseRunLocks(ctx, r.ID, r.ActionID, keep...)
			}
			return ok, nil
		}
		if i == len(e.UnlockPauses) {
			break
		}
		e.log.Warn("store final state and release locks failed, retrying", "run", r.ID, "error", err)
		e.pause(e.UnlockPauses[i])
	}
	// Perhaps only the locks cannot be released: the state alone is worth
	// more than none.
	ok, serr := e.store.SetRunState(ctx, r.ID, from, state, msg)
	if serr != nil {
		e.log.Error("store final state failed, the run keeps its state and its locks until the next start", "run", r.ID, "state", state, "error", serr)
		return false, serr
	}
	if state != store.StateInterrupted {
		// All locks are still there. Those to keep need their mark all the same:
		// a remaining revert would release them otherwise.
		e.logStoreErr("mark locks as kept", r.ID, e.store.KeepLocks(ctx, r.ID, keep))
		e.locksStillHeld(ctx, r.ID, r.ActionID, err)
	}
	return ok, nil
}

// pause waits for d, but not when approk is shutting down.
func (e *Engine) pause(d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-e.ctx.Done():
	}
}

// locksStillHeld reports locks that could not be released.
func (e *Engine) locksStillHeld(ctx context.Context, runID, actionID string, err error) {
	e.log.Error("release locks failed, locks still held until released by hand", "run", runID, "error", err)
	e.audit(ctx, "system", "locks_release_failed", runID, actionID, err.Error())
}

// audit records an audit entry. The write is detached from ctx: callers
// audit a change that is already made (or an attempt that was refused), and
// a client that goes away or a shutdown must not drop that entry.
func (e *Engine) audit(ctx context.Context, actor, event, runID, actionID, details string) {
	if err := e.store.Audit(context.WithoutCancel(ctx), actor, event, runID, actionID, details); err != nil {
		e.log.Error("audit write failed", "error", err)
	}
}

// ---- requests ----

// Created is the result of a request.
type Created struct {
	Run      *store.Run
	Warnings []string
	Deduped  bool
}

// RequestFixed requests a run of a fixed action.
func (e *Engine) RequestFixed(ctx context.Context, req Requester, actionID string, raw map[string]any, reason, ticket string, dryRun bool) (*Created, error) {
	ticket, err := e.checkRequestText(ctx, req, actionID, reason, ticket)
	if err != nil {
		return nil, err
	}
	return e.requestFixed(ctx, req, actionID, raw, reason, ticket, dryRun, false)
}

// requestFixed is RequestFixed; with mustWait the request is refused instead
// of started when the action needs no approval (see create).
func (e *Engine) requestFixed(ctx context.Context, req Requester, actionID string, raw map[string]any, reason, ticket string, dryRun, mustWait bool) (*Created, error) {
	c := e.Catalog()
	a, ok := c.Actions[actionID]
	if !ok {
		return nil, ErrNotFound
	}
	if a.Approval == action.ApprovalDisabled {
		return nil, fmt.Errorf("%w: action %s is disabled", ErrForbidden, a.ID)
	}
	if a.Source == action.SourceSaved {
		if info := c.Saved[a.ID]; info == nil || info.State != store.SavedActive {
			return nil, fmt.Errorf("%w: action %s is disabled", ErrForbidden, a.ID)
		}
		if err := e.checkSavedPin(ctx, a.ID, a.VersionNo, action.CodeHash(a), a.Version, true); err != nil {
			e.audit(ctx, req.Actor, pinEvent(err), "", a.ID, err.Error())
			return nil, fmt.Errorf("%w: %w", ErrConflict, err)
		}
	}
	params, err := action.ResolveParams(a.Params, raw)
	if err != nil {
		e.audit(ctx, req.Actor, "validation_failed", "", a.ID, err.Error())
		return nil, err
	}
	return e.create(ctx, req, a, params, reason, ticket, nil, dryRun, mustWait)
}

// checkRequestText refuses a reason or ticket with an invisible character
// (see action.IsHiddenControl): the approver reads both as text and the
// requester chooses them. It returns the ticket as it is stored
// (ticket.Normalize). It runs where a client or a person hands in a
// request (RequestFixed, SubmitAdhoc, RequestRevert), not in create: the
// reason and the ticket of a run that is requested again or reverted come
// from an older run and stay as they are, and the pages show such a character
// made visible.
func (e *Engine) checkRequestText(ctx context.Context, req Requester, actionID, reason, rawTicket string) (string, error) {
	for _, f := range []struct{ label, text string }{{"reason", reason}, {"ticket", rawTicket}} {
		if err := action.CheckVisible(f.label, f.text); err != nil {
			e.audit(ctx, req.Actor, "validation_failed", "", actionID, err.Error())
			return "", &action.ValidationError{Problems: []string{err.Error()}}
		}
	}
	return ticket.Normalize(rawTicket), nil
}

// SubmitAdhoc validates and records an ad-hoc submission.
func (e *Engine) SubmitAdhoc(ctx context.Context, req Requester, sub *action.Submission) (*Created, error) {
	stored, err := e.checkRequestText(ctx, req, "adhoc", sub.Reason, sub.Ticket)
	if err != nil {
		return nil, err
	}
	ttl, err := ParseApprovalTTL(sub.ApprovalTTL)
	if err != nil {
		return nil, err
	}
	req.ApprovalTTL = ttl
	req.DocumentID = sub.DocumentID
	id := "adhoc-" + ulid.New()
	a := sub.ToAction(id)
	res, err := action.Validate(a, e.opts)
	if err != nil {
		e.audit(ctx, req.Actor, "validation_failed", "", "adhoc", err.Error())
		return nil, err
	}
	raw := map[string]any{}
	for k, v := range sub.Params {
		raw[k] = v
	}
	params, err := action.ResolveParams(a.Params, raw)
	if err != nil {
		return nil, err
	}
	// Ad-hoc code never runs before a human has seen it: no automatic dry run.
	return e.create(ctx, req, a, params, sub.Reason, stored, res, false, false)
}

func paramsHash(p map[string]string) string {
	b, _ := json.Marshal(p)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (e *Engine) resolveTargets(a *action.Action, params map[string]string) (map[string][]string, []string, error) {
	byPart := map[string][]string{}
	set := map[string]bool{}
	for _, p := range a.Parts {
		ts, err := action.ResolveTargets(p.Targets, params, a.Env)
		if err != nil {
			return nil, nil, &action.ValidationError{Problems: []string{err.Error()}}
		}
		byPart[p.ID] = ts
		for _, t := range ts {
			set[t] = true
		}
	}
	all := make([]string, 0, len(set))
	for t := range set {
		all = append(all, t)
	}
	sort.Strings(all)
	return byPart, all, nil
}

// createGuard is what create has to check before it records a run: the
// store's guard and, for each of its limits, the refusal to answer with.
type createGuard struct {
	store.CreateGuard
	refusals []func(n int) (detail string, err error)
}

// addLimit appends a limit with its refusal.
func (g *createGuard) addLimit(l store.Limit, refuse func(n int) (string, error)) {
	g.Limits = append(g.Limits, l)
	g.refusals = append(g.refusals, refuse)
}

// newCreateGuard collects the conditions of a request: the dedup match (nil
// for none), the rate limit and the cooldown of a fixed action (each for the
// client, then for all clients) and the open approvals of the client. The
// order is the order of the checks.
func (e *Engine) newCreateGuard(req Requester, a *action.Action, dedup *store.DedupMatch, needsApproval bool) *createGuard {
	g := &createGuard{}
	g.Dedup = dedup
	clients := []string{req.ClientID, ""}
	if req.ClientID == "" {
		clients = clients[1:]
	}
	if a.Kind == action.KindFixed {
		if rl := a.RateLimit; rl != nil {
			for _, client := range clients {
				g.addLimit(store.Limit{Kind: store.LimitRuns, ActionID: a.ID, ClientID: client, Within: rl.Per.D(), Max: rl.Max},
					func(int) (string, error) {
						err := fmt.Errorf("%w: at most %d runs per %s", ErrRateLimited, rl.Max, rl.Per)
						return err.Error(), err
					})
			}
		}
		if a.Cooldown > 0 {
			for _, client := range clients {
				g.addLimit(store.Limit{Kind: store.LimitRuns, ActionID: a.ID, ClientID: client, Within: a.Cooldown.D(), Max: 1},
					func(int) (string, error) {
						err := fmt.Errorf("%w: cooldown of %s", ErrRateLimited, a.Cooldown)
						return err.Error(), err
					})
			}
		}
	}
	if needsApproval && req.ClientID != "" {
		g.addLimit(store.Limit{Kind: store.LimitOpen, ClientID: req.ClientID, Max: e.cfg.Limits.MaxPendingPerClient},
			func(n int) (string, error) {
				return "too many open approvals", fmt.Errorf("%w: too many open approvals (%d)", ErrRateLimited, n)
			})
	}
	return g
}

// refused turns what the store reported for the guard (a duplicate, an open
// ad-hoc run of the client with the same title, a limit that is reached, or
// another error) into the answer of create. A title conflict is a conflict
// (ErrConflict) that names the open run; it and a limit that is reached are
// audited.
func (e *Engine) refused(ctx context.Context, req Requester, a *action.Action, g *createGuard, err error) (*Created, error) {
	var dup *store.DuplicateError
	var tc *store.TitleConflictError
	var lim *store.LimitError
	switch {
	case errors.As(err, &dup):
		full, err := e.store.GetRun(ctx, dup.RunID)
		if err != nil {
			return nil, err
		}
		return &Created{Run: full, Warnings: full.Warnings, Deduped: true}, nil
	case errors.As(err, &tc):
		title := clipTitle(tc.Title)
		e.audit(ctx, req.Actor, "duplicate_title_refused", "", a.ID, fmt.Sprintf("open run %s (%s), title %q", tc.RunID, tc.State, title))
		return nil, fmt.Errorf("%w: an open run %s of this client already has the title %q (%s); cancel it first (approk_cancel_run) or use another title",
			ErrConflict, tc.RunID, title, tc.State)
	case errors.As(err, &lim) && lim.Index < len(g.refusals):
		detail, refusal := g.refusals[lim.Index](lim.Count)
		e.audit(ctx, req.Actor, "rate_limited", "", a.ID, detail)
		return nil, refusal
	}
	return nil, err
}

// maxTitleInMessage is the length (in characters) at which a title is cut in
// an error message and an audit entry.
const maxTitleInMessage = 128

// clipTitle cuts a title to maxTitleInMessage characters (not bytes, so no
// character is split) and marks the cut with an ellipsis.
func clipTitle(s string) string {
	if r := []rune(s); len(r) > maxTitleInMessage {
		return string(r[:maxTitleInMessage]) + "…"
	}
	return s
}

// maxTicket is the longest ticket of a decision, in bytes.
const maxTicket = maxRunText

// maxRunText is the longest reason or ticket of a run, in characters.
const maxRunText = 2000

// createOption changes the run that create is about to record.
type createOption func(*store.Run)

// create records a new run. With mustWait it refuses an action that needs no
// approval, because the caller promised a human decides before anything
// runs; the check uses the same action that is recorded, so a configuration
// reload cannot slip in between.
func (e *Engine) create(ctx context.Context, req Requester, a *action.Action, params map[string]string, reason, ticket string, res *action.Result, dryRun, mustWait bool, opts ...createOption) (*Created, error) {
	noApproval := e.Catalog().NoApproval(a, time.Now())
	if mustWait && noApproval {
		return nil, fmt.Errorf("%w: action %s needs no approval any more; run it from the action page", ErrConflict, a.ID)
	}
	if res == nil {
		res = &action.Result{}
		// Fixed actions were validated on load; collect their warnings again.
		for _, l := range e.Catalog().Loaded {
			if l.Action == a && l.Result != nil {
				res = l.Result
			}
		}
	}
	if utf8.RuneCountInString(reason) > maxRunText || utf8.RuneCountInString(ticket) > maxRunText {
		return nil, &action.ValidationError{Problems: []string{"reason and ticket are limited to 2000 characters"}}
	}
	ttl, err := e.approvalTTL(req)
	if err != nil {
		return nil, err
	}
	if req.DocumentID != "" {
		// A client attaches its own documents only. The message is the same
		// for a document that does not exist and one of another client, so
		// the answer does not tell a client which ids exist.
		doc, err := e.store.DocumentByID(ctx, req.DocumentID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && req.ClientID != "" && doc.ClientID != req.ClientID) {
			return nil, &action.ValidationError{Problems: []string{fmt.Sprintf("document_id %q: there is no such document of yours (share it first)", req.DocumentID)}}
		} else if err != nil {
			return nil, err
		}
	}
	secret := a.SecretParams()
	codeHash := action.CodeHash(a)
	ph := paramsHash(params)

	dedupKey := a.ID
	if a.Kind == action.KindAdhoc {
		dedupKey = ""
	}
	needsApproval := !noApproval
	// A revert run is never deduplicated by what it contains (two runs of
	// one action have the same revert code): the store allows one open revert
	// per reverted run instead.
	var dedup *store.DedupMatch
	if a.Kind != action.KindRevert {
		// The same request with another document is another request: the
		// approver must see the document that this one names.
		dedup = &store.DedupMatch{ActionID: dedupKey, ClientID: req.ClientID, UserID: req.UserID, ParamsHash: ph, CodeHash: codeHash, DocumentID: req.DocumentID}
	}
	// The guard is checked twice. Here, to refuse (or answer with the open
	// run) before the checks of the calls, which can take seconds, and the
	// archive. And when the run is recorded, in the same transaction as the
	// insert: only that one holds against requests at the same moment, which
	// all pass this check before any of them has recorded its run.
	guard := e.newCreateGuard(req, a, dedup, needsApproval)
	// A client has one open ad-hoc request per title. Requests of users (the
	// web interface: run again, templates) and every other kind are not held
	// to it.
	if a.Kind == action.KindAdhoc && req.ClientID != "" {
		guard.SameTitle = &store.TitleMatch{ClientID: req.ClientID, Title: a.Title}
	}
	if err := e.store.CheckGuard(ctx, &guard.CreateGuard); err != nil {
		return e.refused(ctx, req, a, guard, err)
	}
	targets, _, err := e.resolveTargets(a, params)
	if err != nil {
		return nil, err
	}
	callWarnings, err := e.checkCalls(ctx, a, params)
	if err != nil {
		e.audit(ctx, req.Actor, "validation_failed", "", a.ID, err.Error())
		return nil, &action.ValidationError{Problems: []string{err.Error()}}
	}
	warnings := append(slices.Clone(res.Warnings), callWarnings...)
	if dryRun && a.Kind == action.KindFixed && !a.AnyDryRun() {
		warnings = append(warnings, action.WarnNoDryRun)
	}

	sealed := ""
	secretVals := map[string]string{}
	for k := range secret {
		if v, ok := params[k]; ok {
			secretVals[k] = v
		}
	}
	if len(secretVals) > 0 {
		b, _ := json.Marshal(secretVals)
		if sealed, err = e.box.Seal(b); err != nil {
			return nil, fmt.Errorf("secret parameters need APPROK_SECRET_KEY: %w", err)
		}
	}

	runID := ulid.New()
	created := time.Now()
	dir := e.archiveDir(runID, created)
	if err := writeArchive(dir, a); err != nil {
		return nil, fmt.Errorf("archive: %w", err)
	}
	r := &store.Run{
		ID: runID, ActionID: a.ID, Kind: a.Kind, ActionVersion: a.Version, Title: a.Title,
		Category: string(a.Category()), ClientID: req.ClientID, UserID: req.UserID,
		Params: action.MaskParams(params, secret), ParamsSealed: sealed, ParamsHash: ph,
		Reason: reason, Ticket: ticket, CodeHash: codeHash, ArchivePath: dir, Warnings: warnings, DocumentID: req.DocumentID,
	}
	if a.Kind == action.KindFixed && a.Display != nil {
		client := ""
		if req.ClientID != "" {
			client = strings.TrimPrefix(req.Actor, "client:")
		}
		r.Title, r.Display = a.Display.Resolve(a, params, client, req.Actor)
	}
	hasBackup := false
	for i, p := range a.Parts {
		r.Parts = append(r.Parts, &store.RunPart{Idx: i, PartID: p.ID, Category: string(p.Category), Executor: p.Executor, State: "pending",
			Isolation: e.isolationOf(p.Executor)})
		hasBackup = hasBackup || (p.Category == action.Irreversible && p.Backup != nil)
	}
	for _, o := range opts {
		o(r)
	}
	autoDryRun := dryRun && a.Kind == action.KindFixed && a.AnyDryRun()
	var ap *store.Approval
	switch {
	case needsApproval:
		r.State = store.StatePendingApproval
		ap = &store.Approval{ID: ulid.New(), State: "pending", BackupEnabled: hasBackup, ExpiresAt: created.Add(ttl)}
		if hold := e.holdFor(a, ttl); hold > 0 {
			// Until create has asked all reviews (ReviewsAskedAt), no sweep
			// or answer may decide that they are all answered.
			ap.HoldUntil = created.Add(hold)
		}
	default:
		r.State = store.StateQueued
		r.BackupEnabled = hasBackup
		r.BindingHash = action.BindingHash(codeHash, a, params, targets, e.isolation(a), action.Decision{BackupEnabled: hasBackup})
	}
	if autoDryRun {
		r.State = store.StateDryRun
		r.DryRunState = "running"
	}
	if err := e.store.CreateRunGuarded(ctx, r, ap, &guard.CreateGuard); err != nil {
		os.RemoveAll(dir)
		return e.refused(ctx, req, a, guard, err)
	}
	details := fmt.Sprintf("kind=%s category=%s state=%s", a.Kind, r.Category, r.State)
	if r.Display != nil && r.Display.RequestedBy != "" {
		details += " requested_by=" + r.Display.RequestedBy
	}
	e.audit(ctx, req.Actor, "requested", runID, a.ID, details)
	for _, p := range res.PathHits {
		e.audit(ctx, req.Actor, "warn_path", runID, a.ID, "mentions protected path "+p)
	}
	if ap != nil {
		e.audit(ctx, "system", "approval_requested", runID, a.ID, "expires "+ap.ExpiresAt.UTC().Format(time.RFC3339))
		if ap.Held() {
			// Visible to the approvers (inbox, push, callback) only when the
			// asked reviews are answered or the hold has timed out.
			e.audit(ctx, "system", "approval_held", runID, a.ID, "until "+ap.HoldUntil.UTC().Format(time.RFC3339)+": waits for the asked reviews")
			e.emit(Event{Name: EventApprovalHeld, RunID: runID})
			e.settleHold(ctx, ap.ID, e.requestPolicyReviews(ctx, r, a))
		} else {
			e.emit(Event{Name: EventApprovalRequested, RunID: runID})
			e.requestPolicyReviews(ctx, r, a)
		}
	} else {
		detail := "approval: none, category " + r.Category
		if !a.ApprovalUntil.IsZero() {
			detail += ", until " + a.ApprovalUntil.UTC().Format(time.RFC3339)
		}
		e.audit(ctx, "system", "run_without_approval", runID, a.ID, detail)
	}
	e.writeRunJSON(ctx, runID)
	switch r.State {
	case store.StateDryRun:
		e.goDryRun(runID, true)
	case store.StateQueued:
		e.goExecute(runID)
	}
	full, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	return &Created{Run: full, Warnings: warnings}, nil
}

// callCheckTimeout bounds the checks of executor.CallChecker per request.
const callCheckTimeout = 10 * time.Second

// checkCalls lets executors that implement executor.CallChecker check the
// scripts of each part against their target (mcp: tools and input
// schemas) with the request's parameters. A failed check refuses the
// request; a check that could not run is returned as a warning. Secret
// parameter values are masked in both.
func (e *Engine) checkCalls(ctx context.Context, a *action.Action, params map[string]string) ([]string, error) {
	env := map[string]string{}
	var secrets []string
	for k, v := range params {
		env[action.ParamEnvName(k)] = v
	}
	for k := range a.SecretParams() {
		if v := params[k]; v != "" {
			secrets = append(secrets, v)
		}
	}
	masker := newMasker(secrets)
	mask := func(s string) string {
		if masker != nil {
			return masker.Replace(s)
		}
		return s
	}
	// The check is part of the request: a client that goes away cancels it.
	ctx, cancel := context.WithTimeout(ctx, callCheckTimeout)
	defer cancel()
	var warnings []string
	for _, p := range a.Parts {
		cc, ok := e.execs[p.Executor].(executor.CallChecker)
		if !ok {
			continue
		}
		scripts := p.Scripts()
		if len(scripts) == 0 {
			continue
		}
		// One check per part: the scripts together are code of the same language.
		w, err := cc.CheckCalls(ctx, strings.Join(scripts, "\n"), env)
		if err != nil {
			return nil, fmt.Errorf("part %s: %s", p.ID, mask(err.Error()))
		}
		if w != "" && !slices.Contains(warnings, mask(w)) {
			warnings = append(warnings, mask(w))
		}
	}
	return warnings, nil
}

// runParams returns the real parameter values of a run (secrets unsealed).
func (e *Engine) runParams(r *store.Run) (map[string]string, error) {
	out := map[string]string{}
	maps.Copy(out, r.Params)
	if r.ParamsSealed != "" {
		b, err := e.box.Open(r.ParamsSealed)
		if err != nil {
			return nil, fmt.Errorf("secret parameters: %w", err)
		}
		var sv map[string]string
		if err := json.Unmarshal(b, &sv); err != nil {
			return nil, err
		}
		maps.Copy(out, sv)
	}
	return out, nil
}

// ---- approvals ----

// ApprovalInput is a human decision.
type ApprovalInput struct {
	Categories    map[string]action.Category
	BackupEnabled bool
	DoubleConfirm bool
	// ConfirmFailedReview confirms that the approver has read the failed
	// reviews of the run and approves anyway. Without it, Approve refuses
	// while a valid review of the run failed.
	ConfirmFailedReview bool
	// Comment is the optional text of the approver (up to MaxCommentLength
	// characters). The requester sees it in the approval, like a denial reason.
	Comment string
}

// Decide computes the effective categories and the binding hash for an
// approval input without storing anything (also used for previews).
func (e *Engine) Decide(r *store.Run, a *action.Action, in ApprovalInput) (action.Decision, string, []string, error) {
	var notes []string
	cats := map[string]action.Category{}
	known := map[string]bool{}
	irreversible, hasBackup := false, false
	for _, p := range a.Parts {
		known[p.ID] = true
		c := p.Category
		if v, ok := in.Categories[p.ID]; ok && v != "" {
			c = v
		}
		if err := action.RequiredFieldsFor(p, c); err != nil {
			return action.Decision{}, "", nil, &action.ValidationError{Problems: []string{err.Error()}}
		}
		if c != p.Category {
			dir := "changed"
			if catRank(c) < catRank(p.Category) {
				dir = "downgraded"
			}
			notes = append(notes, fmt.Sprintf("part %s %s from %s to %s", p.ID, dir, p.Category, c))
		}
		cats[p.ID] = c
		if c == action.Irreversible {
			irreversible = true
			hasBackup = hasBackup || p.Backup != nil
		}
	}
	for id := range in.Categories {
		if !known[id] {
			return action.Decision{}, "", nil, &action.ValidationError{Problems: []string{"unknown part " + id}}
		}
	}
	if irreversible && !in.DoubleConfirm {
		return action.Decision{}, "", nil, &action.ValidationError{Problems: []string{"irreversible parts need the double confirmation"}}
	}
	d := action.Decision{Categories: cats, BackupEnabled: in.BackupEnabled && hasBackup}
	params, err := e.runParams(r)
	if err != nil {
		return action.Decision{}, "", nil, err
	}
	targets, _, err := e.resolveTargets(a, params)
	if err != nil {
		return action.Decision{}, "", nil, err
	}
	return d, action.BindingHash(r.CodeHash, a, params, targets, e.isolation(a), d), notes, nil
}

// isolationOf is the configured confinement of an executor alias.
func (e *Engine) isolationOf(alias string) string {
	if ex, ok := e.execs[alias]; ok {
		return executor.Isolation(ex)
	}
	return ""
}

// EnforcedIsolation returns what the executor of an alias will enforce on
// this host, or "" if it cannot tell in advance (see
// executor.EnforcementPreview).
func (e *Engine) EnforcedIsolation(alias string) string {
	if ex, ok := e.execs[alias]; ok {
		return executor.EnforcedIsolation(ex)
	}
	return ""
}

// isolation maps each part ID to the configured confinement of its executor.
func (e *Engine) isolation(a *action.Action) map[string]string {
	m := map[string]string{}
	for _, p := range a.Parts {
		m[p.ID] = e.isolationOf(p.Executor)
	}
	return m
}

func catRank(c action.Category) int {
	switch c {
	case action.Reversible:
		return 1
	case action.Irreversible:
		return 2
	}
	return 0
}

// Approve records a human approval and queues the run. Only users with the
// approver or admin role can approve; API clients never can.
func (e *Engine) Approve(ctx context.Context, approvalID string, u *store.User, in ApprovalInput) error {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return ErrForbidden
	}
	ap, err := e.store.GetApproval(ctx, approvalID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if ap.State != "pending" {
		note := ""
		if ap.State == store.StateStale {
			if r, err := e.store.GetRun(ctx, ap.RunID); err == nil {
				note = staleNote(r)
			}
		}
		return fmt.Errorf("%w: approval is %s%s", ErrConflict, ap.State, note)
	}
	r, err := e.store.GetRun(ctx, ap.RunID)
	if err != nil {
		return err
	}
	if r.State == store.StatePendingApproval {
		if stale, err := e.staleIfIsolationChanged(ctx, r); err != nil {
			return fmt.Errorf("%w: %w", ErrConflict, err)
		} else if stale {
			return fmt.Errorf("%w: %s", ErrConflict, staleMsg)
		}
	}
	if r.State != store.StatePendingApproval || r.DryRunState == "running" {
		return fmt.Errorf("%w: run is %s (dry run %s)%s", ErrConflict, r.State, r.DryRunState, staleNote(r))
	}
	required := e.RequiredApprovals()
	if required > 1 && r.UserID != "" && r.UserID == u.ID {
		return e.errOwnRequest("run")
	}
	a, err := LoadArchivedAction(r)
	if err != nil {
		return err
	}
	if err := e.staleIfActionUnavailable(ctx, r, a); err != nil {
		return err
	}
	d, binding, notes, err := e.Decide(r, a, in)
	if err != nil {
		return err
	}
	reviews, err := e.store.ReviewsOfRun(ctx, r.ID)
	if err != nil {
		return err
	}
	failed := failedOf(reviews, r)
	if len(failed) > 0 && !in.ConfirmFailedReview {
		return failedReviewError(failed)
	}
	ap.BindingHash, ap.BackupEnabled, ap.DecidedBy = binding, d.BackupEnabled, "user:"+u.Username
	ap.Comment = clipComment(in.Comment)
	ap.ConfirmedCategories = map[string]string{}
	for k, v := range d.Categories {
		ap.ConfirmedCategories[k] = string(v)
	}
	if in.DoubleConfirm {
		ap.DoubleConfirmedAt = time.Now()
	}
	// The comment belongs to this vote; the one of the vote that decides is
	// the comment of the approval, the others stay readable in its votes.
	voter := voteOf(u)
	voter.Comment = ap.Comment
	done, err := e.store.ApproveVote(ctx, ap, voter, required)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	for _, n := range notes {
		e.audit(ctx, "user:"+u.Username, "category_changed", r.ID, r.ActionID, n)
	}
	detail := fmt.Sprintf("binding=%s backup=%v", binding[:16], d.BackupEnabled)
	if required > 1 {
		detail += fmt.Sprintf(" approvals=%d/%d", ap.Given, required)
	}
	if !done {
		if ap.Comment != "" {
			detail += fmt.Sprintf(" comment=%q", ap.Comment)
		}
		// A vote, not yet the decision: nothing starts, the run waits for
		// the other approvers (who get a notification).
		e.audit(ctx, "user:"+u.Username, "approval_voted", r.ID, r.ActionID, detail)
		e.emit(Event{Name: EventApprovalVoted, RunID: r.ID, Except: exceptVoters(u.ID, r.UserID)})
		return nil
	}
	if sum := reviewSummary(reviews, r); sum != "" {
		detail += " " + sum
	}
	if ap.Comment != "" {
		detail += fmt.Sprintf(" comment=%q", ap.Comment)
	}
	e.audit(ctx, "user:"+u.Username, "approved", r.ID, r.ActionID, detail)
	if len(failed) > 0 {
		e.audit(ctx, "user:"+u.Username, "approved_despite_failed_review", r.ID, r.ActionID, "confirmed after reading the failed review of "+reviewerNames(failed))
	}
	e.recordFingerprint(ctx, r, a, time.Now().UTC())
	e.emit(Event{Name: EventApproved, RunID: r.ID})
	e.writeRunJSON(ctx, r.ID)
	e.goExecute(r.ID)
	return nil
}

// CheckApproval closes a pending approval whose configured isolation
// changed or whose fixed action was disabled or deleted since the request
// (state stale) and reports it. Callers use it before they show or record a
// decision.
func (e *Engine) CheckApproval(ctx context.Context, approvalID string) error {
	ap, err := e.store.GetApproval(ctx, approvalID)
	if err != nil {
		return err
	}
	if ap.State != "pending" {
		return nil
	}
	r, err := e.store.GetRun(ctx, ap.RunID)
	if err != nil {
		return err
	}
	if r.State == store.StatePendingApproval {
		if stale, err := e.staleIfIsolationChanged(ctx, r); err != nil {
			return fmt.Errorf("%w: %w", ErrConflict, err)
		} else if stale {
			return fmt.Errorf("%w: %s", ErrConflict, staleMsg)
		}
		// An unreadable archive is reported when the decision is made.
		if a, err := LoadArchivedAction(r); err == nil {
			return e.staleIfActionUnavailable(ctx, r, a)
		}
	}
	return nil
}

// Deny rejects a pending approval.
func (e *Engine) Deny(ctx context.Context, approvalID string, u *store.User, reason string) error {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return ErrForbidden
	}
	ap, err := e.store.GetApproval(ctx, approvalID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	reason = clipComment(reason)
	if err := e.store.CloseApproval(ctx, ap.ID, "denied", "user:"+u.Username, reason, store.StateDenied, reason); err != nil {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	e.stopDryRun(ap.RunID)
	voter := voteOf(u)
	voter.Comment = reason
	e.logStoreErr("record deny vote", ap.RunID, e.store.RecordDeny(ctx, ap.ID, voter))
	// The approval is closed: read the run for the audit entry even if ctx
	// ends now, and write the entry without an action if it cannot be read.
	var actionID string
	if r, err := e.store.GetRun(context.WithoutCancel(ctx), ap.RunID); err != nil {
		e.log.Error("read the denied run for the audit entry", "run", ap.RunID, "error", err)
	} else {
		actionID = r.ActionID
	}
	e.audit(ctx, "user:"+u.Username, "denied", ap.RunID, actionID, reason)
	e.emit(Event{Name: EventDenied, RunID: ap.RunID})
	e.writeRunJSON(ctx, ap.RunID)
	return nil
}

// ExpireApprovals ends approvals whose deadline has passed.
func (e *Engine) ExpireApprovals(ctx context.Context) {
	e.expireSubmissions(ctx)
	list, err := e.store.ExpiredApprovals(ctx, time.Now())
	if err != nil {
		e.log.Error("expire approvals", "error", err)
		return
	}
	for _, ap := range list {
		if err := e.store.CloseApproval(ctx, ap.ID, "expired", "system", "", store.StateExpired, "approval deadline passed"); err != nil {
			continue
		}
		e.stopDryRun(ap.RunID)
		// The approval is closed: record it even if a shutdown begins now.
		bk := context.WithoutCancel(ctx)
		r, _ := e.store.GetRun(bk, ap.RunID)
		if r != nil {
			e.audit(bk, "system", "expired", r.ID, r.ActionID, "")
			e.emit(Event{Name: EventExpired, RunID: r.ID})
			e.writeRunJSON(bk, r.ID)
		}
	}
}

// ---- cancel, dry run button, locks ----

// Cancel stops a run: pending and queued runs end as cancelled, a running run
// is terminated and reverted, a run that waits for the restart of approk ends
// as interrupted and keeps its locks. A revert that runs, a run that is being
// finished and a shutdown refuse it with ErrConflict. An accepted cancel is in
// the audit log.
func (e *Engine) Cancel(ctx context.Context, runID, actor string) error {
	var state string
	// The run can change between the look at it and the cancel. Look again
	// once: the second look finds its goroutine or its end.
	for range 2 {
		r, err := e.store.GetRun(ctx, runID)
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		state = r.State
		done, ended, err := e.cancelRun(ctx, r, actor)
		if err != nil {
			return err
		}
		if !done {
			continue
		}
		e.audit(ctx, actor, "cancel", runID, r.ActionID, "")
		if ended {
			e.writeRunJSON(ctx, runID)
			e.emit(Event{Name: EventRunFinished, RunID: runID})
		}
		return nil
	}
	return fmt.Errorf("%w: run is %s", ErrConflict, state)
}

// cancelRun cancels r as it was read. done is false when the run is not in
// that state any more or cannot be cancelled in it. ended says that this call
// ended the run, so that the caller has to announce it; otherwise finishRun
// or abandonRestart does.
func (e *Engine) cancelRun(ctx context.Context, r *store.Run, actor string) (done, ended bool, err error) {
	why := "cancelled by " + actor
	switch r.State {
	case store.StatePendingApproval, store.StateDryRun:
		if ap, aerr := e.store.ApprovalByRun(ctx, r.ID); aerr == nil {
			done, err = true, e.store.CloseApproval(ctx, ap.ID, store.ApprovalCancelled, actor, why, store.StateCancelled, why)
		} else {
			done, err = e.store.SetRunState(ctx, r.ID, []string{r.State}, store.StateCancelled, why)
		}
		if err != nil {
			return false, false, fmt.Errorf("%w: %w", ErrConflict, err)
		}
		if done {
			e.stopDryRun(r.ID)
		}
		return done, done, nil
	case store.StateQueued, store.StateRunning, store.StateReverting, store.StateRestarting:
		if done, err = e.requestCancel(r.ID, actor); done || err != nil {
			return done, false, err
		}
		// Nothing works on the run.
		switch r.State {
		case store.StateQueued:
			done, err = e.store.SetRunState(ctx, r.ID, []string{store.StateQueued}, store.StateCancelled, why)
			return done, done, err
		case store.StateRestarting:
			done, err = e.abandonRestart(e.detached(), r, why+restartCancelled)
			return done, false, err
		}
	}
	return false, false, nil
}

// StartDryRun starts a dry run of a pending run after a human has seen
// the code (the "Start dry run" button). It never runs automatically for
// ad-hoc code. A run without a part that has dry_run: true is refused.
func (e *Engine) StartDryRun(ctx context.Context, runID string, u *store.User) error {
	if u == nil || !auth.CanApprove(u.Role) {
		return ErrForbidden
	}
	r, err := e.store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if r.State == store.StatePendingApproval {
		if stale, err := e.staleIfIsolationChanged(ctx, r); err != nil {
			return fmt.Errorf("%w: %w", ErrConflict, err)
		} else if stale {
			return fmt.Errorf("%w: %s", ErrConflict, staleMsg)
		}
	}
	if r.State != store.StatePendingApproval || r.DryRunState == "running" {
		return fmt.Errorf("%w: run is %s%s", ErrConflict, r.State, staleNote(r))
	}
	a, err := LoadArchivedAction(r)
	if err != nil {
		return err
	}
	if err := e.staleIfActionUnavailable(ctx, r, a); err != nil {
		return err
	}
	if !a.AnyDryRun() {
		return fmt.Errorf("%w: no part of this run has dry_run: true", ErrConflict)
	}
	if ok, err := e.store.StartDryRun(ctx, runID); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%w: a dry run is running already, or the run no longer waits for its approval", ErrConflict)
	}
	e.audit(ctx, "user:"+u.Username, "dry_run_started", runID, r.ActionID, "")
	e.goDryRun(runID, false)
	return nil
}

// TargetStatus asks every executor used by a run whether processes are
// still alive (based on the wrapper's PID files).
func (e *Engine) TargetStatus(ctx context.Context, runID string) (map[string]string, error) {
	r, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range r.Parts {
		if _, done := out[p.Executor]; done {
			continue
		}
		ex, ok := e.execs[p.Executor]
		if !ok {
			out[p.Executor] = "executor not configured"
			continue
		}
		_, detail, err := ex.Status(ctx, runID)
		if err != nil {
			detail = "status unknown: " + err.Error()
		}
		out[p.Executor] = detail
	}
	return out, nil
}

// ReleaseLocks frees the locks of a finished (e.g. interrupted) run and
// returns the targets it released. A run without locks is not an error: the
// result is empty and nothing is recorded in the audit log.
func (e *Engine) ReleaseLocks(ctx context.Context, runID string, u *store.User) ([]string, error) {
	if u == nil || !auth.CanApprove(u.Role) {
		return nil, ErrForbidden
	}
	r, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return nil, ErrNotFound
	}
	if !store.Final(r.State) {
		return nil, fmt.Errorf("%w: run is %s", ErrConflict, r.State)
	}
	released, err := e.store.UnlockTargets(ctx, runID)
	if err != nil {
		return nil, err
	}
	if len(released) > 0 {
		e.audit(ctx, "user:"+u.Username, "locks_released", runID, r.ActionID, strings.Join(released, ", "))
	}
	return released, nil
}

// ---- retention ----

// Janitor applies retention: archive, audit, expired sessions and kept work
// directories. Errors are logged; the next run retries.
func (e *Engine) Janitor(ctx context.Context) {
	e.purgeArchives(ctx, time.Now().Add(-e.cfg.Retention.Archive.D()))
	// Fingerprints are kept as long as the archive that a diff needs.
	if _, err := e.store.PurgeFingerprints(ctx, time.Now().Add(-e.cfg.Retention.Archive.D())); err != nil {
		e.log.Error("fingerprint retention", "error", err)
	}
	e.backfillFingerprints(ctx)
	if _, err := e.store.PurgeAudit(ctx, time.Now().Add(-e.cfg.Retention.Audit.D())); err != nil {
		e.log.Error("audit retention", "error", err)
	}
	if _, err := e.store.PurgeExpiredSessions(ctx, time.Now()); err != nil {
		e.log.Error("session retention", "error", err)
	}
	e.cleanupWorkdirs(ctx)
}

// purgeArchives removes the archive directories (<archive>/<year>/<run>) of
// final runs that finished before cutoff. Directories that are not runs,
// such as the documents store, are left alone. The run rows stay.
func (e *Engine) purgeArchives(ctx context.Context, cutoff time.Time) {
	years, err := os.ReadDir(e.cfg.Paths.Archive)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			e.log.Error("archive retention: read archive", "error", err)
		}
		return
	}
	for _, y := range years {
		if !y.IsDir() {
			continue
		}
		dir := filepath.Join(e.cfg.Paths.Archive, y.Name())
		runs, err := os.ReadDir(dir)
		if err != nil {
			e.log.Error("archive retention: read directory", "dir", dir, "error", err)
			continue
		}
		for _, rd := range runs {
			r, err := e.store.GetRun(ctx, rd.Name())
			if errors.Is(err, store.ErrNotFound) {
				continue // not a run
			} else if err != nil {
				e.log.Error("archive retention: load run", "run", rd.Name(), "error", err)
				continue
			}
			if !store.Final(r.State) || r.FinishedAt.IsZero() || r.FinishedAt.After(cutoff) {
				continue
			}
			if err := os.RemoveAll(filepath.Join(dir, rd.Name())); err != nil {
				e.log.Error("archive retention: remove archive", "run", r.ID, "error", err)
			}
		}
	}
}

// cleanupWorkdirs removes kept work directories whose cleanup time passed.
func (e *Engine) cleanupWorkdirs(ctx context.Context) {
	due, err := e.store.RunsWithWorkdirDue(ctx, time.Now())
	if err != nil {
		e.log.Error("work directory cleanup: list runs", "error", err)
		return
	}
	for _, d := range due {
		r, err := e.store.GetRun(ctx, d.ID) // the list has no parts, so no executors
		if err != nil {
			e.log.Error("work directory cleanup: load run", "run", d.ID, "error", err)
			continue
		}
		seen := map[string]bool{}
		ok := true
		for _, p := range r.Parts {
			if seen[p.Executor] {
				continue
			}
			seen[p.Executor] = true
			ex := e.execs[p.Executor]
			if ex == nil {
				continue
			}
			for _, wid := range []string{r.ID, r.ID + dryRunWorkdirSuffix} {
				cctx, cancel := context.WithTimeout(ctx, time.Minute)
				s, err := ex.Prepare(cctx, wid)
				if err == nil {
					err = s.Close(cctx, true)
				}
				cancel()
				if err != nil {
					ok = false
					e.log.Warn("work directory cleanup failed", "run", r.ID, "error", err)
				}
			}
		}
		if ok {
			e.logStoreErr("clear work directory cleanup time", r.ID, e.store.SetWorkdirCleanup(ctx, r.ID, time.Time{}))
		}
	}
}

// AllowedAction reports whether a client permission list allows an action.
// Entries are action IDs or "group:<name>", both with path.Match patterns.
func AllowedAction(patterns []string, a *action.Action) bool {
	for _, p := range patterns {
		if g, ok := strings.CutPrefix(p, "group:"); ok {
			if m, _ := path.Match(g, a.Group); m && a.Group != "" {
				return true
			}
			continue
		}
		if m, _ := path.Match(p, a.ID); m {
			return true
		}
	}
	return false
}

// isolationChanges lists the parts of r whose configured isolation differs
// from the one stored when the run was created.
func (e *Engine) isolationChanges(r *store.Run) []string {
	var out []string
	for _, p := range r.Parts {
		if now := e.isolationOf(p.Executor); now != p.Isolation {
			out = append(out, fmt.Sprintf("part %s: %q when requested, now %q", p.PartID, p.Isolation, now))
		}
	}
	return out
}

const staleMsg = "sandbox configuration changed since the request, request the run again"

// approvalUnreadableMsg is what users see when the isolation changed but the
// approval could not be loaded; the store error itself only goes to the log.
const approvalUnreadableMsg = "sandbox configuration changed since the request, but its approval could not be loaded; try again or check the server log"

// staleIfIsolationChanged closes a pending approval whose stored isolation
// differs from the current configuration. It reports whether the action
// must be refused: true on a mismatch, even if closing the approval as
// stale failed (fail closed), and true with an error if the approval could
// not be loaded. Callers reject on true or on an error; that error is safe
// to show to users, the cause is logged.
func (e *Engine) staleIfIsolationChanged(ctx context.Context, r *store.Run) (bool, error) {
	changes := e.isolationChanges(r)
	if len(changes) == 0 {
		return false, nil
	}
	ap, err := e.store.ApprovalByRun(ctx, r.ID)
	if err != nil {
		e.log.Error("isolation changed, approval not loaded", "run", r.ID, "error", err)
		return true, errors.New(approvalUnreadableMsg)
	}
	if ap.State != "pending" {
		return true, nil // already closed (for example stale); never proceed
	}
	if err := e.store.CloseApproval(ctx, ap.ID, store.StateStale, "system", staleMsg, store.StateStale, staleMsg); err != nil {
		e.log.Error("close stale approval", "run", r.ID, "error", err)
		return true, nil
	}
	e.stopDryRun(r.ID)
	e.audit(ctx, "system", "approval_stale", r.ID, r.ActionID, strings.Join(changes, "; "))
	e.emit(Event{Name: EventRunFinished, RunID: r.ID})
	e.writeRunJSON(ctx, r.ID)
	return true, nil
}

// unavailableReason says why a run of the fixed action a must not start now:
// the saved action was disabled or deleted, the version of the run is refused
// by revalidateSaved, or the YAML action is blocked with `approval: disabled`
// or is not in the catalog any more (file deleted or invalid, or a saved
// action has taken its ID).
// It returns "" when nothing speaks against it.
// Ad-hoc and revert runs have no catalog entry and are never refused here
// (a revert undoes a finished run and stays possible). The saved state is
// read from the database, which SetSavedState changes before it rebuilds
// the catalog; the error is a store failure, the caller fails closed.
func (e *Engine) unavailableReason(ctx context.Context, r *store.Run, a *action.Action) (string, error) {
	if r.Kind != action.KindFixed {
		return "", nil
	}
	if a.Source == action.SourceSaved {
		h, err := e.store.SavedActionByID(ctx, r.ActionID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && h.State == store.SavedDeleted) {
			return "action " + r.ActionID + " was deleted", nil
		} else if err != nil {
			return "", err
		}
		if h.State != store.SavedActive {
			return "action " + r.ActionID + " is disabled", nil
		}
		// The version of the run is not offered any more (the check of this
		// release refuses it): the run would be approved and then not start.
		//nolint:nilerr // the refusal is the answer (a reason), not a failure of the check
		if err := revalidateSaved(a); err != nil {
			return "action " + r.ActionID + " is refused: " + err.Error(), nil
		}
		return "", nil
	}
	cur, ok := e.Catalog().Actions[r.ActionID]
	if !ok || cur.Source != action.SourceYAML {
		return "action " + r.ActionID + " was removed", nil
	}
	if cur.Approval == action.ApprovalDisabled {
		return "action " + r.ActionID + " is disabled", nil
	}
	return "", nil
}

// staleIfActionUnavailable closes the pending approval of a run whose fixed
// action was disabled, deleted or removed since the request (state stale, like a
// changed sandbox configuration) and returns a conflict. A decision on it
// would otherwise start an action that "cannot be started" (SPEC 3.1). The
// run can be requested again once the action is enabled. The error is safe
// to show to users.
func (e *Engine) staleIfActionUnavailable(ctx context.Context, r *store.Run, a *action.Action) error {
	reason, err := e.unavailableReason(ctx, r, a)
	if err != nil {
		e.log.Error("check action state", "run", r.ID, "error", err)
		return fmt.Errorf("%w: the state of action %s could not be checked; try again or check the server log", ErrConflict, r.ActionID)
	}
	if reason == "" {
		return nil
	}
	msg := reason + " since the request, request the run again"
	ap, err := e.store.ApprovalByRun(ctx, r.ID)
	if err != nil {
		e.log.Error("action unavailable, approval not loaded", "run", r.ID, "error", err)
	} else if ap.State == "pending" {
		if err := e.store.CloseApproval(ctx, ap.ID, store.StateStale, "system", msg, store.StateStale, msg); err != nil {
			e.log.Error("close stale approval", "run", r.ID, "error", err)
		} else {
			e.stopDryRun(r.ID)
			e.audit(ctx, "system", "approval_stale", r.ID, r.ActionID, reason)
			e.emit(Event{Name: EventRunFinished, RunID: r.ID})
			e.writeRunJSON(ctx, r.ID)
		}
	}
	return fmt.Errorf("%w: %s", ErrConflict, msg)
}

// staleNote is the reason a run was closed as stale (": action x is
// disabled since the request, ..."), for the conflict that answers a decision
// on it, or "" when the run is not stale.
func staleNote(r *store.Run) string {
	if r.State == store.StateStale && r.Message != "" {
		return ": " + r.Message
	}
	return ""
}

// staleApprovals closes every open approval whose isolation changed, for
// example by a configuration change before a restart, or whose fixed action
// is disabled, deleted or removed. With a non-empty onlyAction it looks at the open
// approvals of that action only (SetSavedState calls it, so the inbox and
// the count of open requests do not keep an approval that cannot be given).
func (e *Engine) staleApprovals(ctx context.Context, onlyAction string) {
	list, err := e.store.PendingApprovals(ctx)
	if err != nil {
		e.log.Error("check open approvals", "error", err)
		return
	}
	for _, ap := range list {
		r, err := e.store.GetRun(ctx, ap.RunID)
		if err != nil {
			e.log.Error("check open approvals: load run", "run", ap.RunID, "error", err)
			continue
		}
		if r.State != store.StatePendingApproval || (onlyAction != "" && r.ActionID != onlyAction) {
			continue
		}
		// The errors are logged inside (the cause); the message they carry
		// is for users and the approval stays open for the checks before
		// every approve and start, which fail closed.
		if stale, _ := e.staleIfIsolationChanged(ctx, r); stale {
			continue
		}
		if a, err := LoadArchivedAction(r); err == nil {
			_ = e.staleIfActionUnavailable(ctx, r, a)
		}
	}
}

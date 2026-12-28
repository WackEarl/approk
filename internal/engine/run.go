package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// Part states.
const (
	PartPending      = "pending"
	PartSkipped      = "skipped"
	PartBackup       = "backup"
	PartRunning      = "running"
	PartTesting      = "testing"
	PartOK           = "ok"
	PartFailed       = "failed"
	PartTimeout      = "timeout"
	PartReverting    = "reverting"
	PartReverted     = "reverted"
	PartRevertFailed = "revert_failed"
	PartNotReverted  = "not_reverted"
	// PartAwaitingRestart: the code of a part with restarts_approk runs (or
	// has run) and approk may stop at any time; the run continues with the
	// test of the part after the restart.
	PartAwaitingRestart = store.PartAwaitingRestart
)

// goExecute and goDryRun start work that outlives the call that caused it
// (an approval, a request, the restart recovery). They deliberately take no
// context from the caller: a client that disconnects right after approving
// must not cancel the run. execute and dryRun derive their own contexts.
func (e *Engine) goExecute(runID string) {
	e.wg.Go(func() {
		e.execute(runID)
	})
}

func (e *Engine) goDryRun(runID string, automatic bool) {
	e.wg.Go(func() {
		e.dryRun(runID)
		if automatic {
			e.afterDryRun(e.detached(), runID)
		}
	})
}

// detached is the context for the bookkeeping of runs, dry runs and
// reverts: store writes, audit entries and the archive. It keeps the values
// of the engine context but is never cancelled, so neither a shutdown nor a
// cancelled or timed-out run can prevent its outcome from being recorded.
func (e *Engine) detached() context.Context { return context.WithoutCancel(e.ctx) }

// afterDryRun moves a run out of the dry_run state.
func (e *Engine) afterDryRun(ctx context.Context, runID string) {
	r, err := e.store.GetRun(ctx, runID)
	if err != nil || r.State != store.StateDryRun {
		return
	}
	_, err = e.store.ApprovalByRun(ctx, runID)
	switch {
	case err == nil:
		_, _ = e.store.SetRunState(ctx, runID, []string{store.StateDryRun}, store.StatePendingApproval, "")
		return
	case !errors.Is(err, store.ErrNotFound):
		// Only "no approval" means that none is needed. A run whose approval
		// cannot be looked up must not start as if it needed none: it stays
		// in dry_run, and the next start sorts it out.
		e.log.Error("look up the approval after the dry run", "run", runID, "error", err)
		return
	}
	if ok, _ := e.store.SetRunState(ctx, runID, []string{store.StateDryRun}, store.StateQueued, ""); ok {
		e.goExecute(runID)
	}
}

// dryRunWorkdirSuffix is appended to the run id for the work directory of a
// dry run, so it does not share it with the run itself.
const dryRunWorkdirSuffix = "-dryrun"

// runCtx is the state of one execution.
type runCtx struct {
	e        *Engine
	run      *store.Run
	act      *action.Action
	params   map[string]string
	targets  map[string][]string
	locks    []string // every target of the run, sorted (resolved once in prepareRun)
	cats     map[string]action.Category
	backup   bool
	sessions map[string]*openSession
	outputs  map[string][]byte
	runLog   *syncWriter
	runFile  *os.File
	masker   *masker
	approval *store.Approval
	dryRun   bool
	// sandbox is the enforced confinement reported per part ID.
	sandbox map[string]string
	// resume is set when the run continues after approk restarted itself.
	resume *resumeInfo
	// work is the entry of the run in Engine.active (nil in a dry run).
	work *activeWork
	// mayRunIn lists the containers in which a command may still run
	// (ExecResult.ExecMayRunIn).
	mayRunIn []string
	// unmarked lists the targets whose locks have to be kept for that, but
	// could not be marked in the store yet: the end of the run does it.
	unmarked []string
}

func (rc *runCtx) partDir(i int) string { return partDir(rc.run.ArchivePath, i, rc.act.Parts[i]) }

// openSession is a session of a run and whether the next step can use it.
type openSession struct {
	executor.Session
	// ready is set when all files of the action are uploaded. A session that
	// is not ready is kept all the same: closeSessions has to remove its work
	// directory.
	ready bool
}

// session returns the session of the run on an executor, with the files of
// the action in its work directory. A session that lost its connection is
// replaced by a new one on the same work directory, which stays as it is: it
// can hold outputs and backups.
func (rc *runCtx) session(ctx context.Context, alias string) (executor.Session, error) {
	o := rc.sessions[alias]
	lost := o != nil && executor.Disconnected(o.Session)
	if o != nil && o.ready && !lost {
		return o.Session, nil
	}
	if o == nil || lost {
		ex, ok := rc.e.execs[alias]
		if !ok {
			return nil, fmt.Errorf("executor %q is not configured", alias)
		}
		wid := rc.run.ID
		if rc.dryRun {
			wid += dryRunWorkdirSuffix
		}
		pctx, cancel := sessionRequest(ctx)
		s, err := ex.Prepare(pctx, wid)
		cancel()
		if err != nil {
			return nil, err
		}
		if o != nil {
			_ = o.Close(ctx, false) // its connection is gone already
		}
		o = &openSession{Session: s}
		rc.sessions[alias] = o
	}
	for _, f := range rc.act.Files {
		data, err := action.FileData(f)
		if err != nil {
			return nil, fmt.Errorf("file %s: %w", f.Name, err)
		}
		if err := put(ctx, o, "files/"+f.Name, data); err != nil {
			return nil, err
		}
	}
	o.ready = true
	return o.Session, nil
}

// closeSessions closes the sessions of the run and, with remove, removes
// their work directories. It reports whether a work directory could not be
// removed, so the caller can let the janitor remove it later. It uses its
// own bounded context: work directories must be cleaned up even after the
// run was cancelled or timed out.
func (rc *runCtx) closeSessions(remove bool) (left bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for alias, s := range rc.sessions {
		if err := s.Close(ctx, remove); err != nil {
			rc.e.log.Warn("closing session failed", "run", rc.run.ID, "executor", alias, "error", err)
			left = left || (remove && errors.Is(err, executor.ErrWorkdirNotRemoved))
		}
	}
	return left
}

// baseEnv is the environment shared by every script of a part.
func (rc *runCtx) baseEnv(p action.Part) map[string]string {
	env := map[string]string{}
	maps.Copy(env, rc.act.Env)
	for k, v := range rc.params {
		env[action.ParamEnvName(k)] = v
	}
	env["APPROK_RUN_ID"] = rc.run.ID
	env["APPROK_PART"] = p.ID
	env["APPROK_DRY_RUN"] = "0"
	if rc.dryRun {
		env["APPROK_DRY_RUN"] = "1"
	}
	return env
}

// withInputs copies the named values into the session and adds
// APPROK_IN_<NAME> for each.
func (rc *runCtx) withInputs(ctx context.Context, s executor.Session, env map[string]string, names []string) (map[string]string, error) {
	out := map[string]string{}
	maps.Copy(out, env)
	for _, n := range names {
		v, ok := rc.outputs[n]
		if !ok {
			continue
		}
		if err := put(ctx, s, "in/"+n, v); err != nil {
			return nil, err
		}
		out["APPROK_IN_"+strings.ToUpper(n)] = s.Workdir() + "/in/" + n
	}
	return out, nil
}

// sessionRequestMax bounds each request that prepares a session or uploads to
// it: the context of a run ends late or not at all, and a target can accept the
// connection without answering (tests shorten it).
var sessionRequestMax = 30 * time.Second

func sessionRequest(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, sessionRequestMax, fmt.Errorf("the target did not answer within %s", sessionRequestMax))
}

func put(ctx context.Context, s executor.Session, name string, data []byte) error {
	ctx, cancel := sessionRequest(ctx)
	defer cancel()
	return s.Put(ctx, name, data)
}

// outputsAfterEnd bounds reading the outputs of a part whose run was cancelled
// or timed out, for all outputs of the part together (tests shorten it).
var outputsAfterEnd = 10 * time.Second

// collectOutputs reads declared outputs of a part after it ran. A run that was
// cancelled or timed out still needs them, for the revert, so they are read
// with a deadline of their own then; an output whose reading the end of the
// run cut off is read again. There is no revert, and so no reading, while
// approk shuts down or in a dry run. Without a session none of the remaining
// outputs can be read, so it is not tried once for each of them.
func (rc *runCtx) collectOutputs(ctx context.Context, p action.Part, lw *logWriter) {
	ended := false
	for i := 0; i < len(p.Outputs); i++ {
		if ctx.Err() != nil && !ended {
			if rc.dryRun || shuttingDown(ctx) {
				return
			}
			ended = true
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), outputsAfterEnd)
			defer cancel()
		}
		n := p.Outputs[i]
		var v []byte
		s, err := rc.session(ctx, p.Executor)
		opened := err == nil
		if opened {
			v, err = s.Get(ctx, "out/"+n, rc.e.cfg.Limits.MaxValueBytes)
		}
		if err != nil {
			if ctx.Err() != nil && !ended {
				i-- // again, with the own deadline
				continue
			}
			if !opened {
				for _, n := range p.Outputs[i:] {
					lw.Note("output %s not available: %v", n, err)
				}
				return
			}
			lw.Note("output %s not available: %v", n, err)
			continue
		}
		rc.outputs[n] = v
	}
}

func (rc *runCtx) readOutput(ctx context.Context, alias, name string) ([]byte, error) {
	s, err := rc.session(ctx, alias)
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, "out/"+name, rc.e.cfg.Limits.MaxValueBytes)
}

func (rc *runCtx) logFor(i int, name string) (*logWriter, error) {
	p := rc.act.Parts[i]
	return newLogWriter(filepath.Join(rc.partDir(i), name+".log"), rc.runLog, "["+p.ID+"/"+name+"]", rc.masker, rc.e.cfg.Limits.MaxLogBytes)
}

func (rc *runCtx) exec(ctx context.Context, s executor.Session, p action.Part, mode executor.Mode, step, code string, env map[string]string, timeout time.Duration, lw *logWriter) executor.ExecResult {
	req := executor.ExecRequest{Mode: mode, Part: p.ID, Step: step, Language: p.Language, Code: code, Env: env, Timeout: timeout,
		Restarts: p.RestartsApprok && mode == executor.ModeRun}
	if rc.masker != nil {
		req.Mask = rc.masker.Replace
	}
	res, err := s.Exec(ctx, req, lw)
	if res.ExecMayRunIn != "" && !rc.dryRun {
		rc.keepLocks(p, res.ExecMayRunIn)
	}
	if res.Sandbox != "" {
		lw.Note("%s sandbox: %s", step, res.Sandbox)
		rc.sandbox[p.ID] = res.Sandbox
	}
	if err != nil {
		// Executor errors can quote parameter values (mcp: a schema
		// violation); secret ones are masked like in the log.
		if rc.masker != nil {
			err = errors.New(rc.masker.Replace(err.Error()))
		}
		lw.Note("%s could not run: %v", step, err)
		res.ExitCode = -1
		res.Err = err
		return res
	}
	switch {
	case res.TimedOut:
		lw.Note("%s timed out after %s%s", step, timeout, stopNote(res))
	case res.Canceled:
		lw.Note("%s cancelled%s", step, stopNote(res))
	default:
		lw.Note("%s exited with %d", step, res.ExitCode)
	}
	return res
}

// keepLocks makes the run keep the locks of part p, whatever happens to it
// from here on, until a person releases them: a command of the part may still
// run in container.
func (rc *runCtx) keepLocks(p action.Part, container string) {
	e, bk := rc.e, rc.e.detached()
	if !slices.Contains(rc.mayRunIn, container) {
		rc.mayRunIn = append(rc.mayRunIn, container)
	}
	for _, t := range rc.targets[p.ID] {
		if !slices.Contains(rc.unmarked, t) {
			rc.unmarked = append(rc.unmarked, t)
		}
	}
	if err := e.store.KeepLocks(bk, rc.run.ID, rc.unmarked); err != nil {
		e.log.Error("mark locks as kept failed, the end of the run repeats it", "run", rc.run.ID, "error", err)
	} else {
		rc.unmarked = nil
	}
	e.audit(bk, "system", "exec_may_still_run", rc.run.ID, rc.run.ActionID, "part "+p.ID+": "+mayRunNote([]string{container}))
}

// locksKept ends the message of a run whose locks a person has to release.
const locksKept = "locks kept until released"

func mayRunNote(containers []string) string {
	return "the command may still run in container " + strings.Join(containers, ", ") + "; " + locksKept
}

// stopNote is added to the message of a stopped script when the target did not
// confirm that it ended.
func stopNote(res executor.ExecResult) string {
	if res.EndUnconfirmed {
		return "; the remote process did not stop"
	}
	return ""
}

// runTest runs a test script with retries within its total timeout.
func (rc *runCtx) runTest(ctx context.Context, s executor.Session, p action.Part, step string, t *action.Script, env map[string]string, lw *logWriter) (bool, int) {
	deadline := time.Now().Add(t.Timeout.D())
	attempts := 0
	for attempts < t.Retries {
		remaining := time.Until(deadline)
		if remaining <= 0 || ctx.Err() != nil {
			break
		}
		attempts++
		res := rc.exec(ctx, s, p, executor.ModeTest, step, t.Run, env, remaining, lw)
		if res.OK() {
			return true, attempts
		}
		if attempts < t.Retries {
			select {
			case <-ctx.Done():
				return false, attempts
			case <-time.After(min(t.Interval.D(), max(time.Until(deadline), 0))):
			}
		}
	}
	return false, attempts
}

// verify checks code and binding hashes before a part runs.
func (rc *runCtx) verify() error {
	a, err := LoadArchivedAction(rc.run)
	if err != nil {
		return err
	}
	expected := rc.run.BindingHash
	if rc.approval != nil {
		if rc.approval.BindingHash != expected {
			return errors.New("binding hash of run and approval differ")
		}
	}
	got := action.BindingHash(rc.run.CodeHash, a, rc.params, rc.targets, rc.e.isolation(a), action.Decision{Categories: rc.cats, BackupEnabled: rc.backup})
	if got != expected {
		return fmt.Errorf("binding hash mismatch (%s != %s)", got[:12], expected[:12])
	}
	return nil
}

// setPart stores the state of a part. ctx is usually the execution context
// of the run; the write is detached from its cancellation so that a
// cancelled or timed-out run still records how far each part got.
func (rc *runCtx) setPart(ctx context.Context, rp *store.RunPart) {
	if err := rc.e.store.UpdatePart(context.WithoutCancel(ctx), rc.run.ID, rp); err != nil {
		rc.e.log.Error("update part", "run", rc.run.ID, "error", err)
	}
}

// prepareRun loads everything needed to execute or dry-run a run.
func (e *Engine) prepareRun(ctx context.Context, r *store.Run, dry bool) (*runCtx, error) {
	a, err := LoadArchivedAction(r)
	if err != nil {
		return nil, err
	}
	params, err := e.runParams(r)
	if err != nil {
		return nil, err
	}
	targets, locks, err := e.resolveTargets(a, params)
	if err != nil {
		return nil, err
	}
	var secrets []string
	for k := range a.SecretParams() {
		if v := params[k]; v != "" {
			secrets = append(secrets, v)
		}
	}
	masker := newMasker(secrets)
	rc := &runCtx{e: e, run: r, act: a, params: params, targets: targets, locks: locks, cats: map[string]action.Category{},
		sessions: map[string]*openSession{}, outputs: map[string][]byte{}, masker: masker, dryRun: dry, sandbox: map[string]string{},
		backup: r.BackupEnabled}
	for _, p := range r.Parts {
		rc.cats[p.PartID] = action.Category(p.Category)
	}
	if ap, err := e.store.ApprovalByRun(ctx, r.ID); err == nil {
		rc.approval = ap
	}
	name := "run.log"
	if dry {
		name = "dryrun.log"
	}
	f, err := os.OpenFile(filepath.Join(r.ArchivePath, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	rc.runFile = f
	rc.runLog = &syncWriter{w: f}
	return rc, nil
}

// dryRun executes every part with dry_run enabled in dry-run mode. It
// never runs backup, revert or test scripts.
func (e *Engine) dryRun(runID string) {
	bk := e.detached()
	// The dry run is registered under the run's ID like a run, so that
	// whatever closes the request can stop its script (stopDryRun).
	base, cancelBase := context.WithCancelCause(e.ctx)
	defer cancelBase(nil)
	w := &activeWork{runID: runID, dryRun: true, cancel: cancelBase}
	if e.register(w) != nil {
		return // shutting down: the restart marks the dry run as interrupted
	}
	defer e.unregister(w)
	r, err := e.store.GetRun(bk, runID)
	if err != nil {
		return
	}
	// The request may have been closed before the dry run was registered, when
	// stopDryRun found nothing. The run is read after register, so a close is
	// seen here or stops the registered work.
	if r.State != store.StatePendingApproval && r.State != store.StateDryRun {
		e.logStoreErr("store dry run result", runID, e.store.SetDryRun(bk, runID, "failed", ""))
		return
	}
	rc, err := e.prepareRun(bk, r, true)
	if err != nil {
		e.logStoreErr("store dry run result", runID, e.store.SetDryRun(bk, runID, "failed", "dry run could not start: "+err.Error()))
		return
	}
	defer rc.runFile.Close()
	// Unlike a run, a dry run changes nothing, so a shutdown may stop it.
	ctx, cancel := context.WithTimeout(base, e.cfg.Limits.RunTimeoutMax.D())
	defer cancel()
	var plan strings.Builder
	state := "done"
	for i, p := range rc.act.Parts {
		if !p.DryRunEnabled() {
			why := "dry_run: false"
			if p.DryRun == nil {
				why = "no dry_run: true"
			}
			fmt.Fprintf(&plan, "== %s: not executed in dry run (%s)\n", p.ID, why)
			continue
		}
		lw, err := rc.logFor(i, "dryrun")
		if err != nil {
			state = "failed"
			break
		}
		s, err := rc.session(ctx, p.Executor)
		var res executor.ExecResult
		if err == nil {
			var env map[string]string
			env, err = rc.withInputs(ctx, s, rc.baseEnv(p), inputNames(p.Inputs))
			if err == nil {
				res = rc.exec(ctx, s, p, executor.ModeDryRun, "dryrun", p.Code, env, p.Timeout.D(), lw)
				rc.collectOutputs(ctx, p, lw)
			}
		}
		if err != nil {
			lw.Note("dry run failed: %v", err)
			res.ExitCode = -1
		}
		lw.Close()
		fmt.Fprintf(&plan, "== %s: exit %d (plan reported by the script, not verified)\n%s", p.ID, res.ExitCode, lw.Tail())
		if !res.OK() {
			state = "failed"
		}
	}
	if rc.closeSessions(true) {
		// The dry run work directory could not be removed: let the janitor retry.
		e.logStoreErr("store work directory cleanup time", runID, e.store.SetWorkdirCleanup(bk, runID, time.Now().Add(e.cfg.Retention.Workdir.D())))
	}
	if errors.Is(context.Cause(ctx), errRunEnded) {
		// The request was closed meanwhile: what the stopped
		// script printed is no plan, so none is kept.
		e.logStoreErr("store dry run result", runID, e.store.SetDryRun(bk, runID, "failed", ""))
		return
	}
	e.logStoreErr("store dry run result", runID, e.store.SetDryRun(bk, runID, state, plan.String()))
	e.audit(bk, "system", "dry_run", runID, r.ActionID, state)
}

// outputsUpTo lists the outputs of parts 0..i (for revert and backup).
func (rc *runCtx) outputsUpTo(i int) []string {
	var names []string
	for j := 0; j <= i; j++ {
		names = append(names, rc.act.Parts[j].Outputs...)
	}
	return names
}

func inputNames(in []string) []string {
	out := make([]string, len(in))
	for i, n := range in {
		out[i] = action.InputName(n)
	}
	return out
}

// execute runs an approved (or approval-free) queued run to its end.
func (e *Engine) execute(runID string) {
	// Runs are not tied to the engine context: stopping it only stops
	// waiting runs (they stay queued). Shutdown stops a running run with
	// the cause ErrShutdown, which makes it interrupted, not cancelled.
	// ctx is cancelled by Cancel or Shutdown and bounds the execution; bk
	// records the outcome.
	bk := e.detached()
	ctx, cancel := context.WithCancelCause(bk)
	defer cancel(nil)
	w := &activeWork{runID: runID, cancel: cancel}
	if e.register(w) != nil {
		return // shutting down: the run stays queued
	}
	defer e.unregister(w)

	r, err := e.store.GetRun(bk, runID)
	if err != nil || r.State != store.StateQueued {
		return
	}
	end := runEnd{work: w, run: r, from: []string{store.StateQueued, store.StateRunning, store.StateReverting}}

	// A run that has been queued for too long does not start: whoever still
	// wants it requests it again (a new decision).
	maxAge := e.cfg.Limits.QueuedMaxAge.D()
	age := time.Since(e.queuedSince(bk, r))
	sl := &slot{e: e, notAfter: time.Now().Add(maxAge - age)}
	defer sl.free()
	err = sl.take(ctx)
	switch {
	case errors.Is(err, ErrShutdown):
		return
	case errors.Is(err, errWaitedTooLong):
		e.finishRun(bk, end, store.StateQueuedTimeout, e.queuedTooLong())
		return
	case err != nil:
		e.finishRun(bk, end, store.StateCancelled, err.Error()+" while queued")
		return
	}
	rc, err := e.prepareRun(bk, r, false)
	if err != nil {
		e.finishRun(bk, end, store.StateHalted, "could not start: "+err.Error())
		return
	}
	defer rc.runFile.Close()
	rc.work = w
	if rc.act.Source == action.SourceSaved {
		if err := e.checkSavedPin(bk, rc.act.ID, rc.act.VersionNo, r.CodeHash, r.ActionVersion, false); err != nil {
			e.audit(bk, "system", pinEvent(err), runID, r.ActionID, err.Error())
			e.finishRun(bk, end, store.StateHalted, "not started: "+err.Error())
			return
		}
	}

	// Take all locks in sorted order, waiting up to locks.wait_timeout. The
	// slot is free during that wait and held again afterwards.
	if state, msg, quit := e.lockAll(ctx, sl, runID, rc.locks); quit {
		return
	} else if state != "" {
		e.finishRun(bk, end, state, msg)
		return
	}
	// The action may have been disabled or deleted while the run waited for
	// a slot or for its locks (or while approk was down).
	if reason, err := e.unavailableReason(bk, r, rc.act); err != nil || reason != "" {
		if err != nil {
			reason = "could not check the state of action " + r.ActionID + ": " + err.Error()
		}
		e.finishRun(bk, end, store.StateHalted, "not started: "+reason)
		return
	}
	// A cancel that came after the last look at the locks: do not start.
	if err := e.stopCause(ctx); err != nil && !errors.Is(err, ErrShutdown) {
		e.finishRun(bk, end, store.StateCancelled, err.Error()+" while queued")
		return
	}
	// The check of the action and the start are two statements, and the saved
	// action can be disabled or deleted between them (a human clicks while the
	// lock is taken). The start repeats the check in its own UPDATE, so a run
	// never becomes running after the action was locked.
	if e.beforeStartRun != nil {
		e.beforeStartRun(runID)
	}
	savedID := ""
	if r.Kind == action.KindFixed && rc.act.Source == action.SourceSaved {
		savedID = r.ActionID
	}
	if ok, err := e.store.StartRun(bk, runID, savedID); !ok {
		e.logStoreErr("start run", runID, err)
		if cause := e.leave(ctx, w); cause != nil {
			e.finishRun(bk, end, store.StateCancelled, cause.Error()+" while queued")
			return
		}
		e.releaseRunLocks(bk, runID, r.ActionID)
		if err == nil && savedID != "" {
			// Either the run is not queued any more (cancelled: finishRun
			// changes nothing then) or the action was locked just now.
			if reason, rerr := e.unavailableReason(bk, r, rc.act); rerr == nil && reason != "" {
				e.finishRun(bk, end, store.StateHalted, "not started: "+reason)
			}
		}
		return
	}
	e.audit(bk, "system", "run_started", runID, r.ActionID, "")
	runCtxT, cancelT := context.WithTimeout(ctx, e.cfg.Limits.RunTimeoutMax.D())
	defer cancelT()

	state, msg := rc.runParts(runCtxT)
	e.conclude(bk, rc, end, state, msg)
}

// queuedTooLong is the message of a run that reached limits.queued_max_age.
func (e *Engine) queuedTooLong() string {
	return "queued for longer than limits.queued_max_age (" + e.cfg.Limits.QueuedMaxAge.D().String() + ")"
}

// queuedSince is when the run began to wait: its creation, or the decision
// when that is later (a request can wait for its approval for a day). A run
// without an approval counts from its creation, and so does a run whose
// approval cannot be read.
func (e *Engine) queuedSince(ctx context.Context, r *store.Run) time.Time {
	since := r.CreatedAt
	if ap, err := e.store.ApprovalByRun(ctx, r.ID); err == nil && ap.DecidedAt.After(since) {
		since = ap.DecidedAt
	}
	return since
}

// conclude records how a run that holds its locks ended: it closes the
// sessions, keeps or removes the work directories and finishes the run
// (finishRun, which releases the locks, except for those that are kept because
// a command may still run on their target). A run that waits for approk to come
// back (store.StateRestarting) is none of that: it keeps its sessions' work
// directories and its locks and is not finished.
func (e *Engine) conclude(bk context.Context, rc *runCtx, end runEnd, state, msg string) {
	r, runID := end.run, end.run.ID
	e.setPhase(rc.work, phaseFinishing)
	end.rc = rc
	if state == store.StateRestarting {
		deadline := time.Now().Add(e.cfg.Limits.RestartWait.D())
		wait := fmt.Sprintf("approk is restarting; the run continues with the test of the part after the restart (waits until %s)", deadline.UTC().Format("15:04:05 UTC"))
		ok, err := e.store.SetRestarting(bk, runID, deadline, wait, rc.unmarked...)
		e.logStoreErr("store restarting run", runID, err)
		if ok {
			rc.closeSessions(false)
			e.audit(bk, "system", "restarting", runID, r.ActionID, msg)
			e.writeRunJSON(bk, runID)
			return
		}
		state, msg = store.StateInterrupted, "approk shut down while the run was active; locks kept until released"
	}
	keep := state == store.StateReverted || state == store.StateHalted || state == store.StateInterrupted
	if rc.closeSessions(!keep) {
		keep = true // a work directory could not be removed: let the janitor retry
	}
	if keep {
		e.logStoreErr("store work directory cleanup time", runID, e.store.SetWorkdirCleanup(bk, runID, time.Now().Add(e.cfg.Retention.Workdir.D())))
	}
	e.finishRun(bk, end, state, msg)
}

// lockAll takes the locks of a run that holds the slot sl. A run that waits
// for one of the two does not hold the other: while a target is locked, the
// slot is free for other runs, and the locks are only taken with a slot. So
// every attempt waits for a slot again. Only the waits for a lock count for
// locks.wait_timeout.
//
// It returns an empty state when the run has its locks and its slot. Otherwise
// it has neither (an error of the store leaves the slot to the caller), and
// state and msg are the final state of the run, or quit is set when the
// service is shutting down and the run must stay as it is.
func (e *Engine) lockAll(ctx context.Context, sl *slot, runID string, all []string) (state, msg string, quit bool) {
	var waited time.Duration
	err := e.stopCause(ctx)
	for {
		switch {
		case errors.Is(err, ErrShutdown):
			return "", "", true
		case errors.Is(err, errWaitedTooLong):
			return store.StateQueuedTimeout, e.queuedTooLong(), false
		case err != nil:
			return store.StateCancelled, err.Error() + " while waiting for locks", false
		}
		// ctx is the run's context; a cancel is reported by the check above,
		// not as a lock error.
		holder, lerr := e.store.TryLock(context.WithoutCancel(ctx), runID, all)
		if lerr != nil {
			return store.StateHalted, "lock error: " + lerr.Error(), false
		}
		if holder == "" {
			return "", "", false
		}
		sl.free()
		if waited >= e.cfg.Locks.WaitTimeout.D() {
			return store.StateQueuedTimeout, "lock held by run " + holder, false
		}
		began := time.Now()
		select {
		case <-ctx.Done():
		case <-e.ctx.Done():
		case <-time.After(e.LockPoll):
		}
		waited += time.Since(began)
		err = sl.take(ctx) // looks for a stop first
	}
}

// partResult tracks what happened to a part for the revert path.
type partResult struct {
	rp      *store.RunPart
	changed bool // code started (the target may have changed)
	skipped bool
	// awaitRestart: the part restarts approk and approk is being stopped; the
	// run waits for the restart instead of ending.
	awaitRestart bool
	// restartTimedOut: approk was back, but the test of the restarting part
	// did not pass within limits.restart_wait.
	restartTimedOut bool
}

// runParts executes the parts in order and, on failure, walks back. A run
// that continues after a restart of approk starts at the restarting part.
func (rc *runCtx) runParts(ctx context.Context) (string, string) {
	results := make([]*partResult, len(rc.act.Parts))
	for i := range rc.act.Parts {
		results[i] = &partResult{rp: rc.run.Parts[i]}
	}
	first := 0
	if rc.resume != nil {
		first = rc.resume.at
		// What the parts before the restart did decides what a revert has to
		// undo: parts that ran their code changed something, the ones whose
		// precheck found the target reached did not.
		for i := range first {
			results[i].changed = results[i].rp.State == PartOK
			results[i].skipped = results[i].rp.State == PartSkipped
		}
	}
	failedAt, forceHalt, haltNote, bindingBroken := -1, false, "", false
	for i := first; i < len(rc.act.Parts); i++ {
		p := rc.act.Parts[i]
		if err := rc.verify(); err != nil {
			rc.runLog.Write([]byte("[approk] approval no longer valid: " + err.Error() + "\n")) //nolint:errcheck // best-effort run log; the failure is also stored as the part message
			failedAt, forceHalt, haltNote = i, true, "approval no longer valid: "+err.Error()
			results[i].rp.Message = haltNote
			if rc.resume != nil {
				bindingBroken = true
				if i == rc.resume.at {
					// Its code ran, and how it ended is not known.
					results[i].changed = true
					results[i].rp.State, results[i].rp.ExitCode = PartFailed, new(-1)
				}
			}
			break
		}
		ok, halt, note := rc.runPart(ctx, i, p, results[i])
		if !ok {
			failedAt = i
			if halt {
				forceHalt, haltNote = true, note
			}
			break
		}
	}
	if failedAt < 0 {
		return store.StateSucceeded, "all parts ok"
	}
	switch {
	case results[failedAt].awaitRestart:
		// The part restarts approk and approk is stopping: no revert, the run
		// keeps everything and continues with the test after the restart.
		rc.note("approk is stopping while part %s restarts it; the run waits for the restart", rc.act.Parts[failedAt].ID)
		return store.StateRestarting, "part " + rc.act.Parts[failedAt].ID + " restarts approk"
	case results[failedAt].restartTimedOut:
		rc.note("approk did not confirm the restart of part %s within limits.restart_wait; the run is interrupted and its locks are kept until a person releases them", rc.act.Parts[failedAt].ID)
		return store.StateInterrupted, "the restart of approk was not confirmed within limits.restart_wait; locks kept until released"
	}
	if shuttingDown(ctx) {
		// No revert while the service stops: the state of the target is
		// unknown, the run keeps its locks and a person decides.
		rc.note("approk shut down while the run was active; the run is interrupted and its locks are kept until a person releases them")
		return store.StateInterrupted, "approk shut down while the run was active; locks kept until released"
	}
	if bindingBroken {
		return rc.holdPath(ctx, failedAt, results, haltNote)
	}
	rc.e.setPhase(rc.work, phaseReverting)
	_, _ = rc.e.store.SetRunState(context.WithoutCancel(ctx), rc.run.ID, []string{store.StateRunning}, store.StateReverting, "")
	state, msg := rc.revertPath(ctx, failedAt, results)
	if forceHalt {
		state = store.StateHalted
		msg = haltNote + "; " + msg
	}
	return state, msg
}

// runPart runs precheck, backup, code and test of one part.
func (rc *runCtx) runPart(ctx context.Context, i int, p action.Part, res *partResult) (ok, halt bool, note string) {
	if rc.resume != nil && i == rc.resume.at {
		return rc.resumePart(ctx, i, p, res)
	}
	rp := res.rp
	cat := rc.cats[p.ID]
	rp.StartedAt = time.Now()
	rp.State = PartRunning
	rc.setPart(ctx, rp)
	defer func() {
		rp.FinishedAt = time.Now()
		rp.Sandbox = rc.sandbox[p.ID]
		rc.setPart(ctx, rp)
	}()
	fail := func(state, msg string) (bool, bool, string) {
		rp.State, rp.Message = state, msg
		return false, false, ""
	}

	s, err := rc.session(ctx, p.Executor)
	if err != nil {
		return fail(PartFailed, "executor: "+err.Error())
	}
	env, err := rc.withInputs(ctx, s, rc.baseEnv(p), inputNames(p.Inputs))
	if err != nil {
		return fail(PartFailed, "inputs: "+err.Error())
	}

	// 1. precheck
	if p.Precheck != "" {
		lw, err := rc.logFor(i, "precheck")
		if err != nil {
			return fail(PartFailed, err.Error())
		}
		r := rc.exec(ctx, s, p, executor.ModePrecheck, "precheck", p.Precheck, env, p.Timeout.D(), lw)
		lw.Close()
		if r.OK() {
			res.skipped = true
			rp.State = PartSkipped
			rc.setPart(ctx, rp)
			if p.Test == nil {
				rp.Message = "precheck: target already reached"
				return true, false, ""
			}
			tl, err := rc.logFor(i, "test")
			if err != nil {
				return fail(PartFailed, err.Error())
			}
			passed, attempts := rc.runTest(ctx, s, p, "test", p.Test, env, tl)
			tl.Close()
			rp.TestPassed, rp.TestAttempts = new(passed), attempts
			if passed {
				rp.Message = "precheck: target already reached"
				return true, false, ""
			}
			rp.Message = "precheck reported the target as reached, but the test did not confirm it"
			return false, true, "part " + p.ID + ": " + rp.Message
		}
	}

	// 2. backup (irreversible only, if enabled) before the first change.
	if cat == action.Irreversible && rc.backup && p.Backup != nil {
		rp.State = PartBackup
		rc.setPart(ctx, rp)
		lw, err := rc.logFor(i, "backup")
		if err != nil {
			return fail(PartFailed, err.Error())
		}
		benv, err := rc.withInputs(ctx, s, env, rc.outputsUpTo(i))
		if err != nil {
			lw.Close()
			return fail(PartFailed, "inputs: "+err.Error())
		}
		r := rc.exec(ctx, s, p, executor.ModeBackup, "backup", p.Backup.Run, benv, p.Backup.Timeout.D(), lw)
		passed := false
		if r.OK() {
			passed, _ = rc.runTest(ctx, s, p, "backup-test", p.Backup.Test, benv, lw)
		}
		rc.collectOutputs(ctx, p, lw)
		lw.Close()
		if !passed {
			return fail(PartFailed, "backup failed, part not started")
		}
	}

	// 3. code
	rp.State = PartRunning
	rc.setPart(ctx, rp)
	lw, err := rc.logFor(i, "run")
	if err != nil {
		return fail(PartFailed, err.Error())
	}
	res.changed = true
	if p.RestartsApprok {
		// From here on approk may stop at any moment. The state is stored
		// before the code starts, so even a stop that cannot be recorded
		// (SIGKILL) is recognised at the next start.
		rp.State, rp.Message = PartAwaitingRestart, "restarts approk: the run continues with the test after the restart"
		rc.setPart(ctx, rp)
	}
	r := rc.exec(ctx, s, p, executor.ModeRun, "run", p.Code, env, p.Timeout.D(), lw)
	rc.collectOutputs(ctx, p, lw)
	lw.Close()
	if p.RestartsApprok && (r.Detached || shuttingDown(ctx)) {
		// The restart is what stops approk, so how the code ended says
		// nothing: only the test after the restart decides.
		res.awaitRestart = true
		return false, false, ""
	}
	if p.RestartsApprok {
		rp.State, rp.Message = PartRunning, ""
	}
	rp.ExitCode = new(r.ExitCode)
	switch {
	case r.TimedOut:
		return fail(PartTimeout, "code timed out"+stopNote(r))
	case r.Canceled:
		return fail(PartFailed, "cancelled"+stopNote(r))
	case r.Err != nil:
		return fail(PartFailed, r.Err.Error())
	case r.ExitCode != 0:
		return fail(PartFailed, fmt.Sprintf("code exited with %d", r.ExitCode))
	}

	// 4. test (safe parts without a test: the exit code is the result)
	if p.Test != nil {
		rp.State = PartTesting
		rc.setPart(ctx, rp)
		tl, err := rc.logFor(i, "test")
		if err != nil {
			return fail(PartFailed, err.Error())
		}
		passed, attempts := rc.runTest(ctx, s, p, "test", p.Test, env, tl)
		tl.Close()
		rp.TestPassed, rp.TestAttempts = new(passed), attempts
		if !passed {
			if p.RestartsApprok && shuttingDown(ctx) {
				// Stopped during the test: the restart happens only now.
				rp.State, rp.Message = PartAwaitingRestart, "restarts approk: the run continues with the test after the restart"
				res.awaitRestart = true
				return false, false, ""
			}
			msg := "test failed"
			if ctx.Err() != nil {
				msg = "cancelled during test"
			}
			return fail(PartFailed, msg)
		}
	}
	rp.State = PartOK
	return true, false, ""
}

// revertPath walks back from the failed part. It reverts reversible parts
// that changed something, skips safe and skipped parts, and stops at the
// first irreversible part that changed something (halted).
func (rc *runCtx) revertPath(ctx context.Context, failedAt int, results []*partResult) (string, string) {
	var reverted, notReverted []string
	halted, haltMsg := false, ""
	for i := failedAt; i >= 0; i-- {
		p := rc.act.Parts[i]
		res := results[i]
		cat := rc.cats[p.ID]
		if halted {
			if res.changed && cat == action.Reversible {
				res.rp.State = PartNotReverted
				rc.setPart(ctx, res.rp)
				notReverted = append(notReverted, p.ID)
			}
			continue
		}
		if !res.changed || res.skipped || cat == action.Safe {
			continue
		}
		if cat == action.Irreversible {
			halted = true
			haltMsg = "stopped at irreversible part " + p.ID
			if rc.backup && p.Backup != nil {
				if s, ok := rc.sessions[p.Executor]; ok {
					haltMsg += fmt.Sprintf(" (backup ran in work directory %s on %s)", s.Workdir(), p.Executor)
				}
			}
			notReverted = append(notReverted, p.ID)
			continue
		}
		// reversible
		if ok := rc.revertPart(i, p, res); ok {
			reverted = append(reverted, p.ID)
		} else {
			halted = true
			haltMsg = fmt.Sprintf("revert of part %s failed", p.ID)
			notReverted = append(notReverted, p.ID)
		}
	}
	sort.Strings(reverted)
	summary := fmt.Sprintf("part %s failed; reverted: %s; not reverted: %s", rc.act.Parts[failedAt].ID, list(reverted), list(notReverted))
	if halted {
		return store.StateHalted, haltMsg + "; " + summary
	}
	return store.StateReverted, summary
}

// holdPath stops a run that continued after a restart of approk and whose
// approval no longer matches the configuration. Nothing is reverted: the
// archived revert scripts would run against the changed configuration, which
// is what the approval no longer covers. The parts that changed something
// stay as they are, reversible ones marked not_reverted so that the remaining
// revert (which checks the binding itself) can offer them to a person.
func (rc *runCtx) holdPath(ctx context.Context, failedAt int, results []*partResult, why string) (string, string) {
	ctx = context.WithoutCancel(ctx)
	var left []string
	for i := failedAt; i >= 0; i-- {
		p := rc.act.Parts[i]
		res := results[i]
		cat := rc.cats[p.ID]
		if !res.changed || res.skipped || cat == action.Safe {
			continue
		}
		if cat == action.Reversible {
			res.rp.State = PartNotReverted
			rc.setPart(ctx, res.rp)
		}
		left = append(left, p.ID)
	}
	sort.Strings(left)
	rc.note("the run was held without a revert: the approval no longer matches the configuration")
	return store.StateHalted, fmt.Sprintf("%s; the run continued after a restart of approk and nothing was run or reverted; changed and not reverted: %s", why, list(left))
}

func list(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

// revertPart runs the revert and its test. It uses its own context: a
// cancelled run must still be able to walk back.
func (rc *runCtx) revertPart(i int, p action.Part, res *partResult) bool {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rp := res.rp
	rp.State = PartReverting
	rc.setPart(ctx, rp)
	lw, err := rc.logFor(i, "revert")
	if err != nil {
		rp.State = PartRevertFailed
		rc.setPart(ctx, rp)
		return false
	}
	defer lw.Close()
	s, err := rc.session(ctx, p.Executor)
	if err != nil {
		lw.Note("executor: %v", err)
		rp.State = PartRevertFailed
		rc.setPart(ctx, rp)
		return false
	}
	// Revert gets the outputs of its own part and all earlier parts.
	env, err := rc.withInputs(ctx, s, rc.baseEnv(p), rc.outputsUpTo(i))
	if err != nil {
		lw.Note("inputs: %v", err)
		rp.State = PartRevertFailed
		rc.setPart(ctx, rp)
		return false
	}
	r := rc.exec(ctx, s, p, executor.ModeRevert, "revert", p.Revert.Run, env, p.Revert.Timeout.D(), lw)
	passed := false
	if r.OK() {
		passed, _ = rc.runTest(ctx, s, p, "revert-test", p.Revert.Test, env, lw)
	}
	if passed {
		rp.State, rp.Reverted = PartReverted, true
	} else {
		rp.State = PartRevertFailed
	}
	rc.setPart(ctx, rp)
	return passed
}

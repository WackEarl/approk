package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// A part with restarts_approk restarts approk itself. The run does not end
// when approk stops during that part: it goes to the state "restarting" and
// keeps its locks. At the next start approk takes it up again: it reopens the
// work directories on the targets, reads back the outputs of the parts
// before, runs the test of the restarting part (with its usual retries, but
// not longer than limits.restart_wait after the stop) and continues with the
// remaining parts. The code of the restarting part is not run again, and its
// exit code decides nothing: the connection to the target may have died with
// approk, only the test says whether the restart worked.
//
// What the resumed run runs is what was approved: the action comes from the
// archive of the run, its parameters from the stored run, and before every
// part, the restarting one included, the binding hash of the approval is
// checked again against the current configuration. A change in between (a
// target, an executor, a sandbox setting) halts the run, and unlike in a run
// that never stopped, nothing is reverted either: the archived revert
// scripts would run against the changed configuration. The parts that
// changed something are marked not_reverted for a person to decide (the
// remaining revert checks the binding again). Nothing that was not approved
// runs, and no revert runs against what was not approved.

// restartReconnectEvery is the pause between attempts to reopen a work
// directory on the target while it is not reachable yet (tests shorten it).
var restartReconnectEvery = 2 * time.Second

// resumeInfo says where a resumed run continues.
type resumeInfo struct {
	at       int       // index of the restarting part
	deadline time.Time // end of the wait (limits.restart_wait after the stop)
}

// restartingPart returns the index of the part of r that waits for the
// restart, or -1.
func restartingPart(r *store.Run) int {
	for i, p := range r.Parts {
		if p.State == PartAwaitingRestart {
			return i
		}
	}
	return -1
}

// recoverRestarts runs at the start of the service. Runs that were running
// when approk was stopped hard (killed before it could record the wait) and
// whose restarting part had started are moved to "restarting" like a clean
// stop would have done; then every restarting run is taken up. It must run
// before MarkInterrupted, which would end such runs as interrupted.
func (e *Engine) recoverRestarts(ctx context.Context) error {
	ids, err := e.store.MarkRestarting(ctx, time.Now().Add(e.cfg.Limits.RestartWait.D()))
	if err != nil {
		return err
	}
	for _, id := range ids {
		e.audit(ctx, "system", "restarting", id, "", "approk stopped while the run restarts it")
	}
	return nil
}

// resumeRestarting takes up the runs that wait for approk to come back. They
// get their slots before all other runs (see queueResuming).
func (e *Engine) resumeRestarting(ctx context.Context) error {
	runs, err := e.store.ListRuns(ctx, store.RunFilter{States: []string{store.StateRestarting}, Limit: 1000})
	if err != nil {
		return err
	}
	e.queueResuming(len(runs))
	for _, r := range runs {
		e.wg.Go(func() {
			sl := &slot{e: e, resuming: true}
			defer sl.leaveQueue() // when it ends without a slot
			e.resumeRun(r.ID, sl)
		})
	}
	return nil
}

// restartCancelled follows "cancelled by <actor>" in the message of a run that
// was cancelled in the state restarting.
const restartCancelled = " while the run waited for the restart of approk"

// abandonRestart ends a restarting run that does not continue: interrupted,
// locks kept, like a run that was active when approk stopped, because
// something may still run on the target. It reports whether it ended the run
// (false without an error: the run is not restarting any more); only then the
// end is announced. An error is logged and means that nothing changed.
func (e *Engine) abandonRestart(bk context.Context, r *store.Run, why string) (bool, error) {
	msg := why + "; locks kept until released"
	if ok, err := e.storeEnd(bk, r, []string{store.StateRestarting}, store.StateInterrupted, msg); !ok {
		return false, err
	}
	for _, p := range r.Parts {
		if p.State == PartAwaitingRestart {
			p.Message = why
			p.FinishedAt = time.Now()
			if err := e.store.UpdatePart(bk, r.ID, p); err != nil {
				e.log.Error("update part", "run", r.ID, "error", err)
			}
		}
	}
	e.logStoreErr("store work directory cleanup time", r.ID, e.store.SetWorkdirCleanup(bk, r.ID, time.Now().Add(e.cfg.Retention.Workdir.D())))
	e.audit(bk, "system", "interrupted", r.ID, r.ActionID, why)
	e.audit(bk, "system", "run_finished", r.ID, r.ActionID, store.StateInterrupted+": "+msg)
	e.writeRunJSON(bk, r.ID)
	e.emit(Event{Name: EventRunFinished, RunID: r.ID})
	return true, nil
}

// resumeRun takes up a restarting run, with sl as its slot. When it does not come to continue it,
// the run stays restarting for the next start, unless it was cancelled.
func (e *Engine) resumeRun(runID string, sl *slot) {
	bk := e.detached()
	ctx, cancel := context.WithCancelCause(bk)
	defer cancel(nil)
	w := &activeWork{runID: runID, cancel: cancel}
	if e.register(w) != nil {
		return // shutting down: the run stays restarting
	}
	defer e.unregister(w)

	r, err := e.store.GetRun(bk, runID)
	if err != nil || r.State != store.StateRestarting {
		return
	}
	if e.continueRestarting(ctx, w, r, sl) {
		return
	}
	if cause := e.leave(ctx, w); cause != nil {
		_, _ = e.abandonRestart(bk, r, cause.Error()+restartCancelled) // logs its error
	}
}

// continueRestarting waits for a slot and runs the rest of a restarting run.
// The run holds its locks already. It reports false when it left the run as it
// was.
func (e *Engine) continueRestarting(ctx context.Context, w *activeWork, r *store.Run, sl *slot) bool {
	bk, runID := e.detached(), r.ID
	abandon := func(why string) bool {
		e.setPhase(w, phaseFinishing)
		ok, _ := e.abandonRestart(bk, r, why) // logs its error
		return ok
	}
	deadline, err := e.store.RestartDeadline(bk, runID)
	if err != nil {
		e.logStoreErr("read restart deadline", runID, err)
		return false
	}
	if deadline.IsZero() {
		deadline = time.Now().Add(e.cfg.Limits.RestartWait.D())
	}
	at := restartingPart(r)
	if at < 0 {
		return abandon("the run waits for a restart, but no part is restarting approk")
	}
	if time.Now().After(deadline) {
		return abandon("approk was not back within limits.restart_wait")
	}
	defer sl.free()
	if sl.take(ctx) != nil {
		return false
	}
	rc, err := e.prepareRun(bk, r, false)
	if err != nil {
		return abandon("the run could not be taken up again: " + err.Error())
	}
	defer rc.runFile.Close()
	rc.work, rc.resume = w, &resumeInfo{at: at, deadline: deadline}
	if e.stopCause(ctx) != nil {
		return false // the last look: a later cancel is one of a running run
	}
	if ok, err := e.store.ResumeRun(bk, runID); !ok {
		e.logStoreErr("resume run", runID, err)
		return false
	}
	e.audit(bk, "system", "run_resumed", runID, r.ActionID, "part "+rc.act.Parts[at].ID)
	rc.note("approk is back; the run continues with the test of part %s", rc.act.Parts[at].ID)
	runCtxT, cancelT := context.WithTimeout(ctx, e.cfg.Limits.RunTimeoutMax.D())
	defer cancelT()
	state, msg := rc.runParts(runCtxT)
	e.conclude(bk, rc, runEnd{work: w, run: r, from: []string{store.StateRunning, store.StateReverting}}, state, msg)
	return true
}

// resumePart continues the restarting part: it reopens the session, reads
// back the outputs of the parts up to this one, and runs the test.
func (rc *runCtx) resumePart(ctx context.Context, i int, p action.Part, res *partResult) (ok, halt bool, note string) {
	rp := res.rp
	res.changed = true // its code ran before approk stopped
	if rp.ExitCode == nil {
		// How the code ended is not known (approk was gone); -1 as for any
		// run that was cut off. It also lets the remaining revert list an
		// irreversible restarting part among those that stay changed.
		rp.ExitCode = new(-1)
	}
	defer func() {
		rp.FinishedAt = time.Now()
		rp.Sandbox = rc.sandbox[p.ID]
		rc.setPart(ctx, rp)
	}()
	fail := func(state, msg string) (bool, bool, string) {
		rp.State, rp.Message = state, msg
		return false, false, ""
	}
	// Whatever happens here is bounded by the wait that began when approk
	// stopped.
	wctx, cancel := context.WithDeadline(ctx, rc.resume.deadline)
	defer cancel()
	late := func() bool { return wctx.Err() != nil && ctx.Err() == nil }
	notBack := func(err error) (bool, bool, string) {
		if late() {
			res.restartTimedOut = true
			rp.State, rp.Message = PartTimeout, "approk was back, but the target did not answer within limits.restart_wait: "+err.Error()
			return false, false, ""
		}
		return fail(PartFailed, "after the restart: "+err.Error())
	}
	rp.State, rp.Message = PartTesting, "approk is back; testing"
	rc.setPart(ctx, rp)

	s, err := rc.reconnect(wctx, p.Executor)
	if err != nil {
		return notBack(err)
	}
	if err := rc.waitCodeEnded(wctx, p.Executor); err != nil {
		return notBack(err)
	}
	rc.reloadOutputs(wctx, i)
	// A failure here ends the part failed and starts the revert path, which
	// then sees the outputs that reloadOutputs has read so far.
	env, err := rc.withInputs(wctx, s, rc.baseEnv(p), inputNames(p.Inputs))
	if err != nil {
		return notBack(err)
	}
	tl, err := rc.logFor(i, "test")
	if err != nil {
		return fail(PartFailed, err.Error())
	}
	passed, attempts := rc.runTest(wctx, s, p, "test", p.Test, env, tl)
	tl.Close()
	rp.TestPassed, rp.TestAttempts = new(passed), attempts
	if !passed {
		switch {
		case p.RestartsApprok && shuttingDown(ctx):
			// Stopped again before the test could pass: wait for the next start.
			rp.State, rp.Message = PartAwaitingRestart, "restarts approk: the run continues with the test after the restart"
			res.awaitRestart = true
			return false, false, ""
		case late():
			res.restartTimedOut = true
			rp.State, rp.Message = PartTimeout, "the test did not pass within limits.restart_wait"
			return false, false, ""
		}
		msg := "test failed after the restart"
		if ctx.Err() != nil {
			msg = "cancelled during the test after the restart"
		}
		return fail(PartFailed, msg)
	}
	rc.collectOutputs(wctx, p, tl)
	rp.State, rp.Message = PartOK, "the test confirmed the restart"
	return true, false, ""
}

// reconnect reopens the work directory of the run on an executor, trying
// again while the target is not reachable (it may restart together with
// approk) until ctx ends.
func (rc *runCtx) reconnect(ctx context.Context, alias string) (executor.Session, error) {
	for {
		s, err := rc.session(ctx, alias)
		if err == nil {
			return s, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w (last error: %w)", context.Cause(ctx), err)
		case <-time.After(restartReconnectEvery):
		}
	}
}

// waitCodeEnded waits until the code of the restarting part has ended on its
// target. The ssh executor leaves it running on the target when approk stops,
// and the rest of the restart script may still be running when approk is back.
// The test, the parts after it, the release of the locks and the removal of
// the work directory must not run while it does. Executors that do not keep
// processes (docker and the others) answer that nothing runs. A target that
// cannot be asked is not waited for.
func (rc *runCtx) waitCodeEnded(ctx context.Context, alias string) error {
	ex, ok := rc.e.execs[alias]
	if !ok {
		return nil
	}
	for first := true; ; first = false {
		running, _, err := ex.Status(ctx, rc.run.ID)
		if err != nil {
			if ctx.Err() == nil {
				rc.note("the target cannot say whether the restart code has ended: %v", err)
			}
			return nil
		}
		if !running {
			return nil
		}
		if first {
			rc.note("the code of the restarting part still runs on the target; waiting for it to end")
		}
		select {
		case <-ctx.Done():
			return errors.New("the code that restarts approk was still running on the target")
		case <-time.After(restartReconnectEvery):
		}
	}
}

// reloadOutputs reads back the declared outputs of the parts up to part
// upTo from the work directories on the targets: they were kept in memory
// only, and the work directories survive approk. An output that cannot be
// read is left out, as in a run that never stopped (a later part that needs
// it fails on its own).
func (rc *runCtx) reloadOutputs(ctx context.Context, upTo int) {
	for j := 0; j <= upTo; j++ {
		p := rc.act.Parts[j]
		if len(p.Outputs) == 0 {
			continue
		}
		s, err := rc.session(ctx, p.Executor)
		if err != nil {
			rc.note("outputs of part %s cannot be read back: %v", p.ID, err)
			continue
		}
		for _, n := range p.Outputs {
			v, err := s.Get(ctx, "out/"+n, rc.e.cfg.Limits.MaxValueBytes)
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					rc.note("output %s of part %s is not available: %v", n, p.ID, err)
				}
				continue
			}
			rc.outputs[n] = v
		}
	}
}

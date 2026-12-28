package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// RevertPlan describes what the button "Start remaining revert" of a
// halted run would do.
type RevertPlan struct {
	// Parts are the IDs of the parts that are reverted, in the order of the
	// revert (the last part first). Empty when there is nothing to revert.
	Parts []string `json:"parts"`
	// Irreversible lists the irreversible parts that changed something and
	// stay as they are: a revert never touches them.
	Irreversible []string `json:"irreversible,omitempty"`
	// Blocked is the reason the revert cannot be started, if there is one.
	Blocked string `json:"blocked,omitempty"`
	// Plan identifies this exact plan. The confirmation carries it, so a
	// run that changed in between is never reverted by an old confirmation.
	Plan string `json:"plan,omitempty"`
}

// Available reports whether the revert can be started.
func (p RevertPlan) Available() bool { return len(p.Parts) > 0 && p.Blocked == "" }

// remainingParts returns the indexes of the parts that still need their
// revert, last part first: reversible parts that completed or failed
// halfway and whose revert has not run (not_reverted) or did not pass
// (revert_failed).
func remainingParts(r *store.Run) []int {
	var idx []int
	for i, p := range slices.Backward(r.Parts) {
		if p.Category == string(action.Reversible) && (p.State == PartNotReverted || p.State == PartRevertFailed) {
			idx = append(idx, i)
		}
	}
	return idx
}

// changedIrreversible lists the irreversible parts that ran their code.
func changedIrreversible(r *store.Run) []string {
	var ids []string
	for _, p := range r.Parts {
		if p.Category != string(action.Irreversible) || p.ExitCode == nil {
			continue
		}
		switch p.State {
		case PartOK, PartFailed, PartTimeout:
			ids = append(ids, p.PartID)
		}
	}
	return ids
}

// RemainingRevert computes the revert plan of a run. Only halted runs have
// one.
func (e *Engine) RemainingRevert(r *store.Run) RevertPlan {
	var plan RevertPlan
	if r.State != store.StateHalted {
		return plan
	}
	idx := remainingParts(r)
	if len(idx) == 0 {
		return plan
	}
	var state []string
	for _, i := range idx {
		plan.Parts = append(plan.Parts, r.Parts[i].PartID)
		state = append(state, r.Parts[i].PartID+"="+r.Parts[i].State)
	}
	plan.Irreversible = changedIrreversible(r)
	sum := sha256.Sum256([]byte(r.ID + "|" + r.State + "|" + strings.Join(state, ",")))
	plan.Plan = hex.EncodeToString(sum[:8])
	plan.Blocked = e.revertBlocked(r, idx)
	return plan
}

// revertBlocked explains why a halted run cannot be reverted any more, or
// returns an empty string. A change of the configuration since the run
// counts: the approval of the run was bound to it.
func (e *Engine) revertBlocked(r *store.Run, idx []int) string {
	if r.WorkdirCleanupAt.IsZero() {
		return "the work directory of the run was removed, so the revert has no inputs any more"
	}
	if changes := e.isolationChanges(r); len(changes) > 0 {
		return "the configuration changed since the run (" + strings.Join(changes, "; ") + ")"
	}
	for _, i := range idx {
		if e.execs[r.Parts[i].Executor] == nil {
			return fmt.Sprintf("executor %q of part %s is not configured any more", r.Parts[i].Executor, r.Parts[i].PartID)
		}
	}
	a, err := LoadArchivedAction(r)
	if err != nil {
		return "the archived action cannot be read: " + err.Error()
	}
	params, err := e.runParams(r)
	if err != nil {
		return "the parameters of the run cannot be read: " + err.Error()
	}
	targets, _, err := e.resolveTargets(a, params)
	if err != nil {
		return "the targets cannot be resolved: " + err.Error()
	}
	cats := map[string]action.Category{}
	for _, p := range r.Parts {
		cats[p.PartID] = action.Category(p.Category)
	}
	got := action.BindingHash(r.CodeHash, a, params, targets, e.isolation(a), action.Decision{Categories: cats, BackupEnabled: r.BackupEnabled})
	if r.BindingHash != "" && got != r.BindingHash {
		return "the configuration changed since the run (binding hash differs)"
	}
	return ""
}

// StartRemainingRevert starts the revert of the parts that were not
// reverted when a run halted, in reverse order. Only a signed-in approver
// or admin can do it, and only with the confirmation of the exact plan
// they were shown. The state change from halted to reverting is atomic, so
// a second request (double click, second tab) never starts a second revert.
func (e *Engine) StartRemainingRevert(ctx context.Context, runID string, u *store.User, plan string, confirmed bool) error {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return ErrForbidden
	}
	if !confirmed {
		return &action.ValidationError{Problems: []string{"the remaining revert needs the confirmation"}}
	}
	r, err := e.store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	actor := "user:" + u.Username
	if r.State != store.StateHalted {
		return fmt.Errorf("%w: run is %s", ErrConflict, r.State)
	}
	p := e.RemainingRevert(r)
	switch {
	case len(p.Parts) == 0:
		return fmt.Errorf("%w: nothing is left to revert", ErrConflict)
	case p.Blocked != "":
		e.audit(ctx, actor, "revert_refused", r.ID, r.ActionID, p.Blocked)
		return fmt.Errorf("%w: remaining revert refused: %s", ErrConflict, p.Blocked)
	case plan == "" || plan != p.Plan:
		return fmt.Errorf("%w: the remaining parts changed since the confirmation was shown, reload the run", ErrConflict)
	}
	// The revert is registered before the state changes: from the moment the
	// run is reverting, Cancel and Shutdown reach it.
	rctx, cancel := context.WithCancelCause(e.detached())
	w := &activeWork{runID: r.ID, cancel: cancel}
	if err := e.register(w); err != nil {
		cancel(nil)
		return err
	}
	msg := "remaining revert of " + strings.Join(p.Parts, ", ") + " started by " + u.Username
	ok, err := e.store.SetRunState(ctx, r.ID, []string{store.StateHalted}, store.StateReverting, msg)
	if err == nil && !ok {
		err = fmt.Errorf("%w: another revert of this run was started first", ErrConflict)
	}
	if err != nil {
		e.unregister(w)
		cancel(nil)
		return err
	}
	// The work directory is needed until the revert is done: push its
	// cleanup out, so the janitor leaves it alone (and still removes it
	// later if the service dies before the revert ends).
	e.logStoreErr("store work directory cleanup time", r.ID, e.store.SetWorkdirCleanup(ctx, r.ID, time.Now().Add(e.cfg.Retention.Workdir.D())))
	e.audit(ctx, actor, "revert_started", r.ID, r.ActionID, "parts: "+strings.Join(p.Parts, ", ")+"; irreversible parts stay: "+list(p.Irreversible))
	e.writeRunJSON(ctx, r.ID)
	e.wg.Go(func() { e.walkBackRemaining(rctx, w, r.Message) })
	return nil
}

// haltedBefore returns what is worth keeping of msg, the message of a halted
// run, in the message of its next remaining revert, so that it does not grow
// with every attempt. Attempts that did not start are left out. With first,
// so are attempts that ran something, and why the run halted at first is left.
func haltedBefore(msg string, first bool) string {
	for strings.HasPrefix(msg, "remaining revert") && (first || !strings.HasPrefix(msg, remainingDetail)) {
		_, msg, _ = strings.Cut(msg, haltedBeforeMark)
		msg = strings.TrimSuffix(msg, ")")
	}
	return msg
}

// walkBackRemaining walks back over the parts that were not reverted. w is its
// registered entry and ctx the context that Cancel and Shutdown end through
// it; earlier is the message of the run from when it halted. When it is
// stopped before the first script, or the inputs of the reverts cannot be
// read, the run is halted again, so that a person can start another attempt.
func (e *Engine) walkBackRemaining(ctx context.Context, w *activeWork, earlier string) {
	defer w.cancel(nil)
	defer e.unregister(w)
	runID := w.runID
	bk := e.detached() // records the outcome

	r, err := e.store.GetRun(bk, runID)
	if err != nil || r.State != store.StateReverting {
		return
	}
	end := runEnd{work: w, run: r, from: []string{store.StateReverting}, remaining: true, earlier: haltedBefore(earlier, false)}

	stopped := func(cause error) {
		msg := "remaining revert " + cause.Error() + " before it started"
		if errors.Is(cause, ErrShutdown) {
			msg = "remaining revert not started: " + cause.Error()
		}
		e.finishRun(bk, end, store.StateHalted, msg)
	}
	sl := &slot{e: e}
	defer sl.free()
	if err := sl.take(ctx); err != nil {
		stopped(err)
		return
	}
	rc, err := e.prepareRun(bk, r, false)
	if err != nil {
		e.finishRun(bk, end, store.StateHalted, "remaining revert could not start: "+err.Error())
		return
	}
	defer rc.runFile.Close()
	if err := rc.verify(); err != nil {
		e.audit(bk, "system", "revert_refused", runID, r.ActionID, err.Error())
		e.finishRun(bk, end, store.StateHalted, "remaining revert refused, the configuration changed since the run: "+err.Error())
		return
	}
	if state, msg, quit := e.lockAll(ctx, sl, runID, rc.locks); quit {
		stopped(ErrShutdown)
		return
	} else if state != "" {
		e.finishRun(bk, end, store.StateHalted, "remaining revert not started: "+msg)
		return
	}

	// The outputs are read while the revert can still be stopped. A stop is
	// looked for before the error of the reading, which it may have caused.
	// The work directories stay: the next attempt needs them.
	loadErr := rc.loadOutputs(ctx)
	if err := e.beginRevert(ctx, w); err != nil {
		rc.closeSessions(false)
		stopped(err)
		return
	}
	if loadErr != nil {
		rc.closeSessions(false)
		e.finishRun(bk, end, store.StateHalted, "remaining revert not started: "+loadErr.Error())
		return
	}
	state, msg := rc.revertRemaining()
	rc.closeSessions(false)
	end.earlier, end.rc = haltedBefore(earlier, true), rc
	e.finishRun(bk, end, state, msg)
}

// revertRemaining reverts the parts left over by a halted run, last part
// first, and stops at the first revert that does not pass. Irreversible
// parts are never touched.
func (rc *runCtx) revertRemaining() (string, string) {
	idx := remainingParts(rc.run)
	var reverted, failed, left []string
	for n, i := range idx {
		p := rc.act.Parts[i]
		res := &partResult{rp: rc.run.Parts[i], changed: true}
		if ok := rc.revertPart(i, p, res); ok {
			reverted = append(reverted, p.ID)
			continue
		}
		failed = append(failed, p.ID)
		for _, j := range idx[n+1:] {
			left = append(left, rc.act.Parts[j].ID)
		}
		break
	}
	summary := fmt.Sprintf(remainingDetail+"reverted: %s; revert failed: %s; not reverted: %s", list(reverted), list(failed), list(left))
	stays := changedIrreversible(rc.run)
	if len(stays) > 0 {
		summary += "; irreversible parts stay changed: " + list(stays)
	}
	switch {
	case len(failed) > 0:
		return store.StateHalted, summary
	case len(stays) > 0:
		return store.StateHaltedReverted, summary
	}
	return store.StateReverted, summary
}

// loadOutputs reads the declared outputs back from the kept work directories,
// up to the last part that is left to revert: a revert needs those of its own
// part and of the parts before it. An output that is not there for good is
// noted and left out, as in a run that never stopped. An error means that an
// output could not be read, so that a revert would run without its input.
func (rc *runCtx) loadOutputs(ctx context.Context) error {
	idx := remainingParts(rc.run)
	if len(idx) == 0 {
		return nil
	}
	for _, p := range rc.act.Parts[:idx[0]+1] {
		for _, n := range p.Outputs {
			v, err := rc.readOutput(ctx, p.Executor, n)
			if errors.Is(err, executor.ErrOutputUnavailable) {
				rc.note("output %s of %s not available: %v", n, p.ID, err)
				continue
			} else if err != nil {
				return errors.New(rc.mask(fmt.Sprintf("output %s of part %s cannot be read: %v", n, p.ID, err)))
			}
			rc.outputs[n] = v
		}
	}
	return nil
}

// mask hides the secrets of the run in s.
func (rc *runCtx) mask(s string) string {
	if rc.masker == nil { // the run has no secrets
		return s
	}
	return rc.masker.Replace(s)
}

// note writes a line of the service to the run log, with secrets masked.
func (rc *runCtx) note(format string, args ...any) {
	_, _ = rc.runLog.Write([]byte(rc.mask("[approk] "+fmt.Sprintf(format, args...)) + "\n"))
}

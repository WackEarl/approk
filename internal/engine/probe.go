package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
)

// Probe states.
const (
	// ProbeOK: every check of the probe passed.
	ProbeOK = "ok"
	// ProbeFailed: the probe ran and a check said no (a container that is
	// not running, an unexpected response).
	ProbeFailed = "failed"
	// ProbeUnknown: the probe could not tell (error, timeout).
	ProbeUnknown = "unknown"
)

// Limits of the live status.
const (
	// probeMinInterval is the shortest time between two runs of a probe,
	// also when a client asks for a fresh result.
	probeMinInterval = 5 * time.Second
	// probeParallel is how many probes run at the same time.
	probeParallel = 4
	probeLogLimit = 8 << 10
	probeDetail   = 300
)

// ProbeResult is the last result of a status probe.
type ProbeResult struct {
	// Key is "alias/name".
	Key   string `json:"key"`
	Title string `json:"title"`
	State string `json:"state"`
	// Detail says what the probe saw, or why the state is unknown. It never
	// contains secrets: executors keep them out of their output.
	Detail    string    `json:"detail"`
	CheckedAt time.Time `json:"checked_at"`
	// Cached is true when the result came from an earlier run.
	Cached bool `json:"cached"`
}

// ErrNoProbe is returned for a probe that is not configured.
var ErrNoProbe = errors.New("no such status probe")

type probeEntry struct {
	key   string
	alias string
	probe config.Probe
	res   atomic.Pointer[ProbeResult]
	run   chan struct{} // holds a token while the probe runs; others wait and reuse its result
}

// probes keeps the results of the status probes: one run per probe at a
// time, a result is reused for the cache time of the probe, and at most
// probeParallel probes run at once.
type probes struct {
	mu      sync.Mutex
	entries map[string]*probeEntry
	sem     chan struct{}
	now     func() time.Time
}

func newProbes() *probes {
	return &probes{entries: map[string]*probeEntry{}, sem: make(chan struct{}, probeParallel), now: time.Now}
}

func (e *Engine) probeEntry(key string) *probeEntry {
	alias, name, _ := strings.Cut(key, "/")
	c, ok := e.cfg.Executors[alias]
	pr, found := c.Probes[name]
	if !ok || !found || e.execs[alias] == nil {
		return nil
	}
	e.probes.mu.Lock()
	defer e.probes.mu.Unlock()
	if en := e.probes.entries[key]; en != nil {
		return en
	}
	en := &probeEntry{key: key, alias: alias, probe: pr, run: make(chan struct{}, 1)}
	e.probes.entries[key] = en
	return en
}

// ProbeKeys lists the status probes that actions show (only YAML actions
// have any).
func (e *Engine) ProbeKeys() []string {
	set := map[string]bool{}
	for _, a := range e.Catalog().Actions {
		for _, k := range ActionProbes(a) {
			set[k] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// ActionProbes returns the status probes of a fixed action from a YAML
// file. Saved actions have none.
func ActionProbes(a *action.Action) []string {
	if a.Source == action.SourceSaved || a.Kind != action.KindFixed {
		return nil
	}
	return a.Status
}

// ProbeTitle returns the label of a probe.
func (e *Engine) ProbeTitle(key string) string {
	en := e.probeEntry(key)
	if en == nil {
		return key
	}
	return probeTitle(en)
}

func probeTitle(en *probeEntry) string {
	if en.probe.Title != "" {
		return en.probe.Title
	}
	_, name, _ := strings.Cut(en.key, "/")
	return name
}

// ProbeCached returns the last result of a probe without running it.
func (e *Engine) ProbeCached(key string) (ProbeResult, bool) {
	en := e.probeEntry(key)
	if en == nil {
		return ProbeResult{}, false
	}
	if r := en.res.Load(); r != nil {
		out := *r
		out.Cached = true
		return out, true
	}
	return ProbeResult{}, false
}

// Probe returns the result of a status probe. A result younger than the
// cache time of the probe is reused. With refresh, a result older than the
// minimum interval (5 s) is replaced even if the cache time has not passed.
// Concurrent calls for one probe share one run. The probe only reads: it
// needs no approval and nothing in it can be set by the caller.
func (e *Engine) Probe(ctx context.Context, key string, refresh bool) (ProbeResult, error) {
	en := e.probeEntry(key)
	if en == nil {
		return ProbeResult{}, ErrNoProbe
	}
	fresh := func() (ProbeResult, bool) {
		r := en.res.Load()
		if r == nil {
			return ProbeResult{}, false
		}
		age := e.probes.now().Sub(r.CheckedAt)
		ttl := en.probe.Cache.D()
		if ttl == 0 {
			ttl = config.DefaultProbeCache
		}
		if refresh {
			ttl = probeMinInterval
		}
		if age < ttl {
			out := *r
			out.Cached = true
			return out, true
		}
		return ProbeResult{}, false
	}
	if r, ok := fresh(); ok {
		return r, nil
	}
	// Wait for a run that is already under way instead of starting a second.
	select {
	case en.run <- struct{}{}:
	case <-ctx.Done():
		return ProbeResult{}, ctx.Err()
	}
	defer func() { <-en.run }()
	if r, ok := fresh(); ok {
		return r, nil
	}
	res := e.runProbe(en)
	en.res.Store(&res)
	return res, nil
}

// runProbe runs the code of a probe once and turns the outcome into a result.
func (e *Engine) runProbe(en *probeEntry) (res ProbeResult) {
	res = ProbeResult{Key: en.key, Title: probeTitle(en), State: ProbeUnknown}
	defer func() {
		if r := recover(); r != nil {
			res.State, res.Detail = ProbeUnknown, "the probe failed unexpectedly"
			e.log.Error("status probe panicked", "probe", en.key, "panic", fmt.Sprint(r))
		}
		res.CheckedAt = e.probes.now()
	}()
	timeout := en.probe.Timeout.D()
	if timeout == 0 {
		timeout = config.DefaultProbeTimeout
	}
	// Concurrent callers share one probe run, so it must not depend on the
	// context of the caller that happened to start it; a shutdown stops it.
	ctx, cancel := context.WithTimeout(e.ctx, timeout+time.Second)
	defer cancel()
	select {
	case e.probes.sem <- struct{}{}:
		defer func() { <-e.probes.sem }()
	case <-ctx.Done():
		res.Detail = "no free probe slot in time"
		return res
	}
	ex := e.execs[en.alias]
	d, ok := ex.(executor.Declarative)
	if !ok {
		res.Detail = "the executor has no status probes"
		return res
	}
	// The code was checked when the executor was created; check again so a
	// changed or replaced executor cannot turn a probe into an action.
	if rc, ok := ex.(executor.ReadOnlyChecker); !ok || rc.CheckReadOnly(en.probe.Code) != nil {
		res.Detail = "the probe code is not read-only"
		return res
	}
	sess, err := ex.Prepare(ctx, "probe-"+strings.ReplaceAll(en.key, "/", "-"))
	if err != nil {
		res.Detail = cleanDetail("cannot start the probe: " + err.Error())
		return res
	}
	defer func() {
		// The work directory is removed even when the probe was cancelled or
		// timed out, but a target that stopped answering must not hold the
		// probe slot for good.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_ = sess.Close(cctx, true)
	}()
	var out limitedBuffer
	out.limit = probeLogLimit
	r, err := sess.Exec(ctx, executor.ExecRequest{
		Mode: executor.ModeTest, Part: "probe", Language: d.Language(), Code: en.probe.Code, Timeout: timeout,
	}, &out)
	switch {
	case err != nil:
		res.Detail = cleanDetail(err.Error())
	case r.Err != nil:
		res.Detail = cleanDetail(r.Err.Error())
	case r.TimedOut:
		res.Detail = fmt.Sprintf("timed out after %s", timeout)
	case r.Canceled:
		res.Detail = "cancelled"
	case r.ExitCode == 0:
		res.State, res.Detail = ProbeOK, probeSummary(out.String())
	default:
		res.State, res.Detail = ProbeFailed, probeSummary(out.String())
	}
	return res
}

// probeSummary condenses the output of a probe: the last lines that say
// what the check saw, without the lines that name the request, connection
// or tool call.
func probeSummary(log string) string {
	var lines []string
	for l := range strings.SplitSeq(log, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "sending ") && !strings.HasPrefix(l, "connecting to MCP server ") && !strings.HasPrefix(l, "calling tool ") {
			lines = append(lines, l)
		}
	}
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return cleanDetail(strings.Join(lines, " · "))
}

// cleanDetail makes text safe for one line of the UI: no control
// characters, collapsed spaces, limited length.
func cleanDetail(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > probeDetail {
		s = string(r[:probeDetail]) + "…"
	}
	return s
}

// limitedBuffer keeps the first limit bytes and drops the rest. The probe
// summary reads the last lines of what was kept, which is enough for the
// short output of a check.
type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

package action

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// ValidationError lists every problem found in a definition.
type ValidationError struct {
	Problems []string `json:"problems"`
}

func (e *ValidationError) Error() string {
	return "validation failed: " + strings.Join(e.Problems, "; ")
}

// Linter checks scripts. Syntax errors block, findings are warnings.
type Linter interface {
	Check(language, code string) (warnings []string, syntaxErr error)
}

// ExecutorInfo describes a configured executor alias for validation.
type ExecutorInfo struct {
	AllowAdhoc bool
	// Language and Plan are set for executors that do not run scripts but
	// a small declarative language of their own (for example docker).
	// Every script of such a part must use Language; Plan checks it and is
	// used instead of the linter. Such parts cannot pass values (inputs,
	// outputs).
	Language string
	Plan     func(code string) ([]string, error)
	// Params lists the action parameters that code uses (optional).
	Params func(code string) []string
	// TouchedContainers lists the containers that code touches (optional,
	// docker). When set, the part's targets must name exactly these
	// containers as "container:<name>".
	TouchedContainers func(code string) []string
	// Probes are the names of the status probes of the alias.
	Probes map[string]bool
	// CanRestartApprok is set for executors whose parts may restart approk
	// itself (restarts_approk): the code keeps running on the target when
	// approk stops (ssh, docker).
	CanRestartApprok bool
}

// Options configure validation.
type Options struct {
	// MaxParts is the maximum number of parts per action (default 5).
	MaxParts           int
	SoftLimitChars     int
	HardLimitChars     int
	MaxFileBytes       int
	PartTimeoutDefault time.Duration
	PartTimeoutMax     time.Duration
	Executors          map[string]ExecutorInfo
	Linter             Linter
	// SafePatterns trigger a hint when found in the code of a safe part.
	SafePatterns []*regexp.Regexp
	// WarnPaths trigger a warning when found in any script or file.
	WarnPaths []string
}

// DefaultMaxParts is used when Options.MaxParts is not set.
const DefaultMaxParts = 5

// Languages lists supported script languages.
var Languages = map[string]string{"bash": "sh", "sh": "sh", "python": "py"}

var (
	actionIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	adhocIDRE  = regexp.MustCompile(`^adhoc-[0-9A-Z]{26}$`)
	partIDRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	envNameRE  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	fileNameRE = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)
)

// deniedEnv are variable names an action may not set because they change
// how interpreters or the loader behave.
var deniedEnv = map[string]bool{
	"PATH": true, "IFS": true, "ENV": true, "BASH_ENV": true, "SHELLOPTS": true,
	"BASHOPTS": true, "PS4": true, "HOME": true, "PYTHONPATH": true, "PYTHONSTARTUP": true,
	"TMPDIR": true, "GODEBUG": true,
}

// EnvNameAllowed reports whether an action may set the variable.
func EnvNameAllowed(n string) bool {
	return envNameRE.MatchString(n) && !deniedEnv[n] && !strings.HasPrefix(n, "LD_") &&
		!strings.HasPrefix(n, "APPROK_")
}

// Result is the outcome of a successful validation.
type Result struct {
	Warnings []string `json:"warnings"`
	// PathHits lists configured warn_paths that occur in the action.
	PathHits []string `json:"path_hits,omitempty"`
}

// Validate checks an action, fills defaults and computes its version. On
// success the action is ready to run. Files must already be resolved
// (Content or ContentBase64 set).
func Validate(a *Action, o Options) (*Result, error) {
	v := &validator{o: o, res: &Result{}}
	v.action(a)
	if len(v.problems) > 0 {
		sort.Strings(v.problems)
		return nil, &ValidationError{Problems: v.problems}
	}
	a.Version = Version(a)
	return v.res, nil
}

type validator struct {
	o        Options
	problems []string
	res      *Result
	// plan checks the scripts of the current part when its executor has a
	// declarative language (ExecutorInfo.Plan).
	plan func(code string) ([]string, error)
	// paramsUsed lists the parameters that code of the current part uses.
	paramsUsed func(code string) []string
	// declared are the parameters of the action by name.
	declared map[string]Param
	// touchedContainers lists the containers that code of the current part
	// touches (docker), or nil when its executor does not report them.
	touchedContainers func(code string) []string
}

func (v *validator) bad(format string, args ...any) {
	v.problems = append(v.problems, fmt.Sprintf(format, args...))
}

func (v *validator) warn(format string, args ...any) {
	v.res.Warnings = append(v.res.Warnings, fmt.Sprintf(format, args...))
}

func (v *validator) action(a *Action) {
	switch a.Kind {
	case KindFixed:
		if !actionIDRE.MatchString(a.ID) {
			v.bad("id %q must match [a-z0-9-]+ (max 64)", a.ID)
		}
		if a.Approval == "" {
			a.Approval = ApprovalRequired
		}
	case KindAdhoc:
		if !adhocIDRE.MatchString(a.ID) {
			v.bad("invalid ad-hoc id %q", a.ID)
		}
		a.Approval = ApprovalRequired
	case KindRevert:
		// It carries the ID of the action it undoes (fixed or ad-hoc) and
		// always needs its own approval.
		if !actionIDRE.MatchString(a.ID) && !adhocIDRE.MatchString(a.ID) {
			v.bad("invalid id %q", a.ID)
		}
		a.Approval = ApprovalRequired
	default:
		v.bad("unknown kind %q", a.Kind)
	}
	if strings.TrimSpace(a.Title) == "" {
		v.bad("title is required")
	}
	v.visible("title", a.Title)
	switch a.Approval {
	case ApprovalRequired, ApprovalDisabled:
	case ApprovalNone:
		for _, p := range UnrestrictedParams(a.Params) {
			v.bad("approval: none needs restricted parameters: %s", p)
		}
		if !a.ApprovalUntil.IsZero() && !time.Now().Before(a.ApprovalUntil) {
			v.warn("approval_until %s has passed: the action needs an approval again", a.ApprovalUntil.UTC().Format(time.RFC3339))
		}
	default:
		v.bad("approval must be required, none or disabled")
	}
	if !a.ApprovalUntil.IsZero() && a.Approval != ApprovalNone {
		v.bad("approval_until only goes with approval: none")
	}
	// YAML takes offsets that JSON refuses, and the version is a hash over
	// JSON. Converting to UTC instead would change hashes that are stored.
	if _, err := a.ApprovalUntil.MarshalJSON(); err != nil {
		v.bad("approval_until: time zone offset must be less than 24 hours")
	}
	if a.RateLimit != nil && (a.RateLimit.Max < 1 || a.RateLimit.Per <= 0) {
		v.bad("rate_limit needs max >= 1 and per > 0")
	}

	v.params(a)
	v.declared = map[string]Param{}
	for _, p := range a.Params {
		v.declared[p.Name] = p
	}
	v.status(a)
	v.display(a)
	for name, value := range a.Env {
		if !EnvNameAllowed(name) {
			v.bad("env %q is not an allowed variable name", name)
		}
		v.visible(envLabel(name), value)
	}
	v.files(a)
	v.res.Warnings = append(v.res.Warnings, DefinitionWarnings(a)...)

	maxParts := v.o.MaxParts
	if maxParts <= 0 {
		maxParts = DefaultMaxParts
	}
	if len(a.Parts) < 1 || len(a.Parts) > maxParts {
		v.bad("an action needs 1 to %d parts, got %d", maxParts, len(a.Parts))
	}
	seenPart := map[string]bool{}
	outputOwner := map[string]string{} // output name -> part id
	known := map[string]bool{}
	for _, p := range a.Params {
		known[p.Name] = true
	}
	for n := range a.Env {
		known[n] = true
	}
	for i := range a.Parts {
		p := &a.Parts[i]
		label := fmt.Sprintf("part %d (%s)", i+1, p.ID)
		if !partIDRE.MatchString(p.ID) {
			v.bad("%s: id must match [a-z0-9][a-z0-9_-]*", label)
		} else if seenPart[p.ID] {
			v.bad("%s: duplicate part id", label)
		}
		seenPart[p.ID] = true
		v.part(a, p, label, known, outputOwner)
		for _, out := range p.Outputs {
			if !paramNameRE.MatchString(out) {
				v.bad("%s: output %q must match [a-z][a-z0-9_]*", label, out)
				continue
			}
			if owner, dup := outputOwner[out]; dup {
				v.bad("%s: output %q already declared by part %s", label, out, owner)
				continue
			}
			outputOwner[out] = p.ID
		}
	}
}

func (v *validator) params(a *Action) {
	seen := map[string]bool{}
	for _, p := range a.Params {
		if !paramNameRE.MatchString(p.Name) {
			v.bad("parameter %q: name must match [a-z][a-z0-9_]*", p.Name)
		}
		if seen[p.Name] {
			v.bad("parameter %q: duplicate", p.Name)
		}
		seen[p.Name] = true
		switch p.Type {
		case "string", "int", "number", "bool":
		case "choice":
			if len(p.Values) == 0 {
				v.bad("parameter %q: choice needs values", p.Name)
			}
		default:
			v.bad("parameter %q: unknown type %q", p.Name, p.Type)
		}
		if p.Pattern != "" {
			if _, err := compilePattern(p.Pattern); err != nil {
				v.bad("parameter %q: invalid pattern", p.Name)
			}
		}
		// JSON has no NaN and no infinity, so the version of a definition
		// with one could not be computed. This holds for every type, also
		// where the bounds have no effect.
		finite := true
		if p.Min != nil && !isFinite(*p.Min) {
			v.bad("parameter %q: min must be a finite number", p.Name)
			finite = false
		}
		if p.Max != nil && !isFinite(*p.Max) {
			v.bad("parameter %q: max must be a finite number", p.Name)
			finite = false
		}
		if p.Default != nil {
			err := checkDefault(p.Default)
			if err == nil && finite {
				_, err = checkParam(p, p.Default)
			}
			if err != nil {
				v.bad("parameter %q: default %v", p.Name, err)
			}
		}
	}
}

func isFinite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// checkDefault refuses a default that is not a text, a number or a boolean,
// and a number that is not finite: JSON cannot hold all of these.
func checkDefault(d any) error {
	switch n := d.(type) {
	case string, bool, int, int64, uint64:
		return nil
	case float64:
		if isFinite(n) {
			return nil
		}
		return errors.New("must be a finite number")
	case json.Number:
		if f, err := n.Float64(); err == nil && isFinite(f) {
			return nil
		}
		return errors.New("must be a finite number")
	}
	return errors.New("must be a single value")
}

// ValidPartID reports whether s is a legal part ID. Code that turns an ID
// into a path checks it again with this right before use.
func ValidPartID(s string) bool { return partIDRE.MatchString(s) }

// ValidFileName reports whether s is a legal name for a file of an action.
func ValidFileName(s string) bool { return fileNameRE.MatchString(s) }

func (v *validator) files(a *Action) {
	maxBytes := v.o.MaxFileBytes
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	seen := map[string]bool{}
	for _, f := range a.Files {
		if !fileNameRE.MatchString(f.Name) {
			v.bad("file %q: invalid name", f.Name)
			continue
		}
		if seen[f.Name] {
			v.bad("file %q: duplicate", f.Name)
		}
		seen[f.Name] = true
		data, err := FileData(f)
		if err != nil {
			v.bad("file %q: %v", f.Name, err)
			continue
		}
		if len(data) > maxBytes {
			v.bad("file %q: %d bytes exceeds the limit of %d", f.Name, len(data), maxBytes)
		}
		v.pathHits("file "+f.Name, string(data))
	}
}

// IsBinary reports whether the content of a file is not plain text: it is not
// valid UTF-8 or it has a NUL byte. The pages show such bytes as <0x...>.
func IsBinary(data []byte) bool {
	return !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0
}

// DefinitionWarnings returns the warnings about what a person cannot simply
// read in the definition: files with binary content and secret parameters with
// a default. Validate has them in its result; a stored action that is read back
// without Validate gets them from here.
func DefinitionWarnings(a *Action) []string {
	var out []string
	for _, f := range a.Files {
		if data, err := FileData(f); err == nil && IsBinary(data) {
			out = append(out, fmt.Sprintf(warnBinary, "file "+f.Name))
		}
	}
	for _, name := range secretDefaults(a) {
		out = append(out, fmt.Sprintf(warnUnshown, name))
	}
	return out
}

// secretDefaults lists the secret parameters that have a default.
func secretDefaults(a *Action) []string {
	var out []string
	for _, p := range a.Params {
		if p.Secret && p.Default != nil {
			out = append(out, p.Name)
		}
	}
	return out
}

// CheckSubmitted returns what is refused in a definition that somebody
// submits, but not in one that the operator keeps as a file: a secret parameter
// with a default. The value is never shown, so whoever reviews the submission
// would approve something that the page cannot show. It is no rule of Validate:
// the files of the operator and the versions that are active already stay as
// they are. The message does not have the value.
func CheckSubmitted(a *Action) error {
	var problems []string
	for _, name := range secretDefaults(a) {
		problems = append(problems, fmt.Sprintf("parameter %q: a secret parameter of a submitted action must not have a default, because the reviewer cannot see the value", name))
	}
	if len(problems) == 0 {
		return nil
	}
	return &ValidationError{Problems: problems}
}

// FileData returns the decoded content of a file.
func FileData(f File) ([]byte, error) {
	if f.Content != "" && f.ContentBase64 != "" {
		return nil, errors.New("set content or content_base64, not both")
	}
	if f.ContentBase64 != "" {
		b, err := base64.StdEncoding.DecodeString(f.ContentBase64)
		if err != nil {
			return nil, errors.New("invalid base64")
		}
		return b, nil
	}
	return []byte(f.Content), nil
}

func (v *validator) part(a *Action, p *Part, label string, known map[string]bool, outputOwner map[string]string) {
	if strings.TrimSpace(p.Title) == "" {
		v.bad("%s: title is required", label)
	}
	v.visible(label+": title", p.Title)
	if strings.TrimSpace(p.Purpose) == "" {
		v.bad("%s: purpose is required", label)
	}
	v.visible(label+": purpose", p.Purpose)
	if !p.Category.Valid() {
		v.bad("%s: category must be reversible, irreversible or safe", label)
	}
	info, ok := v.o.Executors[p.Executor]
	switch {
	case !ok:
		v.bad("%s: unknown executor %q", label, p.Executor)
	case a.Kind == KindAdhoc && !info.AllowAdhoc:
		v.bad("%s: executor %q does not allow ad-hoc scripts", label, p.Executor)
	}
	defer func() { v.plan, v.paramsUsed, v.touchedContainers = nil, nil, nil }()
	v.touchedContainers = nil
	switch {
	case info.Plan != nil:
		v.plan, v.paramsUsed = info.Plan, info.Params
		v.touchedContainers = info.TouchedContainers
		if p.Language != info.Language {
			v.bad("%s: executor %q needs language %s", label, p.Executor, info.Language)
		}
		if len(p.Inputs) > 0 || len(p.Outputs) > 0 {
			v.bad("%s: executor %q cannot pass inputs or outputs", label, p.Executor)
		}
	default:
		if _, ok := Languages[p.Language]; !ok {
			v.bad("%s: language must be bash, sh or python", label)
		}
	}
	p.Timeout = v.timeout(label+": timeout", p.Timeout)
	if p.RestartsApprok {
		switch {
		case ok && !info.CanRestartApprok:
			v.bad("%s: restarts_approk is only allowed on the ssh and docker executors; the code of other executors ends with approk", label)
		case p.Test == nil:
			v.bad("%s: a part that restarts approk needs a test: the test alone decides whether the restart worked", label)
		}
		v.warn(warnRestarts, label)
	}

	if strings.TrimSpace(p.Code) == "" {
		v.bad("%s: code is required", label)
	}
	v.script(label+": code", p.Language, p.Code)
	// approk itself keeps the dry run of a declarative executor from changing
	// anything; a script has to do it. Only code counts, a dry run runs
	// nothing else.
	if ok && info.Plan == nil && p.DryRunEnabled() && !strings.Contains(p.Code, "APPROK_DRY_RUN") {
		v.warn(warnDryRunCode, label)
	}
	if p.Precheck != "" {
		v.script(label+": precheck", p.Language, p.Precheck)
	}
	if p.Test != nil {
		v.test(label+": test", p.Language, p.Test)
	} else if p.Category == Reversible || p.Category == Irreversible {
		v.bad("%s: a %s part needs a test", label, p.Category)
	}
	switch {
	case p.Revert != nil && p.Category != Reversible:
		v.bad("%s: revert is only allowed for reversible parts", label)
	case p.Revert == nil && p.Category == Reversible:
		v.bad("%s: a reversible part needs a revert", label)
	case p.Revert != nil:
		v.step(label+": revert", p.Language, p.Revert)
	}
	switch {
	case p.Backup != nil && p.Category != Irreversible:
		v.bad("%s: backup is only allowed for irreversible parts", label)
	case p.Backup != nil:
		v.step(label+": backup", p.Language, p.Backup)
	}

	// The patterns are checked in every category. In a safe part a hit
	// contradicts the category; in the others it is a fact the approver sees
	// in the risk line.
	shown := map[string]bool{} // two patterns can have the same name
	text := withoutCommentLines(p.Code)
	for _, re := range v.o.SafePatterns {
		if !re.MatchString(text) {
			continue
		}
		name, what := patternName(re.String())
		if shown[name] {
			continue
		}
		shown[name] = true
		if p.Category == Safe {
			v.warn(warnSafeContains, label, name, what)
		} else {
			v.warn(warnContains, label, name, what)
		}
	}

	for i, t := range p.Targets {
		if !v.visible(fmt.Sprintf("%s: target %d", label, i+1), t) {
			continue
		}
		if strings.TrimSpace(t) == "" || len(t) > 256 {
			v.bad("%s: invalid target %q", label, t)
			continue
		}
		for _, m := range targetRefRE.FindAllStringSubmatch(t, -1) {
			if !known[m[1]] {
				v.bad("%s: target %q references unknown parameter or env %q", label, t, m[1])
			}
		}
		if strings.Contains(t, "APPROK_PARAM_") {
			v.bad("%s: target %q: use ${name}, not APPROK_PARAM_<NAME>", label, t)
		}
	}
	v.dockerTargets(label, p)
	for _, in := range p.Inputs {
		owner, name := splitInput(in)
		prod, ok := outputOwner[name]
		switch {
		case !ok:
			v.bad("%s: input %q is not an output of an earlier part", label, in)
		case owner != "" && owner != prod:
			v.bad("%s: input %q: output %q belongs to part %s", label, in, name, prod)
		}
	}
}

// splitInput splits "part.name" or "name".
func splitInput(in string) (part, name string) {
	if before, after, ok := strings.Cut(in, "."); ok {
		return before, after
	}
	return "", in
}

// InputName returns the output name an input refers to.
func InputName(in string) string { _, n := splitInput(in); return n }

func (v *validator) timeout(label string, d Duration) Duration {
	if d == 0 {
		d = Duration(v.o.PartTimeoutDefault)
	}
	if v.o.PartTimeoutMax > 0 && d.D() > v.o.PartTimeoutMax {
		v.bad("%s %s exceeds the maximum %s", label, d, v.o.PartTimeoutMax)
	}
	return d
}

func (v *validator) test(label, lang string, t *Script) {
	if strings.TrimSpace(t.Run) == "" {
		v.bad("%s: run is required", label)
	}
	if t.Retries < 0 || t.Retries > 100 {
		v.bad("%s: retries must be between 1 and 100", label)
	}
	if t.Retries == 0 {
		t.Retries = 1
	}
	if t.Interval == 0 {
		t.Interval = Duration(time.Second)
	}
	t.Timeout = v.timeout(label+" timeout", t.Timeout)
	v.script(label, lang, t.Run)
}

func (v *validator) step(label, lang string, s *Step) {
	if strings.TrimSpace(s.Run) == "" {
		v.bad("%s: run is required", label)
	}
	s.Timeout = v.timeout(label+" timeout", s.Timeout)
	v.script(label, lang, s.Run)
	if s.Test == nil {
		v.bad("%s: needs its own test", label)
	} else {
		v.test(label+" test", lang, s.Test)
	}
}

func (v *validator) script(label, lang, code string) {
	// Whoever approves reads this text: it must not hide or reorder anything
	// (Trojan Source). Code, precheck, test, revert and backup all come here.
	if !v.visible(label, code) {
		return
	}
	n := utf8.RuneCountInString(code)
	if v.o.HardLimitChars > 0 && n > v.o.HardLimitChars {
		v.bad("%s: %d characters exceeds the hard limit of %d", label, n, v.o.HardLimitChars)
		return
	}
	if v.o.SoftLimitChars > 0 && n > v.o.SoftLimitChars {
		v.warn(warnLong, label, n, v.o.SoftLimitChars)
	}
	v.pathHits(label, code)
	if v.plan != nil {
		if _, err := v.plan(code); err != nil {
			v.bad("%s: %v", label, err)
			return
		}
		v.usedParams(label, code)
		return
	}
	if v.o.Linter == nil || code == "" {
		return
	}
	if _, ok := Languages[lang]; !ok {
		return
	}
	warnings, syntaxErr := v.o.Linter.Check(lang, code)
	if syntaxErr != nil {
		v.bad("%s: syntax error: %v", label, syntaxErr)
	}
	for _, w := range warnings {
		v.warn("%s: %s", label, w)
	}
}

// usedParams checks that the parameters which declarative code uses are
// defined by the action, so a typo shows up on load and not in the run.
func (v *validator) usedParams(label, code string) {
	if v.paramsUsed == nil {
		return
	}
	for _, n := range v.paramsUsed(code) {
		d, ok := v.declared[n]
		switch {
		case !ok:
			v.bad("%s: uses parameter ${%s}, which the action does not define", label, n)
		case !d.Required && d.Default == nil:
			v.warn(warnOptional, label, n)
		}
	}
}

// status checks the live status references of a fixed action: "alias/name"
// of a probe in the executor configuration. Ad-hoc actions have none.
func (v *validator) status(a *Action) {
	if len(a.Status) == 0 {
		return
	}
	if a.Kind != KindFixed {
		v.bad("status is only for fixed actions")
		return
	}
	seen := map[string]bool{}
	for _, ref := range a.Status {
		alias, name, _ := strings.Cut(ref, "/")
		info, ok := v.o.Executors[alias]
		switch {
		case seen[ref]:
			v.bad("status: %q is listed twice", ref)
		case !ok || !info.Probes[name]:
			v.bad("status: %q is not a probe of the executor configuration (use alias/probe)", ref)
		}
		seen[ref] = true
	}
	if len(a.Status) > MaxStatusProbes {
		v.bad("status: at most %d probes per action", MaxStatusProbes)
	}
}

func (v *validator) pathHits(label, text string) {
	for _, p := range v.o.WarnPaths {
		if p != "" && strings.Contains(text, p) {
			v.warn(warnProtected, label, p)
			v.res.PathHits = append(v.res.PathHits, p)
		}
	}
}

// RequiredFieldsFor checks whether a part can run with the given (confirmed)
// category. It is used when a human changes a category in the approval.
func RequiredFieldsFor(p Part, c Category) error {
	if !c.Valid() {
		return fmt.Errorf("part %s: unknown category %q", p.ID, c)
	}
	if (c == Reversible || c == Irreversible) && p.Test == nil {
		return fmt.Errorf("part %s: %s needs a test", p.ID, c)
	}
	if c == Reversible && p.Revert == nil {
		return fmt.Errorf("part %s: reversible needs a revert", p.ID)
	}
	return nil
}

// dockerTargets checks the targets (the lock keys) of a docker part against
// the containers its code touches. Every container that
// the code, precheck, test, revert or backup of the part touches must be
// listed as "container:<name>", and every "container:<name>" target must be
// one of them. Targets with another prefix are not about containers and are
// not checked.
func (v *validator) dockerTargets(label string, p *Part) {
	if v.touchedContainers == nil {
		return
	}
	touched := map[string]bool{}
	for _, code := range p.Scripts() {
		for _, c := range v.touchedContainers(code) {
			touched[c] = true
		}
	}
	if len(touched) == 0 {
		// The code does not parse; that error is reported on its own.
		return
	}
	declared := map[string]bool{}
	for _, t := range p.Targets {
		if name, ok := strings.CutPrefix(t, "container:"); ok {
			declared[name] = true
		}
	}
	for _, c := range slices.Sorted(maps.Keys(touched)) {
		if !declared[c] {
			v.bad("%s: code touches container %q, but targets does not list %q", label, c, "container:"+c)
		}
	}
	for _, c := range slices.Sorted(maps.Keys(declared)) {
		if !touched[c] {
			v.bad("%s: target %q names a container that the code does not touch (code touches: %s)", label, "container:"+c, strings.Join(slices.Sorted(maps.Keys(touched)), ", "))
		}
	}
}

// withoutCommentLines drops the lines that only hold a comment (# ...): they
// do not run, so a pattern in them is no finding. A comment behind code on
// the same line stays; there a # can also be part of a string. A line that
// starts with # is only a comment when it has no quote, backtick or $( in it:
// it can be the middle of a quoted string that goes over several lines
// (echo 'a<newline># b'; rm x), and then the rest of the line runs. Only blanks
// and tabs are skipped before the #: other white space (a no-break space)
// is part of a word in bash, so the # is no comment there. After a line that
// ends with a backslash the # line is no comment either: bash joins the two
// lines (echo foo\<newline># c; rm x runs the rm).
func withoutCommentLines(code string) string {
	if !strings.Contains(code, "#") {
		return code
	}
	lines := strings.Split(code, "\n")
	out := lines[:0]
	continued := false // the line before ends with a backslash
	for _, l := range lines {
		t := strings.Trim(l, " \t")
		isComment := strings.HasPrefix(t, "#") && !continued && !strings.ContainsAny(t, "'\"`") && !strings.Contains(t, "$(")
		continued = strings.HasSuffix(l, "\\")
		if !isComment {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

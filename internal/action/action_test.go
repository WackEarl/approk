package action

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/lint"
)

func opts() Options {
	return Options{
		SoftLimitChars:     60,
		HardLimitChars:     10000,
		PartTimeoutDefault: 30 * time.Second,
		PartTimeoutMax:     10 * time.Minute,
		Executors:          map[string]ExecutorInfo{"host-ssh": {AllowAdhoc: true}, "local": {}},
		Linter:             lint.Local{},
		SafePatterns:       []*regexp.Regexp{regexp.MustCompile(`\bdocker rm\b`), regexp.MustCompile(`\brm\b`)},
		WarnPaths:          []string{"/protected"},
	}
}

func loadExample(t *testing.T) *Action {
	t.Helper()
	data, err := os.ReadFile("../../examples/templates/set-log-level.yaml")
	if err != nil {
		t.Fatal(err)
	}
	a, err := ParseYAML(data, "../../examples/templates")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func loadAdhoc(t *testing.T) (*Submission, *Action) {
	t.Helper()
	data, err := os.ReadFile("../../examples/adhoc.json")
	if err != nil {
		t.Fatal(err)
	}
	var s Submission
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return &s, s.ToAction("adhoc-01JZ0000000000000000000000")
}

func TestExamplesAreValid(t *testing.T) {
	a := loadExample(t)
	res, err := Validate(a, opts())
	if err != nil {
		t.Fatalf("fixed example: %v", err)
	}
	if a.Version == "" || a.Category() != Reversible {
		t.Fatalf("version %q category %s", a.Version, a.Category())
	}
	if a.Parts[0].Test.Retries != 1 || !a.Parts[0].DryRunEnabled() || a.Parts[1].DryRunEnabled() {
		t.Fatal("defaults or dry_run not applied")
	}
	_ = res
	_, ad := loadAdhoc(t)
	if _, err := Validate(ad, opts()); err != nil {
		t.Fatalf("adhoc example: %v", err)
	}
	if ad.Approval != ApprovalRequired {
		t.Fatal("adhoc must always require approval")
	}
}

func TestValidationProblems(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(a *Action)
		want   string
	}{
		{"too many parts", func(a *Action) {
			for len(a.Parts) < 6 {
				p := a.Parts[1]
				p.ID += "x"
				a.Parts = append(a.Parts, p)
			}
		}, "1 to 5 parts"},
		{"no parts", func(a *Action) { a.Parts = nil }, "1 to 5 parts"},
		{"bad id", func(a *Action) { a.ID = "Bad_ID" }, "id \"Bad_ID\""},
		{"unknown category", func(a *Action) { a.Parts[0].Category = "maybe" }, "category must be"},
		{"unknown executor", func(a *Action) { a.Parts[0].Executor = "nope" }, "unknown executor"},
		{"reversible without revert", func(a *Action) { a.Parts[0].Revert = nil }, "needs a revert"},
		{"reversible without test", func(a *Action) { a.Parts[0].Test = nil }, "needs a test"},
		{"revert on safe", func(a *Action) { a.Parts[1].Revert = a.Parts[0].Revert }, "revert is only allowed"},
		{"backup on reversible", func(a *Action) { a.Parts[0].Backup = &Step{Run: "true", Test: &Script{Run: "true"}} }, "backup is only allowed"},
		{"revert without test", func(a *Action) { a.Parts[0].Revert.Test = nil }, "needs its own test"},
		{"hard limit", func(a *Action) { a.Parts[0].Code = strings.Repeat("ä", 10001) }, "hard limit"},
		{"hard limit test", func(a *Action) { a.Parts[0].Test.Run = strings.Repeat("#", 10001) }, "hard limit"},
		{"syntax error", func(a *Action) { a.Parts[0].Code = "# --- x ---\nif then(\n" }, "syntax error"},
		{"own output as input", func(a *Action) { a.Parts[0].Inputs = []string{"old_log_level"} }, "not an output of an earlier part"},
		{"later output as input", func(a *Action) {
			a.Parts[0].Inputs = []string{"later"}
			a.Parts[1].Outputs = []string{"later"}
		}, "not an output of an earlier part"},
		{"wrong owner", func(a *Action) { a.Parts[1].Inputs = []string{"restart.old_log_level"} }, "belongs to part set-value"},
		{"duplicate output", func(a *Action) { a.Parts[1].Outputs = []string{"old_log_level"} }, "already declared"},
		{"unknown target ref", func(a *Action) { a.Parts[1].Targets = []string{"container:${nope}"} }, "unknown parameter or env"},
		{"param env style target", func(a *Action) { a.Parts[1].Targets = []string{"container:APPROK_PARAM_CONTAINER"} }, "use ${name}"},
		{"approval none with free text param", func(a *Action) { a.Approval = ApprovalNone; a.Params[0].Pattern = "" }, "free text"},
		{"bad env name", func(a *Action) { a.Env = map[string]string{"LD_PRELOAD": "x"} }, "not an allowed variable"},
		{"timeout above max", func(a *Action) { a.Parts[0].Timeout = Duration(time.Hour) }, "exceeds the maximum"},
		{"bad language", func(a *Action) { a.Parts[0].Language = "ruby" }, "language must be"},
		{"file too large", func(a *Action) { a.Files = []File{{Name: "big.txt", Content: strings.Repeat("x", 1<<20+1)}} }, "exceeds the limit"},
		{"bad file name", func(a *Action) { a.Files = []File{{Name: "../x", Content: "x"}} }, "invalid name"},
		{"bad param type", func(a *Action) { a.Params[0].Type = "list" }, "unknown type"},
		{"choice without values", func(a *Action) { a.Params[1].Values = nil }, "choice needs values"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := loadExample(t)
			c.mutate(a)
			_, err := Validate(a, opts())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestConfigurableMaxParts(t *testing.T) {
	grow := func(a *Action, n int) {
		for len(a.Parts) < n {
			p := a.Parts[1]
			p.ID = fmt.Sprintf("extra-%d", len(a.Parts))
			a.Parts = append(a.Parts, p)
		}
	}
	o := opts()
	o.MaxParts = 7
	a := loadExample(t)
	grow(a, 7)
	if _, err := Validate(a, o); err != nil {
		t.Fatalf("7 parts with max 7: %v", err)
	}
	grow(a, 8)
	if _, err := Validate(a, o); err == nil || !strings.Contains(err.Error(), "1 to 7 parts") {
		t.Fatalf("8 parts with max 7: %v", err)
	}
	o.MaxParts = 1
	if _, err := Validate(loadExample(t), o); err == nil {
		t.Fatal("2 parts accepted with max 1")
	}
	_, ad := loadAdhoc(t)
	grow2 := ad.Parts[0]
	grow2.ID = "second"
	ad.Parts = append(ad.Parts, grow2)
	if _, err := Validate(ad, o); err == nil || !strings.Contains(err.Error(), "1 to 1 parts") {
		t.Fatalf("ad-hoc with max 1: %v", err)
	}
}

func TestAdhocExecutorMustAllowAdhoc(t *testing.T) {
	_, a := loadAdhoc(t)
	a.Parts[0].Executor = "local"
	if _, err := Validate(a, opts()); err == nil || !strings.Contains(err.Error(), "does not allow ad-hoc") {
		t.Fatalf("got %v", err)
	}
}

func TestApprovalNoneAllowedForAllCategoriesWithRestrictedParams(t *testing.T) {
	a := loadExample(t) // reversible, params: anchored pattern + choice
	a.Approval = ApprovalNone
	if _, err := Validate(a, opts()); err != nil {
		t.Fatalf("reversible with restricted params: %v", err)
	}
	b := loadExample(t)
	b.Approval = ApprovalNone
	b.Parts[0].Category = Irreversible
	b.Parts[0].Revert = nil
	if _, err := Validate(b, opts()); err != nil {
		t.Fatalf("irreversible with restricted params: %v", err)
	}
	c := loadExample(t)
	c.Approval = ApprovalNone
	c.Params = nil
	c.Parts[1].Targets = nil
	if _, err := Validate(c, opts()); err != nil {
		t.Fatalf("no params: %v", err)
	}
}

func TestUnrestrictedParams(t *testing.T) {
	one, ten := 1.0, 10.0
	cases := []struct {
		p    Param
		free bool
	}{
		{Param{Name: "a", Type: "choice", Values: []string{"x"}}, false},
		{Param{Name: "a", Type: "bool"}, false},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z0-9-]{1,32}$"}, false},
		{Param{Name: "a", Type: "int", Min: &one, Max: &ten}, false},
		{Param{Name: "a", Type: "string"}, true},
		{Param{Name: "a", Type: "string", Pattern: "[a-z]+"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z]+"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^.*$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^.+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: `^[\s\S]*$`}, true},
		{Param{Name: "a", Type: "string", Pattern: "^(?s).*$"}, true},
		{Param{Name: "a", Type: "string", Pattern: `^[a-z]+\$`}, true},
		{Param{Name: "a", Type: "int", Min: &one}, true},
		{Param{Name: "a", Type: "number"}, true},
		// Legitimate patterns stay restricted.
		{Param{Name: "a", Type: "string", Pattern: "^(start|stop|restart)$"}, false},
		{Param{Name: "a", Type: "string", Pattern: "^[A-Za-z0-9 .,:-]{1,120}$"}, false},
		// These accept shell metacharacters and are refused. The newline
		// cases also pass a probe without one: a class that lists \n.
		{Param{Name: "a", Type: "string", Pattern: `^[a-z;]+$`}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z\\n]+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[^;]+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z`]+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z$()]+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z|&>]+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "(?m)^[a-z]+$"}, true},
		// One metacharacter per row, so that dropping one probe is noticed.
		{Param{Name: "a", Type: "string", Pattern: "^[a-z\\r]+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z|]+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z&]+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z>]+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z<]+$"}, true},
		// The check reads the pattern as the validation of a value does:
		// wrapped, ^[a-z]+|[0-9]$ is a whole value of letters or a digit.
		{Param{Name: "a", Type: "string", Pattern: "^[a-z]+|[0-9]$"}, false},
		// ... and a whole value of ^[a-z]+|;$ can be a single ;, which the
		// sample values of 1.1.0 (a;b) did not find.
		{Param{Name: "a", Type: "string", Pattern: "^[a-z]+|;$"}, true},
		// The patterns of the review of 1.1.0 (#411).
		{Param{Name: "a", Type: "string", Pattern: "^(a|b|c.*)$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^id:.+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^/srv/.+$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^backup-.*$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^.{7}$"}, true},
		{Param{Name: "a", Type: "string", Pattern: "^[a-z]+;[0-9]+$"}, true},
	}
	for _, c := range cases {
		got := len(UnrestrictedParams([]Param{c.p})) > 0
		if got != c.free {
			t.Errorf("%+v: unrestricted=%v, want %v", c.p, got, c.free)
		}
	}
}

// The pattern of a parameter is anchored as a whole before it is compiled:
// an alternation or an inline flag must not break out of ^ and $, because
// the values end up in the environment of a script that runs without a
// human for approval: none.
func TestParamPatternIsFullyAnchored(t *testing.T) {
	evil := []string{"foo; rm -rf /", "abc\n; rm -rf /", "abc\n", "\nabc", "bar; id"}
	cases := []struct {
		pattern string
		good    []string
		bad     []string
	}{
		{"^foo|bar$", []string{"foo", "bar"}, append([]string{"xfoo", "barx"}, evil...)},
		{"^(?m)[a-z]+$", []string{"abc"}, evil},
		{"^[a-z]+(?m)$", []string{"abc"}, evil},
		{"^(?s)[a-z]+$", []string{"abc"}, evil},
		{"^a$|^b$", []string{"a", "b"}, []string{"a\nb", "a; b", "ab"}},
		{"^[a-z0-9-]+$", []string{"web-1", "a"}, []string{"a b", "a\n", "A", ""}},
		{"^(start|stop|restart)$", []string{"start", "stop", "restart"}, []string{"start\n", "starts", "stop; id", "xstart"}},
	}
	for _, c := range cases {
		d := Param{Name: "p", Type: "string", Pattern: c.pattern}
		if u := UnrestrictedParams([]Param{d}); len(u) > 0 {
			t.Errorf("%q: legitimate pattern reported as unrestricted: %v", c.pattern, u)
		}
		for _, v := range c.good {
			if _, err := ResolveParams([]Param{d}, map[string]any{"p": v}); err != nil {
				t.Errorf("%q: %q refused: %v", c.pattern, v, err)
			}
		}
		for _, v := range c.bad {
			if _, err := ResolveParams([]Param{d}, map[string]any{"p": v}); err == nil {
				t.Errorf("%q: %q accepted", c.pattern, v)
			}
		}
	}
}

// The error of approk validate names the metacharacter the pattern allows.
func TestUnrestrictedParamsNamesTheMetacharacter(t *testing.T) {
	for pattern, want := range map[string]string{
		"^[a-z;]+$":   "a semicolon",
		"^[a-z\\n]+$": "a newline",
		"^[a-z\\r]+$": "a carriage return",
		"^[a-z`]+$":   "a backtick",
		"^[a-z$()]+$": "a dollar sign $",
		"^[a-z|]+$":   "a pipe |",
		"^[a-z&]+$":   "an ampersand &",
		"^[a-z>]+$":   "a greater-than sign >",
		"^[a-z<]+$":   "a less-than sign <",
		"^[a-z ;]+$":  "a semicolon",
		"^.{1,100}$":  "a carriage return, a semicolon, a backtick and 5 more",
		"^[^;]{1,5}$": "a newline, a carriage return, a backtick and 5 more",
		"^(?s).+$":    "a newline, a carriage return, a semicolon and 6 more",
	} {
		got := UnrestrictedParams([]Param{{Name: "a", Type: "string", Pattern: pattern}})
		if len(got) != 1 || !strings.Contains(got[0], "shell metacharacters: "+want) {
			t.Errorf("%q: got %q, want a message with %q", pattern, got, want)
		}
	}
}

// Validate and the check of a value use the same compiled pattern: an
// action with approval: none passes Validate exactly when the wrapped
// pattern is restricted, and the value check refuses what the wrapped
// pattern refuses.
func TestValidateUsesTheWrappedPattern(t *testing.T) {
	a := loadExample(t)
	a.Approval = ApprovalNone
	a.Params = []Param{{Name: "p", Type: "string", Pattern: "^[a-z]+|[0-9]$"}}
	if _, err := Validate(a, opts()); err != nil && strings.Contains(err.Error(), "metacharacters") {
		t.Fatalf("Validate = %v, want the wrapped pattern to count as restricted", err)
	}
	if _, err := ResolveParams(a.Params, map[string]any{"p": "ab; id"}); err == nil {
		t.Fatal("accepted a value that the wrapped pattern does not match as a whole")
	}
	a.Params = []Param{{Name: "p", Type: "string", Pattern: "^[a-z|]+$"}}
	if _, err := Validate(a, opts()); err == nil || !strings.Contains(err.Error(), "shell metacharacters: a pipe") {
		t.Fatalf("Validate = %v, want the pipe named", err)
	}
}

// A pattern that is broken on its own stays invalid even when wrapping it
// would make it compile (^a)(b$).
func TestParamPatternBrokenStaysInvalid(t *testing.T) {
	d := Param{Name: "p", Type: "string", Pattern: "^a)(b$"}
	if _, err := ResolveParams([]Param{d}, map[string]any{"p": "ab"}); err == nil {
		t.Fatal("accepted a value for an invalid pattern")
	}
	a := loadExample(t)
	a.Params = []Param{d}
	if _, err := Validate(a, opts()); err == nil || !strings.Contains(err.Error(), "invalid pattern") {
		t.Fatalf("Validate = %v, want invalid pattern", err)
	}
}

// An unanchored pattern keeps its search semantics for actions that need
// an approval (the human sees the value); only approval: none refuses it.
func TestParamPatternUnanchoredStillSearches(t *testing.T) {
	d := Param{Name: "p", Type: "string", Pattern: "[a-z]+"}
	if _, err := ResolveParams([]Param{d}, map[string]any{"p": "123 abc"}); err != nil {
		t.Fatal(err)
	}
}

func TestAdhocNeverApprovalNone(t *testing.T) {
	s, _ := loadAdhoc(t)
	a := s.ToAction("adhoc-01JZ0000000000000000000000")
	a.Approval = ApprovalNone
	if _, err := Validate(a, opts()); err != nil {
		t.Fatal(err)
	}
	if a.Approval != ApprovalRequired {
		t.Fatal("ad-hoc approval must be forced to required")
	}
}

func TestWarnings(t *testing.T) {
	a := loadExample(t)
	a.Parts[1].Code = "docker rm -f x /protected/y\n"
	res, err := Validate(a, opts())
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(res.Warnings, "\n")
	for _, want := range []string{"soft limit", "safe part contains", "protected path"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing warning %q in:\n%s", want, joined)
		}
	}
	if len(res.PathHits) == 0 {
		t.Error("path hit not reported")
	}
}

// A script without a "# --- heading ---" comment is valid and gets no warning
// about it; headings are only a readability tip.
func TestNoWarningForMissingBlockHeading(t *testing.T) {
	a := loadExample(t)
	for i := range a.Parts {
		if a.Parts[i].Executor == "local" || a.Parts[i].Language != "" {
			a.Parts[i].Code = "echo no heading here\n"
			break
		}
	}
	res, err := Validate(a, opts())
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range res.Warnings {
		if strings.Contains(strings.ToLower(w), "heading") {
			t.Errorf("unexpected warning about block headings: %s", w)
		}
	}
}

func TestUnknownYAMLFieldRejected(t *testing.T) {
	_, err := ParseYAML([]byte("id: x\ntitle: y\nunknown: 1\nparts: []\n"), ".")
	if err == nil {
		t.Fatal("unknown field accepted")
	}
}

// The message names the key and where it is, not the Go type behind it.
func TestUnknownYAMLFieldMessage(t *testing.T) {
	for name, parse := range map[string]func([]byte) (*Action, error){
		"ParseYAML":       func(b []byte) (*Action, error) { return ParseYAML(b, ".") },
		"ParseDefinition": ParseDefinition,
	} {
		_, err := parse([]byte("id: x\ntitel: y\nparts: []\n"))
		if err == nil {
			t.Fatalf("%s accepted an unknown field", name)
		}
		msg := err.Error()
		if want := `unknown key "titel" at the top level (did you mean "title"?)`; !strings.Contains(msg, want) {
			t.Errorf("%s error = %q, want it to contain %q", name, msg, want)
		}
		if strings.Contains(msg, "not found in type") {
			t.Errorf("%s error leaks the Go type: %s", name, msg)
		}
	}
}

func TestLoadDirIsolatesBrokenFiles(t *testing.T) {
	dir := t.TempDir()
	good, _ := os.ReadFile("../../examples/templates/set-log-level.yaml")
	os.WriteFile(dir+"/a.yaml", good, 0o600)
	os.Mkdir(dir+"/sub", 0o700)
	os.WriteFile(dir+"/sub/broken.yaml", []byte("id: broken\ntitle: x\nparts: []\n"), 0o600)
	os.WriteFile(dir+"/z.yml", good, 0o600) // duplicate id
	os.WriteFile(dir+"/f.txt", []byte("hello"), 0o600)
	os.WriteFile(dir+"/withfile.yaml", []byte(strings.Replace(string(good), "id: set-log-level", "id: with-file\nfiles:\n  - name: tpl.txt\n    path: f.txt", 1)), 0o600)
	os.WriteFile(dir+"/escape.yaml", []byte(strings.Replace(string(good), "id: set-log-level", "id: escape\nfiles:\n  - name: x\n    path: ../x", 1)), 0o600)
	ls, err := LoadDir(dir, opts())
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]bool{}
	for _, l := range ls {
		status[l.Path] = l.Err == nil
	}
	want := map[string]bool{"a.yaml": true, "sub/broken.yaml": false, "z.yml": false, "withfile.yaml": true, "escape.yaml": false}
	for p, ok := range want {
		if status[p] != ok {
			t.Errorf("%s: ok=%v want %v", p, status[p], ok)
		}
	}
}

func TestResolveParams(t *testing.T) {
	min1, max5 := 1.0, 5.0
	defs := []Param{
		{Name: "s", Type: "string", Required: true, Pattern: "^[a-z]+$"},
		{Name: "n", Type: "int", Min: &min1, Max: &max5, Default: 2},
		{Name: "b", Type: "bool"},
		{Name: "c", Type: "choice", Values: []string{"x", "y"}},
	}
	got, err := ResolveParams(defs, map[string]any{"s": "abc", "b": true, "c": "y"})
	if err != nil {
		t.Fatal(err)
	}
	if got["n"] != "2" || got["b"] != "true" || got["s"] != "abc" {
		t.Fatalf("got %v", got)
	}
	bad := []map[string]any{
		{},
		{"s": "ABC"},
		{"s": "a", "n": 9.0},
		{"s": "a", "n": 1.5},
		{"s": "a", "c": "z"},
		{"s": "a", "b": "yes"},
		{"s": "a", "zzz": "1"},
		{"s": 5.0},
	}
	for _, raw := range bad {
		if _, err := ResolveParams(defs, raw); err == nil {
			t.Errorf("accepted %v", raw)
		}
	}
}

func TestResolveTargets(t *testing.T) {
	got, err := ResolveTargets([]string{"file:${CONFIG}", "container:${name}"}, map[string]string{"name": "web"}, map[string]string{"CONFIG": "/a"})
	if err != nil || got[0] != "file:/a" || got[1] != "container:web" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := ResolveTargets([]string{"x:${missing}"}, nil, nil); err == nil {
		t.Fatal("missing reference accepted")
	}
}

func TestHashes(t *testing.T) {
	a := loadExample(t)
	if _, err := Validate(a, opts()); err != nil {
		t.Fatal(err)
	}
	params := map[string]string{"container": "web", "log_level": "info"}
	targets := map[string][]string{"set-value": {"file:/srv/example/app.conf"}, "restart": {"container:web"}}
	ch := CodeHash(a)
	base := BindingHash(ch, a, params, targets, nil, Decision{BackupEnabled: true})

	t.Run("code hash covers every script and files", func(t *testing.T) {
		mut := []func(b *Action){
			func(b *Action) { b.Parts[0].Code += " " },
			func(b *Action) { b.Parts[0].Precheck += " " },
			func(b *Action) { b.Parts[0].Test.Run += " " },
			func(b *Action) { b.Parts[0].Revert.Run += " " },
			func(b *Action) { b.Parts[0].Revert.Test.Run += " " },
			func(b *Action) { b.Files = []File{{Name: "f", Content: "x"}} },
		}
		for i, m := range mut {
			b := loadExample(t)
			m(b)
			if CodeHash(b) == ch {
				t.Errorf("mutation %d did not change code hash", i)
			}
		}
		b := loadExample(t)
		b.Title = "other"
		if CodeHash(b) != ch {
			t.Error("title must not change the code hash")
		}
	})
	t.Run("binding hash covers decisions", func(t *testing.T) {
		cases := map[string]string{
			"category downgrade": BindingHash(ch, a, params, targets, nil, Decision{BackupEnabled: true, Categories: map[string]Category{"set-value": Safe}}),
			"backup off":         BindingHash(ch, a, params, targets, nil, Decision{BackupEnabled: false}),
			"param":              BindingHash(ch, a, map[string]string{"container": "db", "log_level": "info"}, targets, nil, Decision{BackupEnabled: true}),
			"target":             BindingHash(ch, a, params, map[string][]string{"restart": {"container:db"}}, nil, Decision{BackupEnabled: true}),
			"code hash":          BindingHash("x", a, params, targets, nil, Decision{BackupEnabled: true}),
			"sandbox":            BindingHash(ch, a, params, targets, map[string]string{"restart": "profile none"}, Decision{BackupEnabled: true}),
		}
		for name, h := range cases {
			if h == base {
				t.Errorf("%s did not change the binding hash", name)
			}
		}
		same := BindingHash(ch, a, params, targets, nil, Decision{BackupEnabled: true, Categories: map[string]Category{"set-value": Reversible}})
		if same != base {
			t.Error("confirming the proposed category must keep the hash")
		}
		b := *a
		b.Parts = append([]Part(nil), a.Parts...)
		b.Parts[0].Timeout = Duration(time.Minute)
		if BindingHash(ch, &b, params, targets, nil, Decision{BackupEnabled: true}) == base {
			t.Error("timeout change did not change the binding hash")
		}
	})
}

func TestRequiredFieldsFor(t *testing.T) {
	a := loadExample(t)
	if err := RequiredFieldsFor(a.Parts[1], Reversible); err == nil {
		t.Error("safe part without revert upgraded to reversible")
	}
	if err := RequiredFieldsFor(a.Parts[0], Safe); err != nil {
		t.Error(err)
	}
	if err := RequiredFieldsFor(a.Parts[1], Irreversible); err != nil {
		t.Error(err)
	}
}

// A part may restart approk only on an executor whose code survives approk,
// and only with a test: the test alone says whether the restart worked.
func TestRestartsApprokValidation(t *testing.T) {
	canRestart := func() Options {
		o := opts()
		o.Executors = map[string]ExecutorInfo{"host-ssh": {AllowAdhoc: true, CanRestartApprok: true}, "local": {}}
		return o
	}
	a := loadExample(t)
	a.Parts[0].RestartsApprok = true
	res, err := Validate(a, canRestart())
	if err != nil {
		t.Fatalf("restarts_approk on an ssh part with a test: %v", err)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "restarts approk itself") }) {
		t.Errorf("warnings %q, want one that says the part restarts approk", res.Warnings)
	}

	a = loadExample(t)
	a.Parts[0].RestartsApprok = true
	a.Parts[0].Executor = "local"
	if _, err := Validate(a, canRestart()); err == nil || !strings.Contains(err.Error(), "only allowed on the ssh and docker executors") {
		t.Errorf("restarts_approk on the local executor: %v", err)
	}

	a = loadExample(t)
	a.Parts[0].RestartsApprok = true
	a.Parts[0].Test = nil
	a.Parts[0].Category, a.Parts[0].Revert = Safe, nil
	if _, err := Validate(a, canRestart()); err == nil || !strings.Contains(err.Error(), "needs a test") {
		t.Errorf("restarts_approk without a test: %v", err)
	}
}

// The binding hash covers restarts_approk, and leaves it out when false, so
// the hash of every part that does not restart approk is what it was before.
func TestBindingHashCoversRestartsApprok(t *testing.T) {
	a := loadExample(t)
	if _, err := Validate(a, opts()); err != nil {
		t.Fatal(err)
	}
	h := func() string {
		return BindingHash("code", a, nil, map[string][]string{}, map[string]string{}, Decision{})
	}
	plain := h()
	a.Parts[0].RestartsApprok = true
	if h() == plain {
		t.Error("restarts_approk is not part of the binding hash")
	}
	b, _ := json.Marshal(bindingPart{ID: "x"})
	if strings.Contains(string(b), "restarts_approk") {
		t.Errorf("a part that does not restart approk marshals as %s", b)
	}
}

// The binding hash of an action that does not restart approk is the one that
// version 1.0.5 computed. Approvals and archived runs carry such hashes, so a
// change to the hashed fields or their order must show up here.
func TestBindingHashIsStableForExistingActions(t *testing.T) {
	a := loadExample(t)
	// The dry_run keys of the example as they were in 1.0.5.
	a.Parts[0].DryRun, a.Parts[1].DryRun = nil, new(false)
	if _, err := Validate(a, opts()); err != nil {
		t.Fatal(err)
	}
	const want = "4494aeef095b02d8def6bc86d8e14789cfc78356f9ff413868802dc231550ed1"
	if got := BindingHash("code", a, nil, map[string][]string{}, map[string]string{}, Decision{}); got != want {
		t.Errorf("BindingHash() = %s, want the hash of 1.0.5 (%s)", got, want)
	}
}

func TestApprovalUntil(t *testing.T) {
	until := time.Now().Add(time.Hour)
	a := loadExample(t)
	a.Approval, a.ApprovalUntil = ApprovalNone, until
	if _, err := Validate(a, opts()); err != nil {
		t.Fatalf("approval none with approval_until: %v", err)
	}
	if !a.NoApprovalAt(time.Now()) || a.NoApprovalAt(until) || a.NoApprovalAt(until.Add(time.Second)) {
		t.Fatal("the window must be open before approval_until and closed from it on")
	}
	// An end in the past loads (the action then needs approval) with a warning.
	b := loadExample(t)
	b.Approval, b.ApprovalUntil = ApprovalNone, time.Now().Add(-time.Hour)
	res, err := Validate(b, opts())
	if err != nil || !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "approval_until") }) {
		t.Fatalf("expired window: %v %v", err, res)
	}
	if b.NoApprovalAt(time.Now()) {
		t.Fatal("an ended window runs without approval")
	}
	// It only goes with approval: none.
	for _, mode := range []string{"", ApprovalRequired, ApprovalDisabled} {
		c := loadExample(t)
		c.Approval, c.ApprovalUntil = mode, until
		if _, err := Validate(c, opts()); err == nil || !strings.Contains(err.Error(), "approval_until only goes with approval: none") {
			t.Errorf("approval %q: %v", mode, err)
		}
	}
	// Without it nothing changes: no new field in the hash of old actions.
	d := loadExample(t)
	d.Approval = ApprovalNone
	if _, err := Validate(d, opts()); err != nil {
		t.Fatal(err)
	}
	if !d.NoApprovalAt(time.Now().Add(1000 * time.Hour)) {
		t.Fatal("approval: none without a window never ends")
	}
	before := Version(d)
	d.ApprovalUntil = until
	if Version(d) == before {
		t.Fatal("approval_until is not part of Version")
	}
	d.ApprovalUntil = time.Time{}
	if Version(d) != before {
		t.Fatal("a zero approval_until changes the version")
	}
}

// approval_until that is there but empty (null, the zero time, "") would mean
// "no end" in Go: it is refused instead. Quoted and plain time stamps and an
// unquoted date (midnight UTC) are the same time; a quoted date and any date
// in JSON are strings, not times, and are refused.
func TestApprovalUntilMustBeATime(t *testing.T) {
	doc := func(until string) []byte {
		return []byte("id: a\ntitle: t\napproval: none\napproval_until: " + until + "\nparts: []\n")
	}
	for _, until := range []string{"null", "~", "0001-01-01T00:00:00Z", `"0001-01-01T00:00:00Z"`, `""`, "tomorrow", `"2030-01-31"`, `'2030-01-31'`} {
		if _, err := ParseDefinition(doc(until)); err == nil {
			t.Errorf("ParseDefinition accepted approval_until: %s", until)
		}
		if _, err := ParseYAML(doc(until), t.TempDir()); err == nil {
			t.Errorf("ParseYAML accepted approval_until: %s", until)
		}
	}
	if _, err := ParseDefinition(doc("null")); err == nil || !strings.Contains(err.Error(), "leave the key out") {
		t.Errorf("the message does not say what to do: %v", err)
	}
	want := time.Date(2030, 1, 31, 0, 0, 0, 0, time.UTC)
	for _, until := range []string{"2030-01-31", "2030-01-31T00:00:00Z", `"2030-01-31T00:00:00Z"`, `"2030-01-31T01:00:00+01:00"`} {
		a, err := ParseDefinition(doc(until))
		if err != nil || !a.ApprovalUntil.Equal(want) {
			t.Errorf("approval_until: %s -> %v, %v", until, a, err)
		}
	}
	// In JSON only a full time stamp is a time: a date is a string there and
	// fails closed like a quoted date in YAML.
	for _, j := range []string{`{"id":"a","title":"t","approval":"none","approval_until":"2030-01-31","parts":[]}`, `{"id":"a","title":"t","approval":"none","approval_until":"","parts":[]}`} {
		if _, err := ParseDefinition([]byte(j)); err == nil {
			t.Errorf("JSON accepted: %s", j)
		}
	}
	if a, err := ParseDefinition([]byte(`{"id":"a","title":"t","approval":"none","approval_until":"2030-01-31T00:00:00Z","parts":[]}`)); err != nil || !a.ApprovalUntil.Equal(want) {
		t.Errorf("JSON with a full time stamp: %v %v", a, err)
	}
	// The key left out is no end.
	a, err := ParseDefinition([]byte("id: a\ntitle: t\napproval: none\nparts: []\n"))
	if err != nil || !a.ApprovalUntil.IsZero() {
		t.Errorf("without the key: %v %v", a, err)
	}
	// An empty document of another kind is not this check's business.
	if _, err := ParseDefinition([]byte("[]")); err == nil {
		t.Error("a list is no action")
	}
}

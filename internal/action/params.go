package action

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

var paramNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// MaxParamValueLen caps every parameter value (in bytes).
const MaxParamValueLen = 64 * 1024

func sortParams(ps []Param) {
	sort.Slice(ps, func(i, j int) bool { return ps[i].Name < ps[j].Name })
}

// ParamEnvName returns the environment variable name for a parameter.
func ParamEnvName(name string) string { return "APPROK_PARAM_" + strings.ToUpper(name) }

// ResolveParams validates raw values against the definitions and returns
// normalized string values (as passed to the parts' environment).
// Unknown parameters are rejected; defaults fill in missing optional values.
func ResolveParams(defs []Param, raw map[string]any) (map[string]string, error) {
	known := map[string]Param{}
	for _, d := range defs {
		known[d.Name] = d
	}
	var problems []string
	for name := range raw {
		if _, ok := known[name]; !ok {
			problems = append(problems, fmt.Sprintf("unknown parameter %q", name))
		}
	}
	out := map[string]string{}
	for _, d := range defs {
		v, ok := raw[d.Name]
		if !ok || v == nil {
			switch {
			case d.Default != nil:
				v = d.Default
			case d.Required:
				problems = append(problems, fmt.Sprintf("parameter %q is required", d.Name))
				continue
			default:
				continue
			}
		}
		s, err := checkParam(d, v)
		if err != nil {
			problems = append(problems, fmt.Sprintf("parameter %q: %v", d.Name, err))
			continue
		}
		out[d.Name] = s
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, &ValidationError{Problems: problems}
	}
	return out, nil
}

func checkParam(d Param, v any) (string, error) {
	switch d.Type {
	case "string", "":
		s, ok := v.(string)
		if !ok {
			return "", errors.New("must be a string")
		}
		if len(s) > MaxParamValueLen {
			return "", errors.New("value too long")
		}
		// The binding hash is a hash over JSON, and JSON turns invalid UTF-8
		// into U+FFFD: two different values could then share one approval.
		if !utf8.ValidString(s) {
			return "", errors.New("must be valid UTF-8")
		}
		n := utf8.RuneCountInString(s)
		if d.MinLen != nil && n < *d.MinLen {
			return "", fmt.Errorf("shorter than %d characters", *d.MinLen)
		}
		if d.MaxLen != nil && n > *d.MaxLen {
			return "", fmt.Errorf("longer than %d characters", *d.MaxLen)
		}
		if d.Pattern != "" {
			re, err := compilePattern(d.Pattern)
			if err != nil {
				return "", errors.New("invalid pattern")
			}
			if !re.MatchString(s) {
				return "", fmt.Errorf("does not match %s", d.Pattern)
			}
		}
		return s, nil
	case "int", "number":
		f, err := toFloat(v)
		if err != nil {
			return "", err
		}
		if d.Type == "int" && f != math.Trunc(f) {
			return "", errors.New("must be an integer")
		}
		if d.Min != nil && f < *d.Min {
			return "", fmt.Errorf("less than %v", *d.Min)
		}
		if d.Max != nil && f > *d.Max {
			return "", fmt.Errorf("greater than %v", *d.Max)
		}
		if d.Type == "int" {
			return strconv.FormatInt(int64(f), 10), nil
		}
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	case "bool":
		switch b := v.(type) {
		case bool:
			return strconv.FormatBool(b), nil
		case string:
			if b == "true" || b == "false" {
				return b, nil
			}
		}
		return "", errors.New("must be true or false")
	case "choice":
		s := fmt.Sprint(v)
		if slices.Contains(d.Values, s) {
			return s, nil
		}
		return "", fmt.Errorf("must be one of %s", strings.Join(d.Values, ", "))
	}
	return "", fmt.Errorf("unknown type %q", d.Type)
}

func toFloat(v any) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case int:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case string:
		f, err := strconv.ParseFloat(n, 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, nil
		}
	}
	return 0, errors.New("must be a number")
}

// arbitraryPatterns are anchored patterns that still allow any text.
var arbitraryPatterns = map[string]bool{
	`^.*$`: true, `^.+$`: true, `^[\s\S]*$`: true, `^[\s\S]+$`: true, `^(.*)$`: true, `^(.+)$`: true,
	`^[^\n]*$`: true, `^[^\n]+$`: true, `^\S*$`: true, `^\S+$`: true,
}

// anchoredPattern reports whether p claims to match a whole value: it starts
// with ^ and ends with an unescaped $.
func anchoredPattern(p string) bool {
	return strings.HasPrefix(p, "^") && strings.HasSuffix(p, "$") && !strings.HasSuffix(p, `\$`)
}

// compilePattern compiles the pattern of a parameter. A pattern that starts
// with ^ and ends with $ is wrapped as ^(?:...)$ first, so that neither an
// alternation (^foo|bar$) nor an inline flag ((?m) makes ^ and $ match at
// every line) can break out of the anchors: the outer ^ and $ stay outside
// the group and only ever match the start and the end of the whole value.
// Validation of the values and the check for approval: none both use it, so
// they see the same pattern. Other patterns keep their search semantics
// (they are refused for approval: none anyway).
func compilePattern(p string) (*regexp.Regexp, error) {
	re, err := regexp.Compile(p)
	if err != nil || !anchoredPattern(p) {
		return re, err
	}
	// The original compiled on its own, so it is balanced and the wrapper
	// cannot be used to close a group early (^a)(b$).
	return regexp.Compile("^(?:" + p + ")$")
}

// probes are values with shell metacharacters. A pattern that accepts one of
// them does not restrict the value in a meaningful way. The first is free
// text; the others each carry one dangerous element, because a pattern can
// allow a single one (^[^;]+$ allows everything but ;, ^[a-z\n]+$ lists a
// newline) without allowing free text. Space is not in the list: it is
// common in legitimate patterns.
var probes = []probe{
	{"a;b $(c) `d` 'e' \"f\" | g & h > i", "free text"},
	{"a\nb", "a newline"}, {"a\rb", "a carriage return"}, {"a;b", "a semicolon"},
	{"a`b`", "a backtick"}, {"a$(b)", "$("}, {"a|b", "a pipe |"},
	{"a&b", "an ampersand &"}, {"a>b", "a greater-than sign >"}, {"a<b", "a less-than sign <"},
}

// probe is a value with a shell metacharacter and a name for it that
// approk validate shows.
type probe struct{ value, what string }

// UnrestrictedParams lists parameters that do not limit their values to a
// fixed set, as required for approval: none. choice and bool are always
// restricted; string needs an anchored, strict pattern; int and number
// need min and max.
func UnrestrictedParams(defs []Param) []string {
	var out []string
	for _, d := range defs {
		switch d.Type {
		case "choice", "bool":
		case "int", "number":
			if d.Min == nil || d.Max == nil {
				out = append(out, d.Name+" (needs min and max)")
			}
		default:
			p := d.Pattern
			switch {
			case p == "":
				out = append(out, d.Name+" (free text, needs a pattern)")
			case !anchoredPattern(p):
				out = append(out, d.Name+" (pattern must start with ^ and end with $)")
			case arbitraryPatterns[p]:
				out = append(out, d.Name+" (pattern allows any text)")
			default:
				re, err := compilePattern(p)
				if err != nil {
					out = append(out, d.Name+" (invalid pattern)")
					break
				}
				// Name the first probe the pattern accepts, so the author
				// sees what to take out of the pattern.
				if i := slices.IndexFunc(probes, func(pr probe) bool { return re.MatchString(pr.value) }); i >= 0 {
					out = append(out, d.Name+" (pattern allows shell metacharacters: "+probes[i].what+")")
				}
			}
		}
	}
	return out
}

// MaskParams returns a copy of params with secret values replaced by "***".
func MaskParams(params map[string]string, secret map[string]bool) map[string]string {
	out := make(map[string]string, len(params))
	for k, v := range params {
		if secret[k] {
			out[k] = "***"
		} else {
			out[k] = v
		}
	}
	return out
}

var targetRefRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ResolveTargets substitutes ${name} in targets with parameter or env values.
func ResolveTargets(targets []string, params, env map[string]string) ([]string, error) {
	out := make([]string, 0, len(targets))
	for _, t := range targets {
		var missing string
		r := targetRefRE.ReplaceAllStringFunc(t, func(m string) string {
			name := m[2 : len(m)-1]
			if v, ok := params[name]; ok {
				return v
			}
			if v, ok := env[name]; ok {
				return v
			}
			missing = name
			return m
		})
		if missing != "" {
			return nil, fmt.Errorf("target %q: unknown reference %q", t, missing)
		}
		out = append(out, r)
	}
	return out, nil
}

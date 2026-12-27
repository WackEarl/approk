package action

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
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
		s, err := checkParam(d, plainNumber(v))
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
	case "int":
		i, err := toInt(v)
		if err != nil {
			return "", err
		}
		if err := checkIntRange(i, d.Min, d.Max); err != nil {
			return "", err
		}
		return strconv.FormatInt(i, 10), nil
	case "number":
		f, err := toFloat(v)
		if err != nil {
			return "", err
		}
		if d.Min != nil && f < *d.Min {
			return "", fmt.Errorf("less than %v", *d.Min)
		}
		if d.Max != nil && f > *d.Max {
			return "", fmt.Errorf("greater than %v", *d.Max)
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

// maxExactFloat is 2^53. From here on a float64 cannot hold every integer, so
// an integer that came through a float64 may not be the one that was sent.
const maxExactFloat = 1 << 53

var (
	digitsRE = regexp.MustCompile(`^[+-]?[0-9]+$`)

	errIntRange    = fmt.Errorf("must be between %d and %d", math.MinInt64, math.MaxInt64)
	errIntNotation = errors.New("too large for this notation; write it as plain digits")
)

// plainNumber turns a json.Number into the Go value that the checks work on:
// digits become an int64, digits outside of int64 stay as they are, and any
// other notation becomes a float64. Other values are returned unchanged.
func plainNumber(v any) any {
	n, ok := v.(json.Number)
	if !ok {
		return v
	}
	s := n.String()
	// -0 is a float64, because an integer has no negative zero.
	if digitsRE.MatchString(s) && s != "-0" {
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i
		}
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	return n
}

// toInt reads an integer without rounding it. Digits are read as int64. Any
// other notation goes through a float64 and is refused from 2^53 on, where
// the float64 may be another integer than the one that was written.
func toInt(v any) (int64, error) {
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int64:
		return n, nil
	case uint64: // YAML has these only for values above int64
		if n > math.MaxInt64 {
			return 0, errIntRange
		}
		return int64(n), nil
	case json.Number:
		return toInt(n.String())
	case string:
		if digitsRE.MatchString(n) {
			i, err := strconv.ParseInt(n, 10, 64)
			if err != nil {
				return 0, errIntRange
			}
			return i, nil
		}
	}
	f, err := toFloat(v)
	switch {
	case err != nil:
		return 0, err
	case f != math.Trunc(f):
		return 0, errors.New("must be an integer")
	case math.Abs(f) >= maxExactFloat:
		return 0, errIntNotation
	}
	return int64(f), nil
}

// checkIntRange compares i with the bounds exactly, not as a float64.
func checkIntRange(i int64, lo, hi *float64) error {
	n := new(big.Float).SetInt64(i)
	if lo != nil {
		if math.IsNaN(*lo) { // big.NewFloat panics on it
			return errors.New("min is not a number")
		}
		if n.Cmp(big.NewFloat(*lo)) < 0 {
			return fmt.Errorf("less than %v", *lo)
		}
	}
	if hi != nil {
		if math.IsNaN(*hi) {
			return errors.New("max is not a number")
		}
		if n.Cmp(big.NewFloat(*hi)) > 0 {
			return fmt.Errorf("greater than %v", *hi)
		}
	}
	return nil
}

func toFloat(v any) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case int:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case json.Number:
		return toFloat(n.String())
	case string:
		f, err := strconv.ParseFloat(n, 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, nil
		}
	}
	return 0, errors.New("must be a number")
}

// anchoredPattern reports whether p claims to match a whole value: it starts
// with ^ and ends with an unescaped $.
func anchoredPattern(p string) bool {
	return strings.HasPrefix(p, "^") && strings.HasSuffix(p, "$") && !strings.HasSuffix(p, `\$`)
}

// compilePattern compiles the pattern of a parameter as effectivePattern
// reads it. Validation of the values and the check for approval: none both
// use that pattern, so they see the same one.
func compilePattern(p string) (*regexp.Regexp, error) {
	re, err := regexp.Compile(p)
	if err != nil || !anchoredPattern(p) {
		return re, err
	}
	// The original compiled on its own, so it is balanced and the wrapper
	// cannot be used to close a group early (^a)(b$).
	return regexp.Compile(effectivePattern(p))
}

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
			default:
				// The syntax tree of the pattern, not sample values: a
				// pattern that can match a metacharacter anywhere in a
				// value does not restrict the value.
				meta, err := patternMeta(p)
				switch {
				case err != nil:
					out = append(out, d.Name+" (invalid pattern)")
				case meta != 0:
					// Name them, so the author sees what to take out.
					out = append(out, d.Name+" (pattern allows shell metacharacters: "+meta.describe()+")")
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

// WithoutSecretDefaults returns a copy of a for an answer of the API, in which
// the default of a secret parameter is "***". a itself is not changed. The copy
// is only for output: it must not be run or hashed.
func WithoutSecretDefaults(a *Action) *Action {
	out := *a
	out.Params = slices.Clone(a.Params)
	for i, p := range out.Params {
		if p.Secret && p.Default != nil {
			out.Params[i].Default = "***"
		}
	}
	return &out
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

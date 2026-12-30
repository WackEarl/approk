// Package lint runs syntax checks (bash -n, sh -n, python) and optional
// shellcheck on scripts, and compares the shebang with the language. Syntax
// errors block, everything else is a warning.
package lint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"time"
)

// Local checks scripts with interpreters found on this machine.
type Local struct {
	// UseShellcheck enables shellcheck findings when the binary exists.
	UseShellcheck bool
}

const checkTimeout = 10 * time.Second

func run(name string, stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: name and arguments are fixed by the caller (interpreters, shellcheck)
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func available(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// shellName maps a script language to the name of its interpreter. The result
// is always one of a few fixed names, never the caller's string, so the
// program that run starts is not influenced by the script being checked.
func shellName(language string) string {
	switch language {
	case "bash":
		return "bash"
	case "sh":
		return "sh"
	}
	return ""
}

// Check implements action.Linter.
func (l Local) Check(language, code string) (warnings []string, syntaxErr error) {
	if w := shebangWarning(language, code); w != "" {
		warnings = append(warnings, w)
	}
	switch language {
	case "bash", "sh":
		shell := shellName(language)
		if !available(shell) {
			return append(warnings, shell+" not available, syntax not checked"), nil
		}
		if out, err := run(shell, code, "-n"); err != nil {
			syntaxErr = errors.New(cleanShell(out))
		} else {
			warnings = append(warnings, shellWarnings(out)...)
		}
		if syntaxErr == nil && l.UseShellcheck && available("shellcheck") {
			out, err := run("shellcheck", code, "-s", shell, "-f", "gcc", "-")
			var ee *exec.ExitError
			if err != nil && errors.As(err, &ee) && out != "" {
				for line := range strings.SplitSeq(out, "\n") {
					warnings = append(warnings, "shellcheck: "+strings.TrimPrefix(line, "-:"))
				}
			}
		}
	case "python":
		if !available("python3") {
			return append(warnings, "python3 not available, syntax not checked"), nil
		}
		out, err := run("python3", code, "-c", "import ast,sys; ast.parse(sys.stdin.read(), '<code>')")
		if err != nil {
			lines := strings.Split(out, "\n")
			syntaxErr = errors.New(lines[len(lines)-1])
		}
	}
	return warnings, syntaxErr
}

func cleanShell(out string) string {
	out = strings.ReplaceAll(out, "bash: ", "")
	out = strings.ReplaceAll(out, "sh: ", "")
	if out == "" {
		return "invalid syntax"
	}
	return out
}

// shellWarningRE is a warning of bash -n, for example
//
//	bash: line 2: warning: here-document at line 1 delimited by end-of-file (wanted `EOF')
//
// bash prints it and ends with exit code 0.
var shellWarningRE = regexp.MustCompile(`(?m)^(?:bash: |sh: )?(line \d+: warning: .+)$`)

func shellWarnings(out string) []string {
	var ws []string
	for _, m := range shellWarningRE.FindAllStringSubmatch(out, -1) {
		ws = append(ws, clip(m[1], 200))
	}
	return ws
}

// shebangWarning says that the first line of a script names another
// interpreter than its language. approk starts the interpreter of the language
// and never reads the shebang, so only the text is misleading. A shebang of sh
// is no contradiction to bash, which runs it; the other way round it is.
func shebangWarning(language, code string) string {
	if language != "bash" && language != "sh" && language != "python" {
		return ""
	}
	line, ok := strings.CutPrefix(code, "#!")
	if !ok {
		return ""
	}
	line, _, _ = strings.Cut(line, "\n")
	name := interpreter(strings.Fields(line))
	switch strings.TrimRight(name, "0123456789.-") { // python3.12 is python
	case "", language:
		return ""
	case "sh":
		if language == "bash" {
			return ""
		}
	}
	return fmt.Sprintf("shebang: the first line %q names %q, but the language is %s; the language decides, the shebang is ignored",
		clip("#!"+strings.TrimSpace(line), 80), clip(name, 40), language)
}

// interpreter returns the name of the program that the words of a shebang
// start, without its directory: also the one behind env and its options.
func interpreter(words []string) string {
	if len(words) == 0 {
		return ""
	}
	if name := path.Base(words[0]); name != "env" {
		return name
	}
	for i := 1; i < len(words); i++ {
		w := words[i]
		if long, ok := strings.CutPrefix(w, "--"); ok {
			name, value, inline := strings.Cut(long, "=")
			switch {
			case name == "split-string" && value != "":
				return interpreter(append([]string{"env", value}, words[i+1:]...))
			case !inline && (name == "unset" || name == "chdir" || name == "argv0"):
				i++ // the next word is its value
			}
			continue
		}
		if short, ok := strings.CutPrefix(w, "-"); ok {
			// -S, -u, -C and -a take the rest of the word or the next word.
			j := strings.IndexAny(short, "SuCa")
			switch {
			case j < 0:
			case short[j] == 'S' && short[j+1:] != "":
				return interpreter(append([]string{"env", short[j+1:]}, words[i+1:]...))
			case short[j] != 'S' && short[j+1:] == "":
				i++
			}
			continue
		}
		if !strings.Contains(w, "=") { // NAME=value sets a variable
			return path.Base(w)
		}
	}
	return ""
}

// clip keeps a text that comes from the script short.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "\u2026"
	}
	return s
}

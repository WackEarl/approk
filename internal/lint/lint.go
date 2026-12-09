// Package lint runs syntax checks (bash -n, sh -n, python) and optional
// shellcheck on scripts. Syntax errors block, lint findings are warnings.
package lint

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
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
	switch language {
	case "bash", "sh":
		shell := shellName(language)
		if !available(shell) {
			return []string{shell + " not available, syntax not checked"}, nil
		}
		if out, err := run(shell, code, "-n"); err != nil {
			syntaxErr = errors.New(cleanShell(out))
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
			return []string{"python3 not available, syntax not checked"}, nil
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

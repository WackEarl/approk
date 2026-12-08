// Package lint runs syntax checks (bash -n, sh -n, python) and optional
// shellcheck on scripts. Syntax errors block, lint findings are warnings.
package lint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	cmd := exec.CommandContext(ctx, name, args...)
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

// Check implements action.Linter.
func (l Local) Check(language, code string) (error, []string) {
	var warnings []string
	var syntax error
	switch language {
	case "bash", "sh":
		if !available(language) {
			return nil, []string{language + " not available, syntax not checked"}
		}
		if out, err := run(language, code, "-n"); err != nil {
			syntax = errors.New(cleanShell(out))
		}
		if syntax == nil && l.UseShellcheck && available("shellcheck") {
			shell := language
			out, err := run("shellcheck", code, "-s", shell, "-f", "gcc", "-")
			var ee *exec.ExitError
			if err != nil && errors.As(err, &ee) && out != "" {
				for _, line := range strings.Split(out, "\n") {
					warnings = append(warnings, "shellcheck: "+strings.TrimPrefix(line, "-:"))
				}
			}
		}
	case "python":
		if !available("python3") {
			return nil, []string{"python3 not available, syntax not checked"}
		}
		out, err := run("python3", code, "-c", "import ast,sys; ast.parse(sys.stdin.read(), '<code>')")
		if err != nil {
			lines := strings.Split(out, "\n")
			syntax = fmt.Errorf("%s", lines[len(lines)-1])
		}
	}
	return syntax, warnings
}

func cleanShell(out string) string {
	out = strings.ReplaceAll(out, "bash: ", "")
	out = strings.ReplaceAll(out, "sh: ", "")
	if out == "" {
		return "invalid syntax"
	}
	return out
}

package lint

import (
	"os/exec"
	"strings"
	"testing"
)

func TestLocalSyntax(t *testing.T) {
	l := Local{}
	cases := []struct {
		lang, code string
		bad        bool
	}{
		{"bash", "echo ok\n", false},
		{"bash", "if then fi(\n", true},
		{"sh", "for x in; do echo $x; done\n", false},
		{"sh", "case x in\n", true},
		{"python", "print('ok')\n", false},
		{"python", "def (:\n", true},
	}
	for _, c := range cases {
		if _, err := exec.LookPath(map[string]string{"bash": "bash", "sh": "sh", "python": "python3"}[c.lang]); err != nil {
			t.Skipf("%s not installed", c.lang)
		}
		_, err := l.Check(c.lang, c.code)
		if (err != nil) != c.bad {
			t.Errorf("%s %q: err=%v, want bad=%v", c.lang, c.code, err, c.bad)
		}
	}
}

func TestShellcheckFindingsAreWarnings(t *testing.T) {
	if _, err := exec.LookPath("shellcheck"); err != nil {
		t.Skip("shellcheck not installed")
	}
	warnings, err := Local{UseShellcheck: true}.Check("bash", "rm $1\n")
	if err != nil {
		t.Fatalf("lint finding must not be a syntax error: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatal("expected a shellcheck warning for unquoted $1")
	}
}

// Only the fixed interpreter names are ever started; any other language is
// not checked at all, and nothing of it reaches exec.
func TestShellNameOnlyReturnsFixedInterpreters(t *testing.T) {
	for in, want := range map[string]string{"bash": "bash", "sh": "sh", "": "", "zsh": "", "../../bin/sh": "", "bash -c id": ""} {
		if got := shellName(in); got != want {
			t.Errorf("shellName(%q) = %q, want %q", in, got, want)
		}
	}
	warnings, err := Local{UseShellcheck: true}.Check("../../bin/sh", "touch /tmp/should-not-exist\n")
	if err != nil || len(warnings) != 0 {
		t.Errorf("unknown language: %v %v", warnings, err)
	}
}

// The shebang is compared with the language: every case that is a contradiction
// and every one that is none.
func TestShebangWarning(t *testing.T) {
	for _, c := range []struct{ lang, line, names string }{
		{"bash", "#!/bin/bash", ""},
		{"bash", "#!/bin/sh", ""},
		{"bash", "#! /usr/local/bin/bash5.2 -e", ""},
		{"bash", "#!/usr/bin/env bash", ""},
		{"bash", "#!/bin/bash\r", ""},
		{"sh", "#!/bin/sh -e", ""},
		{"python", "#!/usr/bin/python3.12", ""},
		{"python", "#!/usr/bin/env -S python3 -u", ""},
		{"python", "#!/usr/bin/env -Spython3 -u", ""},
		{"python", "#!/usr/bin/env -iS python3", ""},
		{"python", "#!/usr/bin/env --split-string=python3 -u", ""},
		{"python", "#!/usr/bin/env -i -u HOME --chdir /tmp --unset=X A=b /opt/bin/python3", ""},
		{"bash", "# no shebang", ""},
		{"bash", " #!/usr/bin/perl", ""},
		{"bash", "#!", ""},
		{"bash", "#!/usr/bin/env", ""},
		{"docker", "#!/usr/bin/perl", ""},

		{"sh", "#!/bin/bash", "bash"},
		{"sh", "#!/usr/bin/env bash", "bash"},
		{"bash", "#!/usr/bin/python3", "python3"},
		{"bash", "#!/usr/bin/env -S python3 -u", "python3"},
		{"bash", "#!/usr/bin/env -u HOME A=b perl", "perl"},
		{"python", "#!/bin/sh", "sh"},
		{"python", "#!/usr/bin/pythonista", "pythonista"},
		{"bash", "#!/usr/bin/\u202ehsab", `\u202ehsab`},
	} {
		got := shebangWarning(c.lang, c.line+"\necho hi\n")
		if c.names == "" {
			if got != "" {
				t.Errorf("%s, %q: unexpected warning %s", c.lang, c.line, got)
			}
			continue
		}
		if !strings.Contains(got, ` names "`+c.names+`", but the language is `+c.lang+"; the language decides") {
			t.Errorf("%s, %q: got %q", c.lang, c.line, got)
		}
	}
	if got := shebangWarning("bash", "#!/"+strings.Repeat("x", 5000)); got == "" || len(got) > 400 {
		t.Errorf("a long first line gives %d bytes", len(got))
	}
}

// A shebang that contradicts the language never blocks, and it is reported
// next to a syntax error.
func TestShebangIsOnlyAWarning(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	warnings, err := Local{}.Check("sh", "#!/bin/bash\necho hi\n")
	if err != nil || len(warnings) != 1 || !strings.HasPrefix(warnings[0], "shebang: ") {
		t.Errorf("got %q, %v", warnings, err)
	}
}

// bash -n reports a here-document without its end line as a warning and ends
// with exit code 0.
func TestOpenHeredocIsAWarning(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not installed")
	}
	warnings, err := Local{}.Check("bash", "cat <<EOF\necho hi\n EOF\n")
	if err != nil {
		t.Fatalf("an open here-document must not block: %v", err)
	}
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], "line ") || !strings.Contains(warnings[0], "warning: here-document at line 1") || !strings.Contains(warnings[0], "EOF") {
		t.Errorf("got %q", warnings)
	}
	if warnings, err := (Local{}).Check("bash", "cat <<EOF\nline 2: warning: text\nEOF\n"); err != nil || len(warnings) != 0 {
		t.Errorf("a closed here-document: %q, %v", warnings, err)
	}
	// With a syntax error there is no warning: the script is refused.
	if warnings, err := (Local{}).Check("bash", "if true; then\ncat <<EOF\n"); err == nil || len(warnings) != 0 {
		t.Errorf("with a syntax error: %q, %v", warnings, err)
	}
}

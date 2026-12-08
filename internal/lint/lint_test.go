package lint

import (
	"os/exec"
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

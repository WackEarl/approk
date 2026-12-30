package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// browserScriptExt marks a test that runs a browser script itself. It is
// declared outside TestCIRunsEveryBrowserTest so that the test does not count
// itself as a browser test.
const browserScriptExt = ".mjs"

// TestCIRunsEveryBrowserTest: browser tests are skipped without Node and
// Chromium, and only the CI job a11y installs them. It runs a list of tests, so
// every browser test of this package has to match its -run expression.
func TestCIRunsEveryBrowserTest(t *testing.T) {
	t.Parallel()
	run := a11yRunExpression(t)
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	fset := token.NewFileSet()
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || !usesBrowser(fn) {
				continue
			}
			found++
			if !run.MatchString(fn.Name.Name) {
				t.Errorf("%s (%s) is a browser test, but the -run expression of the CI job a11y does not match it", fn.Name.Name, file)
			}
		}
	}
	if found == 0 {
		t.Fatal("no browser test found")
	}
}

// a11yRunExpression is the -run expression of the step "Accessibility check" in
// the CI job a11y.
func a11yRunExpression(t *testing.T) *regexp.Regexp {
	t.Helper()
	data, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	for _, step := range workflow.Jobs["a11y"].Steps {
		if step.Name != "Accessibility check" {
			continue
		}
		if m := regexp.MustCompile(`\s-run\s+'([^']+)'`).FindStringSubmatch(step.Run); m != nil {
			return regexp.MustCompile(m[1])
		}
	}
	t.Fatal("no -run expression in the step \"Accessibility check\" of the job a11y")
	return nil
}

// usesBrowser reports whether fn calls uiBrowser or uiBrowserWith, or names a
// browser script.
func usesBrowser(fn *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fn, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && (id.Name == "uiBrowser" || id.Name == "uiBrowserWith") {
				found = true
			}
		case *ast.BasicLit:
			if n.Kind == token.STRING {
				if s, err := strconv.Unquote(n.Value); err == nil && strings.HasSuffix(s, browserScriptExt) {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

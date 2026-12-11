package executor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/sandbox"
)

// Regression (S1): a script replaces out/ or in/ of its work directory with
// a symlink to a directory it cannot reach under Landlock. approk runs
// outside the sandbox and must not follow the link when it reads outputs
// or writes inputs.
func TestScriptCannotRedirectApprokThroughSymlinks(t *testing.T) {
	needLandlock(t, 1)
	for _, profile := range []string{"workdir", "readonly"} {
		t.Run(profile, func(t *testing.T) {
			b := newSbox(t, config.Executor{Sandbox: profile}, SandboxOptions{})
			victim := filepath.Join(b.root, "victim")
			os.Mkdir(victim, 0o700)
			os.WriteFile(filepath.Join(victim, "secret"), []byte("top-secret\n"), 0o600)
			os.WriteFile(filepath.Join(victim, "value"), []byte("ORIGINAL"), 0o600)
			code := `
cd "$APPROK_WORKDIR"
for d in out in; do
  mv "$d" "$d.real" 2>/dev/null && ln -s "$VICTIM" "$d" 2>/dev/null && echo SWAPPED-$d
done
ln -s "$VICTIM/secret" out/secret 2>/dev/null
ln -s "$VICTIM" out/dir 2>/dev/null
echo finished
`
			_, out, err := b.run(code, map[string]string{"VICTIM": victim})
			if err != nil || !strings.Contains(out, "finished") {
				t.Fatalf("%v %q", err, out)
			}
			if strings.Contains(out, "SWAPPED") {
				t.Errorf("the script could replace a work subdirectory: %q", out)
			}
			if v, err := b.s.Get(context.Background(), "out/secret", 64); err == nil {
				t.Errorf("approk read through a symlink: %q", v)
			}
			_ = b.s.Put(context.Background(), "in/value", []byte("PWNED"))
			if got, _ := os.ReadFile(filepath.Join(victim, "value")); string(got) != "ORIGINAL" {
				t.Errorf("approk wrote through a symlink: %q", got)
			}
		})
	}
}

// Regression (S1): even if out/ is a symlink (planted by hand here, the
// way a script without Landlock could), approk must not leave the work
// directory.
func TestWorkdirAccessStaysInsideRoot(t *testing.T) {
	t.Setenv(sandbox.TestABIEnv, "0")
	b := newSbox(t, config.Executor{Sandbox: "none"}, SandboxOptions{AllowUnconfined: true})
	victim := filepath.Join(b.root, "victim")
	os.Mkdir(victim, 0o700)
	os.WriteFile(filepath.Join(victim, "secret"), []byte("top-secret\n"), 0o600)
	os.WriteFile(filepath.Join(victim, "value"), []byte("ORIGINAL"), 0o600)
	for _, d := range []string{"out", "in", "files"} {
		p := filepath.Join(b.s.Workdir(), d)
		if err := os.Rename(p, p+".real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, p); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := b.s.Get(context.Background(), "out/secret", 64); err == nil {
		t.Errorf("Get followed out/ outside the work directory: %q", v)
	}
	for _, name := range []string{"in/value", "files/value"} {
		_ = b.s.Put(context.Background(), name, []byte("PWNED"))
	}
	if got, _ := os.ReadFile(filepath.Join(victim, "value")); string(got) != "ORIGINAL" {
		t.Errorf("Put followed a symlinked directory: %q", got)
	}
	// The code file goes to code/, which is not swapped here; the run
	// itself must still work.
	if _, _, err := b.run("true", nil); err != nil {
		t.Fatalf("run: %v", err)
	}
}

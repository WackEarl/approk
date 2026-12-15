package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// exampleAction is a minimal action on an executor of the test environment
// (alias fake), with the given id and executor alias.
func exampleAction(id, executor string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte(`id: ` + id + `
title: Example ` + id + `
parts:
  - id: only
    title: Do it
    purpose: Test
    category: safe
    executor: ` + executor + `
    language: bash
    code: |
      true
`)}
}

func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

// A missing actions directory and an empty one both get the examples; the
// files are private to approk and load without errors.
func TestInstallExamplesFillsAMissingOrEmptyDirectory(t *testing.T) {
	src := fstest.MapFS{"b-second.yaml": exampleAction("second", "fake"), "a-first.yaml": exampleAction("first", "fake")}
	for name, prepare := range map[string]func(dir string){
		"missing": func(dir string) { _ = os.RemoveAll(dir) },
		"empty":   func(dir string) { _ = os.RemoveAll(dir); _ = os.MkdirAll(dir, 0o700) },
		"only other files": func(dir string) {
			_ = os.RemoveAll(dir)
			_ = os.MkdirAll(dir, 0o700)
			_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("keep"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			en := newEnv(t, nil)
			dir := en.cfg.Paths.Actions
			prepare(dir)
			res, err := en.e.InstallExamples(src)
			if err != nil {
				t.Fatal(err)
			}
			if res.Existing || !slices.Equal(res.Installed, []string{"a-first.yaml", "b-second.yaml"}) || len(res.Skipped) != 0 {
				t.Fatalf("result %+v", res)
			}
			for _, f := range []string{"a-first.yaml", "b-second.yaml"} {
				fi, err := os.Stat(filepath.Join(dir, f))
				if err != nil || fi.Mode().Perm() != 0o600 {
					t.Fatalf("%s: %v %v", f, fi, err)
				}
			}
			if name == "only other files" {
				if b, _ := os.ReadFile(filepath.Join(dir, "notes.txt")); string(b) != "keep" {
					t.Fatalf("notes.txt = %q", b)
				}
			}
			c, err := en.e.Reload(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range c.Loaded {
				if l.Err != nil {
					t.Errorf("%s: %v", l.Path, l.Err)
				}
			}
			if c.Actions["first"] == nil || c.Actions["second"] == nil {
				t.Fatalf("actions %v", c.Actions)
			}
		})
	}
}

// Whatever is in the directory stays as it is: no example is added, no file
// changes, whether the action is at the top, in a subdirectory or a .yml file.
func TestInstallExamplesLeavesExistingActionsAlone(t *testing.T) {
	src := fstest.MapFS{"example.yaml": exampleAction("example", "fake")}
	for name, file := range map[string]string{"yaml": "mine.yaml", "yml": "mine.yml", "subdirectory": "team/mine.yaml", "broken file": "broken.yaml"} {
		t.Run(name, func(t *testing.T) {
			en := newEnv(t, nil)
			dir := en.cfg.Paths.Actions
			p := filepath.Join(dir, file)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			body := "id: mine\n"
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			before := listFiles(t, dir)
			res, err := en.e.InstallExamples(src)
			if err != nil {
				t.Fatal(err)
			}
			if !res.Existing || len(res.Installed) != 0 || len(res.Skipped) != 0 {
				t.Fatalf("result %+v", res)
			}
			if after := listFiles(t, dir); !slices.Equal(before, after) {
				t.Fatalf("files %v, were %v", after, before)
			}
			if b, _ := os.ReadFile(p); string(b) != body {
				t.Fatalf("%s changed: %q", file, b)
			}
		})
	}
}

// An example that this configuration cannot load (here: it names an executor
// that does not exist) is reported and not written; the others are.
func TestInstallExamplesSkipsWhatDoesNotLoad(t *testing.T) {
	en := newEnv(t, nil)
	dir := en.cfg.Paths.Actions
	src := fstest.MapFS{
		"needs-docker.yaml": exampleAction("needs-docker", "docker"),
		"works.yaml":        exampleAction("works", "fake"),
		"not-yaml.txt":      &fstest.MapFile{Data: []byte("ignored")},
		"broken.yaml":       &fstest.MapFile{Data: []byte("id: [\n")},
	}
	res, err := en.e.InstallExamples(src)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Installed, []string{"works.yaml"}) {
		t.Fatalf("installed %v", res.Installed)
	}
	if got := listFiles(t, dir); !slices.Equal(got, []string{"works.yaml"}) {
		t.Fatalf("files %v", got)
	}
	if len(res.Skipped) != 2 || res.Skipped[0].File != "broken.yaml" || res.Skipped[1].File != "needs-docker.yaml" || !strings.Contains(res.Skipped[1].Reason, `unknown executor "docker"`) {
		t.Fatalf("skipped %+v", res.Skipped)
	}
}

// When no example loads, nothing is written and no directory is created.
func TestInstallExamplesWritesNothingWhenNothingLoads(t *testing.T) {
	en := newEnv(t, nil)
	dir := en.cfg.Paths.Actions
	_ = os.RemoveAll(dir)
	res, err := en.e.InstallExamples(fstest.MapFS{"a.yaml": exampleAction("a", "docker")})
	if err != nil || len(res.Installed) != 0 || len(res.Skipped) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory was created: %v", err)
	}
}

// A directory that cannot be written is an error for the caller to log, not
// a partial install.
func TestInstallExamplesReportsAnUnwritableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	en := newEnv(t, nil)
	dir := en.cfg.Paths.Actions
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	res, err := en.e.InstallExamples(fstest.MapFS{"a.yaml": exampleAction("a", "fake")})
	if err == nil || len(res.Installed) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := listFiles(t, dir); len(got) != 0 {
		t.Fatalf("files %v", got)
	}
}

// A write that fails after the first file leaves nothing behind: the
// directory would otherwise count as "has actions" at the next start and
// never get the rest. The failure is made by a directory that has the name of
// the second example.
func TestInstallExamplesIsAllOrNothing(t *testing.T) {
	en := newEnv(t, nil)
	dir := en.cfg.Paths.Actions
	if err := os.MkdirAll(filepath.Join(dir, "b.yaml"), 0o700); err != nil { // a directory is not an action file
		t.Fatal(err)
	}
	res, err := en.e.InstallExamples(fstest.MapFS{
		"a.yaml": exampleAction("a", "fake"),
		"b.yaml": exampleAction("b", "fake"),
		"c.yaml": exampleAction("c", "fake"),
	})
	if err == nil || !strings.Contains(err.Error(), "b.yaml") {
		t.Fatalf("err = %v", err)
	}
	if len(res.Installed) != 0 {
		t.Errorf("result lists %v", res.Installed)
	}
	if got := listFiles(t, dir); len(got) != 0 {
		t.Errorf("files left behind: %v", got)
	}
	// With the obstacle gone the next call installs everything.
	if err := os.Remove(filepath.Join(dir, "b.yaml")); err != nil {
		t.Fatal(err)
	}
	res, err = en.e.InstallExamples(fstest.MapFS{"a.yaml": exampleAction("a", "fake"), "b.yaml": exampleAction("b", "fake")})
	if err != nil || len(res.Installed) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
}

// An existing file is never overwritten, even when it appears between the
// check and the write.
func TestWriteNewFileDoesNotOverwrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.yaml")
	if err := os.WriteFile(p, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeNewFile(p, []byte("other")); err == nil {
		t.Fatal("overwrote an existing file")
	}
	if b, _ := os.ReadFile(p); string(b) != "mine" {
		t.Fatalf("file = %q", b)
	}
}

func TestHasActionFile(t *testing.T) {
	dir := t.TempDir()
	if has, err := hasActionFile(filepath.Join(dir, "missing")); err != nil || has {
		t.Fatalf("missing: %v %v", has, err)
	}
	if has, err := hasActionFile(dir); err != nil || has {
		t.Fatalf("empty: %v %v", has, err)
	}
	_ = os.WriteFile(filepath.Join(dir, "x.yaml.bak"), nil, 0o600)
	_ = os.Mkdir(filepath.Join(dir, "sub.yaml"), 0o700) // a directory is not a file
	if has, err := hasActionFile(dir); err != nil || has {
		t.Fatalf("other names: %v %v", has, err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "a", "b"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "a", "b", "x.yml"), nil, 0o600)
	if has, err := hasActionFile(dir); err != nil || !has {
		t.Fatalf("nested: %v %v", has, err)
	}
}

// The same rule as action.LoadDir: the suffix is case sensitive, a symbolic
// link to a file counts, and an unreadable directory is an error.
func TestHasActionFileFollowsTheRuleOfTheLoader(t *testing.T) {
	t.Run("upper case suffix", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "x.YAML"), nil, 0o600)
		_ = os.WriteFile(filepath.Join(dir, "y.Yml"), nil, 0o600)
		if has, err := hasActionFile(dir); err != nil || has {
			t.Fatalf("%v %v", has, err)
		}
	})
	t.Run("symbolic link to a file", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "real.txt")
		_ = os.WriteFile(target, nil, 0o600)
		if err := os.Symlink(target, filepath.Join(dir, "a.yaml")); err != nil {
			t.Skip(err)
		}
		if has, err := hasActionFile(dir); err != nil || !has {
			t.Fatalf("%v %v", has, err)
		}
	})
	t.Run("symbolic link as the directory", func(t *testing.T) {
		linked, link := t.TempDir(), filepath.Join(t.TempDir(), "actions")
		if err := os.Symlink(linked, link); err != nil {
			t.Skip(err)
		}
		if has, err := hasActionFile(link); err != nil || has {
			t.Fatalf("empty target: %v %v", has, err)
		}
		_ = os.WriteFile(filepath.Join(linked, "a.yaml"), nil, 0o600)
		if has, err := hasActionFile(link); err != nil || !has {
			t.Fatalf("a target with an action: %v %v", has, err)
		}
	})
	t.Run("unreadable subdirectory", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can read every directory")
		}
		dir := t.TempDir()
		sub := filepath.Join(dir, "locked")
		_ = os.Mkdir(sub, 0o700)
		_ = os.Chmod(sub, 0)
		t.Cleanup(func() { _ = os.Chmod(sub, 0o700) })
		if has, err := hasActionFile(dir); err == nil || has {
			t.Fatalf("%v %v", has, err)
		}
	})
}

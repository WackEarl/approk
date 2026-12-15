package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/WackEarl/approk/internal/action"
)

// ExampleResult tells what InstallExamples did.
type ExampleResult struct {
	// Existing is true when the actions directory already had action files:
	// nothing was written then.
	Existing bool
	// Installed lists the files that were written.
	Installed []string
	// Skipped lists the examples that this configuration cannot load, for
	// example because they need an executor or a probe that is not
	// configured. They were not written.
	Skipped []SkippedExample
}

// SkippedExample is an example action that was not installed.
type SkippedExample struct {
	File   string
	Reason string
}

// InstallExamples writes the example actions of src (one action per *.yaml
// file at its top) into the actions directory, but only when that directory
// has no action file (*.yaml or *.yml, at any depth) yet: it is missing or
// empty. Existing actions are never touched, and an existing file is never
// overwritten. An example is installed only when it loads with this
// configuration (the executors, commands and probes it names exist), so the
// directory never starts with an action that does not load.
//
// Call it before Start, which loads the directory.
func (e *Engine) InstallExamples(src fs.FS) (ExampleResult, error) {
	var res ExampleResult
	dir := e.cfg.Paths.Actions
	has, err := hasActionFile(dir)
	if err != nil {
		return res, fmt.Errorf("check the actions directory: %w", err)
	}
	if has {
		res.Existing = true
		return res, nil
	}
	names, err := fs.Glob(src, "*.yaml")
	if err != nil {
		return res, err
	}
	slices.Sort(names)
	type example struct {
		name string
		data []byte
	}
	var install []example
	for _, name := range names {
		data, err := fs.ReadFile(src, name)
		if err != nil {
			return res, err
		}
		if err := e.exampleLoads(data, dir); err != nil {
			res.Skipped = append(res.Skipped, SkippedExample{File: name, Reason: err.Error()})
			continue
		}
		install = append(install, example{name, data})
	}
	if len(install) == 0 {
		return res, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return res, err
	}
	for _, ex := range install {
		if err := writeNewFile(filepath.Join(dir, path.Base(ex.name)), ex.data); err != nil {
			return res, fmt.Errorf("write %s: %w", ex.name, err)
		}
		res.Installed = append(res.Installed, ex.name)
	}
	return res, nil
}

// exampleLoads reports why an example would not load with this
// configuration, as the load of the actions directory would.
func (e *Engine) exampleLoads(data []byte, dir string) error {
	a, err := action.ParseYAML(data, dir)
	if err != nil {
		return err
	}
	_, err = action.Validate(a, e.opts)
	return err
}

// hasActionFile reports whether dir holds a file that the load of the
// actions directory reads (*.yaml or *.yml). A directory that does not exist
// holds none.
func hasActionFile(dir string) (bool, error) {
	errFound := errors.New("found")
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".yml")) {
			return errFound
		}
		return nil
	})
	switch {
	case errors.Is(err, errFound):
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// writeNewFile creates name (private to approk) and fails when it exists.
func writeNewFile(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(name)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

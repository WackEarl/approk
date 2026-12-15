package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// needDocker are the example actions that act on the approk container
// through a docker executor. They load only with
// examples/config.container-docker.yaml; every other example must load with
// examples/config.container.yaml, the configuration of the image.
var needDocker = []string{"approk-doctor.yaml", "approk-logs.yaml", "backup-database.yaml", "restart-approk.yaml", "validate-config.yaml"}

// validateExamples copies the example actions into an actions directory of a
// copy of the configuration (the container paths moved below a temporary
// directory) and returns what `approk validate` reports per file.
func validateExamples(t *testing.T, config string) (loaded, failed []string) {
	t.Helper()
	dir := t.TempDir()
	conf, err := os.ReadFile(filepath.Join("..", "..", "examples", config))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/data", "/actions", "/archive", "/work"} {
		conf = bytes.ReplaceAll(conf, []byte(": "+p+"\n"), []byte(": "+filepath.Join(dir, p)+"\n"))
		conf = bytes.ReplaceAll(conf, []byte(": "+p+" "), []byte(": "+filepath.Join(dir, p)+" "))
	}
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, conf, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "actions"), 0o700); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "examples", "actions", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no example actions: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "actions", filepath.Base(f)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, out, _ := cli(t, "", "-config", cfg, "validate")
	for _, m := range regexp.MustCompile(`(?m)^(ok  |FAIL) (\S+?)[: ]`).FindAllStringSubmatch(out, -1) {
		if m[1] == "FAIL" {
			failed = append(failed, m[2])
		} else {
			loaded = append(loaded, m[2])
		}
	}
	if len(loaded)+len(failed) != len(files) {
		t.Fatalf("validate reported %d of %d files:\n%s", len(loaded)+len(failed), len(files), out)
	}
	return loaded, failed
}

// No example action may be one that does not load: with the configuration of
// the image every example loads except the ones that need a docker executor,
// and those load with the container configuration that has one.
func TestExampleActionsLoadWithTheContainerConfigurations(t *testing.T) {
	loaded, failed := validateExamples(t, "config.container.yaml")
	if want := needDocker; !slices.Equal(failed, want) {
		t.Errorf("not loaded with config.container.yaml: %v, want exactly %v (an example that needs no docker executor must load; one that needs it belongs into needDocker)", failed, want)
	}
	if len(loaded) == 0 {
		t.Error("no example loads with config.container.yaml")
	}
	loaded, failed = validateExamples(t, "config.container-docker.yaml")
	if len(failed) != 0 {
		t.Errorf("not loaded with config.container-docker.yaml: %v", failed)
	}
	if len(loaded) < len(needDocker)+1 {
		t.Errorf("loaded with config.container-docker.yaml: %v", loaded)
	}
}

// config.container-docker.yaml is config.container.yaml plus the executor
// docker: the rest must not drift apart.
func TestContainerDockerConfigExtendsTheContainerConfig(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "examples", name))
		if err != nil {
			t.Fatal(err)
		}
		var keep []string
		for line := range strings.SplitSeq(string(b), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") && line != "" {
				keep = append(keep, line)
			}
		}
		return strings.Join(keep, "\n")
	}
	plain, withDocker := read("config.container.yaml"), read("config.container-docker.yaml")
	head, _, ok := strings.Cut(withDocker, "\n  docker:\n")
	if !ok || strings.TrimSpace(head) != strings.TrimSpace(plain) {
		t.Errorf("config.container-docker.yaml must start with the content of config.container.yaml, then add the executor docker.\nplain:\n%s\nwith docker:\n%s", plain, withDocker)
	}
}

// approk serve fills an empty actions directory with the examples that load
// with its configuration, says what it skipped, and leaves everything alone
// when the setting is off or an action is there.
func TestServeInstallsExamplesIntoAnEmptyActionsDirectory(t *testing.T) {
	t.Run("empty directory", func(t *testing.T) {
		addr := freePort(t)
		cfg, dir := writeConfig(t, addr)
		stop := serveFor(t, cfg, addr)
		log := stop()
		got := installedExamples(t, filepath.Join(dir, "actions"))
		if want := []string{"check-disk-space.yaml", "check-sandbox.yaml"}; !slices.Equal(got, want) {
			t.Errorf("installed %v, want %v", got, want)
		}
		if !strings.Contains(log, "example actions installed") {
			t.Errorf("no log line about the installed examples:\n%s", log)
		}
		if !strings.Contains(log, "example actions skipped") {
			t.Errorf("no log line about the skipped examples:\n%s", log)
		}
		// The docker examples need an executor this configuration lacks.
		for _, f := range []string{"approk-doctor.yaml", "restart-approk.yaml"} {
			if !strings.Contains(log, f) {
				t.Errorf("the log does not name %s as skipped:\n%s", f, log)
			}
		}
	})
	t.Run("an action is there", func(t *testing.T) {
		addr := freePort(t)
		cfg, dir := writeConfig(t, addr)
		mine := filepath.Join(dir, "actions", "mine.yaml")
		if err := os.WriteFile(mine, []byte("id: mine\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		stop := serveFor(t, cfg, addr)
		log := stop()
		if got := installedExamples(t, filepath.Join(dir, "actions")); !slices.Equal(got, []string{"mine.yaml"}) {
			t.Errorf("files %v", got)
		}
		if b, _ := os.ReadFile(mine); string(b) != "id: mine\n" {
			t.Errorf("mine.yaml changed: %q", b)
		}
		if strings.Contains(log, "example action") {
			t.Errorf("log mentions example actions:\n%s", log)
		}
	})
	t.Run("switched off", func(t *testing.T) {
		addr := freePort(t)
		cfg, dir := writeConfig(t, addr)
		f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("actions:\n  install_examples: false\n"); err != nil {
			t.Fatal(err)
		}
		f.Close()
		stop := serveFor(t, cfg, addr)
		stop()
		if got := installedExamples(t, filepath.Join(dir, "actions")); len(got) != 0 {
			t.Errorf("installed %v although actions.install_examples is false", got)
		}
	})
}

func installedExamples(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

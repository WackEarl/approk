package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/sandbox"
)

// Every configured file with a secret is a protected path, and doctor warns
// when the script user can read it.
func TestDoctorSecretFiles(t *testing.T) {
	so := executor.SandboxOptions{RunAs: sandbox.RunAs{UID: 10001, GID: 10001, Set: true}}
	for name, add := range map[string]func(cfg *config.Config, file string){
		"callback bearer token": func(cfg *config.Config, file string) {
			cfg.Callbacks.Clients = map[string]config.CallbackClient{"bot": {BearerTokenFile: file}}
		},
		"docker tls key": func(cfg *config.Config, file string) {
			cfg.Executors["x"] = config.Executor{Type: "docker", TLS: config.DockerTLS{KeyFile: file}}
		},
		"http tls key": func(cfg *config.Config, file string) {
			cfg.Executors["x"] = config.Executor{Type: "http", TLS: config.DockerTLS{KeyFile: file}}
		},
		"http header of the alias": func(cfg *config.Config, file string) {
			cfg.Executors["x"] = config.Executor{Type: "http", Headers: map[string]config.HTTPHeader{"Authorization": {File: file}}}
		},
		"http header of a request": func(cfg *config.Config, file string) {
			cfg.Executors["x"] = config.Executor{Type: "http", Requests: map[string]config.HTTPRequest{
				"status": {Headers: map[string]config.HTTPHeader{"X-Key": {File: file}}}}}
		},
		"mcp header": func(cfg *config.Config, file string) {
			cfg.Executors["x"] = config.Executor{Type: "mcp", Headers: map[string]config.HTTPHeader{"Authorization": {File: file}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			// The script user has to get as far as the file.
			for _, d := range []string{dir, filepath.Dir(dir)} {
				if err := os.Chmod(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cfg := testConfig(t, dir, "")
			file := filepath.Join(dir, "secret-file")
			if err := os.WriteFile(file, []byte("value"), 0o600); err != nil {
				t.Fatal(err)
			}
			add(cfg, file)
			if !slices.Contains(protectedPaths(cfg), file) {
				t.Errorf("%s is not a protected path: %q", file, protectedPaths(cfg))
			}
			if slices.Contains(protectedPaths(cfg), "") {
				t.Error("empty protected path")
			}
			warned := func() int {
				return strings.Count(strings.Join(sandboxWarnings(cfg, so, 0), "\n"), "protected path "+file+" is readable by the script user")
			}
			if n := warned(); n != 0 {
				t.Errorf("%d warnings for a file with mode 0600", n)
			}
			if err := os.Chmod(file, 0o644); err != nil {
				t.Fatal(err)
			}
			if n := warned(); n != 1 {
				t.Errorf("%d warnings for a file with mode 0644, want 1", n)
			}
		})
	}
}

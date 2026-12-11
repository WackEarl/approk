package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
)

// signInEnv is the environment that tells the browser scripts in
// internal/server/a11y which user to sign in as (password: the test password).
// The scripts get it through the environment, not the command line, so it does
// not show up in a process list.
func signInEnv(user string) []string {
	return []string{"APPROK_UI_USER=" + user, "APPROK_UI_PASSWORD=" + password}
}

// uiBrowser runs internal/server/a11y/ui.mjs <suite> as an administrator
// that signs in first, against an instance with a few users. It needs node and the Playwright browser of the
// accessibility check (npm ci in internal/server/a11y).
func uiBrowser(t *testing.T, suite string) {
	t.Helper()
	dir, err := filepath.Abs("a11y")
	if err != nil {
		t.Fatal(err)
	}
	skip := func(why string) {
		t.Helper()
		if os.Getenv("APPROK_REQUIRE_AXE") == "1" {
			t.Fatal(why)
		}
		t.Skip(why + " (APPROK_REQUIRE_AXE=1 makes this mandatory)")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		skip("node not found")
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules", "playwright")); err != nil {
		skip("run `npm ci` in internal/server/a11y first")
	}
	en := newEnv(t, mixedAction(), hello())
	// newEnv already has the users admin, alice and victor.
	if _, err := admin.CreateUser(t.Context(), en.st, "test", "carol", password, auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "ui.mjs", en.srv.URL, suite)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), signInEnv("admin")...)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("browser check %s failed: %v", suite, err)
	}
}

// TestThemeToggleBrowser: the header has a sun/moon toggle instead of the
// theme dropdown; it works with mouse and keyboard on desktop and at 390 px,
// follows the browser on the first visit and for a stored "system", keeps
// the choice across reloads and syncs other tabs.
func TestThemeToggleBrowser(t *testing.T) { uiBrowser(t, "theme") }

// TestUsersTableMobile: on the admin page every user has a Delete action
// that is visible and on one line, on desktop and at 390 px, and it opens a
// confirmation page.
func TestUsersTableMobile(t *testing.T) { uiBrowser(t, "users") }

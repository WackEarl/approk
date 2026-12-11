package provision

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeFile(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil { // the umask must not change the mode
		t.Fatal(err)
	}
	return p
}

func TestReadSecretFile(t *testing.T) {
	big := strings.Repeat("x", maxSecretBytes+1)
	tests := []struct {
		name    string
		content string
		want    string
		wantErr error
	}{
		{"plain", "s3cret-value", "s3cret-value", nil},
		{"unix newline", "s3cret-value\n", "s3cret-value", nil},
		{"windows newline", "s3cret-value\r\n", "s3cret-value", nil},
		{"inner and leading spaces are kept", "  pass word  \n", "  pass word  ", nil},
		{"limit", strings.Repeat("x", maxSecretBytes), strings.Repeat("x", maxSecretBytes), nil},
		{"empty", "", "", ErrEmptySecret},
		{"newline only", "\n", "", ErrEmptySecret},
		{"spaces only", "   \n", "", ErrEmptySecret},
		{"two lines", "one\ntwo\n", "", ErrMultiLine},
		{"blank line first", "\nv4lue-xyz\n", "", ErrMultiLine},
		{"too large", big, "", ErrTooLarge},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := writeFile(t, "sf", tc.content, 0o400)
			got, warning, err := ReadSecretFile(p, ScriptUser{})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("secret = %q, want %q", got, tc.want)
			}
			if warning != "" {
				t.Errorf("warning for a 0400 file: %s", warning)
			}
			if leak := strings.TrimSpace(tc.content); err != nil && len(leak) > 3 && !strings.Contains(leak, "\n") && strings.Contains(err.Error(), leak) {
				t.Errorf("the error contains the content: %v", err)
			}
		})
	}
}

func TestReadSecretFileRefusesWhatIsNotARegularFile(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"directory": dir, "pipe": fifo} {
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { _, _, err := ReadSecretFile(path, ScriptUser{}); done <- err }()
			select {
			case err := <-done:
				if !errors.Is(err, ErrNotRegular) {
					t.Errorf("error = %v, want ErrNotRegular", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("blocked on a pipe")
			}
		})
	}
	if _, _, err := ReadSecretFile(filepath.Join(dir, "missing"), ScriptUser{}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
	if _, _, err := ReadSecretFile("relative/secret", ScriptUser{}); !errors.Is(err, ErrNotAbsolute) {
		t.Errorf("relative path: %v", err)
	}
}

func TestPermissionWarnings(t *testing.T) {
	script := ScriptUser{UID: 1234, GID: 5678, Set: true}
	tests := []struct {
		name        string
		mode        os.FileMode
		owner, grp  uint32
		script      ScriptUser
		wantWarning string
	}{
		{"private", 0o400, 65532, 65532, script, ""},
		{"private rw", 0o600, 65532, 65532, script, ""},
		{"world readable", 0o644, 65532, 65532, ScriptUser{}, "readable by every user"},
		{"world readable only", 0o604, 65532, 65532, script, "readable by every user"},
		{"group readable without script user", 0o640, 65532, 65532, ScriptUser{}, ""},
		{"owned by the script user", 0o400, 1234, 65532, script, "belongs to the script user"},
		{"script user as owner without read", 0o200, 1234, 65532, script, ""},
		{"script group can read", 0o440, 65532, 5678, script, "readable by the script group"},
		{"script group without read", 0o400, 65532, 5678, script, ""},
		{"script user unset", 0o440, 1234, 5678, ScriptUser{UID: 1234, GID: 5678}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := permissionWarning("/run/secrets/x", tc.mode, tc.owner, tc.grp, tc.script)
			if tc.wantWarning == "" && got != "" || !strings.Contains(got, tc.wantWarning) {
				t.Errorf("warning = %q, want it to contain %q", got, tc.wantWarning)
			}
			if got != "" && !strings.Contains(got, "/run/secrets/x") {
				t.Errorf("the warning does not name the file: %q", got)
			}
		})
	}
}

func TestReadSecretFileWarnsForWorldReadableFile(t *testing.T) {
	p := writeFile(t, "secret", "s3cret-value\n", 0o644)
	got, warning, err := ReadSecretFile(p, ScriptUser{})
	if err != nil || got != "s3cret-value" {
		t.Fatalf("got %q, %v", got, err)
	}
	if !strings.Contains(warning, p) || strings.Contains(warning, got) {
		t.Errorf("warning = %q", warning)
	}
}

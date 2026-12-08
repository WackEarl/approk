package executor

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runWrapper feeds a raw request to the wrapper script directly.
func runWrapper(t *testing.T, base string, req []byte) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", "../../contrib/approk-wrapper.sh")
	cmd.Env = append(os.Environ(), "APPROK_WRAPPER_BASE="+base, "APPROK_WRAPPER_MAX_BYTES=100")
	cmd.Stdin = bytes.NewReader(req)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		code = ee.ExitCode()
	}
	return string(out), code
}

func TestWrapperRejectsBadRequests(t *testing.T) {
	base := t.TempDir()
	if out, code := runWrapper(t, base, header{mode: "prepare", run: "r1"}.encode()); code != 0 {
		t.Fatalf("prepare: %d %s", code, out)
	}
	os.Symlink("/etc", filepath.Join(base, "r1", "in", "link"))
	cases := map[string][]byte{
		"protocol":   []byte("HELLO\n\n"),
		"run id":     header{mode: "prepare", run: "../x"}.encode(),
		"dot run":    header{mode: "prepare", run: ".."}.encode(),
		"mode":       header{mode: "shell", run: "r1"}.encode(),
		"too large":  header{mode: "put", run: "r1", name: "in/x", body: bytes.Repeat([]byte("x"), 101)}.encode(),
		"put dir":    header{mode: "put", run: "r1", name: "code/x", body: []byte("x")}.encode(),
		"put symlnk": header{mode: "put", run: "r1", name: "in/link", body: []byte("x")}.encode(),
		"short body": []byte("APPROK 1\nmode put\nrun r1\nname in/x\nlength 10\n\nabc"),
		"env name":   header{mode: "run", run: "r1", part: "p.run", lang: "bash", env: map[string]string{"LD_PRELOAD": "x"}, body: []byte("true")}.encode(),
		"language":   header{mode: "run", run: "r1", part: "p.run", lang: "ruby", body: []byte("true")}.encode(),
		"field":      []byte("APPROK 1\nmode prepare\nrun r1\nevil x\nlength 0\n\n"),
	}
	for name, req := range cases {
		out, code := runWrapper(t, base, req)
		if code != 254 || !strings.Contains(out, "approk-wrapper:") {
			t.Errorf("%s: code %d out %q", name, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "x")); err == nil {
		t.Error("path escaped the base directory")
	}
}

package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/store"
)

func writeConfig(t *testing.T, listen string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	body := "server:\n  listen: \"" + listen + "\"\npaths:\n  data: " + dir + "/data\n  actions: " + dir + "/actions\n  archive: " + dir + "/archive\n" +
		"executors:\n  local: { type: script, work_dir: " + dir + "/work }\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(dir+"/actions", 0o700)
	return cfg, dir
}

func cli(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(t.Context(), args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func TestCLI(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	if code, out, _ := cli(t, "", "version"); code != 0 || out != "dev\n" {
		t.Fatal(code, out)
	}
	if code, _, _ := cli(t, "", "bogus"); code != 2 {
		t.Fatal(code)
	}
	if code, out, e := cli(t, "a long enough password\n", "-config", cfg, "user", "add", "root", "admin"); code != 0 || !strings.Contains(out, "user created") {
		t.Fatal(code, out, e)
	}
	if code, _, e := cli(t, "short\n", "-config", cfg, "user", "reset-password", "root"); code != 1 || !strings.Contains(e, "at least") {
		t.Fatal(code, e)
	}
	code, out, _ := cli(t, "", "-config", cfg, "client", "add", "bot", "--actions", "a,b", "--submit-adhoc")
	tok := strings.TrimSpace(out)
	if code != 0 || !regexp.MustCompile(`^apk_[0-9a-f]{8}_[0-9a-f]{48}$`).MatchString(tok) {
		t.Fatal(code, out)
	}
	if code, out, _ := cli(t, "", "-config", cfg, "client", "list"); code != 0 || !strings.Contains(out, "bot") || strings.Contains(out, tok) {
		t.Fatal(code, out)
	}
	if code, out, _ := cli(t, "", "-config", cfg, "client", "rotate", "bot"); code != 0 || strings.TrimSpace(out) == tok {
		t.Fatal(code, out)
	}
	if code, _, _ := cli(t, "", "-config", cfg, "client", "revoke", "bot"); code != 0 {
		t.Fatal(code)
	}
	if code, _, _ := cli(t, "", "-config", cfg, "backup", filepath.Join(dir, "copy.db")); code != 0 {
		t.Fatal(code)
	}
	// S5: the copy holds password hashes and sealed secrets: owner only.
	if fi, err := os.Stat(filepath.Join(dir, "copy.db")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode(), err)
	}
	if code, _, _ := cli(t, "", "-config", cfg, "backup", filepath.Join(dir, "copy.db")); code == 0 {
		t.Fatal("backup overwrote an existing file")
	}

	// validate: one good, one broken action file.
	good, _ := os.ReadFile("../../examples/templates/set-log-level.yaml")
	good = bytes.ReplaceAll(good, []byte("executor: "), []byte("executor: local #"))
	os.WriteFile(filepath.Join(dir, "actions", "good.yaml"), good, 0o600)
	if code, out, e := cli(t, "", "-config", cfg, "validate"); code != 0 || !strings.Contains(out, "ok   good.yaml") {
		t.Fatal(code, out, e)
	}
	os.WriteFile(filepath.Join(dir, "actions", "bad.yaml"), []byte("id: bad\nparts: []\n"), 0o600)
	if code, out, _ := cli(t, "", "-config", cfg, "validate"); code != 1 || !strings.Contains(out, "FAIL bad.yaml") {
		t.Fatal(code, out)
	}
}

// validate warns about a script part that opts in to dry runs but does not
// read APPROK_DRY_RUN. A warning is no failure.
func TestCLIValidateDryRunWarning(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	file := filepath.Join(dir, "actions", "dry.yaml")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	for code, want := range map[string]bool{"echo hi": false, `[ "$APPROK_DRY_RUN" = 1 ] || echo hi`: true} {
		src := "id: dry\ntitle: Dry\nparts:\n  - id: a\n    title: A\n    purpose: Prints a line.\n    category: safe\n    executor: local\n    language: bash\n    dry_run: true\n    code: |\n      " + code + "\n"
		if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		exit, out, e := cli(t, "", "-config", cfg, "validate")
		if exit != 0 || !strings.Contains(out, "ok   dry.yaml") || strings.Contains(out, "APPROK_DRY_RUN") == want {
			t.Errorf("code %q: exit %d, stdout %q, stderr %q; want exit 0 and the warning only without the variable", code, exit, out, e)
		}
	}
}

// A client with the right "review" shows it in the list.
func TestCLIClientReviewRight(t *testing.T) {
	cfg, _ := writeConfig(t, "127.0.0.1:0")
	if code, out, e := cli(t, "", "-config", cfg, "client", "add", "second", "--review"); code != 0 || !strings.HasPrefix(out, "apk_") {
		t.Fatal(code, out, e)
	}
	if code, _, _ := cli(t, "", "-config", cfg, "client", "add", "plain", "--actions", "a"); code != 0 {
		t.Fatal(code)
	}
	code, out, _ := cli(t, "", "-config", cfg, "client", "list")
	if code != 0 {
		t.Fatal(code, out)
	}
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.Contains(line, "second") && !strings.Contains(line, "review"):
			t.Errorf("the right is not listed: %q", line)
		case strings.Contains(line, "plain") && strings.Contains(line, "review"):
			t.Errorf("a client without the right lists it: %q", line)
		}
	}
}

// freePort returns a loopback address that nothing listens on. serve binds
// it only after it has opened and migrated the database, and the port is free
// until then. A port from the kernel's range for ephemeral ports can be taken
// in that time by any other process: the bind(0) of a test server in another
// package, which go test runs in parallel, or an outgoing connection. The
// port is therefore taken from below that range, where only another freePort
// asks for it.
func freePort(t *testing.T) string {
	t.Helper()
	lo, hi := ephemeralPorts()
	for range 200 {
		p := 20000 + rand.IntN(10000)
		if p >= lo && p <= hi {
			continue
		}
		if l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p)); err == nil {
			l.Close()
			return l.Addr().String()
		}
	}
	// The range covers all candidates, or they are all in use: take any port.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// ephemeralPorts is the range of ports that the kernel hands out for bind(0)
// and for the source of outgoing connections. Where the host does not tell,
// it is the Linux default.
func ephemeralPorts() (lo, hi int) {
	lo, hi = 32768, 60999
	b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return lo, hi
	}
	var l, h int
	if _, err := fmt.Sscan(string(b), &l, &h); err == nil && l > 0 && h >= l {
		lo, hi = l, h
	}
	return lo, hi
}

func TestServeBootstrapAndShutdown(t *testing.T) {
	addr := freePort(t)
	cfg, _ := writeConfig(t, addr)
	t.Setenv("APPROK_BOOTSTRAP_USER", "boot")
	bootFile := filepath.Join(t.TempDir(), "bootstrap.password")
	if err := os.WriteFile(bootFile, []byte("bootstrap password 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPROK_BOOTSTRAP_PASSWORD_FILE", bootFile)
	var errb bytes.Buffer
	done, _ := startServe(t, &errb, "-config", cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		if serveListening(&errb) {
			resp, err := http.Get("http://" + addr + "/healthz")
			if err == nil {
				resp.Body.Close()
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("server did not start: ", errb.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
	body := strings.NewReader(`{"username":"boot","password":"bootstrap password 1"}`)
	resp, err := http.Post("http://"+addr+"/api/v1/auth/login", "application/json", body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatal("bootstrap login failed", err)
	}
	resp.Body.Close()
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case code := <-done:
		if code != 0 {
			t.Fatal(code, errb.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no graceful shutdown")
	}
}

func TestCLIStage1b(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	cli(t, "a long enough password\n", "-config", cfg, "user", "add", "root", "admin")
	if code, _, e := cli(t, "", "-config", cfg, "client", "add", "bot", "--share-document"); code != 0 {
		t.Fatal(code, e)
	}
	if code, out, _ := cli(t, "", "-config", cfg, "client", "list"); code != 0 || !strings.Contains(out, "share_document") {
		t.Fatal(out)
	}
	t.Setenv("APPROK_SECRET_KEY", "")
	t.Setenv("APPROK_SECRET_KEY_FILE", "")
	if code, _, e := cli(t, "", "-config", cfg, "client", "callback", "bot", "https://hooks.example/a"); code != 1 || !strings.Contains(e, "APPROK_SECRET_KEY") {
		t.Fatal("callback without key", code, e)
	}
	t.Setenv("APPROK_SECRET_KEY", "k")
	if code, _, e := cli(t, "", "-config", cfg, "client", "callback", "bot", "ftp://x"); code != 1 || !strings.Contains(e, "https") {
		t.Fatal(code, e)
	}
	code, out, _ := cli(t, "", "-config", cfg, "client", "callback", "bot", "https://hooks.example/a")
	if code != 0 || !strings.HasPrefix(out, "whsec_") {
		t.Fatal(code, out)
	}
	st, err := store.Open(t.Context(), filepath.Join(dir, "data", "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := admin.FindClient(t.Context(), st, "bot")
	u, _ := st.UserByName(t.Context(), "root")
	st.SetTOTPPending(t.Context(), u.ID, "sealed")
	st.EnableTOTP(t.Context(), u.ID, 1, []string{"h"})
	st.Close()
	if c.CallbackURL != "https://hooks.example/a" {
		t.Fatal(c.CallbackURL)
	}
	if code, out, _ := cli(t, "", "-config", cfg, "client", "callback", "bot", "-"); code != 0 || !strings.Contains(out, "removed") {
		t.Fatal(out)
	}
	if code, out, _ := cli(t, "", "-config", cfg, "user", "disable-totp", "root"); code != 0 || !strings.Contains(out, "TOTP removed") {
		t.Fatal(out)
	}
	st, _ = store.Open(t.Context(), filepath.Join(dir, "data", "approk.db"))
	defer st.Close()
	if u, _ := st.UserByName(t.Context(), "root"); u.TOTPEnabled {
		t.Fatal("TOTP still on")
	}
	if c, _ := st.ClientByID(t.Context(), c.ID); c.CallbackURL != "" {
		t.Fatal("callback still set")
	}
}

func TestCheckSecretKeyWarnsOnWeakKeys(t *testing.T) {
	for _, tc := range []struct {
		key  string
		warn string
	}{
		{"", "is not set"},
		{"hunter2", "is short"},
		{"0123456789abcdef", ""},
		{strings.Repeat("ab", 32), ""},
	} {
		var buf bytes.Buffer
		checkSecretKey(slog.New(slog.NewTextHandler(&buf, nil)), tc.key)
		got := buf.String()
		if tc.warn == "" && got != "" || tc.warn != "" && !strings.Contains(got, tc.warn) {
			t.Errorf("key %q: log %q, want %q", tc.key, got, tc.warn)
		}
		if tc.key != "" && strings.Contains(got, tc.key) {
			t.Errorf("the key itself must not be logged: %q", got)
		}
	}
}

// D3: the warning about a raw Docker socket appears in the log when the
// service starts, not only in approk doctor.
func TestServeWarnsAboutRawDockerSocket(t *testing.T) {
	for endpoint, warn := range map[string]bool{
		"unix:///var/run/docker.sock":         true,
		"unix:///run/docker-proxy/proxy.sock": false,
		"tcp://docker-proxy:2375":             true,
		"https://docker-proxy:2376":           false,
		"unix:///run/docker-proxy/other.sock": false,
	} {
		t.Run(endpoint, func(t *testing.T) {
			addr := freePort(t)
			cfg, _ := writeConfig(t, addr)
			f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString("  raw: { type: docker, endpoint: \"" + endpoint + "\", containers: { web: [status] } }\n")
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			var errb bytes.Buffer
			done, _ := startServe(t, &errb, "-config", cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for {
				if serveListening(&errb) {
					resp, err := http.Get("http://" + addr + "/readyz")
					if err == nil {
						resp.Body.Close()
						break
					}
				}
				select {
				case <-ctx.Done():
					t.Fatal("server did not start: ", errb.String())
				case <-time.After(50 * time.Millisecond):
				}
			}
			syscall.Kill(os.Getpid(), syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("no graceful shutdown")
			}
			got := strings.Contains(errb.String(), "docker: executor raw") && (strings.Contains(errb.String(), "raw Docker socket") || strings.Contains(errb.String(), "unencrypted"))
			if got != warn {
				t.Errorf("startup log warning = %v, want %v; log:\n%s", got, warn, errb.String())
			}
		})
	}
}

// The Compose quick start in examples/quickstart must stay valid: its
// configuration loads and its example action passes validation.
func TestQuickstartExampleValidates(t *testing.T) {
	dir := t.TempDir()
	conf, err := os.ReadFile("../../examples/quickstart/config.yaml")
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
	act, err := os.ReadFile("../../examples/quickstart/actions/hello.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "actions", "hello.yaml"), act, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, e := cli(t, "", "-config", cfg, "validate"); code != 0 || !strings.Contains(out, "ok   hello.yaml") {
		t.Fatal(code, out, e)
	}
}

func TestUnknownClientsWarningMatchesTheCount(t *testing.T) {
	tests := []struct {
		n    int
		want string
	}{
		{1, "callbacks.clients names a client that is no API client; its settings are not used"},
		{2, "callbacks.clients names clients that are no API clients; their settings are not used"},
		{5, "callbacks.clients names clients that are no API clients; their settings are not used"},
	}
	for _, tc := range tests {
		if got := unknownClientsWarning(tc.n); got != tc.want {
			t.Errorf("unknownClientsWarning(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

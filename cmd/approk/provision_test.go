package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

const (
	provAdminPW  = "file admin password"
	provTesterPW = "file tester password"
	provToken    = "apk_9f8e7d6c_00112233445566778899aabbccddeeff0011223344556677"
)

// provisionSetup writes secret files and a config that provisions them.
func provisionSetup(t *testing.T, addr string) (cfg, dir string) {
	t.Helper()
	cfg, dir = writeConfig(t, addr)
	secrets := filepath.Join(dir, "secrets")
	if err := os.Mkdir(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"admin": provAdminPW + "\n", "tester": provTesterPW, "callback": provToken + "\n"} {
		if err := os.WriteFile(filepath.Join(secrets, name), []byte(content), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, err = f.WriteString(`provision:
  users:
    tester: { role: viewer, password_file: ` + secrets + `/tester }
  clients:
    callback:
      token_file: ` + secrets + `/callback
      read_all_runs: true
`)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPROK_BOOTSTRAP_USER", "root")
	t.Setenv("APPROK_BOOTSTRAP_PASSWORD", "")
	t.Setenv("APPROK_BOOTSTRAP_PASSWORD_FILE", secrets+"/admin")
	return cfg, dir
}

// rewrite replaces a private secret file (mode 0400 cannot be written).
func rewrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o400); err != nil {
		t.Fatal(err)
	}
}

func login(t *testing.T, addr, user, password string) int {
	t.Helper()
	body := strings.NewReader(`{"username":"` + user + `","password":"` + password + `"}`)
	resp, err := http.Post("http://"+addr+"/api/v1/auth/login", "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// An operator who only hands files to the container can sign in, and the
// caller can use its token, without anyone reading a generated secret.
func TestServeProvisionsFromFiles(t *testing.T) {
	addr := freePort(t)
	cfg, _ := provisionSetup(t, addr)
	stop := serveFor(t, cfg, addr)
	if got := login(t, addr, "root", provAdminPW); got != http.StatusOK {
		t.Errorf("admin login with the file password: %d", got)
	}
	if got := login(t, addr, "tester", provTesterPW); got != http.StatusOK {
		t.Errorf("tester login with the file password: %d", got)
	}
	if got := login(t, addr, "root", "wrong password!!"); got == http.StatusOK {
		t.Error("login with a wrong password")
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+provToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var me map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("the provisioned token is refused: %d %v", resp.StatusCode, me)
	}
	log := stop()
	for _, secret := range []string{provAdminPW, provTesterPW, provToken, "9f8e7d6c", "00112233445566778899"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log has %q:\n%s", secret, log)
		}
	}
	for _, want := range []string{"bootstrap admin created", "user created with the password from its file", "client created with the token from its file"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

// A second start with the same files creates nothing and warns about nothing.
func TestServeProvisioningIsRepeatable(t *testing.T) {
	addr := freePort(t)
	cfg, dir := provisionSetup(t, addr)
	serveFor(t, cfg, addr)()
	stop := serveFor(t, cfg, addr)
	log := stop()
	if strings.Contains(log, "created") || strings.Contains(log, "level=WARN") && strings.Contains(log, "provision") {
		t.Errorf("the second start changed or complained:\n%s", log)
	}
	st, err := store.Open(t.Context(), filepath.Join(dir, "data", "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if n, _ := st.CountUsers(t.Context()); n != 2 {
		t.Errorf("%d users, want 2", n)
	}
	if cs, _ := st.Clients(t.Context()); len(cs) != 1 {
		t.Errorf("%d clients, want 1", len(cs))
	}
}

// A bad file stops the start before anything is created.
func TestServeRefusesToStartWithABadProvisioningFile(t *testing.T) {
	addr := freePort(t)
	cfg, dir := provisionSetup(t, addr)
	rewrite(t, filepath.Join(dir, "secrets", "callback"), "not-a-token\n")
	code, _, errOut := cli(t, "", "-config", cfg, "serve")
	if code == 0 || !strings.Contains(errOut, "provision.clients.callback.token_file") {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if strings.Contains(errOut, "not-a-token") {
		t.Errorf("the output has the file content: %s", errOut)
	}
	st, err := store.Open(t.Context(), filepath.Join(dir, "data", "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if n, _ := st.CountUsers(t.Context()); n != 0 {
		t.Errorf("%d users were created although the start was refused", n)
	}
}

func TestValidateChecksProvisioningFiles(t *testing.T) {
	addr := freePort(t)
	cfg, dir := provisionSetup(t, addr)
	if code, out, e := cli(t, "", "-config", cfg, "validate"); code != 0 || strings.Contains(out, "FAIL") {
		t.Fatalf("good files: %d %s %s", code, out, e)
	}
	secrets := filepath.Join(dir, "secrets")
	rewrite(t, filepath.Join(secrets, "tester"), "short\n")
	if err := os.Remove(filepath.Join(secrets, "callback")); err != nil {
		t.Fatal(err)
	}
	code, out, e := cli(t, "", "-config", cfg, "validate")
	if code != 1 || !strings.Contains(out, "FAIL provisioning: provision.users.tester.password_file") || !strings.Contains(out, "FAIL provisioning: provision.clients.callback.token_file") {
		t.Fatalf("%d %s %s", code, out, e)
	}
	// Validate never creates anything.
	if _, err := os.Stat(filepath.Join(dir, "data", "approk.db")); err == nil {
		t.Error("validate opened the real database")
	}
}

// The bootstrap file only matters while there are no users, so validate
// shows its problems as warnings and still exits 0.
func TestValidateTreatsABadBootstrapFileAsAWarning(t *testing.T) {
	addr := freePort(t)
	cfg, dir := provisionSetup(t, addr)
	if err := os.Remove(filepath.Join(dir, "secrets", "admin")); err != nil {
		t.Fatal(err)
	}
	code, out, e := cli(t, "", "-config", cfg, "validate")
	if code != 0 || !strings.Contains(out, "warning: APPROK_BOOTSTRAP_PASSWORD_FILE") {
		t.Fatalf("%d %s %s", code, out, e)
	}
}

func TestDoctorReportsProvisioning(t *testing.T) {
	addr := freePort(t)
	cfg, dir := provisionSetup(t, addr)
	secrets := filepath.Join(dir, "secrets")
	if err := os.Chmod(filepath.Join(secrets, "tester"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(secrets, "callback")); err != nil {
		t.Fatal(err)
	}
	_, out, _ := cli(t, "", "-config", cfg, "doctor")
	for _, want := range []string{
		"WARNING: provision.users.tester.password_file: secret file " + secrets + "/tester is readable by every user",
		"WARNING: provisioning would stop the server from starting: provision.clients.callback.token_file",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{provAdminPW, provTesterPW, provToken} {
		if strings.Contains(out, secret) {
			t.Errorf("doctor prints a secret")
		}
	}
}

func TestProtectedPathsIncludeProvisioningFiles(t *testing.T) {
	addr := freePort(t)
	cfg, dir := provisionSetup(t, addr)
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(protectedPaths(c), "\n")
	for _, name := range []string{"admin", "tester", "callback"} {
		if !strings.Contains(got, filepath.Join(dir, "secrets", name)) {
			t.Errorf("%s file is not protected from scripts:\n%s", name, got)
		}
	}
}

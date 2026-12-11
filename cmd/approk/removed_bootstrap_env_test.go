package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const removedBootstrapMsg = "APPROK_BOOTSTRAP_PASSWORD is no longer supported"

// The removed plain variable stops serve, validate and doctor, also when it
// is empty and when the file variable is set too. The value is never shown.
func TestRemovedPlainBootstrapPasswordStopsCommands(t *testing.T) {
	for _, v := range []struct{ name, value string }{{"set", "plain bootstrap password"}, {"empty", ""}} {
		for _, withFile := range []bool{false, true} {
			for _, cmd := range []string{"serve", "validate", "doctor"} {
				t.Run(cmd+"/"+v.name+"/file="+strconv.FormatBool(withFile), func(t *testing.T) {
					cfg, dir := writeConfig(t, "127.0.0.1:0")
					t.Setenv("APPROK_BOOTSTRAP_USER", "boot")
					t.Setenv("APPROK_BOOTSTRAP_PASSWORD", v.value)
					if withFile {
						f := filepath.Join(dir, "bootstrap.password")
						if err := os.WriteFile(f, []byte("bootstrap password 1\n"), 0o600); err != nil {
							t.Fatal(err)
						}
						t.Setenv("APPROK_BOOTSTRAP_PASSWORD_FILE", f)
					}
					type result struct {
						code      int
						out, errb string
					}
					res := make(chan result, 1)
					go func() {
						code, out, errb := cli(t, "", "-config", cfg, cmd)
						res <- result{code, out, errb}
					}()
					var r result
					select {
					case r = <-res:
					case <-time.After(15 * time.Second):
						// Old behaviour: serve kept running with the plain variable.
						_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
						<-res
						t.Fatalf("%s did not stop although APPROK_BOOTSTRAP_PASSWORD is set", cmd)
					}
					code, out, errb := r.code, r.out, r.errb
					if code == 0 {
						t.Fatalf("%s succeeded although APPROK_BOOTSTRAP_PASSWORD is set", cmd)
					}
					if !strings.Contains(out+errb, removedBootstrapMsg) || !strings.Contains(out+errb, "APPROK_BOOTSTRAP_PASSWORD_FILE") {
						t.Errorf("%s does not explain the removed variable: out=%q err=%q", cmd, out, errb)
					}
					if v.value != "" && strings.Contains(out+errb, v.value) {
						t.Errorf("%s printed the value of APPROK_BOOTSTRAP_PASSWORD", cmd)
					}
					if _, err := os.Stat(filepath.Join(dir, "data", "approk.db")); err == nil && cmd == "serve" {
						t.Errorf("serve opened the database before refusing")
					}
				})
			}
		}
	}
}

// Only the file variable: serve starts and the first admin from the file can
// sign in.
func TestBootstrapPasswordFileOnlyWorks(t *testing.T) {
	addr := freePort(t)
	cfg, dir := writeConfig(t, addr)
	f := filepath.Join(dir, "bootstrap.password")
	if err := os.WriteFile(f, []byte("bootstrap password 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPROK_BOOTSTRAP_USER", "boot")
	t.Setenv("APPROK_BOOTSTRAP_PASSWORD_FILE", f)
	for _, cmd := range []string{"validate", "doctor"} {
		if code, out, errb := cli(t, "", "-config", cfg, cmd); code != 0 || strings.Contains(out+errb, removedBootstrapMsg) {
			t.Fatalf("%s: %d %s %s", cmd, code, out, errb)
		}
	}
	done := make(chan int, 1)
	var errb bytes.Buffer
	go func() {
		done <- run(t.Context(), []string{"-config", cfg, "serve"}, strings.NewReader(""), io.Discard, &errb)
	}()
	waitReady(t, "http://"+addr, &errb)
	resp, err := http.Post("http://"+addr+"/api/v1/auth/login", "application/json",
		strings.NewReader(`{"username":"boot","password":"bootstrap password 1"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Error("login as the admin from the file failed", err)
	}
	if resp != nil {
		resp.Body.Close()
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatal(code, errb.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no shutdown")
	}
}

package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A test that leaves its service running must not end the test binary: the
// service stops with the test through its own context, and no signal is sent
// to the process. Before, such a cleanup sent SIGTERM to the process after
// serve had already restored the default handling, and go test ended with
// "signal: terminated" and no test result.
func TestStartServeEndsWithTheTestWithoutASignal(t *testing.T) {
	var done <-chan int
	var errb bytes.Buffer
	t.Run("leaves the service running", func(t *testing.T) {
		addr := freePort(t)
		cfg, _ := writeConfig(t, addr)
		done, _ = startServe(t, &errb, "-config", cfg)
		waitReady(t, "http://"+addr, &errb)
	})
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("serve exited with %d after the test ended; log:\n%s", code, errb.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the service was still running after its test ended")
	}
}

// Another process can answer on the address of a test before serve has bound
// it: on a loaded host serve needs seconds to migrate the database, and the
// test servers of the other packages run in parallel. Such an answer says
// nothing about serve. A probe that counted would let the test go on and end
// while serve is still migrating, and serve then exits with 1 and "context
// canceled" in the middle of a migration.
func TestServeListeningIgnoresAnotherServerOnTheAddress(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()
	addr := strings.TrimPrefix(other.URL, "http://")
	cfg, _ := writeConfig(t, addr)
	var errb bytes.Buffer
	done, _ := startServe(t, &errb, "-config", cfg)
	resp, err := http.Get(other.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || serveListening(&errb) {
		t.Fatalf("the other server answers %d and serve listening = %v; want 200 and false", resp.StatusCode, serveListening(&errb))
	}
	select {
	case code := <-done: // serve cannot bind the address of the other server
		if code != 1 || !strings.Contains(errb.String(), "address already in use") {
			t.Errorf("serve exited with %d; log:\n%s", code, errb.String())
		}
		if serveListening(&errb) {
			t.Error("serve listening = true after it failed to bind")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not fail on the address of the other server")
	}
}

// freePort must not hand out a port that the kernel gives to any other
// process: ports of the ephemeral range are taken by bind(0) of the test
// servers of other packages while serve is still migrating its database.
func TestFreePortIsOutsideTheEphemeralRange(t *testing.T) {
	lo, hi := ephemeralPorts()
	if lo <= 20000 && hi >= 29999 {
		t.Skipf("the ephemeral range %d-%d covers the ports that freePort prefers", lo, hi)
	}
	for range 20 {
		_, port, err := net.SplitHostPort(freePort(t))
		if err != nil {
			t.Fatal(err)
		}
		if p, _ := strconv.Atoi(port); p >= lo && p <= hi {
			t.Fatalf("port %d is in the ephemeral range %d-%d", p, lo, hi)
		}
	}
}

package main

import (
	"bytes"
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

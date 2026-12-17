package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// serveFor starts `approk serve` with the given extra arguments and returns
// the address and a stop function that ends it and returns the log.
func serveFor(t *testing.T, cfg, addr string, args ...string) func() string {
	t.Helper()
	var errb bytes.Buffer
	done, stop := startServe(t, &errb, append([]string{"-config", cfg}, args...)...)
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
		case code := <-done:
			t.Fatalf("serve exited with %d: %s", code, errb.String())
		case <-ctx.Done():
			t.Fatal("server did not start: ", errb.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
	return func() string {
		stop()
		return errb.String()
	}
}

// serveSink is what startServe hands to serve as its log. It passes the log
// on to the writer of the test and notes when serve has bound its socket.
type serveSink struct {
	mu        sync.Mutex
	w         io.Writer
	listening chan struct{}
	once      sync.Once
}

func (s *serveSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The line goes into the buffer of the test first: a test that sees the
	// gate open must find the line in the log.
	n, err := s.w.Write(p)
	if bytes.Contains(p, []byte("approk listening")) {
		s.once.Do(func() { close(s.listening) })
	}
	return n, err
}

// serveSinks maps the writer that a test gave to startServe (a pointer, so
// that it can be a key) to its serveSink.
var serveSinks sync.Map

// serveListening reports whether the serve that logs to errb has bound its
// socket. Until then another process can answer on the address that the test
// chose, and a probe that is answered says nothing about this serve: the test
// would go on and end while serve is still migrating the database. A writer
// that did not go through startServe counts as listening.
func serveListening(errb io.Writer) bool {
	v, ok := serveSinks.Load(errb)
	if !ok {
		return true
	}
	select {
	case <-v.(*serveSink).listening:
		return true
	default:
		return false
	}
}

func getJSON(t *testing.T, url string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

// startServe runs `approk serve` in the background and returns a channel that
// receives its exit code and a stop function. The service runs on a context
// of its own, not on t.Context(): t.Context() is canceled just before the
// cleanup functions run, and once serve has returned it has restored the
// default handling of SIGTERM. A cleanup that then sends SIGTERM to stop the
// service kills the whole test process with "signal: terminated", and go
// test fails without a test result. The stop function ends the service by
// canceling its context, which serve handles like SIGTERM, and waits for it.
// It is safe to call more than once and runs as a cleanup, so a service that
// the test does not stop ends with the test. Tests of the SIGTERM handling
// itself still send SIGTERM while the service runs.
func startServe(t *testing.T, errb io.Writer, args ...string) (<-chan int, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	sink := &serveSink{w: errb, listening: make(chan struct{})}
	serveSinks.Store(errb, sink)
	t.Cleanup(func() { serveSinks.Delete(errb) })
	exited := make(chan struct{})
	go func() {
		// The goroutine that runs serve publishes the exit code and closes
		// exited itself. A second goroutine that read done to find out when
		// serve ends would compete with a test that reads the exit code: if
		// the test got the value first, exited stayed open and stop waited
		// for 20 s. done has room for one value, so the send does not block.
		done <- run(ctx, append(append([]string{}, args...), "serve"), strings.NewReader(""), io.Discard, sink)
		close(exited)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case <-exited:
			case <-time.After(20 * time.Second):
				t.Error("serve did not stop within 20 s")
			}
		})
	}
	t.Cleanup(stop)
	return done, stop
}

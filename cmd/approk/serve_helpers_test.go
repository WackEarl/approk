package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// serveFor starts `approk serve` with the given extra arguments and returns
// the address and a stop function that ends it and returns the log.
func serveFor(t *testing.T, cfg, addr string, args ...string) func() string {
	t.Helper()
	done := make(chan int, 1)
	var errb bytes.Buffer
	go func() {
		done <- run(t.Context(), append([]string{"-config", cfg, "serve"}, args...), strings.NewReader(""), io.Discard, &errb)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			resp.Body.Close()
			break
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
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("no graceful shutdown")
		}
		return errb.String()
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

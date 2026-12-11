package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestNewLoggerLevels(t *testing.T) {
	tests := []struct {
		level                      string
		debug, info, warn, errored bool
	}{
		{"", false, true, true, true},
		{"info", false, true, true, true},
		{"INFO", false, true, true, true},
		{"debug", true, true, true, true},
		{" Debug ", true, true, true, true},
		{"warn", false, false, true, true},
		{"warning", false, false, true, true},
		{"error", false, false, false, true},
	}
	for _, tc := range tests {
		var buf bytes.Buffer
		log, err := newLogger(&buf, env(map[string]string{"APPROK_LOG_LEVEL": tc.level}))
		if err != nil {
			t.Errorf("newLogger(level %q) = %v", tc.level, err)
			continue
		}
		log.Debug("d")
		log.Info("i")
		log.Warn("w")
		log.Error("e")
		out := buf.String()
		for _, c := range []struct {
			msg  string
			want bool
		}{{"msg=d", tc.debug}, {"msg=i", tc.info}, {"msg=w", tc.warn}, {"msg=e", tc.errored}} {
			if got := strings.Contains(out, c.msg); got != c.want {
				t.Errorf("level %q: %q logged = %v, want %v (output %q)", tc.level, c.msg, got, c.want, out)
			}
		}
	}
}

func TestNewLoggerFormat(t *testing.T) {
	var text, js bytes.Buffer
	tl, err := newLogger(&text, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	tl.Info("hello", "k", "v")
	if !strings.Contains(text.String(), "level=INFO msg=hello k=v") {
		t.Errorf("default format = %q, want the text format", text.String())
	}
	jl, err := newLogger(&js, env(map[string]string{"APPROK_LOG_FORMAT": "JSON"}))
	if err != nil {
		t.Fatal(err)
	}
	jl.Info("hello", "k", "v")
	var rec map[string]any
	if err := json.Unmarshal(js.Bytes(), &rec); err != nil {
		t.Fatalf("json format output %q is not JSON: %v", js.String(), err)
	}
	if rec["msg"] != "hello" || rec["k"] != "v" || rec["level"] != "INFO" {
		t.Errorf("json record = %v", rec)
	}
}

func TestNewLoggerRejectsUnknownValues(t *testing.T) {
	var buf bytes.Buffer
	log, err := newLogger(&buf, env(map[string]string{"APPROK_LOG_LEVEL": "loud", "APPROK_LOG_FORMAT": "xml"}))
	if err == nil {
		t.Fatal("newLogger accepted loud and xml")
	}
	for _, want := range []string{`APPROK_LOG_LEVEL="loud"`, `APPROK_LOG_FORMAT="xml"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to name %s", err, want)
		}
	}
	if log == nil {
		t.Fatal("newLogger returned no usable logger with the error")
	}
}

// A bad value stops every command that logs, but not help or version.
func TestBadLogEnvironment(t *testing.T) {
	t.Setenv("APPROK_LOG_LEVEL", "loud")
	if code, _, errOut := cli(t, "", "validate"); code != 1 || !strings.Contains(errOut, "APPROK_LOG_LEVEL") {
		t.Errorf("validate with a bad level = exit %d, stderr %q; want exit 1 naming APPROK_LOG_LEVEL", code, errOut)
	}
	if code, out, _ := cli(t, "", "version"); code != 0 || out != "dev\n" {
		t.Errorf("version with a bad level = exit %d, stdout %q; want exit 0", code, out)
	}
	if code, out, _ := cli(t, "", "serve", "--help"); code != 0 || out == "" {
		t.Errorf("serve --help with a bad level = exit %d, stdout %q; want exit 0 and help", code, out)
	}
}

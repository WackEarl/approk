package engine

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLogWriterTail checks that Tail returns exactly the last tailSize bytes
// of the output, before and after the tail buffer wraps around, and with
// lines longer than the tail itself.
func TestLogWriterTail(t *testing.T) {
	cases := []struct {
		name  string
		lines func(i int) string
		count int
	}{
		{"short output, no wrap", func(i int) string { return fmt.Sprintf("line %d\n", i) }, 100},
		{"short lines, many wraps", func(i int) string { return fmt.Sprintf("line %06d\n", i) }, 30000},
		{"odd line sizes", func(i int) string { return strings.Repeat(string(rune('a'+i%26)), i%997) + "\n" }, 2000},
		{"line longer than the tail", func(i int) string {
			if i%3 == 1 {
				return strings.Repeat(string(rune('A'+i%26)), tailSize+123) + "\n"
			}
			return fmt.Sprintf("short %d\n", i)
		}, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "p.log")
			w, err := newLogWriter(path, nil, "[p]", nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			var all bytes.Buffer
			for i := range tc.count {
				l := tc.lines(i)
				all.WriteString(l)
				if _, err := w.Write([]byte(l)); err != nil {
					t.Fatal(err)
				}
				if i%1000 == 0 || i == tc.count-1 {
					checkTail(t, w.Tail(), all.Bytes())
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, all.Bytes()) {
				t.Fatalf("part log differs from the output: %d bytes, want %d", len(got), all.Len())
			}
		})
	}
}

func checkTail(t *testing.T, got string, all []byte) {
	t.Helper()
	want := all
	if len(want) > tailSize {
		want = want[len(want)-tailSize:]
	}
	if got != string(want) {
		t.Fatalf("tail has %d bytes and differs from the last %d bytes of the output", len(got), len(want))
	}
}

// TestLogWriterTailKeepsTruncationNote checks that the tail still ends with
// the truncation note once the part log hit its limit.
func TestLogWriterTailKeepsTruncationNote(t *testing.T) {
	w, err := newLogWriter(filepath.Join(t.TempDir(), "p.log"), nil, "[p]", newMasker([]string{"s3cr3t"}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for i := range 500 {
		fmt.Fprintf(w, "s3cr3t %d\n", i)
	}
	tail := w.Tail()
	if !strings.HasSuffix(tail, " bytes]\n") || !strings.Contains(tail, "[approk: log truncated after ") {
		t.Fatalf("tail does not end with the truncation note: %q", tail[max(0, len(tail)-80):])
	}
	if strings.Contains(tail, "s3cr3t") {
		t.Fatal("secret visible in the tail")
	}
}

// TestLogWriterNotesSurviveTheCap is the regression test for the rc4 finding
// that approk's own status lines (such as "run exited with 0") were missing
// once the part log hit its cap: they must always be appended, after the
// truncation marker, to the part log, the run log and the tail, and the
// secrets in them stay masked.
func TestLogWriterNotesSurviveTheCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.log")
	var run bytes.Buffer
	w, err := newLogWriter(path, &run, "[p/run]", newMasker([]string{"s3cr3t"}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 500 {
		fmt.Fprintf(w, "output line %d\n", i)
	}
	w.Note("run exited with %d", 0)
	w.Note("test exited with %d, token s3cr3t", 7)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	part, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{"part log": string(part), "run log": run.String(), "tail": w.Tail()} {
		marker := strings.Index(got, "[approk: log truncated after ")
		note := strings.Index(got, "[approk] run exited with 0\n")
		second := strings.Index(got, "[approk] test exited with 7, token ***\n")
		switch {
		case marker < 0:
			t.Errorf("%s: no truncation marker:\n%s", name, got[max(0, len(got)-200):])
		case note < marker:
			t.Errorf("%s: status line missing after the truncation marker (marker at %d, status line at %d)", name, marker, note)
		case second < note:
			t.Errorf("%s: second status line missing or masked wrongly (at %d)", name, second)
		}
		if strings.Contains(got, "s3cr3t") {
			t.Errorf("%s: secret visible", name)
		}
	}
	if !strings.HasSuffix(w.Tail(), "token ***\n") {
		t.Errorf("tail does not end with the last status line: %q", w.Tail()[max(0, len(w.Tail())-60):])
	}
}

// BenchmarkLogWriter writes a 1 MiB log (the default cap) in short lines,
// the worst case for the tail buffer.
func BenchmarkLogWriter(b *testing.B) {
	for _, lineLen := range []int{20, 200} {
		b.Run(fmt.Sprintf("line=%dB", lineLen), func(b *testing.B) {
			line := []byte(strings.Repeat("x", lineLen-1) + "\n")
			n := (1 << 20) / lineLen
			dir := b.TempDir()
			b.ReportAllocs()
			for b.Loop() {
				w, err := newLogWriter(filepath.Join(dir, "p.log"), &syncWriter{w: io.Discard}, "[p/run]", nil, 1<<20)
				if err != nil {
					b.Fatal(err)
				}
				for range n {
					_, _ = w.Write(line)
				}
				_ = w.Close()
			}
		})
	}
}

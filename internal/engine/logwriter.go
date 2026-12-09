package engine

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// logWriter writes script output line by line to a part log and, with a
// prefix and timestamp, to the run's combined log. Secret values are
// masked and the part log is capped.
type logWriter struct {
	mu        sync.Mutex
	part      *os.File
	run       io.Writer
	prefix    string
	masker    *strings.Replacer
	limit     int
	written   int
	truncated bool
	buf       bytes.Buffer
	tail      bytes.Buffer // last bytes for summaries
}

// minMaskFragment is the shortest line of a multi-line secret that is masked
// on its own. Shorter lines (a bare "a" or "ab") would mangle ordinary output.
const minMaskFragment = 4

// newMasker returns a replacer that hides the secret values and, for a
// multi-line value, each of its lines as well, because output is masked line
// by line and a script may print a secret in pieces. Longer strings go first
// so a line never hides only part of a longer match. It returns nil when
// there is nothing to mask.
func newMasker(secrets []string) *strings.Replacer {
	seen := map[string]bool{}
	var list []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			list = append(list, s)
		}
	}
	for _, v := range secrets {
		add(v)
		if !strings.ContainsAny(v, "\r\n") {
			continue
		}
		for _, l := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
			if len(strings.TrimSpace(l)) >= minMaskFragment {
				add(l)
			}
		}
	}
	if len(list) == 0 {
		return nil
	}
	sort.SliceStable(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	var pairs []string // appended, not pre-sized from len(list), so there is no size arithmetic
	for _, s := range list {
		pairs = append(pairs, s, "***")
	}
	return strings.NewReplacer(pairs...)
}

const tailSize = 64 * 1024

func newLogWriter(path string, run io.Writer, prefix string, masker *strings.Replacer, limit int) (*logWriter, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &logWriter{part: f, run: run, prefix: prefix, masker: masker, limit: limit}, nil
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		i := bytes.IndexByte(w.buf.Bytes(), '\n')
		if i < 0 {
			if w.buf.Len() > 64*1024 { // very long line: flush anyway
				w.emit(w.buf.String() + "\n")
				w.buf.Reset()
			}
			break
		}
		line := string(w.buf.Next(i + 1))
		w.emit(line)
	}
	return len(p), nil
}

func (w *logWriter) emit(line string) {
	if w.masker != nil {
		line = w.masker.Replace(line)
	}
	if w.truncated {
		return
	}
	if w.limit > 0 && w.written+len(line) > w.limit {
		w.truncated = true
		note := fmt.Sprintf("[approk: log truncated after %d bytes]\n", w.written)
		w.part.WriteString(note) //nolint:errcheck // best-effort run log; the line is also kept in the tail and the run log
		w.writeRun(note)
		w.addTail(note)
		return
	}
	w.written += len(line)
	w.part.WriteString(line) //nolint:errcheck // best-effort run log; the line is also kept in the tail and the run log
	w.writeRun(line)
	w.addTail(line)
}

func (w *logWriter) writeRun(line string) {
	if w.run != nil {
		fmt.Fprintf(w.run, "%s %s %s", time.Now().UTC().Format("15:04:05.000"), w.prefix, line)
	}
}

func (w *logWriter) addTail(line string) {
	w.tail.WriteString(line)
	if w.tail.Len() > tailSize {
		b := w.tail.Bytes()
		keep := append([]byte(nil), b[len(b)-tailSize:]...)
		w.tail.Reset()
		w.tail.Write(keep)
	}
}

// Note writes an approk message (not script output) to the logs.
func (w *logWriter) Note(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.emit("[approk] " + fmt.Sprintf(format, args...) + "\n")
}

// Tail returns the last part of the output.
func (w *logWriter) Tail() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tail.String()
}

func (w *logWriter) Close() error {
	w.mu.Lock()
	if w.buf.Len() > 0 {
		w.emit(w.buf.String() + "\n")
		w.buf.Reset()
	}
	w.mu.Unlock()
	return w.part.Close()
}

// syncWriter serializes writes to the combined run log.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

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

	"github.com/WackEarl/approk/internal/executor"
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
	tail      tailRing // last bytes for summaries
	stamp     []byte   // reused buffer for the run log line
}

// minMaskFragment is the shortest line of a multi-line secret that is masked
// on its own. Shorter lines (a bare "a" or "ab") would mangle ordinary output.
const minMaskFragment = 4

// newMasker returns a replacer that hides the secret values and, for a
// multi-line value, each of its lines as well, because output is masked line
// by line and a script may print a secret in pieces. Each of them is also
// hidden in the form it has inside a JSON string. Longer strings go first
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
	addAll := func(s string) {
		add(s)
		for _, f := range executor.JSONForms(s) {
			add(f)
		}
	}
	for _, v := range secrets {
		addAll(v)
		if !strings.ContainsAny(v, "\r\n") {
			continue
		}
		for _, l := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
			if len(strings.TrimSpace(l)) >= minMaskFragment {
				addAll(l)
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

// emit writes a line of script output. Once the cap is reached it writes
// the truncation marker and drops everything after it.
func (w *logWriter) emit(line string) {
	if w.truncated {
		return
	}
	if w.masker != nil {
		line = w.masker.Replace(line)
	}
	if w.limit > 0 && w.written+len(line) > w.limit {
		w.truncated = true
		w.put(fmt.Sprintf("[approk: log truncated after %d bytes]\n", w.written))
		return
	}
	w.written += len(line)
	w.put(line)
}

// put appends an already masked line to the part log, the run log and the
// tail.
func (w *logWriter) put(line string) {
	w.part.WriteString(line) //nolint:errcheck // best-effort run log; the line is also kept in the tail and the run log
	w.writeRun(line)
	w.tail.add(line)
}

func (w *logWriter) writeRun(line string) {
	if w.run == nil {
		return
	}
	b := time.Now().UTC().AppendFormat(w.stamp[:0], "15:04:05.000")
	b = append(b, ' ')
	b = append(b, w.prefix...)
	b = append(b, ' ')
	b = append(b, line...)
	w.stamp = b
	w.run.Write(b) //nolint:errcheck // best-effort run log, like the part log above
}

// tailRing keeps the last tailSize bytes written to it in a fixed buffer,
// so adding a line costs O(len(line)) no matter how long the output is.
type tailRing struct {
	buf  []byte // allocated on first use, len tailSize
	pos  int    // next write position
	full bool   // buf wrapped at least once
}

func (r *tailRing) add(s string) {
	if r.buf == nil {
		r.buf = make([]byte, tailSize)
	}
	if len(s) >= tailSize {
		copy(r.buf, s[len(s)-tailSize:])
		r.pos, r.full = 0, true
		return
	}
	n := copy(r.buf[r.pos:], s)
	if n < len(s) {
		r.pos = copy(r.buf, s[n:])
		r.full = true
		return
	}
	r.pos += n
	if r.pos == tailSize {
		r.pos, r.full = 0, true
	}
}

func (r *tailRing) String() string {
	if !r.full {
		return string(r.buf[:r.pos])
	}
	return string(r.buf[r.pos:]) + string(r.buf[:r.pos])
}

// Note writes an approk message (not script output, such as "run exited
// with 0") to the logs. The cap applies to script output only: a note is
// always written, after the truncation marker if the cap was reached, so the
// outcome of a part is never missing from a log.
func (w *logWriter) Note(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := "[approk] " + fmt.Sprintf(format, args...) + "\n"
	if w.masker != nil {
		line = w.masker.Replace(line)
	}
	w.put(line)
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

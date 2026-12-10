package callback

import (
	"bytes"
	"io"
	"os"
	"strings"
)

const (
	// logTailBytes bounds how much of the end of run.log is read.
	logTailBytes = 128 << 10
	// maxLogLineBytes cuts a single very long line.
	maxLogLineBytes = 1000
)

// logTail returns the last n lines of the run log in the archive directory
// and whether the log has more lines before them. The log was masked when it
// was written, so no secret of the run is in it. A missing or unreadable log
// gives no lines: a callback never fails because of its log excerpt.
func logTail(archive string, n int) (lines []string, truncated bool) {
	if archive == "" || n <= 0 {
		return nil, false
	}
	// os.Root keeps the read inside the archive directory.
	root, err := os.OpenRoot(archive)
	if err != nil {
		return nil, false
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open("run.log")
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	size, off := fi.Size(), int64(0)
	if size > logTailBytes {
		off = size - logTailBytes
	}
	buf := make([]byte, size-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return nil, false
	}
	if off > 0 {
		// The first line is cut in the middle.
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		}
		truncated = true
	}
	text := strings.TrimRight(string(buf), "\n")
	if text == "" {
		return nil, truncated
	}
	lines = strings.Split(text, "\n")
	if len(lines) > n {
		lines, truncated = lines[len(lines)-n:], true
	}
	for i, l := range lines {
		l = strings.TrimRight(l, "\r")
		if len(l) > maxLogLineBytes {
			l = strings.ToValidUTF8(l[:maxLogLineBytes], "") + "…"
		}
		lines[i] = l
	}
	return lines, truncated
}

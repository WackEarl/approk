package engine

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const longLine = 64 * 1024

// logOf writes the pieces to a log writer and returns the part log.
func logOf(t *testing.T, secrets []string, pieces ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "p.log")
	var run bytes.Buffer
	w, err := newLogWriter(path, &run, "[p]", newMasker(secrets), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pieces {
		if n, err := w.Write([]byte(p)); n != len(p) || err != nil {
			t.Fatalf("wrote %d of %d bytes: %v", n, len(p), err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets {
		if len(s) >= 6 && secretPiece(run.String(), s) != "" {
			t.Fatalf("run log shows %q", secretPiece(run.String(), s))
		}
	}
	return string(b)
}

// numbered returns n bytes in which every place looks different, so lost or
// swapped output is noticed.
func numbered(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "%d,", i)
	}
	return b.String()[:n]
}

// A secret at every position around the places where a long line may be cut is
// masked as a whole, and the rest of the line stays complete and in order.
func TestLongLineSecret(t *testing.T) {
	const short, long = "Jt5cYuPd8nGe", "Jt5cYuPd8nGeVk3hQaMf6sBw"
	for name, secrets := range map[string][]string{
		"one secret":                     {long},
		"one is the start of the other":  {short, long},
		"one is the start, other order":  {long, short},
		"the longest is not in the line": {short, strings.Repeat("Zz8", 40)},
	} {
		t.Run(name, func(t *testing.T) {
			hold := len(longestOf(secrets)) - 1
			fill := numbered(longLine + 1000)
			try := func(secret string, at, total int) {
				t.Helper()
				line := fill[:at] + secret + fill[at:]
				line = line[:max(total, at+len(secret))]
				want := fill[:at] + "***" + line[at+len(secret):]
				cuts := []int{0, at - 1, at, at + 1, at + len(short) - 1, at + len(short), at + len(secret) - 1, at + len(secret), longLine, longLine + 1}
				for _, c := range cuts {
					c = min(c, len(line))
					pieces := []string{line[:c], line[c:]}
					if c == 0 {
						pieces = []string{line}
					}
					if got := strings.ReplaceAll(logOf(t, secrets, pieces...), "\n", ""); got != want {
						t.Fatalf("secret at %d, line of %d bytes written in pieces of %d and %d: log of %d bytes differs, around the secret: %q",
							at, len(line), c, len(line)-c, len(got), got[max(0, min(len(got), at)-20):min(len(got), at+40)])
					}
				}
			}
			for _, secret := range secrets[:min(2, len(secrets))] {
				if !strings.HasPrefix(secret, short) {
					continue
				}
				// Around the 64 KiB edge, in a line that ends soon after it.
				for at := longLine - len(secret) - 1; at <= longLine+1; at += 2 {
					try(secret, at, longLine+hold+100)
				}
				// Around the place where the writer cuts: hold bytes before the
				// end of what it has.
				total := longLine + hold + 200
				for at := total - hold - len(secret) - 1; at <= total-hold+1; at++ {
					try(secret, at, total)
				}
			}
		})
	}
}

func longestOf(secrets []string) string {
	l := ""
	for _, s := range secrets {
		if len(s) > len(l) {
			l = s
		}
	}
	return l
}

// However the output arrives, a long line is masked as if it were masked in
// one piece, also with secrets that overlap themselves and each other.
func TestLongLineSecretAnyPieces(t *testing.T) {
	secrets := []string{"aab", "aabab", "ba"}
	rnd := rand.New(rand.NewPCG(1, 602))
	for range 20 {
		line := make([]byte, 3*longLine+rnd.IntN(1000))
		for i := range line {
			line[i] = "abc"[rnd.IntN(3)]
		}
		var pieces []string
		for rest := string(line); rest != ""; {
			n := min(len(rest), 1+rnd.IntN(longLine))
			pieces = append(pieces, rest[:n])
			rest = rest[n:]
		}
		got := logOf(t, secrets, pieces...)
		if strings.Count(got, "\n") < 2 {
			t.Fatal("the line was not written in parts")
		}
		if want := newMasker(secrets).Replace(string(line)); strings.ReplaceAll(got, "\n", "") != want {
			t.Fatalf("log of %d bytes differs from the line masked in one piece", len(got))
		}
	}
}

// Without secrets a long line is written as before: the whole buffer as soon
// as it is longer than 64 KiB.
func TestLongLineSecretNone(t *testing.T) {
	line := numbered(3 * longLine)
	for _, tc := range []struct {
		pieces []string
		want   string
	}{
		{[]string{line[:longLine], "x\n"}, line[:longLine] + "\nx\n"},
		{[]string{line[:longLine]}, line[:longLine] + "\n"},
		{[]string{line[:longLine+1], "rest"}, line[:longLine+1] + "\nrest\n"},
		{[]string{line, "rest\nnext\n"}, line + "\nrest\nnext\n"},
	} {
		if got := logOf(t, nil, tc.pieces...); got != tc.want {
			t.Errorf("%d pieces: log of %d bytes, want %d", len(tc.pieces), len(got), len(tc.want))
		}
	}
}

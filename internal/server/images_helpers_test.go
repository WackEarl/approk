package server

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"testing"
)

// testPNG is a real PNG of w x h pixels (the server checks the bytes of an
// image, so a signature with filler no longer passes).
func testPNG(t testing.TB, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func b64s(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

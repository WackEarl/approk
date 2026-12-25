package docs

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func jpegBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gifBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := gif.Encode(&buf, image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White}), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// webpHeader is the start of a WebP file of the given chunk kind and size.
func webpHeader(kind string, w, h int) []byte {
	b := make([]byte, 40)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	copy(b[8:], "WEBP")
	copy(b[12:], kind)
	binary.LittleEndian.PutUint32(b[16:], uint32(len(b)-20))
	switch kind {
	case "VP8X":
		w, h = w-1, h-1
		copy(b[24:], []byte{byte(w), byte(w >> 8), byte(w >> 16), byte(h), byte(h >> 8), byte(h >> 16)})
	case "VP8L":
		b[20] = 0x2f
		binary.LittleEndian.PutUint32(b[21:], uint32(w-1)|uint32(h-1)<<14)
	case "VP8 ":
		copy(b[23:], []byte{0x9d, 0x01, 0x2a})
		binary.LittleEndian.PutUint16(b[26:], uint16(w))
		binary.LittleEndian.PutUint16(b[28:], uint16(h))
	}
	return b
}

// hugePNG is a PNG whose header claims w x h pixels (the data is not
// there; the check reads the header only).
func hugePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	b := pngBytes(t, 1, 1)
	binary.BigEndian.PutUint32(b[16:], uint32(w))
	binary.BigEndian.PutUint32(b[20:], uint32(h))
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
	return b
}

func attach(name string, b []byte) Attachment { return Attachment{Name: name, Data: b64(b)} }

func md(atts ...Attachment) Input {
	var sb strings.Builder
	for _, a := range atts {
		sb.WriteString("![shot " + a.Name + "](" + a.Name + ")\n")
	}
	if len(atts) == 0 {
		sb.WriteString("text")
	}
	return Input{Title: "t", Format: FormatMarkdown, Content: sb.String(), Attachments: atts}
}

func TestImageValidation(t *testing.T) {
	p := pngBytes(t, 3, 2)
	ok := map[string][]byte{
		"png": p, "jpeg": jpegBytes(t), "gif": gifBytes(t),
		"webp vp8x": webpHeader("VP8X", 10, 20), "webp vp8l": webpHeader("VP8L", 10, 20), "webp vp8": webpHeader("VP8 ", 10, 20),
	}
	want := map[string]string{"png": "image/png", "jpeg": "image/jpeg", "gif": "image/gif", "webp vp8x": "image/webp", "webp vp8l": "image/webp", "webp vp8": "image/webp"}
	for name, b := range ok {
		t.Run("accepts "+name, func(t *testing.T) {
			ds, st := newStore(t, 1024)
			// The type is found in the bytes when none is given.
			d, err := ds.Create(t.Context(), "c1", md(attach("a.img", b)))
			if err != nil {
				t.Fatal(err)
			}
			got, _ := st.DocumentByID(t.Context(), d.ID)
			if got.Files[0].Mime != want[name] {
				t.Fatalf("mime %q, want %q", got.Files[0].Mime, want[name])
			}
		})
	}
	bad := map[string]Input{
		"text named png":  md(Attachment{Name: "a.png", Mime: "image/png", Data: b64([]byte("hello, not an image"))}),
		"svg":             md(Attachment{Name: "a.svg", Mime: "image/svg+xml", Data: b64([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))}),
		"svg bytes png":   md(Attachment{Name: "a.png", Mime: "image/png", Data: b64([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))}),
		"html":            md(Attachment{Name: "a.html", Mime: "text/html", Data: b64([]byte("<script>alert(1)</script>"))}),
		"type mismatch":   md(Attachment{Name: "a.png", Mime: "image/jpeg", Data: b64(p)}),
		"truncated png":   md(attach("a.png", p[:20])),
		"bad webp":        md(attach("a.webp", webpHeader("ABCD", 1, 1))),
		"short webp":      md(attach("a.webp", webpHeader("VP8X", 1, 1)[:20])),
		"too many pixels": md(attach("a.png", hugePNG(t, 7000, 6000))),
		"no pixels":       md(attach("a.png", hugePNG(t, 0, 5))),
		"both":            md(Attachment{Name: "a.png", Data: b64(p), Path: "a.png"}),
		"neither":         md(Attachment{Name: "a.png"}),
		"bad name":        md(Attachment{Name: "../a.png", Data: b64(p)}),
		"image format":    {Title: "t", Format: FormatImage, Mime: "image/png", Content: b64([]byte("not an image"))},
	}
	ds, _ := newStore(t, 1024)
	for name, in := range bad {
		if _, err := ds.Create(t.Context(), "c1", in); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: want invalid document, got %v", name, err)
		}
	}
	t.Run("megapixel limit", func(t *testing.T) {
		if _, err := ds.Create(t.Context(), "c1", md(attach("a.png", hugePNG(t, 8000, 5000)))); err != nil {
			t.Fatalf("exactly 40 megapixels must pass: %v", err)
		}
	})
	t.Run("image over max_image_bytes", func(t *testing.T) {
		ds, _ := newStore(t, 1024)
		ds.WithImages(len(p)-1, 6, "")
		if _, err := ds.Create(t.Context(), "c1", md(attach("a.png", p))); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("attachment: %v", err)
		}
		in := Input{Title: "t", Format: FormatImage, Mime: "image/png", Content: b64(p)}
		if _, err := ds.Create(t.Context(), "c1", in); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("format image: %v", err)
		}
		ds.WithImages(len(p), 6, "")
		if _, err := ds.Create(t.Context(), "c1", md(attach("a.png", p))); err != nil {
			t.Fatalf("exactly the limit: %v", err)
		}
	})
	t.Run("more than max_images", func(t *testing.T) {
		ds, _ := newStore(t, 1024)
		ds.WithImages(1<<20, 2, "")
		if _, err := ds.Create(t.Context(), "c1", md(attach("a.png", p), attach("b.png", p))); err != nil {
			t.Fatalf("two of two: %v", err)
		}
		if _, err := ds.Create(t.Context(), "c1", md(attach("a.png", p), attach("b.png", p), attach("c.png", p))); !errors.Is(err, ErrInvalid) {
			t.Fatalf("three of two: %v", err)
		}
	})
	t.Run("max_bytes is for the text", func(t *testing.T) {
		ds, _ := newStore(t, 64)
		in := md(attach("a.png", pngBytes(t, 200, 200)))
		in.Content = "![shot](a.png)" + strings.Repeat("x", 40)
		if _, err := ds.Create(t.Context(), "c1", in); err != nil {
			t.Fatalf("an image larger than max_bytes is fine: %v", err)
		}
		in.Content = strings.Repeat("x", 65)
		if _, err := ds.Create(t.Context(), "c1", in); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("text over max_bytes: %v", err)
		}
	})
}

// TestWebPSize pins the size read from each chunk kind, above 255 and above
// 65535 (a lost carry in the 24-bit VP8X fields made 512 read as 256).
func TestWebPSize(t *testing.T) {
	for _, c := range []struct {
		kind string
		w, h int
	}{
		{"VP8X", 10, 20}, {"VP8X", 256, 256}, {"VP8X", 512, 300}, {"VP8X", 300, 512},
		{"VP8X", 65536, 1000}, {"VP8X", 1000, 65536}, {"VP8X", 1 << 24, 1}, {"VP8X", 1, 1 << 24},
		{"VP8L", 512, 300}, {"VP8L", 16384, 16384},
		{"VP8 ", 512, 300}, {"VP8 ", 16383, 16383},
	} {
		w, h, ok := webpSize(webpHeader(c.kind, c.w, c.h))
		if !ok || w != c.w || h != c.h {
			t.Errorf("%s %dx%d: read %dx%d ok=%v", c.kind, c.w, c.h, w, h, ok)
		}
	}
	// The error names the real size.
	_, err := checkImage("a.webp", "", webpHeader("VP8X", 65536, 1000))
	if err == nil || !strings.Contains(err.Error(), "65536x1000") {
		t.Errorf("65536x1000 must be refused with its real size, got %v", err)
	}
	if _, err := checkImage("a.webp", "", webpHeader("VP8X", 8000, 5000)); err != nil {
		t.Errorf("exactly 40 megapixels must pass: %v", err)
	}
	if _, err := checkImage("a.webp", "", webpHeader("VP8X", 8001, 5000)); err == nil {
		t.Error("over 40 megapixels must be refused")
	}
}

// TestWebPRIFFLength pins the check of the RIFF length against the data.
func TestWebPRIFFLength(t *testing.T) {
	withLen := func(b []byte, n uint32) []byte {
		c := append([]byte{}, b...)
		binary.LittleEndian.PutUint32(c[4:], n)
		return c
	}
	good := webpHeader("VP8X", 10, 20)
	full := uint32(len(good) - 8)
	for name, c := range map[string]struct {
		b  []byte
		ok bool
	}{
		"exact length":              {withLen(good, full), true},
		"one byte too long":         {withLen(good, full+1), false},
		"far too long":              {withLen(good, 1<<20), false},
		"overflowing length":        {withLen(good, 0xffffffff), false},
		"truncated data":            {good[:len(good)-1], false},
		"truncated to the header":   {good[:30], false},
		"shortest file, exact":      {withLen(webpHeader("VP8L", 4, 4)[:30], 22), true},
		"one byte under the header": {withLen(webpHeader("VP8L", 4, 4)[:29], 21), false},
	} {
		if _, _, ok := webpSize(c.b); ok != c.ok {
			t.Errorf("%s: accepted=%v, want %v", name, ok, c.ok)
		}
		if _, err := checkImage("a.webp", "", c.b); (err == nil) != c.ok {
			t.Errorf("%s: checkImage err=%v, want ok=%v", name, err, c.ok)
		}
	}
}

func TestAltText(t *testing.T) {
	p := pngBytes(t, 2, 2)
	ds, st := newStore(t, 4096)
	create := func(content string, a ...Attachment) error {
		_, err := ds.Create(t.Context(), "c1", Input{Title: "t", Format: FormatMarkdown, Content: content, Attachments: a})
		return err
	}
	if err := create("![](a.png)", attach("a.png", p)); err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "image a.png: alt text is required") {
		t.Fatalf("empty alt: %v", err)
	}
	if err := create("![   ](a.png)", attach("a.png", p)); err == nil {
		t.Fatal("blank alt must be refused")
	}
	if err := create("!["+strings.Repeat("a", 201)+"](a.png)", attach("a.png", p)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("201 characters: %v", err)
	}
	if err := create("!["+strings.Repeat("ä", 200)+"](a.png)", attach("a.png", p)); err != nil {
		t.Fatalf("200 characters (counted as characters, not bytes): %v", err)
	}
	// The attachment's own alt text stands in when the Markdown has none.
	in := Input{Title: "t", Format: FormatMarkdown, Content: "![](a.png)", Attachments: []Attachment{{Name: "a.png", Data: b64(p), Alt: "Login screen"}}}
	d, err := ds.Create(t.Context(), "c1", in)
	if err != nil {
		t.Fatalf("alt on the attachment: %v", err)
	}
	got, _ := st.DocumentByID(t.Context(), d.ID)
	h, err := RenderMarkdown([]byte(in.Content), got.Files, fileURL)
	if err != nil || !strings.Contains(string(h), `alt="Login screen"`) {
		t.Fatalf("%v %s", err, h)
	}
	in.Attachments[0].Alt = strings.Repeat("a", 201)
	if _, err := ds.Create(t.Context(), "c1", in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("201 characters on the attachment: %v", err)
	}
	// An attachment that the text does not use needs no alt text.
	if err := create("no pictures here", attach("a.png", p)); err != nil {
		t.Fatalf("unused attachment: %v", err)
	}
	// A reference to a name that is no attachment is dropped, not checked.
	if err := create("![](other.png)", attach("a.png", p)); err != nil {
		t.Fatalf("unknown reference: %v", err)
	}
}

func TestSha256(t *testing.T) {
	p := pngBytes(t, 5, 5)
	j := jpegBytes(t)
	ds, st := newStore(t, 4096)
	d, err := ds.Create(t.Context(), "c1", md(attach("a.png", p), attach("b.jpg", j)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.DocumentByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, raw := range [][]byte{p, j} {
		sum := sha256.Sum256(raw)
		if got.Files[i].Sha256 != hex.EncodeToString(sum[:]) {
			t.Errorf("file %d: sha256 %q, want %x", i, got.Files[i].Sha256, sum)
		}
		// The hash is of the stored bytes.
		stored, _, err := ds.File(got, got.Files[i].Name)
		if err != nil || !bytes.Equal(stored, raw) {
			t.Errorf("file %d: stored bytes differ (%v)", i, err)
		}
	}
	// Older rows have no hash: they still load.
	if err := json2files(`[{"name":"old.png","mime":"image/png","size":3}]`); err != nil {
		t.Fatal(err)
	}
}

func json2files(s string) error {
	var fs []store.DocFile
	if err := json.Unmarshal([]byte(s), &fs); err != nil || len(fs) != 1 || fs[0].Sha256 != "" {
		return errors.New("old files JSON does not load")
	}
	return nil
}

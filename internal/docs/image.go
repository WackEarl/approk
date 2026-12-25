package docs

import (
	"bytes"
	"encoding/binary"
	"image"
	_ "image/gif"  // registers the GIF decoder for image.DecodeConfig
	_ "image/jpeg" // registers the JPEG decoder
	_ "image/png"  // registers the PNG decoder
)

// maxPixels is the largest picture (width times height) that is accepted.
const maxPixels = 40_000_000

// MaxAltRunes is the longest alt text of an image.
const MaxAltRunes = 200

// sniffImage returns the image type the bytes start like, or "" when they
// are none of the allowed types. It looks at the signature only.
func sniffImage(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "image/gif"
	case len(b) >= 12 && bytes.HasPrefix(b, []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")):
		return "image/webp"
	}
	return ""
}

// checkImage verifies that b is an image of an allowed type and returns the
// type found in the bytes. A declared type (may be empty) must be the same.
// PNG, JPEG and GIF headers are decoded (no pixel data) to read the size;
// WebP has no decoder in the standard library, so its chunk header is read
// by hand (no new dependency).
func checkImage(name, declared string, b []byte) (string, error) {
	if declared != "" && !imageTypes[declared] {
		return "", invalid("attachment %s: type %q is not allowed (png, jpeg, gif, webp)", name, declared)
	}
	got := sniffImage(b)
	if got == "" {
		return "", invalid("attachment %s: the content is not a png, jpeg, gif or webp image", name)
	}
	if declared != "" && declared != got {
		return "", invalid("attachment %s: the content is %s, not %s", name, got, declared)
	}
	var w, h int
	if got == "image/webp" {
		var ok bool
		if w, h, ok = webpSize(b); !ok {
			return "", invalid("attachment %s: not a valid webp image", name)
		}
	} else {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
		if err != nil {
			return "", invalid("attachment %s: not a valid %s image", name, got)
		}
		w, h = cfg.Width, cfg.Height
	}
	if w < 1 || h < 1 || w*h > maxPixels {
		return "", invalid("attachment %s: the picture is %dx%d, at most %d megapixels are allowed", name, w, h, maxPixels/1_000_000)
	}
	return got, nil
}

// webpSize reads the size from the first chunk of a WebP file (VP8, VP8L or
// VP8X) and checks that the RIFF length fits the data.
func webpSize(b []byte) (w, h int, ok bool) {
	if len(b) < 30 || int64(binary.LittleEndian.Uint32(b[4:8]))+8 > int64(len(b)) {
		return 0, 0, false
	}
	switch string(b[12:16]) {
	case "VP8X":
		w = 1 + (int(b[24]) | int(b[25])<<8 | int(b[26])<<16)
		h = 1 + (int(b[27]) | int(b[28])<<8 | int(b[29])<<16)
	case "VP8L":
		if b[20] != 0x2f {
			return 0, 0, false
		}
		v := binary.LittleEndian.Uint32(b[21:25])
		w, h = int(v&0x3fff)+1, int(v>>14&0x3fff)+1
	case "VP8 ":
		if b[23] != 0x9d || b[24] != 0x01 || b[25] != 0x2a {
			return 0, 0, false
		}
		w, h = int(binary.LittleEndian.Uint16(b[26:28])&0x3fff), int(binary.LittleEndian.Uint16(b[28:30])&0x3fff)
	default:
		return 0, 0, false
	}
	return w, h, true
}

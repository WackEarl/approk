package server

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// screenshotPNG is a picture of w x h pixels that looks like a screen: a
// header bar, a column and a button in the given colour.
func screenshotPNG(t *testing.T, w, h int, accent color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill := func(r image.Rectangle, c color.RGBA) {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				img.SetRGBA(x, y, c)
			}
		}
	}
	fill(img.Bounds(), color.RGBA{0xf4, 0xf4, 0xf0, 0xff})
	fill(image.Rect(0, 0, w, h/9), accent)
	fill(image.Rect(w/16, h/4, w/16+w/3, h-h/8), color.RGBA{0xdd, 0xdd, 0xd6, 0xff})
	fill(image.Rect(w/2, h/2, w-w/8, h/2+h/7), accent)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestDecisionImagesBrowser: a decision with a single picture and a
// before/after table, as a phone and a desktop show it in both themes (see
// internal/server/a11y/images.mjs).
// Not parallel: drives a real browser, which needs the machine to itself.
func TestDecisionImagesBrowser(t *testing.T) {
	dir, err := filepath.Abs("a11y")
	if err != nil {
		t.Fatal(err)
	}
	skip := func(why string) {
		t.Helper()
		if os.Getenv("APPROK_REQUIRE_AXE") == "1" {
			t.Fatal(why)
		}
		t.Skip(why + " (APPROK_REQUIRE_AXE=1 makes this mandatory)")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		skip("node not found")
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules", "playwright")); err != nil {
		skip("run `npm ci` in internal/server/a11y first")
	}
	en := newEnv(t)
	bot := en.bearer(en.client("asker", store.Permissions{AskDecision: true, ShareDocument: true}))
	blue, green := color.RGBA{0x1d, 0x46, 0x90, 0xff}, color.RGBA{0x17, 0x67, 0x3a, 0xff}
	var made map[string]any
	if st := bot.do("POST", "/api/v1/decisions", map[string]any{
		"question": "Ship the new login?",
		"options":  []map[string]any{{"key": "yes", "label": "Yes", "recommended": true}, {"key": "no", "label": "No"}},
		"context": "## Login screen\n\nThe whole screen after the change:\n\n![Login screen with the new password field](overview.png)\n\n" +
			"| Before | After |\n|---|---|\n| ![Login before: the password field is hidden](before.png) | ![Login after: the password field is shown](after.png) |\n",
		"attachments": []map[string]string{
			{"name": "overview.png", "data": b64s(screenshotPNG(t, 800, 600, blue))},
			{"name": "before.png", "data": b64s(screenshotPNG(t, 1600, 900, blue))},
			{"name": "after.png", "data": b64s(screenshotPNG(t, 1600, 900, green))},
		},
	}, &made); st != 201 {
		t.Fatalf("ask: %d %v", st, made)
	}
	id := made["decision_id"].(string)
	var d map[string]any
	if st := bot.do("GET", "/api/v1/decisions/"+id, nil, &d); st != 200 {
		t.Fatal(st)
	}
	// A decision whose context is long text without pictures keeps the scroll box.
	var long map[string]any
	if st := bot.do("POST", "/api/v1/decisions", map[string]any{
		"question": "Read the notes?",
		"options":  []map[string]any{{"key": "yes", "label": "Yes"}, {"key": "no", "label": "No"}},
		"context":  strings.Repeat("A line of the notes that is read before the answer.\n\n", 80),
	}, &long); st != 201 {
		t.Fatalf("ask with text: %d %v", st, long)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "images.mjs", en.srv.URL, "/decisions/"+id, "/documents/"+d["context_document_id"].(string), "/decisions/"+long["decision_id"].(string))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), signInEnv("admin")...)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("browser check of the images failed: %v", err)
	}
}

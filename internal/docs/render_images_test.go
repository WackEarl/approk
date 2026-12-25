package docs

import (
	"strings"
	"testing"
)

func TestRenderImageLinkAndCaption(t *testing.T) {
	out := render(t, "![Login screen](a.png)", "a.png")
	for _, want := range []string{
		`<a class="doc-img" href="/documents/D/files/a.png">`,
		`<img src="/documents/D/files/a.png" alt="Login screen">`,
		`<span class="doc-cap" aria-hidden="true">Login screen</span></a>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
	// Alt text is escaped in the attribute and in the caption.
	out = render(t, `![a "q" <b>&](a.png)`, "a.png")
	if strings.Contains(out, "<b>") || strings.Contains(out, `alt="a "q"`) {
		t.Errorf("alt text not escaped: %s", out)
	}
	// Punctuation does not make the alt text vanish, and it stays text.
	out = render(t, `![Login: before & after (v2) "x" <i>](a.png)`, "a.png")
	for _, want := range []string{`alt="Login: before &amp; after (v2) &#34;x&#34; "`, `>Login: before &amp; after (v2) &#34;x&#34; </span>`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
	if strings.Contains(out, "<i>") {
		t.Errorf("markup in the alt text: %s", out)
	}
	// An image the author already put in a link is not wrapped a second time.
	out = render(t, "[![x](a.png)](https://example.com)", "a.png")
	if strings.Contains(out, "doc-img") || strings.Count(out, "<a ") != 1 {
		t.Errorf("nested link: %s", out)
	}
	// Unknown and external images stay out, so there is no link to them either.
	if out := render(t, "![x](https://t.example/p.png) ![y](b.png)", "a.png"); strings.Contains(out, "doc-img") || strings.Contains(out, "<img") {
		t.Errorf("foreign image kept: %s", out)
	}
}

func TestRenderCompareTable(t *testing.T) {
	two := "| Before | After |\n|---|---|\n| ![old](a.png) | ![new](b.png) |\n"
	out := render(t, two, "a.png", "b.png")
	if !strings.Contains(out, `<table class="compare">`) || strings.Count(out, "doc-img\"") != 2 {
		t.Errorf("two columns: %s", out)
	}
	four := "| 1 | 2 | 3 | 4 |\n|---|---|---|---|\n| ![a](a.png) | ![b](b.png) | ![a](a.png) | ![b](b.png) |\n"
	if out := render(t, four, "a.png", "b.png"); !strings.Contains(out, `class="compare"`) {
		t.Errorf("four columns: %s", out)
	}
	five := "| 1 | 2 | 3 | 4 | 5 |\n|---|---|---|---|---|\n| ![a](a.png) | ![a](a.png) | ![a](a.png) | ![a](a.png) | ![a](a.png) |\n"
	not := map[string]string{
		"five columns": five,
		"one column":   "| Only |\n|---|\n| ![a](a.png) |\n",
		"text cell":    "| Before | After |\n|---|---|\n| ![a](a.png) | text |\n",
		"empty cell":   "| Before | After |\n|---|---|\n| ![a](a.png) | |\n",
		"two images":   "| Before | After |\n|---|---|\n| ![a](a.png) ![a](a.png) | ![a](a.png) |\n",
		"text and img": "| Before | After |\n|---|---|\n| see ![a](a.png) | ![a](a.png) |\n",
		"plain table":  "| a | b |\n|---|---|\n| 1 | 2 |\n",
		"unknown img":  "| Before | After |\n|---|---|\n| ![a](a.png) | ![a](zzz.png) |\n",
	}
	for name, src := range not {
		if out := render(t, src, "a.png"); strings.Contains(out, "compare") {
			t.Errorf("%s is marked as a comparison: %s", name, out)
		}
	}
	// A second row of images is part of the comparison.
	out = render(t, two+"| ![c](a.png) | ![d](b.png) |\n", "a.png", "b.png")
	if !strings.Contains(out, `class="compare"`) {
		t.Errorf("two rows: %s", out)
	}
}

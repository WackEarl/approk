package server

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

var (
	inboxCardRe = regexp.MustCompile(`(?s)<a class="card item" href="/approvals/[^"]+">(.*?)</a>`)
	chipTagRe   = regexp.MustCompile(`<span class="chip(?: ([^"]*))?"`)
)

// The approval list shows one chip row below the title (kind, risk, dry run),
// then a truncated action ID and a quiet meta line without a leading separator.
func TestApprovalListCardIsCalm(t *testing.T) {
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	sub := map[string]any{"title": "probe", "parts": []any{map[string]any{
		"id": "echo", "title": "echo", "purpose": "p", "category": "safe", "executor": "local",
		"language": "bash", "code": "# --- echo ---\necho probe"}}}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", sub, &rr); st != 201 {
		t.Fatal(st, rr)
	}
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/")
	m := inboxCardRe.FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no approval card on the list")
	}
	card := m[1]
	title := strings.Index(card, `<strong class="item-title">`)
	chips := strings.Index(card, `<div class="chips">`)
	id := strings.Index(card, `<div class="item-id muted" title="adhoc-`)
	meta := strings.Index(card, `<div class="item-meta muted">`)
	if title < 0 || chips < 0 || id < 0 || meta < 0 || title >= chips || chips >= id || id >= meta {
		t.Fatalf("card order title=%d chips=%d id=%d meta=%d, want title, chips, id, meta:\n%s", title, chips, id, meta, card)
	}
	chipRow := card[chips:id]
	if !strings.Contains(chipRow, `<span class="chip">ad-hoc</span>`) || !chipRe.MatchString(chipRow) {
		t.Errorf("the chip row lacks the neutral ad-hoc chip or the risk chip:\n%s", chipRow)
	}
	if strings.Contains(card, "chip adhoc") || strings.Contains(card, "chip review") {
		t.Errorf("kind labels must use the neutral chip, not a yellow outline:\n%s", card)
	}
	metaHTML := card[meta:]
	if strings.Contains(metaHTML, `">·`) || strings.Contains(metaHTML, `muted"> ·`) {
		t.Errorf("meta line starts with a separator:\n%s", metaHTML)
	}
	if !strings.Contains(metaHTML, `<span>client:bot</span><span>`) {
		t.Errorf("meta line lacks requester and time as separate spans:\n%s", metaHTML)
	}
}

// Every label in the templates uses the one chip component: class "chip" plus
// at most a risk category.
func TestAllLabelsUseOneChipComponent(t *testing.T) {
	entries, err := os.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile("templates/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range chipTagRe.FindAllStringSubmatch(string(b), -1) {
			switch m[1] {
			case "", "safe", "reversible", "irreversible", "{{.}}":
			default:
				t.Errorf("%s: chip with extra style %q; all labels share the one chip component", e.Name(), m[1])
			}
		}
	}
	css := readFile(t, "static/style.css")
	for _, sel := range []string{".chip.adhoc", ".chip.review"} {
		if strings.Contains(css, sel) {
			t.Errorf("style.css still styles %s separately", sel)
		}
	}
	chip := topLevelRule(t, css, ".chip")
	if !strings.Contains(chip, "border: 0") {
		t.Errorf(".chip must have no outline: %s", chip)
	}
}

// topLevelRule returns the declarations of the top-level rule with selector sel.
// Unlike cssRule it ignores comments, which may sit right before a rule.
func topLevelRule(t *testing.T, css, sel string) string {
	t.Helper()
	for _, b := range cssBlocks(css) {
		if selectorMatches(b[0], sel) {
			return b[1]
		}
	}
	t.Fatalf("style.css lacks %s", sel)
	return ""
}

// Contrast in light, system dark and forced dark: chip text on its own tint,
// the neutral chip, the Approve button in the decision bar (label and edge
// against the page), for the brand green.
func TestCalmLabelsContrast(t *testing.T) {
	css := readFile(t, "static/style.css")
	blocks := cssBlocks(css)
	themes := map[string]map[string]string{"light": {}, "dark(system)": {}, "dark(forced)": {}}
	for _, bl := range blocks {
		prelude, decls := bl[0], cssDecls(bl[1])
		inMedia := strings.Contains(prelude, "@media (prefers-color-scheme: dark) > ")
		sel := strings.TrimPrefix(prelude, "@media (prefers-color-scheme: dark) > ")
		if !strings.HasPrefix(sel, ":root") {
			continue
		}
		for k, v := range decls {
			if !strings.HasPrefix(k, "--") {
				continue
			}
			switch {
			case inMedia && selectorMatches(sel, `:root:not([data-theme="light"])`):
				themes["dark(system)"][k] = v
			case !inMedia && selectorMatches(sel, `:root[data-theme="dark"]`):
				themes["dark(forced)"][k] = v
			case !inMedia && selectorMatches(sel, ":root"):
				for _, th := range themes {
					th[k] = v
				}
			}
		}
	}
	check := func(theme, what, fg, bg string, minRatio float64) {
		if !regexp.MustCompile(`^#[0-9a-f]{6}$`).MatchString(fg) || !regexp.MustCompile(`^#[0-9a-f]{6}$`).MatchString(bg) {
			t.Errorf("%s %s: cannot resolve fg=%q bg=%q", theme, what, fg, bg)
			return
		}
		if c := contrastRatio(fg, bg); c < minRatio {
			t.Errorf("%s %s: %s on %s = %.2f:1 < %.1f:1", theme, what, fg, bg, c, minRatio)
		}
	}
	for name, v := range themes {
		get := func(k string) string { return normHex(v[k]) }
		check(name, "neutral chip", get("--chip-fg"), get("--chip-bg"), 4.5)
		for _, cat := range []string{"safe", "reversible", "irreversible"} {
			check(name, cat+" chip", get("--cat-"+cat), get("--cat-"+cat+"-bg"), 4.5)
		}
		check(name, "approve label", get("--on-brand"), get("--brand"), 4.5)
		check(name, "approve edge on page", get("--brand-edge"), get("--bg"), 3)
		check(name, "muted ID/meta on card", get("--muted"), get("--card"), 4.5)
	}
	rule := topLevelRule(t, css, ".actionbar button.primary")
	approve := cssDecls(rule)
	if !strings.Contains(approve["background"], "--brand") {
		t.Errorf("decision bar Approve is not the brand green: %v", approve)
	}
}

// The risk line on the detail page has no separator character in the markup,
// so a narrow screen never wraps a lone "·" to the start of a line.
func TestRiskLineHasNoSeparatorCharacter(t *testing.T) {
	layout := readFile(t, "templates/layout.html")
	i := strings.Index(layout, `{{define "riskline"}}`)
	if i < 0 {
		t.Fatal("no riskline template")
	}
	line := layout[i : i+strings.Index(layout[i:], "{{end}}")]
	if strings.Contains(line, "·") {
		t.Errorf("riskline still contains a separator dot: %s", line)
	}
}

// The action ID on an approval card is cut with an ellipsis instead of wrapping.
func TestApprovalCardIDIsTruncated(t *testing.T) {
	rule := topLevelRule(t, readFile(t, "static/style.css"), ".item-id")
	d := cssDecls(rule)
	for prop, want := range map[string]string{"white-space": "nowrap", "overflow": "hidden", "text-overflow": "ellipsis"} {
		if d[prop] != want {
			t.Errorf(".item-id %s = %q, want %q", prop, d[prop], want)
		}
	}
}

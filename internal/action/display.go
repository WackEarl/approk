package action

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Display says what the pages, the inbox and the push messages show first for
// a run of the action. It only changes what is shown: nothing in it counts for
// rights, limits, the duplicate guard, reviews or callbacks. It is part of the
// definition, so of Version.
type Display struct {
	// Title is the title of the run; ${param} stands for the value of a
	// parameter.
	Title string `yaml:"title" json:"title"`
	// RequestedBy names the parameter in which a client says on whose behalf
	// it asks. approk does not check the value.
	RequestedBy string `yaml:"requested_by,omitempty" json:"requested_by,omitempty"`
	// Highlight lists the parameters shown first, in this order.
	Highlight []Highlight `yaml:"highlight,omitempty" json:"highlight,omitempty"`
	// Details lists the parameters that are shown only under Details.
	Details []string `yaml:"details,omitempty" json:"details,omitempty"`
}

// Highlight is one parameter that is shown first.
type Highlight struct {
	Param string `yaml:"param" json:"param"`
	Label string `yaml:"label" json:"label"`
	// Values replaces a value by a text, for example "0" by "one call".
	Values map[string]string `yaml:"values,omitempty" json:"values,omitempty"`
	// Suffix follows every value that Values does not replace.
	Suffix string `yaml:"suffix,omitempty" json:"suffix,omitempty"`
}

// Limits of a display block, in characters where it is a text.
const (
	maxDisplayTitle      = 100
	maxDisplayLabel      = 40
	maxDisplayHighlight  = 6
	maxDisplayValues     = 20
	maxDisplayValueText  = 40
	maxDisplaySuffix     = 20
	maxHighlightedLength = 200
)

// ArgumentsParam is the parameter that the pages show as a structure (the
// arguments of a call). A display block cannot move it.
const ArgumentsParam = "arguments"

var (
	displayRefRE   = regexp.MustCompile(`\$\{([a-z][a-z0-9_]*)\}`)
	titleValueRE   = regexp.MustCompile(`^[A-Za-z0-9._:/@-]{1,64}$`)
	requestedForRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// display checks the display block of an action.
func (v *validator) display(a *Action) {
	d := a.Display
	if d == nil {
		return
	}
	if a.Kind != KindFixed {
		v.bad("display is only for fixed actions")
		return
	}
	v.displayText("display.title", d.Title, maxDisplayTitle)
	for _, m := range displayRefRE.FindAllStringSubmatch(d.Title, -1) {
		v.displayParam("display.title", m[1])
	}
	if strings.Contains(displayRefRE.ReplaceAllString(d.Title, " "), "${") {
		v.bad("display.title: only ${param} with the name of a parameter is allowed")
	}
	if d.RequestedBy != "" {
		v.displayParam("display.requested_by", d.RequestedBy)
	}
	if len(d.Highlight) > maxDisplayHighlight {
		v.bad("display.highlight: at most %d entries, got %d", maxDisplayHighlight, len(d.Highlight))
	}
	seen := map[string]bool{}
	place := func(label, name string) {
		if !v.displayParam(label, name) {
			return
		}
		if name == ArgumentsParam {
			v.bad("%s: parameter %q keeps its own view and cannot be listed", label, name)
		}
		if seen[name] {
			v.bad("%s: parameter %q is listed twice in highlight and details", label, name)
		}
		seen[name] = true
	}
	for i, h := range d.Highlight {
		label := fmt.Sprintf("display.highlight %d", i+1)
		place(label, h.Param)
		v.displayText(label+": label", h.Label, maxDisplayLabel)
		if len(h.Values) > maxDisplayValues {
			v.bad("%s: at most %d values, got %d", label, maxDisplayValues, len(h.Values))
		}
		for from, to := range h.Values {
			v.visible(label+": values", from)
			v.displayText(fmt.Sprintf("%s: the text for value %q", label, from), to, maxDisplayValueText)
		}
		if h.Suffix != "" {
			v.displayLine(label+": suffix", h.Suffix, maxDisplaySuffix)
		}
	}
	for _, name := range d.Details {
		place("display.details", name)
	}
}

// displayParam records a problem unless name is a parameter of the action that
// is not secret.
func (v *validator) displayParam(label, name string) bool {
	p, ok := v.declared[name]
	switch {
	case !ok:
		v.bad("%s: unknown parameter %q", label, name)
	case p.Secret:
		v.bad("%s: parameter %q is secret and cannot be shown", label, name)
		return false
	}
	return ok
}

// displayText checks a text that must not be empty.
func (v *validator) displayText(label, s string, limit int) {
	if strings.TrimSpace(s) == "" {
		v.bad("%s: must have 1 to %d characters", label, limit)
		return
	}
	v.displayLine(label, s, limit)
}

// displayLine checks the length of a text and that it is one visible line: a
// line break would add a line to a push message.
func (v *validator) displayLine(label, s string, limit int) {
	if n := utf8.RuneCountInString(s); n > limit {
		v.bad("%s: at most %d characters, got %d", label, limit, n)
	}
	if v.visible(label, s) && strings.ContainsAny(s, "\n\t") {
		v.bad("%s: must be one line without tabs", label)
	}
}

// RunDisplay is what the display block of an action gives for one run. It is
// computed once when the run is created and stored with it, so a later change
// of the action does not change what a run shows. The title is the title of
// the run and not in here.
type RunDisplay struct {
	// Requester is the text for who asked: "homey (via mcportal)", or the
	// actor ("client:mcportal", "user:alice") when there is no valid name.
	Requester string `json:"requester"`
	// RequestedBy is the name that the client gave, and Via the client. Both
	// are empty when there is no valid name. approk does not check the name.
	RequestedBy string `json:"requested_by,omitempty"`
	Via         string `json:"via,omitempty"`
	// Highlight are the parameters shown first, with their text.
	Highlight []Highlighted `json:"highlight,omitempty"`
	// Details are the names of the parameters shown only under Details.
	Details []string `json:"details,omitempty"`
}

// Highlighted is one highlighted parameter of a run.
type Highlighted struct {
	Param string `json:"param"`
	Label string `json:"label"`
	Value string `json:"value"`
}

// Resolve computes the title and the display of a run from its resolved
// parameters. client is the name of the client that asks, empty for a request
// of a user, and actor is "client:NAME" or "user:NAME". It never fails: what
// does not fit is shown as without a display block.
func (d *Display) Resolve(a *Action, params map[string]string, client, actor string) (string, *RunDisplay) {
	secret := a.SecretParams()
	value := func(name string) string {
		if secret[name] { // refused by Validate already
			return ""
		}
		return params[name]
	}
	out := &RunDisplay{Requester: actor, Details: d.Details}
	if by := value(d.RequestedBy); client != "" && requestedForRE.MatchString(by) {
		out.RequestedBy, out.Via = by, client
		out.Requester = by + " (via " + client + ")"
	}
	for _, h := range d.Highlight {
		if s, ok := h.text(value(h.Param)); ok {
			out.Highlight = append(out.Highlight, Highlighted{Param: h.Param, Label: h.Label, Value: s})
		}
	}
	title, fits := d.Title, true
	title = displayRefRE.ReplaceAllStringFunc(title, func(ref string) string {
		s := value(displayRefRE.FindStringSubmatch(ref)[1])
		fits = fits && titleValueRE.MatchString(s)
		return s
	})
	if !fits {
		title = a.Title
	}
	return title, out
}

// text returns what is shown for a value, and false when the value is not
// highlighted: it stays with the other parameters then.
func (h Highlight) text(v string) (string, bool) {
	if v == "" || utf8.RuneCountInString(v) > maxHighlightedLength || strings.Contains(v, "\n") {
		return "", false
	}
	if _, hidden := HiddenControl(v); hidden {
		return "", false
	}
	if s, ok := h.Values[v]; ok {
		return s, true
	}
	return v + h.Suffix, true
}

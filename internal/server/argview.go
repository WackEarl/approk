package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// The "arguments" parameter of a run is a JSON document: the call that a
// client asks to have approved. The raw text is one long line with escaped
// line breaks, so the approval page shows it as a structure instead: every
// key with its value, multi-line strings as code blocks, every entry of a
// "parts" list as a card. Long values show their first lines and keep the
// rest one click away; nothing is left out. The raw text stays available.
const (
	// argPreviewLines and argPreviewBytes bound what a long value shows before
	// the rest is folded away.
	argPreviewLines = 10
	argPreviewBytes = 1200
	// argInlineBytes is the longest single-line string that stays next to its
	// key instead of becoming a block of its own.
	argInlineBytes = 80
	// argMaxDepth is the nesting that is drawn as a structure; deeper values
	// are shown as JSON text.
	argMaxDepth = 6
	// argMaxNodes is how many values the structured view draws at most. A
	// document with more values, such as a flat list of tens of thousands of
	// numbers, would make a page with tens of thousands of elements; from the
	// limit on, the rest of a list or object is shown as JSON text.
	argMaxNodes = 2000
)

// argNode is one value of the arguments, ready to render.
type argNode struct {
	Key  string
	Kind string // object, array, parts, text or scalar
	// Text is the literal of a scalar and Class its type (string, number,
	// bool, null or empty).
	Text, Class string
	// Preview is the start of a text and Rest the remainder that is folded
	// away behind MoreLabel; Preview+Rest is the whole text.
	Preview, Rest, MoreLabel string
	Children                 []argNode
	// Nested is set when the value is a JSON document that was carried as a
	// string; JSON is that text, shown separately.
	Nested bool
	JSON   string
	// Position of an entry of a "parts" list, and its category when it is one
	// of the known ones (Cat) or any other text (CatText).
	N, Total     int
	Cat, CatText string
}

// Block reports whether the value gets the full width under its key.
func (n argNode) Block() bool { return n.Kind != "scalar" }

type argFact struct{ Label, Value string }

// argView is the structured view of an "arguments" parameter.
type argView struct {
	Summary []argFact
	Root    argNode
	Raw     string
}

type paramRow struct{ Key, Value string }

// paramsView splits the parameters of a run into plain rows and the
// structured arguments.
type paramsView struct {
	Rows []paramRow
	Args *argView
	// Folded and Empty name the parameters that are not in Rows because the
	// display block of the action lists them under details, or because they
	// have no value. Raw has every parameter with its raw value. All three are
	// only set for a run with a display block, and the page shows Raw under
	// Details.
	Folded, Empty []string
	Raw           []paramRow
}

// runParamView is paramView for a run. With a display block the highlighted
// parameters stand at the top of the page and not in Rows; everything else that
// has a value stays in Rows, except what the block lists under details.
func runParamView(r *store.Run) *paramsView {
	d := r.Display
	if d == nil {
		return paramView(r.Params)
	}
	open := map[string]string{}
	v := &paramsView{}
	highlighted := map[string]bool{}
	for _, h := range d.Highlight {
		highlighted[h.Param] = true
	}
	for _, k := range slices.Sorted(maps.Keys(r.Params)) {
		name, value := visibleControls(k), r.Params[k]
		v.Raw = append(v.Raw, paramRow{Key: name, Value: visibleControls(value)})
		switch {
		case highlighted[k]:
		case value == "":
			v.Empty = append(v.Empty, name)
		case slices.Contains(d.Details, k):
			v.Folded = append(v.Folded, name)
		default:
			open[k] = value
		}
	}
	if p := paramView(open); p != nil {
		v.Rows = p.Rows
		if p.Args != nil {
			v.Args = newArgView(r.Params) // its summary has the server and the tool
		}
	}
	return v
}

// paramView prepares the parameters of a run for the page. A parameter
// named "arguments" that holds a JSON object gets the structured view; any
// other value, and an "arguments" value that is not a JSON object, stays a
// plain row.
func paramView(params map[string]string) *paramsView {
	if len(params) == 0 {
		return nil
	}
	v := &paramsView{}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "arguments" {
			if a := newArgView(params); a != nil {
				v.Args = a
				continue
			}
		}
		v.Rows = append(v.Rows, paramRow{Key: visibleControls(k), Value: visibleControls(params[k])})
	}
	return v
}

// newArgView returns the view of params["arguments"], or nil when it is not
// a JSON object with at least one key.
func newArgView(params map[string]string) *argView {
	raw := params["arguments"]
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") || !json.Valid([]byte(trimmed)) {
		return nil
	}
	root := parseArgNode("", json.RawMessage(trimmed), 0)
	if root.Kind != "object" {
		return nil
	}
	v := &argView{Root: root, Raw: visibleControls(raw)}
	if s := params["server"]; s != "" {
		v.Summary = append(v.Summary, argFact{"Server", visibleControls(s)})
	}
	if t := params["tool"]; t != "" {
		v.Summary = append(v.Summary, argFact{"Tool", visibleControls(t)})
	}
	for i := range root.Children {
		if c := root.Children[i]; c.Key == "parts" && c.Kind == "parts" {
			v.Summary = append(v.Summary, argFact{"Parts", strconv.Itoa(len(c.Children))})
			break
		}
	}
	v.Summary = append(v.Summary, argFact{"Size", byteSize(len(raw))})
	return v
}

// byteSize formats a number of bytes for people.
func byteSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d bytes", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1024*1024))
}

// argBudget counts the nodes of one view and remembers when the limit was
// reached.
type argBudget struct {
	left int
}

// take reports whether one more node may be drawn.
func (b *argBudget) take() bool {
	if b.left <= 0 {
		return false
	}
	b.left--
	return true
}

// parseArgNode builds the node for one valid JSON value, within a fresh
// node budget.
func parseArgNode(key string, raw json.RawMessage, depth int) argNode {
	return parseArgNodeIn(key, raw, depth, &argBudget{left: argMaxNodes})
}

// parseArgNodeIn builds the node for one valid JSON value. Keys stay in
// document order and repeated keys are all kept.
func parseArgNodeIn(key string, raw json.RawMessage, depth int, b *argBudget) argNode {
	key = visibleControls(key)
	if !b.take() {
		return textNode(key, visibleControls(string(raw)))
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return scalarNode(key, "", "empty")
	}
	switch raw[0] {
	case '{', '[':
		if depth >= argMaxDepth {
			return textNode(key, visibleControls(string(raw)))
		}
		if raw[0] == '{' {
			return objectNode(key, raw, depth, b)
		}
		return arrayNode(key, raw, depth, b)
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return textNode(key, visibleControls(string(raw)))
		}
		s = visibleControls(s)
		if s == "" {
			return scalarNode(key, "\"\"", "empty")
		}
		if inner, ok := nestedJSON(s, depth, b); ok {
			return inner.withKey(key)
		}
		if strings.Contains(s, "\n") || len(s) > argInlineBytes {
			return textNode(key, s)
		}
		return scalarNode(key, s, "string")
	case 't', 'f':
		return scalarNode(key, string(raw), "bool")
	case 'n':
		return scalarNode(key, string(raw), "null")
	}
	return scalarNode(key, string(raw), "number")
}

func scalarNode(key, text, class string) argNode {
	return argNode{Key: key, Kind: "scalar", Text: visibleControls(text), Class: class}
}

func objectNode(key string, raw json.RawMessage, depth int, b *argBudget) argNode {
	n := argNode{Key: key, Kind: "object"}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return textNode(key, visibleControls(string(raw)))
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return textNode(key, visibleControls(string(raw)))
		}
		k, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return textNode(key, visibleControls(string(raw)))
		}
		if b.left <= 0 {
			// The node limit is reached: this entry and the rest stay JSON text.
			rest, err := restOfObject(k, v, dec)
			if err != nil {
				return textNode(key, visibleControls(string(raw)))
			}
			n.Children = append(n.Children, cappedNode(rest))
			break
		}
		n.Children = append(n.Children, parseArgNodeIn(k, v, depth+1, b))
	}
	if len(n.Children) == 0 {
		return scalarNode(key, "{}", "empty")
	}
	markParts(&n)
	return n
}

func arrayNode(key string, raw json.RawMessage, depth int, b *argBudget) argNode {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return textNode(key, visibleControls(string(raw)))
	}
	if len(items) == 0 {
		return scalarNode(key, "[]", "empty")
	}
	n := argNode{Key: key, Kind: "array"}
	for i, it := range items {
		if b.left <= 0 {
			// The node limit is reached: this entry and the rest stay JSON text.
			rest, err := json.Marshal(items[i:])
			if err != nil {
				return textNode(key, visibleControls(string(raw)))
			}
			n.Children = append(n.Children, textNode(strconv.Itoa(i+1)+"–"+strconv.Itoa(len(items)), visibleControls(string(rest))))
			break
		}
		n.Children = append(n.Children, parseArgNodeIn(strconv.Itoa(i+1), it, depth+1, b))
	}
	return n
}

// cappedNode is the text node for the rest of an object that is not drawn
// as a structure any more.
func cappedNode(rest []byte) argNode {
	return textNode("…", visibleControls(string(rest)))
}

// restOfObject returns the JSON object of the entry k: v and every entry
// that dec has not read yet.
func restOfObject(k string, v json.RawMessage, dec *json.Decoder) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	kb, err := json.Marshal(k)
	if err != nil {
		return nil, err
	}
	buf.Write(kb)
	buf.WriteByte(':')
	buf.Write(bytes.TrimSpace(v))
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		kk, _ := kt.(string)
		var vv json.RawMessage
		if err := dec.Decode(&vv); err != nil {
			return nil, err
		}
		kb, err := json.Marshal(kk)
		if err != nil {
			return nil, err
		}
		buf.WriteByte(',')
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(bytes.TrimSpace(vv))
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// nestedJSON reads a string value that is itself a JSON object or array, as
// when a call carries the arguments of another tool as JSON text, and
// returns its structure. It reports false when the string is not such a
// document or the depth limit is reached; the string is then shown as text.
func nestedJSON(s string, depth int, b *argBudget) (argNode, bool) {
	t := strings.TrimSpace(s)
	if depth+1 >= argMaxDepth || t == "" || (t[0] != '{' && t[0] != '[') || !json.Valid([]byte(t)) {
		return argNode{}, false
	}
	n := parseArgNodeIn("", json.RawMessage(t), depth+1, b)
	if n.Kind != "object" && n.Kind != "array" && n.Kind != "parts" {
		return argNode{}, false
	}
	n.Nested = true
	n.JSON = s
	return n, true
}

// withKey returns n with the given key.
func (n argNode) withKey(key string) argNode {
	n.Key = key
	return n
}

// markParts turns a "parts" list of an object into cards when every entry is
// an object.
func markParts(root *argNode) {
	for i := range root.Children {
		c := &root.Children[i]
		if c.Key != "parts" || c.Kind != "array" {
			continue
		}
		for _, p := range c.Children {
			if p.Kind != "object" {
				return
			}
		}
		c.Kind = "parts"
		for j := range c.Children {
			p := &c.Children[j]
			p.N, p.Total = j+1, len(c.Children)
			rest := p.Children[:0:0]
			for _, f := range p.Children {
				if f.Key == "category" && f.Kind == "scalar" && p.Cat == "" && p.CatText == "" {
					p.CatText = f.Text
					for _, known := range []action.Category{action.Safe, action.Reversible, action.Irreversible} {
						if f.Text == string(known) {
							p.Cat = f.Text
						}
					}
					continue
				}
				rest = append(rest, f)
			}
			p.Children = rest
		}
		return
	}
}

// textNode splits a long or multi-line text into the part that is shown and
// the part that is folded away.
func textNode(key, s string) argNode {
	n := argNode{Key: key, Kind: "text", Preview: s}
	cut := previewCut(s)
	if cut >= len(s) {
		return n
	}
	n.Preview, n.Rest = s[:cut], s[cut:]
	if lines := strings.Count(strings.TrimRight(s, "\n"), "\n") + 1; lines > argPreviewLines {
		n.MoreLabel = fmt.Sprintf("Show all (%d lines)", lines)
	} else {
		n.MoreLabel = fmt.Sprintf("Show all (%d characters)", utf8.RuneCountInString(s))
	}
	return n
}

// previewCut returns where the folded part of s starts: after
// argPreviewLines lines or argPreviewBytes bytes, whichever comes first, and
// len(s) when there is nothing worth folding.
func previewCut(s string) int {
	cut := 0
	for range argPreviewLines {
		j := strings.IndexByte(s[cut:], '\n')
		if j < 0 {
			cut = len(s)
			break
		}
		cut += j + 1
	}
	if cut > argPreviewBytes {
		cut = argPreviewBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
	}
	if strings.TrimRight(s[cut:], "\n") == "" {
		return len(s)
	}
	return cut
}

// visibleControls makes invisible and direction-changing characters visible:
// every character of action.IsShownAsCode is written as <U+XXXX>. A value can
// then not hide text or reverse the order of what is shown, and what is
// approved is what is displayed.
func visibleControls(s string) string {
	clean := true
	for _, r := range s {
		if action.IsShownAsCode(r) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		if action.IsShownAsCode(r) {
			fmt.Fprintf(&b, "<U+%04X>", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

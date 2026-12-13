package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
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
		v.Rows = append(v.Rows, paramRow{Key: k, Value: params[k]})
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
	v := &argView{Root: root, Raw: raw}
	if s := params["server"]; s != "" {
		v.Summary = append(v.Summary, argFact{"Server", s})
	}
	if t := params["tool"]; t != "" {
		v.Summary = append(v.Summary, argFact{"Tool", t})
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

// parseArgNode builds the node for one valid JSON value. Keys stay in
// document order and repeated keys are all kept.
func parseArgNode(key string, raw json.RawMessage, depth int) argNode {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return scalarNode(key, "", "empty")
	}
	switch raw[0] {
	case '{', '[':
		if depth >= argMaxDepth {
			return textNode(key, string(raw))
		}
		if raw[0] == '{' {
			return objectNode(key, raw, depth)
		}
		return arrayNode(key, raw, depth)
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return textNode(key, string(raw))
		}
		if s == "" {
			return scalarNode(key, "\"\"", "empty")
		}
		if inner, ok := nestedJSON(s, depth); ok {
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
	return argNode{Key: key, Kind: "scalar", Text: text, Class: class}
}

func objectNode(key string, raw json.RawMessage, depth int) argNode {
	n := argNode{Key: key, Kind: "object"}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return textNode(key, string(raw))
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return textNode(key, string(raw))
		}
		k, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return textNode(key, string(raw))
		}
		n.Children = append(n.Children, parseArgNode(k, v, depth+1))
	}
	if len(n.Children) == 0 {
		return scalarNode(key, "{}", "empty")
	}
	markParts(&n)
	return n
}

func arrayNode(key string, raw json.RawMessage, depth int) argNode {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return textNode(key, string(raw))
	}
	if len(items) == 0 {
		return scalarNode(key, "[]", "empty")
	}
	n := argNode{Key: key, Kind: "array"}
	for i, it := range items {
		n.Children = append(n.Children, parseArgNode(strconv.Itoa(i+1), it, depth+1))
	}
	return n
}

// nestedJSON reads a string value that is itself a JSON object or array, as
// when a call carries the arguments of another tool as JSON text, and
// returns its structure. It reports false when the string is not such a
// document or the depth limit is reached; the string is then shown as text.
func nestedJSON(s string, depth int) (argNode, bool) {
	t := strings.TrimSpace(s)
	if depth+1 >= argMaxDepth || t == "" || (t[0] != '{' && t[0] != '[') || !json.Valid([]byte(t)) {
		return argNode{}, false
	}
	n := parseArgNode("", json.RawMessage(t), depth+1)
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

package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// UpdateFlag is a yes/no setting that accepts the usual spellings, also when
// they are quoted or written as 0 and 1: true/false, yes/no, on/off, 1/0, in
// any letter case. Anything else is refused with a message that names the
// setting.
type UpdateFlag bool

// UnmarshalYAML reads the value of the node.
func (b *UpdateFlag) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: ui.update_check must be true or false", n.Line)
	}
	v, ok := parseUpdateFlag(n.Value)
	if !ok {
		return fmt.Errorf("line %d: ui.update_check must be true or false (also yes/no, on/off or 1/0), not %q", n.Line, n.Value)
	}
	*b = UpdateFlag(v)
	return nil
}

func parseUpdateFlag(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "on", "1":
		return true, true
	case "false", "no", "off", "0":
		return false, true
	}
	return false, false
}

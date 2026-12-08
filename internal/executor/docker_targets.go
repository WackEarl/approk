package executor

import (
	"slices"
)

// TouchedContainers implements ContainerUser: the containers that docker code touches.
// An operation names its container directly, "exec <command>" runs in the
// container of the configured command. Code that does not parse yields nil;
// validation reports the parse error itself.
func (d *Docker) TouchedContainers(code string) []string {
	steps, err := d.parse(code)
	if err != nil {
		return nil
	}
	var out []string
	for _, st := range steps {
		name := st.name
		if st.verb == "exec" {
			name = d.commands[st.name].Container
		}
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

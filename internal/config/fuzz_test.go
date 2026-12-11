package config

import (
	"testing"

	"github.com/WackEarl/approk/internal/sandbox"
)

// A-C5: parsing a configuration must never panic, and a configuration that
// is accepted only holds known sandbox profiles, network rules and run_as.
func FuzzParseConfig(f *testing.F) {
	for _, s := range []string{
		"",
		"server: { base_url: \"http://localhost:8080\" }\n",
		"sandbox: { run_as: auto, required: true }\n",
		"sandbox: { run_as: \"10001:10001\" }\n",
		"executors:\n  local: { type: script, sandbox: none }\n",
		"executors:\n  local: { type: script, sandbox: workdir, network: deny }\n",
		"callbacks:\n  clients:\n    bot: { log_lines: 5 }\n",
		"sandbox: { run_as: \"0:0\" }\n",
		"a: [",
		"\xff\xfe",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := Parse(data)
		if err != nil || c == nil {
			return
		}
		for alias, e := range c.Executors {
			if e.Type != "script" {
				continue
			}
			switch e.Sandbox {
			case "", string(sandbox.None), string(sandbox.Workdir), string(sandbox.ReadOnly):
			default:
				t.Fatalf("executor %s: accepted unknown sandbox profile %q", alias, e.Sandbox)
			}
			switch e.Network {
			case "", string(sandbox.NetAllow), string(sandbox.NetDeny):
			default:
				t.Fatalf("executor %s: accepted unknown network rule %q", alias, e.Network)
			}
		}
		if _, err := sandbox.ParseRunAs(c.Sandbox.RunAs, 0); err != nil {
			t.Fatalf("accepted invalid sandbox.run_as %q: %v", c.Sandbox.RunAs, err)
		}
	})
}

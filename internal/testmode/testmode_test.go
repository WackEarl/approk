package testmode

import (
	"io"
	"testing"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

// Guardrail: the environment switch is off unless it is exactly "1".
func TestFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kv      map[string]string
		want    bool
		wantErr bool
	}{
		{"unset", nil, false, false},
		{"empty", map[string]string{EnvEnable: ""}, false, false},
		{"zero", map[string]string{EnvEnable: "0"}, false, false},
		{"one", map[string]string{EnvEnable: "1"}, true, false},
		{"true is not accepted", map[string]string{EnvEnable: "true"}, false, true},
		{"yes is not accepted", map[string]string{EnvEnable: "yes"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FromEnv(env(tc.kv))
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("FromEnv = %v, %v; want %v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// Guardrail: no flag and no environment means off; the flag turns it on and
// an explicit --test-mode=false beats the environment.
func TestFlagSet(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		kv   map[string]string
		want bool
	}{
		{"nothing", nil, nil, false},
		{"flag", []string{"--test-mode"}, nil, true},
		{"env", nil, map[string]string{EnvEnable: "1"}, true},
		{"flag false beats env", []string{"--test-mode=false"}, map[string]string{EnvEnable: "1"}, false},
		{"flag beats env zero", []string{"--test-mode"}, map[string]string{EnvEnable: "0"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, merge := FlagSet("x", io.Discard, env(tc.kv))
			if err := fs.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			got, err := merge()
			if err != nil || got != tc.want {
				t.Errorf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

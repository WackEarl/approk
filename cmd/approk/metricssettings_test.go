package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/provision"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadMetricsSettings(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	short := filepath.Join(dir, "short")
	for p, v := range map[string]string{good: testMetricsSecret + "\n", short: "tooshort\n"} {
		if err := os.WriteFile(p, []byte(v), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name    string
		env     map[string]string
		listen  string
		want    metricsSettings
		wantErr string
	}{
		{name: "off", listen: ":8080"},
		{name: "token", env: map[string]string{"APPROK_METRICS_TOKEN": testMetricsSecret}, listen: ":8080", want: metricsSettings{bearer: testMetricsSecret}},
		{name: "token too short", env: map[string]string{"APPROK_METRICS_TOKEN": "0123456789abcde"}, listen: ":8080", wantErr: "at least 16"},
		{name: "token with space", env: map[string]string{"APPROK_METRICS_TOKEN": "0123456789 abcdef"}, listen: ":8080", wantErr: "printable"},
		{name: "file", env: map[string]string{"APPROK_METRICS_TOKEN_FILE": good}, listen: ":8080", want: metricsSettings{bearer: testMetricsSecret}},
		{name: "short file", env: map[string]string{"APPROK_METRICS_TOKEN_FILE": short}, listen: ":8080", wantErr: "APPROK_METRICS_TOKEN_FILE must have at least 16"},
		{name: "missing file", env: map[string]string{"APPROK_METRICS_TOKEN_FILE": filepath.Join(dir, "missing")}, listen: ":8080", wantErr: "APPROK_METRICS_TOKEN_FILE"},
		{name: "file wins", env: map[string]string{"APPROK_METRICS_TOKEN_FILE": good, "APPROK_METRICS_TOKEN": "another-secret-987654"}, listen: ":8080", want: metricsSettings{bearer: testMetricsSecret}},
		{name: "listen", env: map[string]string{"APPROK_METRICS_LISTEN": "127.0.0.1:9100"}, listen: ":8080", want: metricsSettings{listen: "127.0.0.1:9100"}},
		{name: "listen not host:port", env: map[string]string{"APPROK_METRICS_LISTEN": "9100"}, listen: ":8080", wantErr: "host:port"},
		{name: "listen port 0", env: map[string]string{"APPROK_METRICS_LISTEN": "127.0.0.1:0"}, listen: ":8080", wantErr: "port between"},
		{name: "listen same as main", env: map[string]string{"APPROK_METRICS_LISTEN": "127.0.0.1:8080"}, listen: ":8080", wantErr: "server.listen"},
		{name: "listen same port other host", env: map[string]string{"APPROK_METRICS_LISTEN": "127.0.0.1:8080"}, listen: "127.0.0.2:8080", want: metricsSettings{listen: "127.0.0.1:8080"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := loadMetricsSettings(envOf(tt.env), tt.listen, provision.ScriptUser{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("loadMetricsSettings(%v, %q) error = %v, want one containing %q", tt.env, tt.listen, err, tt.wantErr)
				}
				for _, v := range tt.env {
					if len(v) >= 8 && !strings.Contains(v, "/") && strings.Contains(err.Error(), v) {
						t.Errorf("error %q contains a secret value", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("loadMetricsSettings(%v, %q) error = %v", tt.env, tt.listen, err)
			}
			if got != tt.want {
				t.Errorf("loadMetricsSettings(%v, %q) = %+v, want %+v", tt.env, tt.listen, got, tt.want)
			}
		})
	}
}

func TestValidateAndDoctorCheckMetricsSettings(t *testing.T) {
	cfg, _ := writeConfig(t, "127.0.0.1:18080")
	t.Setenv("APPROK_METRICS_TOKEN", "short")
	t.Setenv("APPROK_METRICS_TOKEN_FILE", "")
	t.Setenv("APPROK_METRICS_LISTEN", "")
	code, out, e := cli(t, "", "-config", cfg, "validate")
	if code == 0 || !strings.Contains(out, "FAIL metrics: APPROK_METRICS_TOKEN must have at least 16") || !strings.Contains(e, "metrics problem") {
		t.Errorf("validate = %d, out %q, err %q; want a metrics failure", code, out, e)
	}
	if strings.Contains(out+e, "short:") || strings.Contains(out+e, " short") {
		t.Errorf("validate output contains the token: %q %q", out, e)
	}
	_, out, _ = cli(t, "", "-config", cfg, "doctor")
	if !strings.Contains(out, "metrics: APPROK_METRICS_TOKEN must have at least 16") {
		t.Errorf("doctor output lacks the metrics problem:\n%s", out)
	}

	t.Setenv("APPROK_METRICS_TOKEN", testMetricsSecret)
	code, out, e = cli(t, "", "-config", cfg, "validate")
	if code != 0 || !strings.Contains(out, "ok   metrics: /metrics on the main address") {
		t.Errorf("validate = %d, out %q, err %q; want ok metrics", code, out, e)
	}
	t.Setenv("APPROK_METRICS_TOKEN", "")
	t.Setenv("APPROK_METRICS_LISTEN", ":19100")
	_, out, _ = cli(t, "", "-config", cfg, "doctor")
	if !strings.Contains(out, "APPROK_METRICS_LISTEN is not a loopback address and no metrics token is set") {
		t.Errorf("doctor output lacks the open metrics warning:\n%s", out)
	}
}

func TestServeRefusesBadMetricsSettings(t *testing.T) {
	cfg, _ := writeConfig(t, freePort(t))
	t.Setenv("APPROK_METRICS_TOKEN", "short")
	code, _, e := cli(t, "", "-config", cfg, "serve")
	if code != 1 || !strings.Contains(e, "metrics: APPROK_METRICS_TOKEN must have at least 16") || strings.Contains(e, "short") && strings.Contains(e, `"short"`) {
		t.Errorf("serve = %d, log %q; want exit 1 with the metrics error", code, e)
	}
}

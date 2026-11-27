package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "lci.toml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const minimal = `
listen_port = 18080
backend_port = 18081
start_command = "/bin/true"
`

func TestLoadMinimalAppliesDefaults(t *testing.T) {
	cfg, err := Load(writeTemp(t, minimal))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ListenIP != "127.0.0.1" || cfg.BackendHost != "127.0.0.1" {
		t.Errorf("default hosts wrong: %+v", cfg)
	}
	if cfg.IdleTimeoutSec != 2700 || cfg.ReadinessPath != "/health" ||
		cfg.ReadinessStatus != 200 || cfg.ReadinessPollSec != 2 ||
		cfg.ReadinessTimeoutSec != 180 || cfg.MaxHoldSec != 1200 ||
		cfg.MaxConcurrentBackend != 4 || cfg.StartAttempts != 5 ||
		cfg.LogLevel != "info" {
		t.Errorf("defaults not applied: %+v", cfg)
	}
	gaps := []int{10, 30, 60, 60, 120}
	if len(cfg.StartRetryGapsSec) != len(gaps) {
		t.Fatalf("default gaps wrong: %v", cfg.StartRetryGapsSec)
	}
	for i := range gaps {
		if cfg.StartRetryGapsSec[i] != gaps[i] {
			t.Fatalf("default gaps wrong: %v", cfg.StartRetryGapsSec)
		}
	}
}

func TestLoadFullConfig(t *testing.T) {
	p := writeTemp(t, minimal+`
listen_ip = "0.0.0.0"
backend_host = "127.0.0.2"
stop_command = "/bin/kill $1"
idle_timeout_sec = 60
readiness_path = "/healthz"
readiness_status = 204
readiness_poll_sec = 1
readiness_timeout_sec = 30
max_hold_sec = 90
max_concurrent_backend = 2
start_attempts = 3
start_retry_gaps_sec = [5, 10]
log_level = "debug"
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ListenIP != "0.0.0.0" || cfg.BackendHost != "127.0.0.2" ||
		cfg.StopCommand != "/bin/kill $1" || cfg.IdleTimeoutSec != 60 ||
		cfg.ReadinessPath != "/healthz" || cfg.ReadinessStatus != 204 ||
		cfg.MaxConcurrentBackend != 2 || cfg.StartAttempts != 3 ||
		cfg.LogLevel != "debug" {
		t.Errorf("full config not parsed: %+v", cfg)
	}
	if cfg.ListenAddr() != "0.0.0.0:18080" || cfg.BackendAddr() != "127.0.0.2:18081" {
		t.Errorf("addr helpers wrong: %s %s", cfg.ListenAddr(), cfg.BackendAddr())
	}
}

func TestLoadErrors(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"missing listen_port", "backend_port = 1\nstart_command = \"x\"\n", "listen_port"},
		{"missing backend_port", "listen_port = 1\nstart_command = \"x\"\n", "backend_port"},
		{"missing start_command", "listen_port = 1\nbackend_port = 2\n", "start_command"},
		{"port out of range", "listen_port = 70000\nbackend_port = 2\nstart_command = \"x\"\n", "listen_port"},
		{"unknown key", minimal + "bogus_key = 1\n", "unknown config keys"},
		{"wrong type", "listen_port = \"nope\"\nbackend_port = 2\nstart_command = \"x\"\n", ""},
		{"bad log level", minimal + "log_level = \"shouty\"\n", "log_level"},
		{"bad readiness path", minimal + "readiness_path = \"health\"\n", "readiness_path"},
		{"negative gap", minimal + "start_retry_gaps_sec = [-1]\n", "start_retry_gaps_sec"},
		{"zero concurrency", minimal + "max_concurrent_backend = 0\n", "max_concurrent_backend"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeTemp(t, tc.content))
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nope.toml")); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestDefaultPath(t *testing.T) {
	p := DefaultPath()
	if filepath.Base(p) != "lci.toml" {
		t.Errorf("DefaultPath = %q, want lci.toml next to binary", p)
	}
}

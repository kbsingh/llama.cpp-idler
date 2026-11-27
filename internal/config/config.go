// Package config loads and validates the LCI TOML configuration.
// The key set, defaults, and semantics are fixed by docs/requirements.md
// §External interfaces / §Configuration.
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"github.com/BurntSushi/toml"
)

// Config mirrors the TOML keys in docs/requirements.md. Do not add, rename,
// or remove fields without updating that document in the same change.
type Config struct {
	ListenIP             string `toml:"listen_ip"`
	ListenPort           int    `toml:"listen_port"`
	BackendHost          string `toml:"backend_host"`
	BackendPort          int    `toml:"backend_port"`
	StartCommand         string `toml:"start_command"`
	StopCommand          string `toml:"stop_command"`
	IdleTimeoutSec       int    `toml:"idle_timeout_sec"`
	ReadinessPath        string `toml:"readiness_path"`
	ReadinessStatus      int    `toml:"readiness_status"`
	ReadinessPollSec     int    `toml:"readiness_poll_sec"`
	ReadinessTimeoutSec  int    `toml:"readiness_timeout_sec"`
	MaxHoldSec           int    `toml:"max_hold_sec"`
	MaxConcurrentBackend int    `toml:"max_concurrent_backend"`
	StartAttempts        int    `toml:"start_attempts"`
	StartRetryGapsSec    []int  `toml:"start_retry_gaps_sec"`
	LogLevel             string `toml:"log_level"`
}

// DefaultPath returns the default config location: lci.toml in the same
// directory as the running binary.
func DefaultPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "lci.toml"
	}
	return filepath.Join(filepath.Dir(exe), "lci.toml")
}

func defaults() Config {
	return Config{
		ListenIP:             "127.0.0.1",
		BackendHost:          "127.0.0.1",
		IdleTimeoutSec:       2700,
		ReadinessPath:        "/health",
		ReadinessStatus:      200,
		ReadinessPollSec:     2,
		ReadinessTimeoutSec:  180,
		MaxHoldSec:           1200,
		MaxConcurrentBackend: 4,
		StartAttempts:        5,
		StartRetryGapsSec:    []int{10, 30, 60, 60, 120},
		LogLevel:             "info",
	}
}

// Load reads path, applies defaults for absent keys, rejects unknown keys and
// invalid values, and returns the validated Config.
func Load(path string) (*Config, error) {
	cfg := defaults()
	md, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return nil, fmt.Errorf("%s: unknown config keys: %v", path, undecoded)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &cfg, nil
}

func validPort(p int) bool { return p >= 1 && p <= 65535 }

func (c *Config) validate() error {
	if c.ListenIP == "" {
		return errors.New("listen_ip must not be empty")
	}
	if !validPort(c.ListenPort) {
		return errors.New("listen_port must be in 1-65535")
	}
	if c.BackendHost == "" {
		return errors.New("backend_host must not be empty")
	}
	if !validPort(c.BackendPort) {
		return errors.New("backend_port must be in 1-65535")
	}
	if c.StartCommand == "" {
		return errors.New("start_command is required")
	}
	if c.IdleTimeoutSec <= 0 {
		return errors.New("idle_timeout_sec must be > 0")
	}
	if c.ReadinessPath == "" || c.ReadinessPath[0] != '/' {
		return errors.New("readiness_path must start with /")
	}
	if c.ReadinessStatus < 100 || c.ReadinessStatus > 599 {
		return errors.New("readiness_status must be a valid HTTP status code")
	}
	if c.ReadinessPollSec <= 0 {
		return errors.New("readiness_poll_sec must be > 0")
	}
	if c.ReadinessTimeoutSec <= 0 {
		return errors.New("readiness_timeout_sec must be > 0")
	}
	if c.MaxHoldSec <= 0 {
		return errors.New("max_hold_sec must be > 0")
	}
	if c.MaxConcurrentBackend < 1 {
		return errors.New("max_concurrent_backend must be >= 1")
	}
	if c.StartAttempts < 1 {
		return errors.New("start_attempts must be >= 1")
	}
	if len(c.StartRetryGapsSec) < 1 {
		return errors.New("start_retry_gaps_sec must not be empty")
	}
	for i, g := range c.StartRetryGapsSec {
		if g < 0 {
			return fmt.Errorf("start_retry_gaps_sec[%d] must be >= 0", i)
		}
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log_level must be one of debug, info, warn, error (got %q)", c.LogLevel)
	}
	return nil
}

// ListenAddr returns host:port for the proxy listener.
func (c *Config) ListenAddr() string {
	return net.JoinHostPort(c.ListenIP, strconv.Itoa(c.ListenPort))
}

// BackendAddr returns host:port the backend is expected to listen on.
func (c *Config) BackendAddr() string {
	return net.JoinHostPort(c.BackendHost, strconv.Itoa(c.BackendPort))
}

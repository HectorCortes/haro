package project

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultHarnessTimeoutSeconds is applied when a harness record omits
// timeout_seconds. The valid range is 1..300 seconds.
const DefaultHarnessTimeoutSeconds = 300

// HarnessConfig is one configured harness record from .haro/config.yaml.
// Record keys are arbitrary data names; harness-specific behavior must stay
// confined to adapters. Unknown record fields are rejected by strict
// decoding.
type HarnessConfig struct {
	// Binary remains for existing headless adapters. New direct-launch records
	// use Executable and Argv so an executable is never encoded as a shell
	// command string.
	Binary         string            `yaml:"binary"`
	Executable     string            `yaml:"executable"`
	Argv           []string          `yaml:"argv"`
	Env            map[string]string `yaml:"env"`
	TimeoutSeconds int               `yaml:"timeout_seconds"`
	// Enabled is a pointer so an omitted field (default true) can be
	// distinguished from an explicit `enabled: false`.
	Enabled *bool `yaml:"enabled"`
}

// Config represents .haro/config.yaml.
type Config struct {
	Version       int                      `yaml:"version"`
	ExternalPaths []string                 `yaml:"external_paths"`
	Harnesses     map[string]HarnessConfig `yaml:"harnesses,omitempty"`
}

// IsEnabled reports whether the harness record is enabled. A nil Enabled
// field defaults to true.
func (h HarnessConfig) IsEnabled() bool {
	return h.Enabled == nil || *h.Enabled
}

// LoadConfig loads .haro/config.yaml from root, returning defaults if missing.
// Empty external_paths defaults to empty slice. Decoding is strict:
// yaml.Decoder.KnownFields(true) rejects both unknown record fields inside
// harnesses and unknown top-level keys, while keeping version/external_paths
// compatible and harness names as arbitrary data keys.
func LoadConfig(root string) (*Config, error) {
	path := filepath.Join(root, ".haro", "config.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Config{Version: 2, ExternalPaths: nil}, nil
		}
		return nil, err
	}
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	if cfg.Version == 0 {
		cfg.Version = 2
	}
	if cfg.ExternalPaths == nil {
		cfg.ExternalPaths = nil
	}
	if err := cfg.NormalizeHarnesses(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// NormalizeHarnesses applies harness defaults and validates ranges:
// nil Enabled defaults to true, zero timeout_seconds defaults to 300, and
// values outside the 1..300 range fail.
func (c *Config) NormalizeHarnesses() error {
	for name, hc := range c.Harnesses {
		if hc.Enabled == nil {
			enabled := true
			hc.Enabled = &enabled
		}
		if hc.TimeoutSeconds == 0 {
			hc.TimeoutSeconds = DefaultHarnessTimeoutSeconds
		}
		if hc.TimeoutSeconds < 1 || hc.TimeoutSeconds > DefaultHarnessTimeoutSeconds {
			return fmt.Errorf("harness %q: timeout_seconds %d outside 1..%d", name, hc.TimeoutSeconds, DefaultHarnessTimeoutSeconds)
		}
		if err := validateHarnessLaunch(name, hc); err != nil {
			return err
		}
		c.Harnesses[name] = hc
	}
	return nil
}

func validateHarnessLaunch(name string, hc HarnessConfig) error {
	if name == "acp-generic" {
		if hc.Binary != "" {
			return fmt.Errorf("harness %q: acp-generic requires executable, not binary", name)
		}
		if hc.Executable == "" {
			return fmt.Errorf("harness %q: executable is required", name)
		}
	}
	if hc.Executable != "" && hc.Binary != "" {
		return fmt.Errorf("harness %q: executable and binary are mutually exclusive", name)
	}
	if hc.Executable == "" && len(hc.Argv) > 0 {
		return fmt.Errorf("harness %q: executable is required when argv is configured", name)
	}
	if hc.Executable != "" {
		if err := validateDirectValue("executable", hc.Executable, true); err != nil {
			return fmt.Errorf("harness %q: %w", name, err)
		}
	}
	if hc.Binary != "" {
		if err := validateDirectValue("binary", hc.Binary, true); err != nil {
			return fmt.Errorf("harness %q: %w", name, err)
		}
	}
	for i, arg := range hc.Argv {
		if err := validateDirectValue(fmt.Sprintf("argv[%d]", i), arg, false); err != nil {
			return fmt.Errorf("harness %q: %w", name, err)
		}
	}
	for key, value := range hc.Env {
		if key == "" || strings.ContainsAny(key, "\x00=") {
			return fmt.Errorf("harness %q: env key %q is invalid", name, key)
		}
		if err := validateDirectValue(fmt.Sprintf("env.%s", key), value, false); err != nil {
			return fmt.Errorf("harness %q: %w", name, err)
		}
	}
	return nil
}

func validateDirectValue(field, value string, executable bool) error {
	if strings.IndexByte(value, 0) >= 0 {
		return fmt.Errorf("%s contains NUL byte", field)
	}
	if strings.Contains(value, "${") || strings.Contains(value, "$(") {
		return fmt.Errorf("%s must not contain interpolation", field)
	}
	if executable && strings.ContainsAny(value, " \t\r\n;&|<>") {
		return fmt.Errorf("%s must be a direct executable path, not a shell command", field)
	}
	return nil
}

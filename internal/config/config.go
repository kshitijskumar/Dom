// Package config loads and validates the user's TOML configuration.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/kshitijskumar/dom/internal/policy"
)

// AliasConfig maps a friendly model name to a provider model.
type AliasConfig struct {
	Provider string        `toml:"provider"`
	Model    string        `toml:"model"`
	Effort   policy.Effort `toml:"effort"`
}

// ProviderConfig holds per-provider overrides.
type ProviderConfig struct {
	Binary string `toml:"binary"`
}

// Config is the user configuration with built-in defaults applied.
type Config struct {
	DefaultEffort         policy.Effort             `toml:"default_effort"`
	DefaultWaitSeconds    int                       `toml:"default_wait_seconds"`
	DefaultTimeoutSeconds int                       `toml:"default_timeout_seconds"`
	MaxDepth              int                       `toml:"max_depth"`
	MaxInlineOutputBytes  int                       `toml:"max_inline_output_bytes"`
	RetentionDays         int                       `toml:"retention_days"`
	AllowFullAccess       bool                      `toml:"allow_full_access"`
	Aliases               map[string]AliasConfig    `toml:"aliases"`
	Providers             map[string]ProviderConfig `toml:"providers"`
}

// Default returns the zero-config defaults.
func Default() Config {
	return Config{
		DefaultEffort:         policy.EffortMedium,
		DefaultWaitSeconds:    25,
		DefaultTimeoutSeconds: 900,
		MaxDepth:              3,
		MaxInlineOutputBytes:  32768,
		RetentionDays:         30,
		Aliases:               map[string]AliasConfig{},
		Providers:             map[string]ProviderConfig{},
	}
}

// MaxSeconds caps durations built from user-supplied seconds so the
// conversion to time.Duration cannot overflow.
const MaxSeconds = 10 * 365 * 24 * 3600

// Seconds converts a seconds count to a Duration, capped at MaxSeconds.
func Seconds(n int) time.Duration {
	if n > MaxSeconds {
		n = MaxSeconds
	}
	return time.Duration(n) * time.Second
}

// RetentionTTL is retention_days as a Duration, capped so that very large
// values mean "keep for a very long time" rather than overflowing.
func (c Config) RetentionTTL() time.Duration {
	days := c.RetentionDays
	if days > MaxSeconds/(24*3600) {
		days = MaxSeconds / (24 * 3600)
	}
	return time.Duration(days) * 24 * time.Hour
}

// Load reads path onto the defaults. A missing file yields the defaults.
// The file is never written.
func Load(path string) (Config, error) {
	cfg := Default()
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Default(), nil
		}
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	if cfg.Aliases == nil {
		cfg.Aliases = map[string]AliasConfig{}
	}
	if cfg.Providers == nil {
		cfg.Providers = map[string]ProviderConfig{}
	}
	return cfg, nil
}

// Validate checks values and that referenced providers are registered. The
// error names the offending key.
func (c Config) Validate(providers []string) error {
	known := map[string]bool{}
	for _, p := range providers {
		known[p] = true
	}
	if !policy.ValidEffort(c.DefaultEffort) {
		return fmt.Errorf("config: default_effort %q must be one of %s", c.DefaultEffort, policy.EffortChoices())
	}
	for _, kv := range []struct {
		key string
		val int
	}{
		{"default_wait_seconds", c.DefaultWaitSeconds},
		{"default_timeout_seconds", c.DefaultTimeoutSeconds},
		{"max_depth", c.MaxDepth},
		{"max_inline_output_bytes", c.MaxInlineOutputBytes},
		{"retention_days", c.RetentionDays},
	} {
		if kv.val < 1 {
			return fmt.Errorf("config: %s must be at least 1, got %d", kv.key, kv.val)
		}
	}
	for _, name := range sortedKeys(c.Aliases) {
		a := c.Aliases[name]
		switch {
		case a.Provider == "":
			return fmt.Errorf("config: aliases.%s.provider is required", name)
		case a.Model == "":
			return fmt.Errorf("config: aliases.%s.model is required", name)
		case !known[a.Provider]:
			return fmt.Errorf("config: aliases.%s.provider %q is not a registered provider", name, a.Provider)
		case a.Effort != "" && !policy.ValidEffort(a.Effort):
			return fmt.Errorf("config: aliases.%s.effort %q must be one of %s", name, a.Effort, policy.EffortChoices())
		}
	}
	for _, name := range sortedKeys(c.Providers) {
		if !known[name] {
			return fmt.Errorf("config: providers.%s is not a registered provider", name)
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

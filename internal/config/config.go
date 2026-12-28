// Package config loads, defaults and validates the worker configuration.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Mode is the sync mode. Dry-run never writes to Open WebUI.
type Mode string

const (
	ModeDryRun Mode = "dry-run"
	ModeApply  Mode = "apply"
)

// Known adapters and catalog providers.
const (
	AdapterOpenRouter = "openrouter"
	AdapterDeepSeek   = "deepseek"
	AdapterOpenCode   = "opencode"
	AdapterZai        = "zai"

	CatalogOpenRouter = "openrouter"
	CatalogDeepSeek   = "deepseek"
	CatalogOpenCode   = "opencode"
	CatalogZai        = "zai"
	CatalogZaiCoding  = "zai-coding-plan"
)

// Duration wraps time.Duration so durations can be decoded from YAML strings.
type Duration struct {
	time.Duration
}

// UnmarshalYAML decodes a duration string such as "1h" or "24h".
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return fmt.Errorf("invalid duration: %w", err)
	}
	parsed, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = parsed
	return nil
}

// MarshalYAML encodes the duration as a Go duration string.
func (d Duration) MarshalYAML() (any, error) {
	return d.String(), nil
}

// Connection binds an Open WebUI connection prefix to an adapter and catalog provider.
type Connection struct {
	Prefix  string `yaml:"prefix"`
	Catalog string `yaml:"catalog"`
	Adapter string `yaml:"adapter"`
	// APIType is the serving protocol for the connection (default chat-completions).
	// DeepSeek connections with "responses" are rejected as unsupported.
	APIType string `yaml:"api_type"`
}

// Features toggles optional owned outputs.
type Features struct {
	ReasoningControls            bool `yaml:"reasoning_controls"`
	ContextDescriptionIfEmpty    bool `yaml:"context_description_if_empty"`
	ContextHelpOnManagedControls bool `yaml:"context_help_on_managed_controls"`
	RequireNativeContextDisplay  bool `yaml:"require_native_context_display"`
	ManageVision                 bool `yaml:"manage_vision"`
	ManageCompaction             bool `yaml:"manage_compaction"`
}

// Config is the worker configuration.
type Config struct {
	Instance             string                `yaml:"instance"`
	StateDir             string                `yaml:"state_dir"`
	PollInterval         Duration              `yaml:"poll_interval"`
	CatalogTTL           Duration              `yaml:"catalog_ttl"`
	MaxWritesPerRun      int                   `yaml:"max_writes_per_run"`
	ExtraListConnections []string              `yaml:"extra_list_connections"`
	Connections          map[string]Connection `yaml:"connections"`
	ApplyAllowlist       []string              `yaml:"apply_allowlist"`
	NewModelAccessGrants []map[string]any      `yaml:"new_model_access_grants"`
	Features             Features              `yaml:"features"`

	// Runtime settings populated from the environment.
	OWUIURL   string `yaml:"-"`
	Mode      Mode   `yaml:"-"`
	LogLevel  string `yaml:"-"`
	LogFormat string `yaml:"-"`
	// ReplyReserve and SafetyMargin are token budgets for opt-in compaction.
	ReplyReserve int `yaml:"reply_reserve"`
	SafetyMargin int `yaml:"safety_margin"`
	// CompactionGlobalCap caps the computed compaction threshold.
	CompactionGlobalCap int `yaml:"compaction_global_cap"`

	// Secret is the resolved Open WebUI API key. Never log it.
	Secret string `yaml:"-"`
}

// Defaults constants.
const (
	DefaultConfigPath      = "/etc/model-sync/config.yaml"
	DefaultStateDir        = "/data"
	DefaultPollInterval    = time.Hour
	DefaultCatalogTTL      = 24 * time.Hour
	DefaultMaxWritesPerRun = 25
	DefaultReplyReserve    = 32768
	DefaultSafetyMargin    = 8192
	DefaultCompactionCap   = 80000
	DefaultLogLevel        = "info"
	DefaultLogFormat       = "text"
)

// Default returns a Config with defaults applied.
func Default() Config {
	return Config{
		Instance:             "default",
		StateDir:             DefaultStateDir,
		PollInterval:         Duration{DefaultPollInterval},
		CatalogTTL:           Duration{DefaultCatalogTTL},
		MaxWritesPerRun:      DefaultMaxWritesPerRun,
		Connections:          map[string]Connection{},
		ApplyAllowlist:       []string{},
		NewModelAccessGrants: []map[string]any{},
		ReplyReserve:         DefaultReplyReserve,
		SafetyMargin:         DefaultSafetyMargin,
		CompactionGlobalCap:  DefaultCompactionCap,
		LogLevel:             DefaultLogLevel,
		LogFormat:            DefaultLogFormat,
	}
}

// Getenv reads an environment variable.
type Getenv func(string) (string, bool)

// OSEnv reads from the process environment.
func OSEnv(key string) (string, bool) {
	return os.LookupEnv(key)
}

// LoadFile reads and validates a configuration file, applying environment overrides.
func LoadFile(path string, env Getenv) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	return Load(data, env)
}

// Load parses YAML, applies defaults and environment overrides, and validates.
func Load(data []byte, env Getenv) (*Config, error) {
	if env == nil {
		env = OSEnv
	}
	cfg := Default()
	// Decode onto defaults so omitted fields keep their default values.
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if cfg.Connections == nil {
		cfg.Connections = map[string]Connection{}
	}

	if v, ok := env("OWUI_URL"); ok && strings.TrimSpace(v) != "" {
		cfg.OWUIURL = strings.TrimSpace(v)
	}
	mode := "dry-run"
	if v, ok := env("SYNC_MODE"); ok && strings.TrimSpace(v) != "" {
		mode = strings.ToLower(strings.TrimSpace(v))
	}
	cfg.Mode = Mode(mode)
	if v, ok := env("LOG_LEVEL"); ok && strings.TrimSpace(v) != "" {
		cfg.LogLevel = strings.ToLower(strings.TrimSpace(v))
	}
	if v, ok := env("LOG_FORMAT"); ok && strings.TrimSpace(v) != "" {
		cfg.LogFormat = strings.ToLower(strings.TrimSpace(v))
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	// Secret resolution: OWUI_KEY takes precedence over OWUI_KEY_FILE.
	if key, ok := env("OWUI_KEY"); ok && strings.TrimSpace(key) != "" {
		cfg.Secret = strings.TrimSpace(key)
	} else if file, ok := env("OWUI_KEY_FILE"); ok && strings.TrimSpace(file) != "" {
		secret, err := ReadSecretFile(strings.TrimSpace(file))
		if err != nil {
			return nil, err
		}
		cfg.Secret = secret
	}
	return &cfg, nil
}

// ReadSecretFile reads and trims a secret file, never including content in errors.
func ReadSecretFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read secret file %s: %w", path, err)
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return "", fmt.Errorf("secret file %s is empty", path)
	}
	return secret, nil
}

// Validate checks configuration invariants.
func (c *Config) Validate() error {
	var errs []string
	if strings.TrimSpace(c.Instance) == "" {
		errs = append(errs, "instance must not be empty")
	}
	if strings.TrimSpace(c.StateDir) == "" {
		errs = append(errs, "state_dir must not be empty")
	} else if fi, err := os.Stat(c.StateDir); err == nil && !fi.IsDir() {
		errs = append(errs, fmt.Sprintf("state_dir %s is not a directory", c.StateDir))
	}
	if c.PollInterval.Duration <= 0 {
		errs = append(errs, "poll_interval must be positive")
	}
	if c.CatalogTTL.Duration <= 0 {
		errs = append(errs, "catalog_ttl must be positive")
	}
	if c.MaxWritesPerRun <= 0 {
		errs = append(errs, "max_writes_per_run must be positive")
	}
	if c.Mode != ModeDryRun && c.Mode != ModeApply {
		errs = append(errs, fmt.Sprintf("unknown sync mode %q (expected dry-run or apply)", c.Mode))
	}
	if len(c.Connections) == 0 {
		errs = append(errs, "connections must not be empty")
	}
	prefixes := map[string]string{}
	for key, conn := range c.Connections {
		if strings.TrimSpace(key) == "" {
			errs = append(errs, "connection key must not be empty")
		}
		if strings.TrimSpace(conn.Prefix) == "" {
			errs = append(errs, fmt.Sprintf("connection %q has empty prefix", key))
		} else if strings.Contains(conn.Prefix, ".") {
			errs = append(errs, fmt.Sprintf("connection %q prefix %q must not contain a dot", key, conn.Prefix))
		} else if strings.ContainsAny(conn.Prefix, " \t\r\n") {
			errs = append(errs, fmt.Sprintf("connection %q prefix %q must not contain whitespace", key, conn.Prefix))
		} else if other, dup := prefixes[conn.Prefix]; dup {
			errs = append(errs, fmt.Sprintf("duplicate prefix %q on connections %q and %q", conn.Prefix, other, key))
		} else {
			prefixes[conn.Prefix] = key
		}
		if !IsKnownAdapter(conn.Adapter) {
			errs = append(errs, fmt.Sprintf("connection %q has unknown adapter %q", key, conn.Adapter))
		}
		if !IsKnownCatalog(conn.Catalog) {
			errs = append(errs, fmt.Sprintf("connection %q has unknown catalog %q", key, conn.Catalog))
		}
	}
	for _, extra := range c.ExtraListConnections {
		if _, ok := c.Connections[extra]; !ok {
			errs = append(errs, fmt.Sprintf("extra_list_connections references unknown connection %q", extra))
		}
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Sprintf("unsupported LOG_LEVEL %q (expected debug, info, warn or error)", c.LogLevel))
	}
	switch c.LogFormat {
	case "text", "json":
	default:
		errs = append(errs, fmt.Sprintf("unsupported LOG_FORMAT %q (expected text or json)", c.LogFormat))
	}
	if c.ReplyReserve < 0 || c.SafetyMargin < 0 {
		errs = append(errs, "reply_reserve and safety_margin must not be negative")
	}
	if c.CompactionGlobalCap <= 0 {
		errs = append(errs, "compaction_global_cap must be positive")
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid configuration: %s", strings.Join(errs, "; "))
	}
	return nil
}

// IsKnownAdapter reports whether the adapter name is supported.
func IsKnownAdapter(name string) bool {
	switch name {
	case AdapterOpenRouter, AdapterDeepSeek, AdapterOpenCode, AdapterZai:
		return true
	default:
		return false
	}
}

// IsKnownCatalog reports whether the models.dev provider key is supported.
func IsKnownCatalog(name string) bool {
	switch name {
	case CatalogOpenRouter, CatalogDeepSeek, CatalogOpenCode, CatalogZai, CatalogZaiCoding:
		return true
	default:
		return false
	}
}

// ErrNotConfigured is returned when an Open WebUI URL or secret is absent.
var ErrNotConfigured = errors.New("not configured")

// ValidateURL checks that raw is an absolute http(s) URL with a host.
func ValidateURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid OWUI_URL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid OWUI_URL %q: must be http(s) with a host", raw)
	}
	return nil
}

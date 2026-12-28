package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func envMap(m map[string]string) Getenv {
	return func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

const sampleYAML = `
instance: home
state_dir: /data
poll_interval: 1h
catalog_ttl: 24h
max_writes_per_run: 25
extra_list_connections: []
connections:
  or-prod: {prefix: or, catalog: openrouter, adapter: openrouter}
  zen-prod: {prefix: zen, catalog: opencode, adapter: opencode}
  ds-prod: {prefix: ds, catalog: deepseek, adapter: deepseek}
  zai-prod: {prefix: zai, catalog: zai, adapter: zai}
apply_allowlist: ["ds.deepseek-flash"]
features:
  reasoning_controls: true
  context_description_if_empty: true
  context_help_on_managed_controls: true
  require_native_context_display: false
  manage_vision: false
  manage_compaction: false
`

func TestLoadSample(t *testing.T) {
	cfg, err := Load([]byte(sampleYAML), envMap(map[string]string{"OWUI_KEY": "  secret  "}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Instance != "home" || cfg.StateDir != "/data" {
		t.Fatalf("unexpected instance/state: %+v", cfg)
	}
	if cfg.PollInterval.Duration != time.Hour || cfg.CatalogTTL.Duration != 24*time.Hour {
		t.Fatalf("unexpected durations: %v %v", cfg.PollInterval, cfg.CatalogTTL)
	}
	if cfg.MaxWritesPerRun != 25 {
		t.Fatalf("max writes = %d", cfg.MaxWritesPerRun)
	}
	if len(cfg.Connections) != 4 || cfg.Connections["or-prod"].Prefix != "or" {
		t.Fatalf("connections = %+v", cfg.Connections)
	}
	if cfg.Mode != ModeDryRun {
		t.Fatalf("mode = %q", cfg.Mode)
	}
	if cfg.Secret != "secret" {
		t.Fatalf("secret not trimmed")
	}
	if !cfg.Features.ReasoningControls || cfg.Features.ManageVision {
		t.Fatalf("features = %+v", cfg.Features)
	}
	if cfg.ReplyReserve != 32768 || cfg.SafetyMargin != 8192 || cfg.CompactionGlobalCap != 80000 {
		t.Fatalf("budget defaults = %d %d %d", cfg.ReplyReserve, cfg.SafetyMargin, cfg.CompactionGlobalCap)
	}
	if len(cfg.NewModelAccessGrants) != 0 {
		t.Fatalf("grants should default to empty")
	}
}

func TestDefaults(t *testing.T) {
	minimal := "connections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n"
	cfg, err := Load([]byte(minimal), envMap(map[string]string{"OWUI_KEY": "k"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.PollInterval.Duration != time.Hour || cfg.CatalogTTL.Duration != 24*time.Hour || cfg.MaxWritesPerRun != 25 {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
	if cfg.StateDir != "/data" {
		t.Fatalf("state dir default = %q", cfg.StateDir)
	}
}

func TestSecretPrecedence(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "key")
	if err := os.WriteFile(secretFile, []byte("  from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load([]byte(sampleYAML), envMap(map[string]string{"OWUI_KEY": "from-env", "OWUI_KEY_FILE": secretFile}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Secret != "from-env" {
		t.Fatalf("OWUI_KEY should win, got %q", cfg.Secret)
	}
	cfg, err = Load([]byte(sampleYAML), envMap(map[string]string{"OWUI_KEY_FILE": secretFile}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Secret != "from-file" {
		t.Fatalf("file secret = %q", cfg.Secret)
	}
}

func TestSecretFileErrors(t *testing.T) {
	dir := t.TempDir()
	_, err := Load([]byte(sampleYAML), envMap(map[string]string{"OWUI_KEY_FILE": filepath.Join(dir, "missing")}))
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("expected error naming path, got %v", err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load([]byte(sampleYAML), envMap(map[string]string{"OWUI_KEY_FILE": empty}))
	if err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("expected empty secret error, got %v", err)
	}
}

func TestEnvOverrides(t *testing.T) {
	cfg, err := Load([]byte(sampleYAML), envMap(map[string]string{
		"OWUI_URL": "http://owui:8080", "SYNC_MODE": "APPLY", "OWUI_KEY": "k",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OWUIURL != "http://owui:8080" || cfg.Mode != ModeApply {
		t.Fatalf("env overrides failed: %+v", cfg)
	}
	cfg, err = Load([]byte(sampleYAML), envMap(map[string]string{"SYNC_MODE": "dry-run", "OWUI_KEY": "k"}))
	if err != nil || cfg.Mode != ModeDryRun {
		t.Fatalf("explicit dry-run failed: %v %+v", err, cfg)
	}
}

func TestValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		env     map[string]string
		wantSub string
	}{
		{
			name:    "unknown adapter",
			yaml:    "connections:\n  a: {prefix: a, catalog: openrouter, adapter: bogus}\n",
			wantSub: "unknown adapter",
		},
		{
			name:    "unknown catalog",
			yaml:    "connections:\n  a: {prefix: a, catalog: bogus, adapter: openrouter}\n",
			wantSub: "unknown catalog",
		},
		{
			name:    "duplicate prefix",
			yaml:    "connections:\n  a: {prefix: p, catalog: openrouter, adapter: openrouter}\n  b: {prefix: p, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "duplicate prefix",
		},
		{
			name:    "missing prefix",
			yaml:    "connections:\n  a: {catalog: openrouter, adapter: openrouter}\n",
			wantSub: "empty prefix",
		},
		{
			name:    "prefix with dot",
			yaml:    "connections:\n  a: {prefix: a.b, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "must not contain a dot",
		},
		{
			name:    "empty connections",
			yaml:    "instance: home\n",
			wantSub: "connections must not be empty",
		},
		{
			name:    "invalid poll duration",
			yaml:    "poll_interval: notaduration\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "parse config",
		},
		{
			name:    "zero poll interval",
			yaml:    "poll_interval: 0s\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "poll_interval must be positive",
		},
		{
			name:    "zero catalog ttl",
			yaml:    "catalog_ttl: 0s\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "catalog_ttl must be positive",
		},
		{
			name:    "empty state dir",
			yaml:    "state_dir: \"\"\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "state_dir must not be empty",
		},
		{
			name:    "state dir is a file",
			yaml:    "state_dir: %STATE_FILE%\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "is not a directory",
		},
		{
			name:    "prefix with whitespace",
			yaml:    "connections:\n  a: {prefix: \"a b\", catalog: openrouter, adapter: openrouter}\n",
			wantSub: "whitespace",
		},
		{
			name:    "empty instance",
			yaml:    "instance: \"\"\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "instance must not be empty",
		},
		{
			name:    "zero writes",
			yaml:    "max_writes_per_run: 0\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "max_writes_per_run must be positive",
		},
		{
			name:    "unknown mode",
			yaml:    "connections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			env:     map[string]string{"SYNC_MODE": "sideways"},
			wantSub: "unknown sync mode",
		},
		{
			name:    "extra list unknown connection",
			yaml:    "extra_list_connections: [nope]\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "extra_list_connections",
		},
		{
			name:    "negative reply reserve",
			yaml:    "reply_reserve: -1\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "reply_reserve",
		},
		{
			name:    "zero compaction cap",
			yaml:    "compaction_global_cap: 0\nconnections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n",
			wantSub: "compaction_global_cap",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"OWUI_KEY": "k"}
			for k, v := range tc.env {
				env[k] = v
			}
			yamlText := tc.yaml
			if strings.Contains(yamlText, "%STATE_FILE%") {
				file := filepath.Join(t.TempDir(), "statefile")
				if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				yamlText = strings.ReplaceAll(yamlText, "%STATE_FILE%", file)
			}
			_, err := Load([]byte(yamlText), envMap(env))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestApplyModeWithAllowlistOrEmpty(t *testing.T) {
	cfg, err := Load([]byte(sampleYAML), envMap(map[string]string{"SYNC_MODE": "apply", "OWUI_KEY": "k"}))
	if err != nil {
		t.Fatalf("apply with allowlist failed: %v", err)
	}
	if cfg.Mode != ModeApply {
		t.Fatal("mode not apply")
	}
	yaml := strings.Replace(sampleYAML, "apply_allowlist: [\"ds.deepseek-flash\"]", "apply_allowlist: []", 1)
	cfg, err = Load([]byte(yaml), envMap(map[string]string{"SYNC_MODE": "apply", "OWUI_KEY": "k"}))
	if err != nil {
		t.Fatalf("apply with empty allowlist failed: %v", err)
	}
	if len(cfg.ApplyAllowlist) != 0 {
		t.Fatalf("allowlist = %+v", cfg.ApplyAllowlist)
	}
}

func TestLogLevelAndFormat(t *testing.T) {
	minimal := "connections:\n  a: {prefix: a, catalog: openrouter, adapter: openrouter}\n"
	cfg, err := Load([]byte(minimal), envMap(map[string]string{"OWUI_KEY": "k"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LogLevel != "info" || cfg.LogFormat != "text" {
		t.Fatalf("log defaults = %q %q", cfg.LogLevel, cfg.LogFormat)
	}
	cfg, err = Load([]byte(minimal), envMap(map[string]string{
		"OWUI_KEY": "k", "LOG_LEVEL": " DEBUG ", "LOG_FORMAT": "JSON",
	}))
	if err != nil {
		t.Fatalf("Load with overrides: %v", err)
	}
	if cfg.LogLevel != "debug" || cfg.LogFormat != "json" {
		t.Fatalf("log overrides = %q %q", cfg.LogLevel, cfg.LogFormat)
	}
	_, err = Load([]byte(minimal), envMap(map[string]string{"OWUI_KEY": "k", "LOG_LEVEL": "verbose"}))
	if err == nil || !strings.Contains(err.Error(), "LOG_LEVEL") {
		t.Fatalf("invalid LOG_LEVEL error = %v", err)
	}
	_, err = Load([]byte(minimal), envMap(map[string]string{"OWUI_KEY": "k", "LOG_FORMAT": "xml"}))
	if err == nil || !strings.Contains(err.Error(), "LOG_FORMAT") {
		t.Fatalf("invalid LOG_FORMAT error = %v", err)
	}
}

func TestZaiCodingPlanCatalog(t *testing.T) {
	y := "connections:\n  z: {prefix: z, catalog: zai-coding-plan, adapter: zai}\n"
	if _, err := Load([]byte(y), envMap(map[string]string{"OWUI_KEY": "k"})); err != nil {
		t.Fatalf("zai-coding-plan should be accepted: %v", err)
	}
}

func TestIsKnownHelpers(t *testing.T) {
	for _, a := range []string{"openrouter", "deepseek", "opencode", "zai"} {
		if !IsKnownAdapter(a) {
			t.Errorf("adapter %s should be known", a)
		}
	}
	if IsKnownAdapter("x") {
		t.Error("x should not be known adapter")
	}
	for _, c := range []string{"openrouter", "deepseek", "opencode", "zai", "zai-coding-plan"} {
		if !IsKnownCatalog(c) {
			t.Errorf("catalog %s should be known", c)
		}
	}
	if IsKnownCatalog("x") {
		t.Error("x should not be known catalog")
	}
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(sampleYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path, envMap(map[string]string{"OWUI_KEY": "k"}))
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if cfg.Instance != "home" {
		t.Fatalf("instance = %q", cfg.Instance)
	}
	if _, err := LoadFile(filepath.Join(dir, "nope.yaml"), envMap(nil)); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestLoadNilEnvUsesOS(t *testing.T) {
	t.Setenv("OWUI_KEY", "oskey")
	t.Setenv("OWUI_URL", "http://example:8080")
	cfg, err := Load([]byte(sampleYAML), nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Secret != "oskey" || cfg.OWUIURL != "http://example:8080" {
		t.Fatalf("OS env not used: %+v", cfg)
	}
}

func TestDurationMarshal(t *testing.T) {
	d := Duration{2 * time.Hour}
	v, err := d.MarshalYAML()
	if err != nil || v != "2h0m0s" {
		t.Fatalf("MarshalYAML = %v, %v", v, err)
	}
}

func TestReadmeConfigExamplesParse(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	blocks := strings.Split(string(data), "```yaml\n")
	parsed := 0
	for _, block := range blocks[1:] {
		body, _, ok := strings.Cut(block, "```")
		if !ok || !strings.Contains(body, "connections:") {
			continue
		}
		if _, err := Load([]byte(body), envMap(map[string]string{"OWUI_KEY": "k"})); err != nil {
			t.Errorf("README YAML block failed to load: %v\n%s", err, body)
		}
		parsed++
	}
	if parsed < 3 {
		t.Fatalf("parsed %d README config examples, want at least 3", parsed)
	}
}

func TestExampleConfigFile(t *testing.T) {
	path := filepath.Join("..", "..", "config.example.yaml")
	cfg, err := LoadFile(path, envMap(map[string]string{"OWUI_KEY": "k"}))
	if err != nil {
		t.Fatalf("config.example.yaml should parse: %v", err)
	}
	if cfg.Instance != "home" || len(cfg.Connections) != 4 {
		t.Fatalf("unexpected example config: %+v", cfg)
	}
	if _, ok := cfg.Connections["or-prod"]; !ok {
		t.Fatal("missing or-prod")
	}
}

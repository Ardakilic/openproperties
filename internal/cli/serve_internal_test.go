package cli

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ardakilic/openproperties/internal/config"
	"github.com/Ardakilic/openproperties/internal/owui"
	"github.com/Ardakilic/openproperties/internal/reconcile"
	"github.com/Ardakilic/openproperties/internal/store"
)

func TestEngineFromConfigErrors(t *testing.T) {
	base := config.Default()
	base.Instance = "home"
	base.StateDir = t.TempDir()
	base.Mode = config.ModeDryRun
	base.OWUIURL = "http://127.0.0.1:1"
	base.Secret = "k"

	// Invalid URL
	cfg := base
	cfg.OWUIURL = "not-a-url"
	if _, _, err := engineFromConfig(&cfg, newLogger(&bytes.Buffer{}, slog.LevelInfo, "text")); err == nil {
		t.Error("expected error for invalid URL")
	}
	// State dir is a file -> store open fails
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = base
	cfg.StateDir = file
	if _, _, err := engineFromConfig(&cfg, newLogger(&bytes.Buffer{}, slog.LevelInfo, "text")); err == nil {
		t.Error("expected error for invalid state dir")
	}
	// Success
	eng, st, err := engineFromConfig(&base, newLogger(&bytes.Buffer{}, slog.LevelInfo, "text"))
	if err != nil {
		t.Fatalf("engineFromConfig: %v", err)
	}
	defer func() { _ = st.Close() }()
	if eng.Client == nil || eng.Catalog == nil || eng.Store == nil {
		t.Error("engine not wired")
	}
}

func TestNewLoggerLevelsAndFormats(t *testing.T) {
	for in, want := range map[string]slog.Level{
		"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn,
		"error": slog.LevelError, "other": slog.LevelInfo,
	} {
		if got := parseLogLevel(in); got != want {
			t.Errorf("parseLogLevel(%q) = %v, want %v", in, got, want)
		}
	}
	for _, format := range []string{"text", "json", "other"} {
		var buf bytes.Buffer
		logger := newLogger(&buf, slog.LevelDebug, format)
		logger.Debug("hello", "k", "v")
		if !strings.Contains(buf.String(), "hello") || !strings.Contains(buf.String(), "v") {
			t.Errorf("%s logger output = %q", format, buf.String())
		}
		if (format == "json") != strings.HasPrefix(strings.TrimSpace(buf.String()), "{") {
			t.Errorf("%s logger wrong format: %q", format, buf.String())
		}
	}
}

func TestRunOncePermissionVia403(t *testing.T) {
	// Server returns 401 on /api/models -> permission path in runOnceImplementation
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	content := strings.ReplaceAll(testConfig, "%STATE%", dir)
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "k")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	_ = os.Unsetenv("SYNC_MODE")
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test")
	if code != ExitError {
		t.Fatalf("exit = %d", code)
	}
}

func TestRunOnceEngineFromConfigError(t *testing.T) {
	// Config validates but state dir points to a file -> engineFromConfig fails
	dir := t.TempDir()
	file := filepath.Join(dir, "notadir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	content := strings.ReplaceAll(testConfig, "%STATE%", file)
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWUI_URL", "http://127.0.0.1:1")
	t.Setenv("OWUI_KEY", "k")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	_ = os.Unsetenv("SYNC_MODE")
	var out, errBuf bytes.Buffer
	if code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test"); code != ExitUsage {
		t.Fatalf("run exit = %d, want %d (stderr=%s)", code, ExitUsage, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"serve", "--config", cfgPath}, &out, &errBuf, "test"); code != ExitUsage {
		t.Fatalf("serve exit = %d, want %d (stderr=%s)", code, ExitUsage, errBuf.String())
	}
}

func TestRunOnceWithConflictsStillExitsZero(t *testing.T) {
	// Fake server with a pre-existing control -> conflict; run should exit 0.
	fake, srv := newFakeServer(t, false)
	fake.setSaved("ds.deepseek-flash", map[string]any{
		"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "base_model_id": nil,
		"params": map[string]any{"model_controls": map[string]any{"catalogThinking": map[string]any{
			"label": "Mine", "display": "menu",
			"options": map[string]any{"x": map[string]any{"label": "X", "params": map[string]any{}}},
		}}},
		"meta":      map[string]any{"description": "Existing"},
		"is_active": true, "updated_at": 1000, "created_at": 1000,
	})
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(strings.ReplaceAll(testConfig, "%STATE%", dir)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "k")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	_ = os.Unsetenv("SYNC_MODE")
	var out, errBuf bytes.Buffer
	if code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test"); code != ExitOK {
		t.Fatalf("exit = %d, stderr=%s", code, errBuf.String())
	}
	if len(fake.posts()) != 0 {
		t.Errorf("pre-existing control must not be written: %v", fake.posts())
	}
}

func TestServeLoopCycleStatuses(t *testing.T) {
	// Exercise the serve cycle callback statuses directly by running serve
	// against a failing server for a short time and cancelling via SIGTERM.
	// We test statuses through scheduler with a controllable ctx instead.
	engCfg := config.Default()
	engCfg.Instance = "home"
	engCfg.StateDir = t.TempDir()
	engCfg.Mode = config.ModeApply
	engCfg.OWUIURL = "http://127.0.0.1:1"
	engCfg.Secret = "k"
	engCfg.Connections = map[string]config.Connection{
		"ds-prod": {Prefix: "ds", Catalog: config.CatalogDeepSeek, Adapter: config.AdapterDeepSeek},
	}
	engCfg.Features.ReasoningControls = true
	engCfg.Features.ContextDescriptionIfEmpty = true
	engCfg.Features.ContextHelpOnManagedControls = true
	engCfg.ApplyAllowlist = []string{"ds.deepseek-flash"}
	eng, st, err := engineFromConfig(&engCfg, newLogger(&bytes.Buffer{}, slog.LevelInfo, "text"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// Permission error
	permSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer permSrv.Close()
	eng.Client = mustClient(t, permSrv.URL)
	res := eng.Run(context.Background())
	if !res.ExitPermission || !res.ExitError {
		t.Errorf("expected permission exit, got %+v", res)
	}

	// Failed run status (upstream 500)
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	eng.Client = mustClient(t, failSrv.URL)
	res = eng.Run(context.Background())
	if !res.ExitError || res.ExitPermission {
		t.Errorf("expected non-permission failure, got %+v", res)
	}

	// Completed with issues (conflict) and completed
	fake, okSrv := newFakeServer(t, false)
	fake.setSaved("ds.deepseek-flash", map[string]any{
		"id": "ds.deepseek-flash", "base_model_id": nil, "name": "ds.deepseek-flash",
		"params": map[string]any{}, "meta": map[string]any{"description": "Existing"},
		"is_active": true, "updated_at": 1, "created_at": 1,
	})
	eng.Client = mustClient(t, okSrv.URL)
	// Reopen store so state from the earlier failing runs cannot interfere.
	_ = st.Close()
	st, err = store.Open(engCfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	eng.Store = st
	res = eng.Run(context.Background())
	if res.ExitError {
		t.Errorf("apply run should not exit error: %+v", res)
	}
	if res.Summary.Writes == 0 {
		t.Errorf("expected a write: %+v", res.Summary)
	}
	// Operator edits the written control -> conflict on next run.
	fake.mu.Lock()
	rec := fake.saved["ds.deepseek-flash"]
	params := rec["params"].(map[string]any)
	params["model_controls"].(map[string]any)["catalogThinking"].(map[string]any)["label"] = "Edited"
	fake.mu.Unlock()
	res = eng.Run(context.Background())
	if res.ExitError {
		t.Errorf("conflict run should not exit error: %+v", res)
	}
	if res.Summary.Conflicted == 0 {
		t.Errorf("expected conflict: %+v", res.Summary)
	}
}

func mustClient(t *testing.T, url string) reconcile.APIClient {
	t.Helper()
	client, err := owui.New(url, "k",
		owui.WithSleep(func(ctx context.Context, d time.Duration) error { return nil }),
		owui.WithMaxAttempts(1),
	)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestRunAndServeStoreOpenError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	readonly := filepath.Join(dir, "readonly")
	if err := os.Mkdir(readonly, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(readonly, 0o755) }()
	cfgPath := filepath.Join(dir, "config.yaml")
	content := strings.ReplaceAll(testConfig, "%STATE%", readonly)
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWUI_URL", "http://127.0.0.1:1")
	t.Setenv("OWUI_KEY", "k")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	_ = os.Unsetenv("SYNC_MODE")
	for _, cmd := range []string{"run", "serve"} {
		var out, errBuf bytes.Buffer
		code := Run([]string{cmd, "--config", cfgPath}, &out, &errBuf, "test")
		if code != ExitError {
			t.Errorf("%s exit = %d, want %d (stderr=%s)", cmd, code, ExitError, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "store") {
			t.Errorf("%s stderr = %q", cmd, errBuf.String())
		}
	}
}

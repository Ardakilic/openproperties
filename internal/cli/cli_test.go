package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestRunUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"no args", nil},
		{"unknown command", []string{"bogus"}},
		{"serve bad flag", []string{"serve", "--nope"}},
		{"serve extra arg", []string{"serve", "--config", "/nonexistent", "extra"}},
		{"run bad flag", []string{"run", "--nope"}},
		{"health bad flag", []string{"health", "--nope"}},
		{"health extra arg", []string{"health", "--state-dir", "/tmp", "extra"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := Run(tc.args, &out, &errBuf, "test")
			if code == ExitOK {
				t.Fatalf("expected non-zero exit, got %d", code)
			}
		})
	}
}

func TestRunHelpAndVersion(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := Run([]string{"help"}, &out, &errBuf, "1.2.3"); code != ExitOK {
		t.Fatalf("help exit = %d", code)
	}
	if !strings.Contains(out.String(), "Usage: model-sync") {
		t.Errorf("usage missing: %q", out.String())
	}
	out.Reset()
	if code := Run([]string{"version"}, &out, &errBuf, "1.2.3"); code != ExitOK {
		t.Fatalf("version exit = %d", code)
	}
	if strings.TrimSpace(out.String()) != "model-sync 1.2.3" {
		t.Errorf("version = %q", out.String())
	}
	out.Reset()
	if code := Run([]string{"--help"}, &out, &errBuf, "1.2.3"); code != ExitOK {
		t.Fatalf("--help exit = %d", code)
	}
}

const testConfig = `
instance: home
state_dir: %STATE%
poll_interval: 1h
catalog_ttl: 24h
max_writes_per_run: 25
connections:
  or-prod: {prefix: or, catalog: openrouter, adapter: openrouter}
  ds-prod: {prefix: ds, catalog: deepseek, adapter: deepseek}
apply_allowlist: ["ds.deepseek-flash"]
features:
  reasoning_controls: true
  context_description_if_empty: true
  context_help_on_managed_controls: true
`

func writeConfig(t *testing.T, stateDir string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := strings.ReplaceAll(testConfig, "%STATE%", stateDir)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type fakeServer struct {
	mu       sync.Mutex
	requests []string
	fail     bool
	saved    map[string]map[string]any
}

func newFakeServer(t *testing.T, fail bool) (*fakeServer, *httptest.Server) {
	t.Helper()
	f := &fakeServer{fail: fail, saved: map[string]map[string]any{}}
	mux := http.NewServeMux()
	record := func(r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
	}
	mux.HandleFunc("/api/models", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if f.fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		resp := map[string]any{"data": []any{
			map[string]any{
				"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "object": "model", "created": 1,
				"owned_by": "openai", "connection_type": "external", "provider": "", "urlIdx": 2,
				"context_window": 1048576, "max_output_tokens": 393216,
				"input_modalities": []any{"text"},
				"effort":           map[string]any{"supported_levels": []any{"low", "high", "max"}, "default_level": "high"},
			},
		}}
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/api/v1/models/all", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if f.fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		list := []map[string]any{}
		for _, m := range f.saved {
			list = append(list, m)
		}
		_ = json.NewEncoder(w).Encode(list)
	})
	mux.HandleFunc("/api/v1/models/model", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if f.fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		id := r.URL.Query().Get("id")
		m, ok := f.saved[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		cp := map[string]any{}
		for k, v := range m {
			cp[k] = v
		}
		cp["write_access"] = true
		_ = json.NewEncoder(w).Encode(cp)
	})
	mux.HandleFunc("/api/v1/models/model/update", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		id, _ := body["id"].(string)
		rec := map[string]any{
			"id": id, "name": body["name"], "base_model_id": body["base_model_id"],
			"params": body["params"], "meta": body["meta"], "is_active": body["is_active"],
			"updated_at": 2000, "created_at": 1000, "user_id": "admin-1", "access_grants": []any{},
		}
		f.mu.Lock()
		f.saved[id] = rec
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(rec)
	})
	mux.HandleFunc("/api/v1/models/create", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		id, _ := body["id"].(string)
		rec := map[string]any{
			"id": id, "name": body["name"], "base_model_id": nil,
			"params": body["params"], "meta": body["meta"], "is_active": true,
			"updated_at": 2000, "created_at": 1000, "user_id": "admin-1", "access_grants": []any{},
		}
		f.mu.Lock()
		f.saved[id] = rec
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(rec)
	})
	mux.HandleFunc("/api/v1/configs/models", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_ = json.NewEncoder(w).Encode(map[string]any{"DEFAULT_MODEL_PARAMS": nil})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeServer) setSaved(id string, rec map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved[id] = rec
}

func (f *fakeServer) posts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		if strings.HasPrefix(r, "POST ") {
			out = append(out, r)
		}
	}
	return out
}

func TestRunAndServeConfigErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		cfg  string
	}{
		{"missing config file", map[string]string{"OWUI_URL": "http://127.0.0.1:1", "OWUI_KEY": "k"}, ""},
		{"invalid config", map[string]string{"OWUI_URL": "http://127.0.0.1:1", "OWUI_KEY": "k"}, "connections:\n  a: {prefix: a, catalog: nope, adapter: nope}\n"},
		{"missing url", map[string]string{"OWUI_KEY": "k"}, testConfig},
		{"missing secret", map[string]string{"OWUI_URL": "http://127.0.0.1:1"}, testConfig},
		{"bad url", map[string]string{"OWUI_URL": "not-a-url", "OWUI_KEY": "k"}, testConfig},
		{"missing secret file", map[string]string{"OWUI_URL": "http://127.0.0.1:1", "OWUI_KEY_FILE": "/nonexistent/secret"}, testConfig},
		{"invalid log level", map[string]string{"OWUI_URL": "http://127.0.0.1:1", "OWUI_KEY": "k", "LOG_LEVEL": "verbose"}, testConfig},
		{"invalid log format", map[string]string{"OWUI_URL": "http://127.0.0.1:1", "OWUI_KEY": "k", "LOG_FORMAT": "xml"}, testConfig},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"OWUI_URL", "OWUI_KEY", "OWUI_KEY_FILE", "SYNC_MODE", "LOG_LEVEL", "LOG_FORMAT"} {
				t.Setenv(k, "")
				_ = os.Unsetenv(k)
			}
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.yaml")
			content := tc.cfg
			if content == "" {
				cfgPath = filepath.Join(dir, "missing.yaml")
			} else {
				content = strings.ReplaceAll(content, "%STATE%", dir)
				if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			for _, cmd := range []string{"run", "serve"} {
				var out, errBuf bytes.Buffer
				code := Run([]string{cmd, "--config", cfgPath}, &out, &errBuf, "test")
				if code != ExitUsage {
					t.Errorf("%s: exit code = %d, want %d (stderr: %s)", cmd, code, ExitUsage, errBuf.String())
				}
			}
		})
	}
}

func TestHealthMissingStaleFresh(t *testing.T) {
	dir := t.TempDir()
	var out, errBuf bytes.Buffer
	if code := Run([]string{"health", "--state-dir", dir}, &out, &errBuf, "test"); code == ExitOK {
		t.Fatal("missing heartbeat should fail")
	}
	if !strings.Contains(errBuf.String(), "no heartbeat") {
		t.Errorf("stderr = %q", errBuf.String())
	}

	// Fresh heartbeat
	hb := Heartbeat{UpdatedAt: time.Now().Unix(), PollIntervalSeconds: 3600, LastRunStatus: "completed"}
	if err := writeHeartbeatJSON(dir, hb); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"health", "--state-dir", dir}, &out, &errBuf, "test"); code != ExitOK {
		t.Fatalf("fresh heartbeat should be healthy, got %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "healthy") {
		t.Errorf("stdout = %q", out.String())
	}

	// Stale heartbeat
	stale := Heartbeat{UpdatedAt: time.Now().Add(-10 * time.Minute).Unix(), PollIntervalSeconds: 3600, LastRunStatus: "completed"}
	if err := writeHeartbeatJSON(dir, stale); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"health", "--state-dir", dir}, &out, &errBuf, "test"); code == ExitOK {
		t.Fatal("stale heartbeat should fail")
	}
	if !strings.Contains(errBuf.String(), "stale") {
		t.Errorf("stderr = %q", errBuf.String())
	}

	// Malformed heartbeat
	if err := os.WriteFile(HeartbeatPath(dir), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"health", "--state-dir", dir}, &out, &errBuf, "test"); code == ExitOK {
		t.Fatal("malformed heartbeat should fail")
	}
	if !strings.Contains(errBuf.String(), "malformed") {
		t.Errorf("stderr = %q", errBuf.String())
	}

	// Missing updated_at
	if err := writeHeartbeatJSON(dir, Heartbeat{}); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"health", "--state-dir", dir}, &out, &errBuf, "test"); code == ExitOK {
		t.Fatal("heartbeat without updated_at should fail")
	}
	// Future timestamp should be treated as fresh (clamped age 0)
	future := Heartbeat{UpdatedAt: time.Now().Add(time.Hour).Unix(), PollIntervalSeconds: 3600}
	if err := writeHeartbeatJSON(dir, future); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"health", "--state-dir", dir}, &out, &errBuf, "test"); code != ExitOK {
		t.Fatal("future heartbeat should be treated as fresh")
	}
}

func writeHeartbeatJSON(dir string, hb Heartbeat) error {
	data, err := json.Marshal(hb)
	if err != nil {
		return err
	}
	return os.WriteFile(HeartbeatPath(dir), data, 0o644)
}

func TestRunDryRunExitZeroNoPosts(t *testing.T) {
	fake, srv := newFakeServer(t, false)
	fake.setSaved("ds.deepseek-flash", map[string]any{
		"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "base_model_id": nil,
		"params": map[string]any{"temperature": 0.5}, "meta": map[string]any{"description": ""},
		"is_active": true, "updated_at": 1000, "created_at": 1000,
	})
	stateDir := t.TempDir()
	cfgPath := writeConfig(t, stateDir)
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "secret-key")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	_ = os.Unsetenv("SYNC_MODE")
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test")
	if code != ExitOK {
		t.Fatalf("run exit = %d, stderr=%s, stdout=%s", code, errBuf.String(), out.String())
	}
	if len(fake.posts()) != 0 {
		t.Errorf("dry run must not POST: %v", fake.posts())
	}
	if strings.Contains(out.String()+errBuf.String(), "secret-key") {
		t.Error("secret leaked in output")
	}
	if !strings.Contains(out.String(), "dry_run=true") {
		t.Errorf("expected dry-run summary in output: %s", out.String())
	}
	// State DB created.
	if _, err := os.Stat(filepath.Join(stateDir, "sync.sqlite3")); err != nil {
		t.Errorf("sqlite file missing: %v", err)
	}
}

func TestRunApplyExitZeroWrites(t *testing.T) {
	fake, srv := newFakeServer(t, false)
	fake.setSaved("ds.deepseek-flash", map[string]any{
		"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "base_model_id": nil,
		"params": map[string]any{"temperature": 0.5}, "meta": map[string]any{"description": "Existing"},
		"is_active": true, "updated_at": 1000, "created_at": 1000,
	})
	stateDir := t.TempDir()
	cfgPath := writeConfig(t, stateDir)
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "secret-key")
	t.Setenv("SYNC_MODE", "apply")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test")
	if code != ExitOK {
		t.Fatalf("apply run exit = %d, stderr=%s", code, errBuf.String())
	}
	if len(fake.posts()) != 1 || fake.posts()[0] != "POST /api/v1/models/model/update" {
		t.Errorf("posts = %v", fake.posts())
	}
	if strings.Contains(out.String()+errBuf.String(), "secret-key") {
		t.Error("secret leaked")
	}
}

func TestRunApplyEmptyAllowlist(t *testing.T) {
	fake, srv := newFakeServer(t, false)
	fake.setSaved("ds.deepseek-flash", map[string]any{
		"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "base_model_id": nil,
		"params": map[string]any{"temperature": 0.5}, "meta": map[string]any{"description": "Existing"},
		"is_active": true, "updated_at": 1000, "created_at": 1000,
	})
	stateDir := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	content := strings.ReplaceAll(testConfig, "%STATE%", stateDir)
	content = strings.Replace(content, `apply_allowlist: ["ds.deepseek-flash"]`, "apply_allowlist: []", 1)
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "secret-key")
	t.Setenv("SYNC_MODE", "apply")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	_ = os.Unsetenv("LOG_LEVEL")
	_ = os.Unsetenv("LOG_FORMAT")
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test")
	if code != ExitOK {
		t.Fatalf("apply with empty allowlist exit = %d, stderr=%s", code, errBuf.String())
	}
	if len(fake.posts()) != 1 || fake.posts()[0] != "POST /api/v1/models/model/update" {
		t.Errorf("posts = %v", fake.posts())
	}
}

func TestRunLoggingDefaultTextAndJSON(t *testing.T) {
	fake, srv := newFakeServer(t, false)
	fake.setSaved("ds.deepseek-flash", map[string]any{
		"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "base_model_id": nil,
		"params": map[string]any{}, "meta": map[string]any{"description": ""},
		"is_active": true, "updated_at": 1000, "created_at": 1000,
	})
	stateDir := t.TempDir()
	cfgPath := writeConfig(t, stateDir)
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "k")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	_ = os.Unsetenv("SYNC_MODE")
	_ = os.Unsetenv("LOG_LEVEL")
	_ = os.Unsetenv("LOG_FORMAT")

	var out, errBuf bytes.Buffer
	if code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test"); code != ExitOK {
		t.Fatalf("default run exit = %d, stderr=%s", code, errBuf.String())
	}
	textOut := out.String()
	if !strings.Contains(textOut, "level=INFO") || !strings.Contains(textOut, `msg="model-sync run"`) {
		t.Errorf("default output not info text: %s", textOut)
	}
	if strings.Contains(textOut, "level=DEBUG") {
		t.Errorf("default output must not include debug: %s", textOut)
	}

	t.Setenv("LOG_FORMAT", "json")
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test"); code != ExitOK {
		t.Fatalf("json run exit = %d, stderr=%s", code, errBuf.String())
	}
	sawRun := false
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("invalid JSON log line %q: %v", line, err)
		}
		if _, ok := rec["time"]; !ok {
			t.Errorf("JSON log missing time: %s", line)
		}
		if _, ok := rec["level"]; !ok {
			t.Errorf("JSON log missing level: %s", line)
		}
		if _, ok := rec["msg"]; !ok {
			t.Errorf("JSON log missing msg: %s", line)
		}
		if rec["msg"] == "model-sync run" {
			sawRun = true
			if rec["mode"] != "dry-run" || rec["instance"] != "home" {
				t.Errorf("JSON attrs wrong: %s", line)
			}
		}
	}
	if !sawRun {
		t.Errorf("missing model-sync run record: %s", out.String())
	}
}

func TestRunLoggingDebugUnresolvedReasoning(t *testing.T) {
	// Z.ai rows carry no reasoning metadata; with reasoning controls disabled
	// no catalog download is needed, so the debug record stays offline.
	mux := http.NewServeMux()
	mux.HandleFunc("/api/models", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
			map[string]any{
				"id": "zai.glm-5.3", "name": "zai.glm-5.3", "object": "model",
				"connection_type": "external", "urlIdx": 0,
				"context_window": 128000, "max_output_tokens": 8192,
				"input_modalities": []any{"text"},
			},
		}})
	})
	mux.HandleFunc("/api/v1/models/all", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{})
	})
	mux.HandleFunc("/api/v1/configs/models", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"DEFAULT_MODEL_PARAMS": nil})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	content := "instance: home\nstate_dir: " + dir + "\nconnections:\n  zai-prod: {prefix: zai, catalog: zai, adapter: zai}\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "k")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	_ = os.Unsetenv("SYNC_MODE")

	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("LOG_FORMAT", "json")
	var out, errBuf bytes.Buffer
	if code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test"); code != ExitOK {
		t.Fatalf("debug run exit = %d, stderr=%s", code, errBuf.String())
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("invalid JSON log line %q: %v", line, err)
		}
		if rec["msg"] == "unresolved reasoning metadata" {
			if rec["level"] != "DEBUG" || rec["model"] != "zai.glm-5.3" {
				t.Errorf("debug record wrong: %s", line)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("expected unresolved reasoning metadata debug record: %s", out.String())
	}

	t.Setenv("LOG_LEVEL", "info")
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test"); code != ExitOK {
		t.Fatalf("info run exit = %d, stderr=%s", code, errBuf.String())
	}
	if strings.Contains(out.String(), "unresolved reasoning metadata") {
		t.Errorf("info level must suppress debug record: %s", out.String())
	}
}

func TestRunInvalidLogEnvFailsBeforeHTTP(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"LOG_LEVEL", "LOG_LEVEL"}, {"LOG_FORMAT", "LOG_FORMAT"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			var hits int
			var mu sync.Mutex
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				hits++
				mu.Unlock()
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer srv.Close()
			cfgPath := writeConfig(t, t.TempDir())
			t.Setenv("OWUI_URL", srv.URL)
			t.Setenv("OWUI_KEY", "k")
			_ = os.Unsetenv("OWUI_KEY_FILE")
			_ = os.Unsetenv("SYNC_MODE")
			_ = os.Unsetenv("LOG_LEVEL")
			_ = os.Unsetenv("LOG_FORMAT")
			bad := "verbose"
			if tc.env == "LOG_FORMAT" {
				bad = "xml"
			}
			t.Setenv(tc.env, bad)
			var out, errBuf bytes.Buffer
			code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test")
			if code != ExitUsage {
				t.Fatalf("exit = %d, want %d (stderr=%s)", code, ExitUsage, errBuf.String())
			}
			if !strings.Contains(errBuf.String(), tc.want) {
				t.Errorf("stderr = %q, want %s", errBuf.String(), tc.want)
			}
			mu.Lock()
			defer mu.Unlock()
			if hits != 0 {
				t.Errorf("HTTP called %d times before validation failure", hits)
			}
		})
	}
}

func TestRunUpstreamFailureExitOne(t *testing.T) {
	_, srv := newFakeServer(t, true)
	stateDir := t.TempDir()
	cfgPath := writeConfig(t, stateDir)
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "secret-key")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	_ = os.Unsetenv("SYNC_MODE")
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test")
	if code != ExitError {
		t.Fatalf("exit = %d, want %d", code, ExitError)
	}
	if !strings.Contains(errBuf.String(), "discovery failed") {
		t.Errorf("stderr = %q", errBuf.String())
	}
}

func TestRunApplyPermissionExitOne(t *testing.T) {
	_, srv := newFakeServer(t, false)
	stateDir := t.TempDir()
	cfgPath := writeConfig(t, stateDir)
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "secret-key")
	t.Setenv("SYNC_MODE", "apply")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	// Point at a server returning 401 on all endpoints.
	unauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer unauth.Close()
	t.Setenv("OWUI_URL", unauth.URL)
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test")
	if code != ExitError {
		t.Fatalf("exit = %d, want %d", code, ExitError)
	}
	if !strings.Contains(errBuf.String(), "HTTP 401") {
		t.Errorf("stderr = %q", errBuf.String())
	}
	_ = srv
}

func TestRunSecretFromFile(t *testing.T) {
	fake, srv := newFakeServer(t, false)
	fake.setSaved("ds.deepseek-flash", map[string]any{
		"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "base_model_id": nil,
		"params": map[string]any{}, "meta": map[string]any{"description": "Existing"},
		"is_active": true, "updated_at": 1000, "created_at": 1000,
	})
	stateDir := t.TempDir()
	cfgPath := writeConfig(t, stateDir)
	secretPath := filepath.Join(t.TempDir(), "owui_key")
	if err := os.WriteFile(secretPath, []byte("  file-secret  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWUI_URL", srv.URL)
	_ = os.Unsetenv("OWUI_KEY")
	t.Setenv("OWUI_KEY_FILE", secretPath)
	_ = os.Unsetenv("SYNC_MODE")
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test")
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr=%s", code, errBuf.String())
	}
	if strings.Contains(out.String()+errBuf.String(), "file-secret") {
		t.Error("secret leaked")
	}
}

func TestRunMissingConfigFlagUsesDefault(t *testing.T) {
	var out, errBuf bytes.Buffer
	// Default config path likely does not exist in test env -> exit 2.
	if _, err := os.Stat("/etc/model-sync/config.yaml"); err == nil {
		t.Skip("/etc/model-sync/config.yaml exists on this machine")
	}
	code := Run([]string{"run"}, &out, &errBuf, "test")
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d", code, ExitUsage)
	}
}

func TestLoadConfigRejectsExtraArgs(t *testing.T) {
	for _, arg := range []string{"serve", "run"} {
		cfgPath := writeConfig(t, t.TempDir())
		t.Setenv("OWUI_URL", "http://127.0.0.1:1")
		t.Setenv("OWUI_KEY", "k")
		var out, errBuf bytes.Buffer
		code := Run([]string{arg, "--config", cfgPath, "unexpected"}, &out, &errBuf, "test")
		if code != ExitUsage {
			t.Errorf("%s with extra arg: exit = %d", arg, code)
		}
	}
}

// TestServeSIGTERM runs the CLI in a subprocess and sends SIGTERM, expecting
// a clean exit code 0.
func TestServeSIGTERM(t *testing.T) {
	if os.Getenv("MODEL_SYNC_HELPER") == "1" {
		var args []string
		if err := json.Unmarshal([]byte(os.Getenv("MODEL_SYNC_ARGS")), &args); err != nil {
			fmt.Fprintln(os.Stderr, "bad helper args:", err)
			os.Exit(2)
		}
		code := Run(args, os.Stdout, os.Stderr, "test")
		os.Exit(code)
	}
	if testing.Short() {
		t.Skip("subprocess test skipped in -short")
	}
	fake, srv := newFakeServer(t, false)
	fake.setSaved("ds.deepseek-flash", map[string]any{
		"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "base_model_id": nil,
		"params": map[string]any{}, "meta": map[string]any{"description": "Existing"},
		"is_active": true, "updated_at": 1000, "created_at": 1000,
	})
	stateDir := t.TempDir()
	cfgPath := writeConfig(t, stateDir)
	argsJSON, _ := json.Marshal([]string{"serve", "--config", cfgPath})
	cmd := exec.Command(os.Args[0], "-test.run=^TestServeSIGTERM$")
	cmd.Env = append(os.Environ(),
		"MODEL_SYNC_HELPER=1",
		"MODEL_SYNC_ARGS="+string(argsJSON),
		"OWUI_URL="+srv.URL,
		"OWUI_KEY=secret-key",
		"SYNC_MODE=dry-run",
	)
	cmd.Env = removeEnv(cmd.Env, "OWUI_KEY_FILE")
	out := &syncBuffer{}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	// Wait for the heartbeat to appear (scheduler started).
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(stateDir, "heartbeat.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			killProcess(cmd)
			t.Fatalf("heartbeat not written; output: %s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Wait until a cycle completed (last_run_status not starting/running).
	for {
		if hb, err := os.ReadFile(filepath.Join(stateDir, "heartbeat.json")); err == nil && !strings.Contains(string(hb), `"starting"`) && !strings.Contains(string(hb), `"running"`) {
			break
		}
		if time.Now().After(deadline) {
			killProcess(cmd)
			t.Fatalf("cycle did not complete; output: %s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve should exit 0 on SIGTERM, got %v; output: %s", err, out.String())
		}
	case <-time.After(10 * time.Second):
		killProcess(cmd)
		t.Fatalf("serve did not exit promptly after SIGTERM; output: %s", out.String())
	}
	if len(fake.posts()) != 0 {
		t.Errorf("dry-run serve must not POST: %v", fake.posts())
	}
	if strings.Contains(out.String(), "secret-key") {
		t.Error("secret leaked in output")
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func removeEnv(env []string, key string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		if !strings.HasPrefix(e, key+"=") {
			out = append(out, e)
		}
	}
	return out
}

var _ = fmt.Sprint
var _ = io.Discard

func killProcess(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func TestServeSIGTERMWithConflictAndErrorStatuses(t *testing.T) {
	if os.Getenv("MODEL_SYNC_HELPER") == "1" {
		var args []string
		if err := json.Unmarshal([]byte(os.Getenv("MODEL_SYNC_ARGS")), &args); err != nil {
			fmt.Fprintln(os.Stderr, "bad helper args:", err)
			os.Exit(2)
		}
		code := Run(args, os.Stdout, os.Stderr, "test")
		os.Exit(code)
	}
	for _, tc := range []struct {
		name string
		fail bool
	}{
		{"conflict-status", false},
		{"error-status", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, srv := newFakeServer(t, tc.fail)
			fake.setSaved("ds.deepseek-flash", map[string]any{
				"id": "ds.deepseek-flash", "base_model_id": nil, "name": "ds.deepseek-flash",
				"params": map[string]any{"model_controls": map[string]any{"catalogThinking": map[string]any{
					"label": "Mine", "display": "menu",
					"options": map[string]any{"x": map[string]any{"label": "X", "params": map[string]any{}}},
				}}},
				"meta": map[string]any{"description": "Existing"}, "is_active": true, "updated_at": 1, "created_at": 1,
			})
			stateDir := t.TempDir()
			cfgPath := writeConfig(t, stateDir)
			argsJSON, _ := json.Marshal([]string{"serve", "--config", cfgPath})
			cmd := exec.Command(os.Args[0], "-test.run=^TestServeSIGTERMWithConflictAndErrorStatuses$")
			cmd.Env = append(os.Environ(),
				"MODEL_SYNC_HELPER=1",
				"MODEL_SYNC_ARGS="+string(argsJSON),
				"OWUI_URL="+srv.URL,
				"OWUI_KEY=secret-key",
				"SYNC_MODE=apply",
			)
			cmd.Env = removeEnv(cmd.Env, "OWUI_KEY_FILE")
			out := &syncBuffer{}
			cmd.Stdout = out
			cmd.Stderr = out
			if err := cmd.Start(); err != nil {
				t.Fatalf("start: %v", err)
			}
			deadline := time.Now().Add(10 * time.Second)
			hbPath := filepath.Join(stateDir, "heartbeat.json")
			for {
				if b, err := os.ReadFile(hbPath); err == nil && !strings.Contains(string(b), `"starting"`) && !strings.Contains(string(b), `"running"`) {
					break
				}
				if time.Now().After(deadline) {
					killProcess(cmd)
					t.Fatalf("no completed cycle; output: %s", out.String())
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("serve should exit 0 on SIGTERM, got %v; output: %s", err, out.String())
				}
			case <-time.After(10 * time.Second):
				killProcess(cmd)
				t.Fatalf("serve did not exit after SIGTERM; output: %s", out.String())
			}
			if tc.fail && !strings.Contains(out.String(), "discovery failed") {
				t.Errorf("expected discovery failure log, output: %s", out.String())
			}
			if !tc.fail && strings.Contains(out.String(), "discovery failed") {
				t.Errorf("unexpected discovery failure log: %s", out.String())
			}
		})
	}
}

func TestRunOncePermissionDeniedFromUpdatedRecord(t *testing.T) {
	// Saved record exists and is writable, but pre-write re-read says no write access.
	_, srcSrv := newFakeServer(t, false)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
				"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "owned_by": "openai", "urlIdx": 2,
				"context_window": 1048576, "max_output_tokens": 393216,
				"effort": map[string]any{"supported_levels": []any{"low", "high", "max"}},
			}}})
		case "/api/v1/models/all":
			_ = json.NewEncoder(w).Encode([]any{map[string]any{
				"id": "ds.deepseek-flash", "base_model_id": nil, "name": "ds.deepseek-flash",
				"params": map[string]any{}, "meta": map[string]any{"description": "Existing"},
				"is_active": true, "updated_at": 1, "created_at": 1,
			}})
		case "/api/v1/models/model":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "ds.deepseek-flash", "base_model_id": nil, "name": "ds.deepseek-flash",
				"params": map[string]any{}, "meta": map[string]any{"description": "Existing"},
				"is_active": true, "updated_at": 1, "created_at": 1, "write_access": false,
			})
		case "/api/v1/configs/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"DEFAULT_MODEL_PARAMS": nil})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	cfgPath := writeConfig(t, dir)
	t.Setenv("OWUI_URL", srv.URL)
	t.Setenv("OWUI_KEY", "k")
	_ = os.Unsetenv("OWUI_KEY_FILE")
	t.Setenv("SYNC_MODE", "apply")
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--config", cfgPath}, &out, &errBuf, "test")
	if code != ExitOK {
		t.Fatalf("run exit = %d, stderr=%s", code, errBuf.String())
	}
	_ = srcSrv
}

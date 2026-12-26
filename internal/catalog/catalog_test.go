package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const sampleCatalog = `{
  "zai": {"models": {
    "glm-5.3": {"limit": {"context": 1000000, "output": 131072}, "modalities": {"input": ["text"], "output": ["text"]}, "reasoning": true, "reasoning_options": [{"type": "effort", "values": ["low", "high", "max"]}]},
    "glm-5.2": {"limit": {"context": 1000000, "output": 131072}, "reasoning": true, "reasoning_options": [{"type": "toggle"}, {"type": "effort", "values": ["high", "max"]}]}
  }},
  "zai-coding-plan": {"models": {
    "glm-5.3": {"limit": {"context": 999, "output": 111}}
  }},
  "openrouter": {"models": {
    "z-ai/glm-5.3": {"limit": {"context": 1048576, "output": 131072}, "modalities": {"input": ["text"], "output": ["text"]}}
  }}
}`

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(srv.Close)
	return srv
}

func TestZeroCallsWhenNotNeeded(t *testing.T) {
	var calls atomic.Int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(sampleCatalog))
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, err := New(Options{StateDir: dir, URL: srv.URL, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	c.BeginCycle()
	if err := c.Ensure(context.Background(), false); err != nil {
		t.Fatalf("Ensure(false): %v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("expected zero HTTP calls, got %d", calls.Load())
	}
}

func TestMultipleModelsNeedOneSharedCall(t *testing.T) {
	var calls atomic.Int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Sat, 26 Dec 2026 10:00:00 GMT")
		_, _ = w.Write([]byte(sampleCatalog))
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, err := New(Options{StateDir: dir, URL: srv.URL, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	c.BeginCycle()
	for i := 0; i < 10; i++ {
		if err := c.Ensure(context.Background(), true); err != nil {
			t.Fatalf("Ensure %d: %v", i, err)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("expected one shared call, got %d", calls.Load())
	}
	if !c.Loaded() {
		t.Error("catalog should be loaded")
	}
	if c.Meta().ETag != `"v1"` || c.Meta().LastModified != "Sat, 26 Dec 2026 10:00:00 GMT" {
		t.Errorf("meta = %+v", c.Meta())
	}
	// Files should exist and be valid.
	if _, err := os.Stat(c.CatalogPath()); err != nil {
		t.Errorf("catalog file missing: %v", err)
	}
	if _, err := os.Stat(c.MetaPath()); err != nil {
		t.Errorf("meta file missing: %v", err)
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("leftover temp file: %s", e.Name())
		}
	}
	// Lookup exact provider and model.
	m, ok := c.Lookup("zai", "glm-5.3")
	if !ok || m.Limit == nil || m.Limit.Context != 1000000 {
		t.Errorf("lookup zai/glm-5.3 = %+v %v", m, ok)
	}
	m, ok = c.Lookup("zai-coding-plan", "glm-5.3")
	if !ok || m.Limit.Context != 999 {
		t.Errorf("lookup zai-coding-plan/glm-5.3 = %+v %v", m, ok)
	}
	if _, ok := c.Lookup("zai", "glm-5.4"); ok {
		t.Error("missing model should not resolve")
	}
	if !c.HasProvider("openrouter") || c.HasProvider("nope") {
		t.Error("HasProvider wrong")
	}
	keys := c.ProviderKeys()
	if strings.Join(keys, ",") != "openrouter,zai,zai-coding-plan" {
		t.Errorf("ProviderKeys = %v", keys)
	}
}

func TestCacheFreshNoNetwork(t *testing.T) {
	var calls atomic.Int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(sampleCatalog))
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, _ := New(Options{StateDir: dir, URL: srv.URL, TTL: 24 * time.Hour, Now: clk.Now})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	// 23h later: fresh, no call.
	clk.Advance(23 * time.Hour)
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Errorf("fresh cache should not refetch, calls=%d", calls.Load())
	}
	// Reopen from disk with same clock: still fresh, no call.
	c2, err := New(Options{StateDir: dir, URL: srv.URL, TTL: 24 * time.Hour, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	c2.BeginCycle()
	if err := c2.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Errorf("reloaded fresh cache should not refetch, calls=%d", calls.Load())
	}
	if !c2.Loaded() {
		t.Error("reloaded catalog should be loaded")
	}
}

func TestConditionalGet304(t *testing.T) {
	var calls atomic.Int32
	var gotIfNoneMatch, gotIfModifiedSince string
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Last-Modified", "Sat, 26 Dec 2026 10:00:00 GMT")
			_, _ = w.Write([]byte(sampleCatalog))
			return
		}
		gotIfNoneMatch = r.Header.Get("If-None-Match")
		gotIfModifiedSince = r.Header.Get("If-Modified-Since")
		w.WriteHeader(http.StatusNotModified)
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, _ := New(Options{StateDir: dir, URL: srv.URL, TTL: 24 * time.Hour, Now: clk.Now})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	clk.Advance(25 * time.Hour)
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatalf("304 should succeed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d", calls.Load())
	}
	if gotIfNoneMatch != `"v1"` {
		t.Errorf("If-None-Match = %q", gotIfNoneMatch)
	}
	if gotIfModifiedSince != "Sat, 26 Dec 2026 10:00:00 GMT" {
		t.Errorf("If-Modified-Since = %q", gotIfModifiedSince)
	}
	if c.Meta().FetchedAt != clk.Now().Unix() {
		t.Errorf("fetched_at not refreshed: %+v", c.Meta())
	}
	if c.Stale() {
		t.Error("304 should not mark stale")
	}
	if _, ok := c.Lookup("zai", "glm-5.3"); !ok {
		t.Error("catalog lost after 304")
	}
}

func Test304WithoutCacheFails(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	})
	dir := t.TempDir()
	c, _ := New(Options{StateDir: dir, URL: srv.URL})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err == nil {
		t.Error("304 without cached catalog must fail")
	}
}

func TestInvalidJSONEmptyAnd500RetainOld(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"invalid json", 200, `{"zai": {"models": `},
		{"empty body", 200, ``},
		{"empty object", 200, `{}`},
		{"provider not object", 200, `{"zai": "no"}`},
		{"provider null", 200, `{"zai": null}`},
		{"provider missing models", 200, `{"zai": {"name": "x"}}`},
		{"models null", 200, `{"zai": {"models": null}}`},
		{"model malformed", 200, `{"zai": {"models": {"m": "x"}}}`},
		{"http 500", 500, `boom`},
		{"http 404", 404, `nope`},
		{"json array", 200, `[]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mode atomic.Int32
			srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if mode.Load() == 0 {
					_, _ = w.Write([]byte(sampleCatalog))
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			dir := t.TempDir()
			clk := &testClock{now: time.Unix(1_800_000_000, 0)}
			c, _ := New(Options{StateDir: dir, URL: srv.URL, TTL: 24 * time.Hour, Now: clk.Now})
			c.BeginCycle()
			if err := c.Ensure(context.Background(), true); err != nil {
				t.Fatalf("initial fetch: %v", err)
			}
			// Corrupt the server response; expire cache.
			mode.Store(1)
			clk.Advance(25 * time.Hour)
			c.BeginCycle()
			err := c.Ensure(context.Background(), true)
			if err == nil {
				t.Fatal("expected error")
			}
			if !c.Stale() {
				t.Error("catalog should be flagged stale")
			}
			m, ok := c.Lookup("zai", "glm-5.3")
			if !ok || m.Limit.Context != 1000000 {
				t.Errorf("previous catalog should be retained: %+v %v", m, ok)
			}
			// No extra call within the same cycle.
			if err2 := c.Ensure(context.Background(), true); err2 != err {
				t.Errorf("second Ensure in same cycle should return same error")
			}
			// Disk catalog should still be the valid previous version.
			data, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
			if err != nil || !strings.Contains(string(data), "glm-5.3") {
				t.Errorf("disk catalog damaged: %v", err)
			}
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".tmp-") {
					t.Errorf("leftover temp file: %s", e.Name())
				}
			}
		})
	}
}

func TestFetchTimeoutRetainsCache(t *testing.T) {
	var slow atomic.Bool
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if slow.Load() {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(sampleCatalog))
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, _ := New(Options{StateDir: dir, URL: srv.URL, TTL: 24 * time.Hour, Now: clk.Now})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	slow.Store(true)
	clk.Advance(25 * time.Hour)
	c.BeginCycle()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := c.Ensure(ctx, true); err == nil {
		t.Fatal("expected timeout error")
	}
	if !c.Stale() {
		t.Error("should be stale after timeout")
	}
	if _, ok := c.Lookup("zai", "glm-5.3"); !ok {
		t.Error("old catalog lost after timeout")
	}
}

func TestCacheExpiryAfter24h(t *testing.T) {
	var calls atomic.Int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(sampleCatalog))
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, _ := New(Options{StateDir: dir, URL: srv.URL, TTL: 24 * time.Hour, Now: clk.Now})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	clk.Advance(24 * time.Hour)
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Errorf("cache should expire after 24h, calls=%d", calls.Load())
	}
}

func TestProviderKeyIsolation(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sampleCatalog))
	})
	dir := t.TempDir()
	c, _ := New(Options{StateDir: dir, URL: srv.URL})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	zai, ok := c.Lookup("zai", "glm-5.3")
	if !ok || zai.Limit.Context != 1000000 {
		t.Errorf("zai glm-5.3 = %+v", zai)
	}
	cp, ok := c.Lookup("zai-coding-plan", "glm-5.3")
	if !ok || cp.Limit.Context != 999 {
		t.Errorf("zai-coding-plan glm-5.3 = %+v", cp)
	}
	// zai-coding-plan has only glm-5.3; must not fall back to zai's other models.
	if _, ok := c.Lookup("zai-coding-plan", "glm-5.2"); ok {
		t.Error("must not fall back to another provider's record")
	}
}

func TestCorruptLocalCacheTreatedAsAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(`{bad`), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sampleCatalog))
	})
	c, err := New(Options{StateDir: dir, URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if c.Loaded() {
		t.Error("corrupt cache should not be loaded")
	}
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatalf("fetch after corrupt cache: %v", err)
	}
	if !c.Loaded() {
		t.Error("catalog should be loaded after fetch")
	}
}

func TestBadMetaTreatedAsAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(sampleCatalog), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "catalog.meta.json"), []byte(`{bad`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := New(Options{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if c.Loaded() {
		t.Error("bad meta should cause reload")
	}
}

func TestNewRequiresStateDir(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Error("expected error for empty state dir")
	}
}

func TestEnsureThenFreshAcrossCycles(t *testing.T) {
	var calls atomic.Int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(sampleCatalog))
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, _ := New(Options{StateDir: dir, URL: srv.URL, Now: clk.Now})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Errorf("fresh cache in second cycle should not fetch, calls=%d", calls.Load())
	}
}

func TestStaleFlagTriggersRefetch(t *testing.T) {
	var calls atomic.Int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(sampleCatalog))
			return
		}
		w.WriteHeader(500)
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, _ := New(Options{StateDir: dir, URL: srv.URL, TTL: 24 * time.Hour, Now: clk.Now})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	// Expire and fail once -> stale remains.
	clk.Advance(25 * time.Hour)
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err == nil {
		t.Fatal("expected failure")
	}
	if !c.Stale() {
		t.Fatal("expected stale")
	}
	// Even if fetched_at were refreshed, stale forces a fetch next cycle.
	c.mu.Lock()
	c.meta.FetchedAt = clk.Now().Unix()
	c.mu.Unlock()
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err == nil {
		t.Fatal("stale flag should force refetch and fail")
	}
	if calls.Load() != 3 {
		t.Errorf("calls = %d", calls.Load())
	}
}

func TestValidateHugeBody(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat(" ", 1024)))
	})
	dir := t.TempDir()
	c, _ := New(Options{StateDir: dir, URL: srv.URL})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err == nil {
		t.Error("whitespace body should fail")
	}
}

func TestAtomicWriteFailure(t *testing.T) {
	dir := t.TempDir()
	// Target directory does not exist -> CreateTemp fails.
	if err := atomicWrite(filepath.Join(dir, "missing", "file"), []byte("x")); err == nil {
		t.Error("expected error for missing directory")
	}
	// Target path is a directory -> rename fails.
	targetDir := filepath.Join(dir, "targetdir")
	if err := os.Mkdir(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(targetDir, []byte("x")); err == nil {
		t.Error("expected error renaming over directory")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestLookupEmptyCacheAndMeta(t *testing.T) {
	dir := t.TempDir()
	c, err := New(Options{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Lookup("zai", "glm-5.3"); ok {
		t.Error("empty cache should not resolve")
	}
	if c.HasProvider("zai") {
		t.Error("empty cache has no providers")
	}
	if len(c.ProviderKeys()) != 0 {
		t.Error("empty cache has no keys")
	}
	if c.Stale() || c.Loaded() {
		t.Error("fresh empty cache should not be stale or loaded")
	}
}

func TestFetchRequestError(t *testing.T) {
	dir := t.TempDir()
	// Invalid URL causes http.NewRequest to fail.
	c, err := New(Options{StateDir: dir, URL: "http://[::1"})
	if err != nil {
		t.Fatal(err)
	}
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err == nil {
		t.Error("expected request build error")
	}
}

func TestSaveMetaFailureOn304(t *testing.T) {
	var calls atomic.Int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte(sampleCatalog))
			return
		}
		w.WriteHeader(http.StatusNotModified)
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, _ := New(Options{StateDir: dir, URL: srv.URL, TTL: time.Hour, Now: clk.Now})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	// Make meta path a directory so saveMeta (atomicWrite rename) fails.
	if err := os.Remove(c.MetaPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(c.MetaPath(), 0o755); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Hour)
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err == nil {
		t.Error("expected metadata write error on 304")
	}
}

func TestSaveMetaFailureAfter200RollsBack(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sampleCatalog))
	})
	dir := t.TempDir()
	c, _ := New(Options{StateDir: dir, URL: srv.URL})
	// Pre-create meta path as directory -> saveMeta fails after catalog written.
	if err := os.Mkdir(c.MetaPath(), 0o755); err != nil {
		t.Fatal(err)
	}
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err == nil {
		t.Error("expected metadata write error after 200")
	}
	if c.Loaded() {
		t.Error("in-memory catalog should roll back when metadata write fails")
	}
}

func TestNullModelEntryRejectedAndOldCatalogPreserved(t *testing.T) {
	var mode atomic.Int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 0 {
			_, _ = w.Write([]byte(sampleCatalog))
			return
		}
		_, _ = w.Write([]byte(`{"zai":{"models":{"glm-5.3":null}}}`))
	})
	dir := t.TempDir()
	clk := &testClock{now: time.Unix(1_800_000_000, 0)}
	c, _ := New(Options{StateDir: dir, URL: srv.URL, TTL: 24 * time.Hour, Now: clk.Now})
	c.BeginCycle()
	if err := c.Ensure(context.Background(), true); err != nil {
		t.Fatalf("initial fetch: %v", err)
	}
	before, err := os.ReadFile(c.CatalogPath())
	if err != nil {
		t.Fatal(err)
	}
	mode.Store(1)
	clk.Advance(25 * time.Hour)
	c.BeginCycle()
	err = c.Ensure(context.Background(), true)
	if err == nil {
		t.Fatal("null model entry must be rejected")
	}
	if !strings.Contains(err.Error(), "is null") {
		t.Errorf("error = %v", err)
	}
	if !c.Stale() {
		t.Error("catalog should be flagged stale")
	}
	m, ok := c.Lookup("zai", "glm-5.3")
	if !ok || m.Limit.Context != 1000000 {
		t.Errorf("previous index not preserved: %+v %v", m, ok)
	}
	after, err := os.ReadFile(c.CatalogPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("previous catalog file must not be replaced on validation failure")
	}
}

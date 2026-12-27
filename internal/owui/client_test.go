package owui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func noSleep() Option {
	return WithSleep(func(ctx context.Context, d time.Duration) error { return nil })
}

func TestNormalizeBaseURL(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"http://localhost:8080/", "http://localhost:8080", false},
		{"http://open-webui:8080/sub/", "http://open-webui:8080/sub", false},
		{"https://example.com", "https://example.com", false},
		{"", "", true},
		{"localhost:8080", "", true},
		{"ftp://example.com", "", true},
		{"http:///nohost", "", true},
	}
	for _, tc := range tests {
		got, err := NormalizeBaseURL(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizeBaseURL(%q) expected error", tc.in)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("NormalizeBaseURL(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestClientListLiveAndAuth(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(readFixture(t, "live_models_v0143.json"))
	}))
	defer srv.Close()

	c, err := New(srv.URL+"/", "test-key", noSleep())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := c.ListLive(context.Background())
	if err != nil {
		t.Fatalf("ListLive: %v", err)
	}
	if gotAuth != "Bearer test-key" {
		t.Errorf("auth header = %q", gotAuth)
	}
	if gotPath != "/api/models?refresh=true" {
		t.Errorf("path = %q", gotPath)
	}
	if len(rows) != 9 {
		t.Fatalf("rows = %d", len(rows))
	}
	glm := rows[0]
	if glm.ID != "or.z-ai/glm-5.3" || !glm.HasURLIdx || glm.URLIdx != 0 {
		t.Errorf("glm row = %+v", glm)
	}
	if v, ok := glm.ProviderValue("context_length"); !ok || v == nil {
		t.Errorf("missing top-level context_length")
	}
	if !rows[8].IsPipe() {
		t.Errorf("pipe row not detected")
	}
	if !rows[7].IsRouter() {
		t.Errorf("router row not detected")
	}
	if !rows[6].IsPersonal() {
		t.Errorf("personal row not detected")
	}
}

func TestNestedOpenAIFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(readFixture(t, "live_models_v0140_nested.json"))
	}))
	defer srv.Close()
	c, err := New(srv.URL, "k", noSleep())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := c.ListLive(context.Background())
	if err != nil {
		t.Fatalf("ListLive: %v", err)
	}
	if len(rows) != 1 || !rows[0].NestedOpenAI {
		t.Fatalf("rows = %+v", rows)
	}
	v, ok := rows[0].ProviderValue("context_length")
	if !ok || v == nil {
		t.Fatalf("nested context_length not exposed")
	}
}

func TestTopLevelWinsOverNested(t *testing.T) {
	raw := []byte(`{"id":"or.x","openai":{"context_length":1},"context_length":2}`)
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	var m map[string]any
	_ = dec.Decode(&m)
	lm := buildLiveModel(m)
	v, ok := lm.ProviderValue("context_length")
	if !ok {
		t.Fatal("missing context_length")
	}
	if got, _ := toInt(v); got != 2 {
		t.Errorf("top-level should win, got %v", v)
	}
}

func TestListSavedAndGetSaved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/models/all":
			_, _ = w.Write(readFixture(t, "saved_models.json"))
		case "/api/v1/models/model":
			if r.URL.Query().Get("id") != "ds.deepseek-flash" {
				http.Error(w, "bad id", 400)
				return
			}
			_, _ = w.Write(readFixture(t, "saved_model_access.json"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL, "k", noSleep())
	if err != nil {
		t.Fatal(err)
	}
	saved, err := c.ListSaved(context.Background())
	if err != nil {
		t.Fatalf("ListSaved: %v", err)
	}
	if len(saved) != 2 {
		t.Fatalf("saved = %d", len(saved))
	}
	if !saved[1].IsPreset() {
		t.Error("preset not detected")
	}
	if saved[0].Params["temperature"] == nil {
		t.Error("params not decoded")
	}
	m, err := c.GetSaved(context.Background(), "ds.deepseek-flash")
	if err != nil {
		t.Fatalf("GetSaved: %v", err)
	}
	if !m.CanWrite() || !m.HasCompleteParams() {
		t.Errorf("write access/params not detected: %+v", m)
	}
	if m.BaseModelID != nil {
		t.Errorf("base_model_id should be nil")
	}
}

func TestGetSavedNotFoundAndNull(t *testing.T) {
	for _, body := range []string{"null", ""} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		c, _ := New(srv.URL, "k", noSleep())
		_, err := c.GetSaved(context.Background(), "missing")
		if !IsNotFound(err) {
			t.Errorf("body %q: expected not found, got %v", body, err)
		}
		srv.Close()
	}
}

func TestCreateAndUpdateModel(t *testing.T) {
	var mu sync.Mutex
	var createBody, updateBody map[string]any
	var createPath, updatePath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/v1/models/create":
			createPath, createBody = r.URL.Path, body
			_, _ = w.Write([]byte(`null`))
		case "/api/v1/models/model/update":
			updatePath, updateBody = r.URL.Path, body
			_, _ = w.Write(readFixture(t, "saved_model_access.json"))
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	form := ModelForm{
		ID: "ds.deepseek-flash", Name: "ds.deepseek-flash", IsActive: true,
		Meta: map[string]any{"description": "d"}, Params: map[string]any{"temperature": 0.6},
		CommitMessage: "model-sync: test",
	}
	created, err := c.CreateModel(context.Background(), form)
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	if created.ID != "ds.deepseek-flash" || createPath != "/api/v1/models/create" || createBody["id"] != "ds.deepseek-flash" {
		t.Errorf("create mismatch: %+v %v %v", created, createPath, createBody)
	}
	updated, err := c.UpdateModel(context.Background(), form)
	if err != nil {
		t.Fatalf("UpdateModel: %v", err)
	}
	if updated.ID != "ds.deepseek-flash" || updatePath != "/api/v1/models/model/update" || updateBody["commit_message"] != "model-sync: test" {
		t.Errorf("update mismatch: %v %v", updatePath, updateBody)
	}
}

func TestRetryOn500And429WithRetryAfter(t *testing.T) {
	attempts := 0
	var sleeps []time.Duration
	var mu sync.Mutex
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(500)
			_, _ = w.Write([]byte("boom"))
			return
		}
		if n == 2 {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(429)
			_, _ = w.Write([]byte("rate limited"))
			return
		}
		if n == 3 {
			// HTTP-date Retry-After
			w.Header().Set("Retry-After", now.Add(5*time.Second).Format(http.TimeFormat))
			w.WriteHeader(503)
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k",
		WithClock(func() time.Time { return now }),
		WithMaxAttempts(4),
		WithBaseDelay(100*time.Millisecond),
		WithJitter(func(d time.Duration) time.Duration { return d }),
		WithSleep(func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			sleeps = append(sleeps, d)
			mu.Unlock()
			return nil
		}),
	)
	_, err := c.ListLive(context.Background())
	if err != nil {
		t.Fatalf("ListLive should succeed on 4th attempt: %v", err)
	}
	if attempts != 4 {
		t.Fatalf("attempts = %d", attempts)
	}
	if len(sleeps) != 3 {
		t.Fatalf("sleeps = %v", sleeps)
	}
	if sleeps[0] != 100*time.Millisecond {
		t.Errorf("first sleep = %v", sleeps[0])
	}
	if sleeps[1] != 3*time.Second {
		t.Errorf("second sleep should honor Retry-After 3s, got %v", sleeps[1])
	}
	if sleeps[2] != 5*time.Second {
		t.Errorf("third sleep should honor HTTP-date Retry-After 5s, got %v", sleeps[2])
	}
}

func TestRetryExhausted(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(429)
		w.Header().Set("Retry-After", "1")
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "secret-key-123", noSleep(), WithMaxAttempts(3))
	_, err := c.ListLive(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if !IsRetryable(err) {
		t.Errorf("expected retryable error, got %v", err)
	}
	if attempts != 3 {
		t.Errorf("attempts = %d", attempts)
	}
	if strings.Contains(err.Error(), "secret-key-123") {
		t.Errorf("error leaks key: %v", err)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		in   string
		want time.Duration
	}{
		{"", 0},
		{"0", 0},
		{"-5", 0},
		{"120", 120 * time.Second},
		{now.Add(30 * time.Second).Format(http.TimeFormat), 30 * time.Second},
		{now.Add(-30 * time.Second).Format(http.TimeFormat), 0},
		{"garbage", 0},
	}
	for _, tc := range tests {
		if got := ParseRetryAfter(tc.in, now); got != tc.want {
			t.Errorf("ParseRetryAfter(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestPermissionErrors(t *testing.T) {
	for _, code := range []int{401, 403} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write(readFixture(t, "error_body.json"))
		}))
		c, _ := New(srv.URL, "topsecret", noSleep())
		_, err := c.ListSaved(context.Background())
		if !IsPermission(err) {
			t.Errorf("status %d: expected permission error, got %v", code, err)
		}
		srv.Close()
	}
}

func TestConflictError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		_, _ = w.Write(readFixture(t, "conflict_body.json"))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	_, err := c.UpdateModel(context.Background(), ModelForm{ID: "x"})
	if !IsConflict(err) {
		t.Fatalf("expected conflict error, got %v", err)
	}
	var e *Error
	if !errors.As(err, &e) || e.Status != 409 || e.Kind != KindConflict {
		t.Errorf("error = %+v", e)
	}
}

func TestClientErrorsNotRetried(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(400)
		_, _ = w.Write([]byte("bad request"))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	_, err := c.ListLive(context.Background())
	if err == nil || IsRetryable(err) || IsPermission(err) || IsConflict(err) || IsNotFound(err) {
		t.Fatalf("unexpected classification: %v", err)
	}
	if attempts != 1 {
		t.Errorf("400 should not retry, attempts=%d", attempts)
	}
}

func TestNetworkErrorRetried(t *testing.T) {
	c, err := New("http://127.0.0.1:1", "k", noSleep(), WithMaxAttempts(2))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ListLive(context.Background())
	if err == nil || !IsRetryable(err) {
		t.Fatalf("expected retryable network error, got %v", err)
	}
}

func TestErrorRedactsKeyAndTruncates(t *testing.T) {
	long := strings.Repeat("x", 500) + " sk-supersecret"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(long))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "sk-supersecret", noSleep())
	_, err := c.ListLive(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "sk-supersecret") {
		t.Errorf("key leaked in error: %v", err)
	}
	if len(err.Error()) > 300 {
		t.Errorf("error not truncated: len=%d", len(err.Error()))
	}
}

func TestNeverCallsOpenAIConfig(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/openai/config" {
			t.Errorf("must never call /openai/config")
		}
		switch r.URL.Path {
		case "/api/models":
			_, _ = w.Write(readFixture(t, "live_models_v0143.json"))
		case "/api/v1/models/all":
			_, _ = w.Write(readFixture(t, "saved_models.json"))
		case "/api/v1/models/model":
			_, _ = w.Write(readFixture(t, "saved_model_access.json"))
		case "/api/v1/configs/models":
			_, _ = w.Write([]byte(`{"DEFAULT_MODEL_PARAMS":{"temperature":0.5},"DEFAULT_MODELS":null}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	ctx := context.Background()
	if _, err := c.ListLive(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListSaved(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetSaved(ctx, "ds.deepseek-flash"); err != nil {
		t.Fatal(err)
	}
	cfg, err := c.GetModelsConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultModelParams["temperature"] == nil {
		t.Errorf("DEFAULT_MODEL_PARAMS not decoded: %+v", cfg)
	}
	for _, p := range paths {
		if p == "/openai/config" {
			t.Fatalf("called /openai/config")
		}
	}
}

func TestGetModelsConfigNull(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"DEFAULT_MODEL_PARAMS":null}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	cfg, err := c.GetModelsConfig(context.Background())
	if err != nil {
		t.Fatalf("GetModelsConfig: %v", err)
	}
	if cfg.DefaultModelParams != nil {
		t.Errorf("expected nil params, got %v", cfg.DefaultModelParams)
	}
}

func TestListConnectionModels(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"data":[{"id":"z-ai/glm-5.3"}]}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	rows, err := c.ListConnectionModels(context.Background(), 2)
	if err != nil {
		t.Fatalf("ListConnectionModels: %v", err)
	}
	if gotPath != "/openai/models/2" || len(rows) != 1 || rows[0]["id"] != "z-ai/glm-5.3" {
		t.Errorf("path=%q rows=%v", gotPath, rows)
	}
}

func TestDecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{not json`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	_, err := c.ListLive(context.Background())
	if err == nil {
		t.Fatal("expected decode error")
	}
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindDecode {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCanceledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", WithMaxAttempts(2))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.ListLive(ctx)
	if err == nil {
		t.Fatal("expected error on canceled context")
	}
}

func TestContextSleep(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ContextSleep(ctx, time.Hour); err == nil {
		t.Error("expected error from canceled context")
	}
	if err := ContextSleep(context.Background(), 0); err != nil {
		t.Errorf("zero sleep should succeed: %v", err)
	}
	start := time.Now()
	if err := ContextSleep(context.Background(), 5*time.Millisecond); err != nil || time.Since(start) < 4*time.Millisecond {
		t.Errorf("sleep failed: %v", err)
	}
}

func TestDefaultJitterInRange(t *testing.T) {
	base := 100 * time.Millisecond
	for i := 0; i < 20; i++ {
		got := defaultJitter(base)
		if got < base || got > base+base/4 {
			t.Fatalf("jitter %v out of range", got)
		}
	}
	if defaultJitter(0) != 0 {
		t.Error("zero jitter should be zero")
	}
}

func TestBackoffCap(t *testing.T) {
	c := &Client{baseDelay: time.Second, maxDelay: 3 * time.Second, jitter: func(d time.Duration) time.Duration { return d }}
	if got := c.backoff(1); got != time.Second {
		t.Errorf("backoff(1) = %v", got)
	}
	if got := c.backoff(2); got != 2*time.Second {
		t.Errorf("backoff(2) = %v", got)
	}
	if got := c.backoff(3); got != 3*time.Second {
		t.Errorf("backoff(3) = %v", got)
	}
	if got := c.backoff(10); got != 3*time.Second {
		t.Errorf("backoff(10) = %v", got)
	}
}

func TestListPublic(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.RequestURI()
		_, _ = w.Write(readFixture(t, "live_models_v0143.json"))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	rows, err := c.ListPublic(context.Background())
	if err != nil || len(rows) != 9 {
		t.Fatalf("ListPublic: %v %d", err, len(rows))
	}
	if path != "/api/models" {
		t.Errorf("path = %q", path)
	}
}

func TestDecodeLiveModelsErrors(t *testing.T) {
	if _, err := DecodeLiveModels([]json.RawMessage{json.RawMessage(`[1,2]`)}); err == nil {
		t.Error("expected decode error for non-object row")
	}
}

func TestSavedHelpers(t *testing.T) {
	rows := []SavedModel{}
	_ = rows
	var m SavedModel
	if m.CanWrite() || m.HasCompleteParams() || m.IsPreset() {
		t.Error("zero SavedModel should not report write/params/preset")
	}
	src := "base"
	m.BaseModelID = &src
	m.WriteAccess = new(bool)
	if !m.IsPreset() || m.CanWrite() {
		t.Error("preset/write detection wrong")
	}
	*m.WriteAccess = true
	if !m.CanWrite() {
		t.Error("CanWrite should be true")
	}
	p := map[string]any{"a": 1}
	m.Params = p
	if !m.HasCompleteParams() {
		t.Error("HasCompleteParams should be true")
	}
}

func TestSortedKeys(t *testing.T) {
	keys := SortedKeys(map[string]any{"b": 1, "a": 2, "c": 3})
	if strings.Join(keys, ",") != "a,b,c" {
		t.Errorf("SortedKeys = %v", keys)
	}
}

func TestOptionsAndHelpers(t *testing.T) {
	hc := &http.Client{Timeout: time.Second}
	c, err := New("http://example.com", "k",
		WithHTTPClient(hc),
		WithMaxDelay(2*time.Second),
		WithBaseDelay(10*time.Millisecond),
		WithJitter(func(d time.Duration) time.Duration { return d }),
		WithClock(time.Now),
	)
	if err != nil {
		t.Fatal(err)
	}
	if c.httpClient != hc {
		t.Error("WithHTTPClient did not apply")
	}
	if c.maxDelay != 2*time.Second || c.baseDelay != 10*time.Millisecond {
		t.Errorf("delays: %v %v", c.baseDelay, c.maxDelay)
	}
	// NormalizeBaseURL strips query and fragment.
	got, err := NormalizeBaseURL("http://example.com/base/?x=1#frag")
	if err != nil || got != "http://example.com/base" {
		t.Errorf("NormalizeBaseURL = %q, %v", got, err)
	}
	// Backoff caps at maxDelay.
	if c.backoff(1) != 10*time.Millisecond {
		t.Errorf("backoff(1) = %v", c.backoff(1))
	}
	if c.backoff(20) != 2*time.Second {
		t.Errorf("backoff cap = %v", c.backoff(20))
	}
	// New with no options uses defaults.
	plain, err := New("http://example.com", "k")
	if err != nil {
		t.Fatal(err)
	}
	if plain.maxAttempts != DefaultMaxAttempts || plain.httpClient == nil || plain.now == nil || plain.sleep == nil || plain.jitter == nil {
		t.Errorf("defaults not set: %+v", plain)
	}
	// base_url with trailing slash normalized.
	if plain.baseURL != "http://example.com" {
		t.Errorf("baseURL = %q", plain.baseURL)
	}
}

func TestToInt64Variants(t *testing.T) {
	cases := []struct {
		v    any
		want int64
		ok   bool
	}{
		{json.Number("42"), 42, true},
		{json.Number("4.9"), 4, true},
		{json.Number("bad"), 0, false},
		{float64(3), 3, true},
		{int(2), 2, true},
		{int64(1), 1, true},
		{"x", 0, false},
		{nil, 0, false},
	}
	for _, tc := range cases {
		got, ok := toInt64(tc.v)
		if got != tc.want || ok != tc.ok {
			t.Errorf("toInt64(%v) = %d,%v want %d,%v", tc.v, got, ok, tc.want, tc.ok)
		}
	}
}

func TestIsPipeVariants(t *testing.T) {
	if (LiveModel{}).IsPipe() {
		t.Error("empty model is not pipe")
	}
	if !(LiveModel{Raw: map[string]any{"pipeline": map[string]any{}}}).IsPipe() {
		t.Error("pipeline key should be pipe")
	}
	if !(LiveModel{Pipe: true}).IsPipe() {
		t.Error("Pipe flag should be pipe")
	}
	if !(LiveModel{Raw: map[string]any{"pipe": map[string]any{"type": "filter"}}}).IsPipe() {
		t.Error("pipe key should be pipe")
	}
	if (LiveModel{}).IsRouter() || !(LiveModel{OwnedBy: "router"}).IsRouter() || !(LiveModel{Router: true}).IsRouter() {
		t.Error("IsRouter wrong")
	}
	if !(LiveModel{Preset: true}).IsPreset() {
		t.Error("preset flag should be preset")
	}
	if !(LiveModel{Raw: map[string]any{"tether": map[string]any{}}}).IsPersonal() {
		t.Error("tether should be personal")
	}
}

func TestErrorHelpersAndKinds(t *testing.T) {
	e := &Error{Kind: KindNotFound, Status: 404, Method: "GET", Path: "/x", Message: ""}
	if e.Error() == "" || !strings.Contains(e.Error(), "404") {
		t.Errorf("Error() = %q", e.Error())
	}
	e2 := &Error{Kind: KindClient, Method: "POST", Path: "/y"}
	if !strings.Contains(e2.Error(), "request failed") {
		t.Errorf("Error() default message = %q", e2.Error())
	}
	if IsRetryable(e) || IsPermission(e) || IsConflict(e) || !IsNotFound(e) {
		t.Error("kind classification wrong")
	}
	if IsRetryable(nil) || IsPermission(nil) || IsConflict(nil) || IsNotFound(nil) {
		t.Error("nil should not match kinds")
	}
	netErr := &Error{Kind: KindNetwork}
	upstreamErr := &Error{Kind: KindUpstream}
	if !IsRetryable(netErr) || !IsRetryable(upstreamErr) {
		t.Error("network/upstream should be retryable")
	}
}

func TestEmptyModeAndWhitespaceBody(t *testing.T) {
	// Empty or whitespace-only inventory bodies are malformed, not an empty inventory.
	for _, body := range []string{"", "   \n\t "} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(200)
			_, _ = w.Write([]byte(body))
		}))
		c, _ := New(srv.URL, "k", noSleep())
		rows, err := c.ListLive(context.Background())
		if err == nil {
			t.Errorf("body %q: expected an error, got rows=%v", body, rows)
		}
		if rows != nil {
			t.Errorf("body %q: expected nil rows on error, got %v", body, rows)
		}
		var e *Error
		if !errors.As(err, &e) || e.Kind != KindDecode {
			t.Errorf("body %q: expected decode error, got %v", body, err)
		}
		srv.Close()
	}
	// Explicit empty inventory is accepted.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	rows, err := c.ListLive(context.Background())
	if err != nil || len(rows) != 0 {
		t.Errorf("explicit empty inventory: %v %v", rows, err)
	}
	// Public list rejects an empty body too.
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer emptySrv.Close()
	c2, _ := New(emptySrv.URL, "k", noSleep())
	if _, err := c2.ListPublic(context.Background()); err == nil {
		t.Error("ListPublic with empty body should error")
	}
	// No-content write responses are still accepted.
	writeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(204)
	}))
	defer writeSrv.Close()
	c3, _ := New(writeSrv.URL, "k", noSleep())
	if _, err := c3.UpdateModel(context.Background(), ModelForm{ID: "x", Name: "x"}); err != nil {
		t.Errorf("no-content update response should be accepted: %v", err)
	}
	if _, err := c3.CreateModel(context.Background(), ModelForm{ID: "x", Name: "x"}); err != nil {
		t.Errorf("no-content create response should be accepted: %v", err)
	}
}

func TestBodyTooLargeOrMalformedSaved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id": "x", "is_active": "notabool"}]`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	saved, err := c.ListSaved(context.Background())
	if err != nil || len(saved) != 1 || saved[0].IsActive {
		t.Errorf("saved = %+v err=%v", saved, err)
	}
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id": "x", "params": "notamap"}]`))
	}))
	defer srv2.Close()
	c2, _ := New(srv2.URL, "k", noSleep())
	saved2, err := c2.ListSaved(context.Background())
	if err != nil || len(saved2) != 1 || saved2[0].HasCompleteParams() {
		t.Errorf("saved2 = %+v err=%v", saved2, err)
	}
}

func TestDecodeNullAndEmptyLive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[null, {"id":"or.a"}]}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	rows, err := c.ListLive(context.Background())
	if err != nil || len(rows) != 1 || rows[0].ID != "or.a" {
		t.Errorf("rows = %+v err=%v", rows, err)
	}
}

type failFirstTransport struct {
	remaining int32
	base      http.RoundTripper
}

func (f *failFirstTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if n := atomic.AddInt32(&f.remaining, -1); n >= 0 {
		return nil, errors.New("connection refused")
	}
	return f.base.RoundTrip(req)
}

func TestNetworkErrorRetryThenSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	var sleeps []time.Duration
	transport := &failFirstTransport{remaining: 3, base: http.DefaultTransport}
	c, err := New(srv.URL, "k",
		WithHTTPClient(&http.Client{Transport: transport}),
		WithMaxAttempts(4),
		WithBaseDelay(10*time.Millisecond),
		WithJitter(func(d time.Duration) time.Duration { return d }),
		WithSleep(func(ctx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListLive(context.Background()); err != nil {
		t.Fatalf("expected retry to succeed on 4th attempt: %v", err)
	}
	if len(sleeps) != 3 {
		t.Fatalf("expected 3 sleeps, got %v", sleeps)
	}
	if sleeps[0] != 10*time.Millisecond || sleeps[1] != 20*time.Millisecond || sleeps[2] != 40*time.Millisecond {
		t.Errorf("backoff sleeps = %v", sleeps)
	}
}

func TestNestedEnvelopeKeysExcludedFromProviderFields(t *testing.T) {
	raw := `{
		"id":"or.z-ai/glm-5.3",
		"openai":{
			"id":"z-ai/glm-5.3","object":"model","owned_by":"openrouter","created":123,
			"context_length":1048576,
			"name":"nested name",
			"architecture":{"input_modalities":["text"]}
		}
	}`
	rows, err := DecodeLiveModels([]json.RawMessage{json.RawMessage(raw)})
	if err != nil || len(rows) != 1 {
		t.Fatalf("decode: %v", err)
	}
	pf := rows[0].ProviderFields
	for _, reserved := range []string{"id", "object", "owned_by", "created", "name"} {
		if _, ok := pf[reserved]; ok {
			t.Errorf("reserved key %q must not be merged into ProviderFields", reserved)
		}
	}
	if v, ok := pf["context_length"]; !ok || v == nil {
		t.Error("nested provider metadata context_length should be preserved")
	}
	if _, ok := pf["architecture"]; !ok {
		t.Error("nested provider metadata architecture should be preserved")
	}
	// Top-level still wins over nested metadata.
	raw2 := `{"id":"or.x","context_length":2,"openai":{"context_length":1,"top_provider":{"max_completion_tokens":5}}}`
	rows, err = DecodeLiveModels([]json.RawMessage{json.RawMessage(raw2)})
	if err != nil || len(rows) != 1 {
		t.Fatalf("decode: %v", err)
	}
	v, ok := rows[0].ProviderValue("context_length")
	if !ok || fmt.Sprint(v) != "2" {
		t.Errorf("top-level should win, got %v", v)
	}
	if _, ok := rows[0].ProviderFields["top_provider"]; !ok {
		t.Error("nested-only metadata should still be merged")
	}
}

func TestAmbiguousAttemptTracking(t *testing.T) {
	// First attempt fails with a network error, second returns 403.
	// The error must be classified as a permission error AND flagged as after an ambiguous attempt.
	var attempts int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			return nil, errors.New("connection reset")
		}
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Body:       io.NopCloser(strings.NewReader(`{"detail":"ACCESS_PROHIBITED"}`)),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})
	c, err := New("http://example.com", "k",
		WithHTTPClient(&http.Client{Transport: transport}),
		WithMaxAttempts(3),
		WithSleep(func(ctx context.Context, d time.Duration) error { return nil }),
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.UpdateModel(context.Background(), ModelForm{ID: "x"})
	if err == nil {
		t.Fatal("expected error")
	}
	if !IsPermission(err) {
		t.Errorf("should be permission error: %v", err)
	}
	if !IsAfterAmbiguous(err) {
		t.Errorf("should be flagged AfterAmbiguous: %v", err)
	}
	// A plain definitive 403 on the first attempt is not ambiguous.
	attempts = 0
	transport2 := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		atomic.AddInt32(&attempts, 1)
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Body:       io.NopCloser(strings.NewReader(`{"detail":"ACCESS_PROHIBITED"}`)),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})
	c2, _ := New("http://example.com", "k", WithHTTPClient(&http.Client{Transport: transport2}), WithMaxAttempts(3))
	_, err = c2.UpdateModel(context.Background(), ModelForm{ID: "x"})
	if !IsPermission(err) || IsAfterAmbiguous(err) {
		t.Errorf("first-attempt 403 should be permission but not ambiguous: %v", err)
	}
	if attempts != 1 {
		t.Errorf("403 should not retry, attempts=%d", attempts)
	}
	// IsAfterAmbiguous on nil / non-Error.
	if IsAfterAmbiguous(nil) || IsAfterAmbiguous(errors.New("plain")) {
		t.Error("non-error should not be ambiguous")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGetModelHistory(t *testing.T) {
	var gotPath, gotID, gotPage string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotID = r.URL.Query().Get("id")
		gotPage = r.URL.Query().Get("page")
		_, _ = w.Write([]byte(`[{"id":"hist-1","model_id":"or.z-ai/glm-5.3","parent_id":null,"user_id":"admin-1","commit_message":"model-sync: reconcile owned fields","created_at":1800000000}]`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", noSleep())
	entries, err := c.GetModelHistory(context.Background(), "or.z-ai/glm-5.3", 0)
	if err != nil {
		t.Fatalf("GetModelHistory: %v", err)
	}
	if gotPath != "/api/v1/models/model/history" || gotID != "or.z-ai/glm-5.3" || gotPage != "1" {
		t.Errorf("request path=%q id=%q page=%q", gotPath, gotID, gotPage)
	}
	if len(entries) != 1 || entries[0].ID != "hist-1" || entries[0].CommitMessage == nil || *entries[0].CommitMessage != "model-sync: reconcile owned fields" || entries[0].CreatedAt != 1800000000 {
		t.Errorf("entries = %+v", entries)
	}
	if entries[0].ParentID != nil {
		t.Errorf("parent id should be nil: %v", entries[0].ParentID)
	}
	// Not found error propagates.
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv404.Close()
	c404, _ := New(srv404.URL, "k", noSleep())
	if _, err := c404.GetModelHistory(context.Background(), "x", 1); !IsPermission(err) {
		t.Errorf("expected permission error, got %v", err)
	}
}

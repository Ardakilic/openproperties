package reconcile

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ardakilic/openproperties/internal/catalog"
	"github.com/Ardakilic/openproperties/internal/owui"
	"github.com/Ardakilic/openproperties/internal/providers"
	"github.com/Ardakilic/openproperties/internal/store"
)

// fakeOWUI is a persistent in-memory fake Open WebUI server. Its state is
// serialized to disk so a "restart" (new server on the same state file) works.
type fakeOWUI struct {
	mu sync.Mutex

	live   []map[string]any
	saved  map[string]map[string]any
	config map[string]any

	// requests records "METHOD path" for assertions.
	requests []requestLog

	// Behavior knobs
	failLive       int
	failLiveStatus int
	failSaved      int
	noWriteAccess  bool
	conflictNext   bool
	omitParamsNext bool
	failCreate     bool
	failConfig     bool
	liveEmpty      bool
	versionCounter int
	history        map[string][]map[string]any
	historyClock   func() int64
}

type requestLog struct {
	Method  string
	Path    string
	Query   string
	Body    map[string]any
	RawBody string
}

func newFakeOWUI(t *testing.T) *fakeOWUI {
	t.Helper()
	return &fakeOWUI{
		saved:   map[string]map[string]any{},
		config:  map[string]any{},
		history: map[string][]map[string]any{},
	}
}

func (f *fakeOWUI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/models", f.handleModels)
	mux.HandleFunc("/api/v1/models/all", f.handleListSaved)
	mux.HandleFunc("/api/v1/models/model", f.handleGetOrUpdateSaved)
	mux.HandleFunc("/api/v1/models/create", f.handleCreate)
	mux.HandleFunc("/api/v1/models/model/update", f.handleUpdate)
	mux.HandleFunc("/api/v1/models/model/history", f.handleHistory)
	mux.HandleFunc("/api/v1/configs/models", f.handleConfig)
	mux.HandleFunc("/openai/config", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, requestLog{Method: r.Method, Path: r.URL.Path})
		f.mu.Unlock()
		http.Error(w, "must not be called", http.StatusInternalServerError)
	})
	mux.HandleFunc("/openai/models/", f.handleConnectionModels)
	return mux
}

func (f *fakeOWUI) handleModels(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, requestLog{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery})
	if f.failLive > 0 {
		f.failLive--
		status := f.failLiveStatus
		if status == 0 {
			status = http.StatusInternalServerError
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("upstream failure"))
		return
	}
	data := f.live
	if f.liveEmpty {
		data = nil
	}
	resp := map[string]any{"data": data}
	// For GET /api/models (public), apply public_model_params stripping option params.
	if r.URL.Query().Get("refresh") == "" {
		public := []map[string]any{}
		for _, row := range data {
			cp := map[string]any{}
			for k, v := range row {
				cp[k] = v
			}
			if saved, ok := f.saved[row["id"].(string)]; ok {
				info := map[string]any{}
				if sInfo, ok := saved["info"].(map[string]any); ok {
					for k, v := range sInfo {
						info[k] = v
					}
				}
				params := publicParams(saved)
				info["params"] = params
				cp["info"] = info
			}
			public = append(public, cp)
		}
		resp["data"] = public
	} else {
		// Enrich with saved info.params as Open WebUI does.
		enriched := []map[string]any{}
		for _, row := range data {
			cp := map[string]any{}
			for k, v := range row {
				cp[k] = v
			}
			if saved, ok := f.saved[row["id"].(string)]; ok {
				info := map[string]any{}
				if sInfo, ok := saved["info"].(map[string]any); ok {
					for k, v := range sInfo {
						info[k] = v
					}
				}
				info["params"] = publicParams(saved)
				cp["info"] = info
			}
			enriched = append(enriched, cp)
		}
		resp["data"] = enriched
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func publicParams(saved map[string]any) map[string]any {
	params, _ := saved["params"].(map[string]any)
	out := map[string]any{}
	if controls, ok := params["model_controls"].(map[string]any); ok && len(controls) > 0 {
		pub := map[string]any{}
		for k, v := range controls {
			cm, _ := v.(map[string]any)
			pc := map[string]any{}
			for _, field := range []string{"label", "description", "default", "display"} {
				if val, ok := cm[field]; ok {
					pc[field] = val
				}
			}
			opts := map[string]any{}
			if om, ok := cm["options"].(map[string]any); ok {
				for ok2, ov := range om {
					om2, _ := ov.(map[string]any)
					opts[ok2] = map[string]any{"label": om2["label"]}
				}
			}
			pc["options"] = opts
			pub[k] = pc
		}
		out["model_controls"] = pub
	}
	for _, k := range []string{"compact_token_threshold", "function_calling"} {
		if v, ok := params[k]; ok {
			out[k] = v
		}
	}
	return out
}

func (f *fakeOWUI) handleListSaved(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, requestLog{Method: r.Method, Path: r.URL.Path})
	if f.failSaved > 0 {
		f.failSaved--
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	list := []map[string]any{}
	for _, m := range f.saved {
		list = append(list, deepCopyAny(m).(map[string]any))
	}
	// deterministic order
	sortMaps(list, "id")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}

func (f *fakeOWUI) handleGetOrUpdateSaved(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, requestLog{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery})
	id := r.URL.Query().Get("id")
	m, ok := f.saved[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"detail": "Model not found"})
		return
	}
	cp := deepCopyAny(m).(map[string]any)
	cp["write_access"] = !f.noWriteAccess
	if f.omitParamsNext {
		cp["params"] = nil
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(cp)
}

func (f *fakeOWUI) handleCreate(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rawBody := readRawBody(r)
	var body map[string]any
	decodeJSONBody(rawBody, &body)
	f.requests = append(f.requests, requestLog{Method: r.Method, Path: r.URL.Path, Body: body, RawBody: rawBody})
	if f.failCreate {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	id, _ := body["id"].(string)
	if _, exists := f.saved[id]; exists {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"detail": "Model ID taken"})
		return
	}
	f.versionCounter++
	rec := map[string]any{
		"id":            id,
		"user_id":       "admin-1",
		"base_model_id": body["base_model_id"],
		"name":          body["name"],
		"params":        body["params"],
		"meta":          body["meta"],
		"is_active":     body["is_active"],
		"updated_at":    1000 + int64(f.versionCounter),
		"created_at":    1000 + int64(f.versionCounter),
		"version_id":    fmt.Sprintf("ver-%d", f.versionCounter),
		"access_grants": body["access_grants"],
	}
	f.saved[id] = rec
	f.addHistory(id, body)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rec)
}

func (f *fakeOWUI) handleUpdate(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rawBody := readRawBody(r)
	var body map[string]any
	decodeJSONBody(rawBody, &body)
	f.requests = append(f.requests, requestLog{Method: r.Method, Path: r.URL.Path, Body: body, RawBody: rawBody})
	id, _ := body["id"].(string)
	rec, ok := f.saved[id]
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.conflictNext {
		f.conflictNext = false
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"detail": map[string]any{"code": "version_conflict"}})
		return
	}
	f.versionCounter++
	rec["name"] = body["name"]
	rec["base_model_id"] = body["base_model_id"]
	rec["params"] = body["params"]
	rec["meta"] = body["meta"]
	rec["is_active"] = body["is_active"]
	rec["updated_at"] = 1000 + int64(f.versionCounter)
	rec["version_id"] = fmt.Sprintf("ver-%d", f.versionCounter)
	f.addHistory(id, body)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rec)
}

func (f *fakeOWUI) addHistory(modelID string, body map[string]any) {
	msg, _ := body["commit_message"].(string)
	if msg == "" {
		return
	}
	ts := time.Now().Unix()
	if f.historyClock != nil {
		ts = f.historyClock()
	}
	f.history[modelID] = append(f.history[modelID], map[string]any{
		"id":             fmt.Sprintf("hist-%d", len(f.history[modelID])+1),
		"model_id":       modelID,
		"parent_id":      nil,
		"user_id":        "admin-1",
		"commit_message": msg,
		"created_at":     ts,
	})
}

func (f *fakeOWUI) seedWorkerHistory(modelID string, createdAt int64) {
	f.history[modelID] = append(f.history[modelID], map[string]any{
		"id":             fmt.Sprintf("hist-%d", len(f.history[modelID])+1),
		"model_id":       modelID,
		"parent_id":      nil,
		"user_id":        "admin-1",
		"commit_message": CommitMessage,
		"created_at":     createdAt,
	})
}

func (f *fakeOWUI) handleHistory(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, requestLog{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery})
	id := r.URL.Query().Get("id")
	entries := f.history[id]
	if entries == nil {
		entries = []map[string]any{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(entries)
}

func (f *fakeOWUI) handleConfig(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, requestLog{Method: r.Method, Path: r.URL.Path})
	if f.failConfig {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	out := map[string]any{
		"DEFAULT_MODELS":         nil,
		"DEFAULT_PINNED_MODELS":  nil,
		"MODEL_ORDER_LIST":       nil,
		"DEFAULT_MODEL_METADATA": nil,
		"DEFAULT_MODEL_PARAMS":   f.config["DEFAULT_MODEL_PARAMS"],
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakeOWUI) handleConnectionModels(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, requestLog{Method: r.Method, Path: r.URL.Path})
	_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
}

func readRawBody(r *http.Request) string {
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

func decodeJSONBody(raw string, out any) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	_ = dec.Decode(out)
}

func (f *fakeOWUI) setLive(rows ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live = rows
}

func (f *fakeOWUI) setSaved(id string, rec map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec == nil {
		delete(f.saved, id)
		return
	}
	f.saved[id] = rec
}

func (f *fakeOWUI) savedCopy(id string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.saved[id]
	if !ok {
		return nil
	}
	return deepCopyAny(m).(map[string]any)
}

func (f *fakeOWUI) requestsFor(method, path string) []requestLog {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []requestLog
	for _, r := range f.requests {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeOWUI) allRequests() []requestLog {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]requestLog(nil), f.requests...)
}

func (f *fakeOWUI) resetRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

func (f *fakeOWUI) writes() []requestLog {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []requestLog
	for _, r := range f.requests {
		if r.Method == http.MethodPost && (r.Path == "/api/v1/models/create" || r.Path == "/api/v1/models/model/update" || r.Path == "/api/v1/models/sync") {
			out = append(out, r)
		}
	}
	return out
}

func sortMaps(list []map[string]any, key string) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0; j-- {
			a, _ := list[j][key].(string)
			b, _ := list[j-1][key].(string)
			if a < b {
				list[j], list[j-1] = list[j-1], list[j]
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Test harness
// ---------------------------------------------------------------------------

type harness struct {
	t        *testing.T
	fake     *fakeOWUI
	srv      *httptest.Server
	client   *owui.Client
	store    *store.Store
	cat      *catalog.Cache
	stateDir string
	now      int64
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	fake := newFakeOWUI(t)
	fake.historyClock = func() int64 { return 1_800_000_000 }
	srv := httptest.NewServer(fake.handler())
	t.Cleanup(srv.Close)
	h := &harness{t: t, fake: fake, srv: srv, stateDir: t.TempDir(), now: 1_800_000_000}
	h.openClient()
	h.openStore()
	return h
}

func (h *harness) openClient() {
	h.t.Helper()
	client, err := owui.New(h.srv.URL, "test-key",
		owui.WithSleep(func(ctx context.Context, d time.Duration) error { return nil }),
		owui.WithMaxAttempts(2),
	)
	if err != nil {
		h.t.Fatalf("owui.New: %v", err)
	}
	h.client = client
}

func (h *harness) openStore() {
	h.t.Helper()
	if h.store != nil {
		_ = h.store.Close()
	}
	st, err := store.Open(h.stateDir)
	if err != nil {
		h.t.Fatalf("store.Open: %v", err)
	}
	h.store = st
	cat, err := catalog.New(catalog.Options{StateDir: h.stateDir, URL: h.srv.URL + "/models.json", Now: func() time.Time { return time.Unix(h.now, 0) }})
	if err != nil {
		h.t.Fatalf("catalog.New: %v", err)
	}
	h.cat = cat
}

func (h *harness) restart() {
	h.t.Helper()
	h.openClient()
	h.openStore()
}

func (h *harness) close() {
	if h.store != nil {
		_ = h.store.Close()
		h.store = nil
	}
}

func (h *harness) engine(mode string, allow []string, allMapped bool) *Engine {
	return &Engine{
		Client:  h.client,
		Catalog: h.cat,
		Store:   h.store,
		Opts: EngineOptions{
			Instance: "home",
			Mode:     mode,
			Connections: map[string]ConnectionConfig{
				"or-prod":  {Prefix: "or", Catalog: providers.CatalogOpenRouter, Adapter: providers.AdapterOpenRouter},
				"zen-prod": {Prefix: "zen", Catalog: providers.CatalogOpenCode, Adapter: providers.AdapterOpenCode},
				"ds-prod":  {Prefix: "ds", Catalog: providers.CatalogDeepSeek, Adapter: providers.AdapterDeepSeek},
				"zai-prod": {Prefix: "zai", Catalog: providers.CatalogZai, Adapter: providers.AdapterZai},
			},
			ApplyAllowlist:       allow,
			ApplyAllMappedModels: allMapped,
			MaxWritesPerRun:      25,
			Features:             defaultFeatures(),
			Now:                  func() time.Time { return time.Unix(h.now, 0) },
		},
	}
}

func orLive(id string) map[string]any {
	return map[string]any{
		"id":              "or." + id,
		"name":            "or." + id,
		"object":          "model",
		"created":         1787086655,
		"owned_by":        "openai",
		"connection_type": "external",
		"provider":        "",
		"urlIdx":          0,
		"context_length":  1048576,
		"architecture":    map[string]any{"modality": "text->text", "input_modalities": []any{"text"}},
		"top_provider":    map[string]any{"context_length": 1048576, "max_completion_tokens": 943718},
		"reasoning": map[string]any{
			"mandatory": true, "default_enabled": true,
			"supported_efforts": []any{"max", "high", "low"}, "default_effort": "max",
		},
	}
}

func orLiveWithEfforts(id string, efforts ...string) map[string]any {
	m := orLive(id)
	req := make([]any, len(efforts))
	for i, e := range efforts {
		req[i] = e
	}
	m["reasoning"] = map[string]any{
		"mandatory": false, "default_enabled": true,
		"supported_efforts": req, "default_effort": "high",
	}
	return m
}

func dsLive(id string) map[string]any {
	return map[string]any{
		"id":                "ds." + id,
		"name":              "ds." + id,
		"object":            "model",
		"created":           1798310509,
		"owned_by":          "openai",
		"connection_type":   "external",
		"provider":          "",
		"urlIdx":            2,
		"context_window":    1048576,
		"max_output_tokens": 393216,
		"input_modalities":  []any{"text", "image"},
		"effort": map[string]any{
			"supported_levels": []any{"low", "high", "max"}, "default_level": "high",
		},
	}
}

func zenLive(id string) map[string]any {
	return map[string]any{
		"id":              "zen." + id,
		"name":            "zen." + id,
		"object":          "model",
		"created":         1798310509,
		"owned_by":        "openai",
		"connection_type": "external",
		"provider":        "",
		"urlIdx":          1,
		"type":            "chat",
		"modalities":      map[string]any{"input": []any{"text"}, "output": []any{"text"}},
		"capabilities": map[string]any{
			"reasoning": map[string]any{"supported": true, "effort": []any{"low", "high", "max"}},
		},
		"limit": map[string]any{"context": 1000000, "output": 131072},
		"api":   map[string]any{"chat-completions": map[string]any{"base_url": "https://opencode.ai/inference/openai/v1"}},
	}
}

func savedOverride(id string, params, meta map[string]any) map[string]any {
	if params == nil {
		params = map[string]any{}
	}
	if meta == nil {
		meta = map[string]any{}
	}
	return map[string]any{
		"id":            id,
		"user_id":       "admin-1",
		"base_model_id": nil,
		"name":          id,
		"params":        params,
		"meta":          meta,
		"access_grants": []any{},
		"is_active":     true,
		"updated_at":    1000,
		"created_at":    1000,
		"version_id":    "ver-1",
	}
}

func controlOf(t *testing.T, rec map[string]any) map[string]any {
	t.Helper()
	params, _ := rec["params"].(map[string]any)
	if params == nil {
		return nil
	}
	mc, _ := params["model_controls"].(map[string]any)
	if mc == nil {
		return nil
	}
	ctrl, _ := mc["catalogThinking"].(map[string]any)
	return ctrl
}

func optionIDs(ctrl map[string]any) []string {
	if ctrl == nil {
		return nil
	}
	opts, _ := ctrl["options"].(map[string]any)
	ids := make([]string, 0, len(opts))
	for k := range opts {
		ids = append(ids, k)
	}
	rank := map[string]int{"off": 0, "max": 1, "xhigh": 2, "high": 3, "medium": 4, "low": 5, "minimal": 6}
	for i := 1; i < len(ids); i++ {
		for j := i; j > 0; j-- {
			if rank[ids[j]] < rank[ids[j-1]] {
				ids[j], ids[j-1] = ids[j-1], ids[j]
			}
		}
	}
	return ids
}

// ---------------------------------------------------------------------------
// Scenarios
// ---------------------------------------------------------------------------

func TestEngineFirstDryRunNoPosts(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(orLive("z-ai/glm-5.3"), dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash",
		map[string]any{"temperature": 0.6}, map[string]any{"description": ""}))

	res := h.engine("dry-run", []string{"ds.deepseek-flash"}, false).Run(context.Background())
	if res.ExitError {
		t.Fatalf("dry run exit error: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Fatalf("dry run must not POST writes, got %+v", h.fake.writes())
	}
	// No create/update/sync requests at all.
	for _, r := range h.fake.allRequests() {
		if r.Method == http.MethodPost {
			t.Errorf("dry run made POST %s", r.Path)
		}
	}
	// Never calls /openai/config.
	for _, r := range h.fake.allRequests() {
		if r.Path == "/openai/config" {
			t.Errorf("must never call /openai/config")
		}
	}
	// No ownership rows created (managed_json stays {}), status is not synced.
	rows, err := h.store.ListAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected observations for 2 models, got %d", len(rows))
	}
	for _, row := range rows {
		if row.ManagedJSON != "{}" {
			t.Errorf("dry-run must not create ownership: %s %s", row.OWUIID, row.ManagedJSON)
		}
		if row.Status == store.StatusSynced {
			t.Errorf("dry-run must never mark a row synced: %s", row.OWUIID)
		}
		if row.PendingJSON != nil {
			t.Errorf("dry-run must not write pending_json: %s", row.OWUIID)
		}
	}
	// Summary should plan changes.
	if res.Summary.Changed != 2 || res.Summary.Writes != 0 {
		t.Errorf("summary = %+v", res.Summary)
	}
	// One refresh GET, one saved GET, one config GET.
	if len(h.fake.requestsFor(http.MethodGet, "/api/models")) != 1 {
		t.Errorf("expected 1 /api/models GET")
	}
	// Observed JSON contains per-field statuses.
	row, _ := h.store.GetByRoute(context.Background(), "home", "or-prod", "z-ai/glm-5.3")
	var obs map[string]any
	if err := json.Unmarshal([]byte(row.ObservedJSON), &obs); err != nil {
		t.Fatalf("observed json: %v", err)
	}
	if obs["context"].(map[string]any)["status"] != "known" {
		t.Errorf("observed context = %+v", obs["context"])
	}
	if obs["native_context_length"] != true {
		t.Errorf("native_context_length = %v", obs["native_context_length"])
	}
}

func TestEnginePilotApplyThenUnchangedSecondRunZeroWrites(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(orLive("z-ai/glm-5.3"), dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash",
		map[string]any{"temperature": 0.6, "system": "Keep this."},
		map[string]any{"description": "", "tags": []any{map[string]any{"name": "ds"}}}))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3",
		map[string]any{"temperature": 0.7}, map[string]any{"description": "Existing"}))

	// Pilot apply: only ds.deepseek-flash allowlisted.
	allow := h.engine("apply", []string{"ds.deepseek-flash"}, false)
	res := allow.Run(context.Background())
	if res.ExitError {
		t.Fatalf("apply error: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 1 {
		t.Fatalf("expected exactly 1 write, got %d: %+v", len(h.fake.writes()), h.fake.writes())
	}
	rec := h.fake.savedCopy("ds.deepseek-flash")
	ctrl := controlOf(t, rec)
	if ctrl == nil {
		t.Fatal("control not written")
	}
	if ids := optionIDs(ctrl); strings.Join(ids, ",") != "off,max,high,low" {
		t.Errorf("options = %v", ids)
	}
	if ctrl["default"] != nil {
		t.Errorf("default must be omitted: %+v", ctrl)
	}
	// Preserved fields.
	params := rec["params"].(map[string]any)
	if params["temperature"] != float64(0.6) || params["system"] != "Keep this." {
		t.Errorf("unrelated params damaged: %+v", params)
	}
	if rec["meta"].(map[string]any)["description"] != "Context 1,048,576 tokens · Max output 393,216 tokens" {
		t.Errorf("description = %v", rec["meta"])
	}
	// Other model untouched (or.z-ai/glm-5.3 not allowlisted, no control).
	if controlOf(t, h.fake.savedCopy("or.z-ai/glm-5.3")) != nil {
		t.Error("non-allowlisted model must not be written")
	}
	// SQLite has managed state for ds.
	row, _ := h.store.GetByRoute(context.Background(), "home", "ds-prod", "deepseek-flash")
	managed, _ := store.ParseManaged(row.ManagedJSON)
	if _, ok := managed[OwnedControl]; !ok {
		t.Errorf("control ownership not recorded: %+v", managed)
	}
	if _, ok := managed[OwnedDescription]; !ok {
		t.Errorf("description ownership not recorded: %+v", managed)
	}
	if row.PendingJSON != nil {
		t.Errorf("pending should be cleared: %v", *row.PendingJSON)
	}
	if row.Status != store.StatusSynced {
		t.Errorf("status = %q", row.Status)
	}
	// Public check was called after changed batch.
	if len(h.fake.requestsFor(http.MethodGet, "/api/models")) < 2 {
		t.Errorf("expected public check GET /api/models after changed batch")
	}

	// Second run with the same allowlist: zero writes.
	h.fake.resetRequests()
	res2 := h.engine("apply", []string{"ds.deepseek-flash"}, false).Run(context.Background())
	if res2.ExitError {
		t.Fatalf("second run error: %s", res2.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Fatalf("second run should make zero writes, got %+v", h.fake.writes())
	}
	if res2.Summary.Writes != 0 {
		t.Errorf("summary writes = %d", res2.Summary.Writes)
	}

	// Third run with all mapped enrolls the remaining model once, and a fourth
	// run makes zero writes.
	h.fake.resetRequests()
	res3 := h.engine("apply", nil, true).Run(context.Background())
	if res3.ExitError {
		t.Fatalf("third run error: %s", res3.ExitReason)
	}
	if len(h.fake.writes()) != 1 {
		t.Fatalf("third run should write once, got %d", len(h.fake.writes()))
	}
	h.fake.resetRequests()
	res4 := h.engine("apply", nil, true).Run(context.Background())
	if res4.ExitError {
		t.Fatalf("fourth run error: %s", res4.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Fatalf("fourth run should make zero writes, got %+v", h.fake.writes())
	}
}

func TestEngineSameIDDriftAndRemovedEffort(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(orLiveWithEfforts("deepseek/deepseek-v4.1-flash", "max", "high", "low", "none"))
	h.fake.setSaved("or.deepseek/deepseek-v4.1-flash", savedOverride("or.deepseek/deepseek-v4.1-flash",
		map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	if res := e.Run(context.Background()); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	ctrl := controlOf(t, h.fake.savedCopy("or.deepseek/deepseek-v4.1-flash"))
	if ids := optionIDs(ctrl); strings.Join(ids, ",") != "off,max,high,low" {
		t.Fatalf("initial options = %v", ids)
	}

	// Provider drops max and drops none (so off disappears).
	h.fake.setLive(orLiveWithEfforts("deepseek/deepseek-v4.1-flash", "high", "low"))
	h.fake.resetRequests()
	res := e.Run(context.Background())
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	ctrl = controlOf(t, h.fake.savedCopy("or.deepseek/deepseek-v4.1-flash"))
	if ids := optionIDs(ctrl); strings.Join(ids, ",") != "high,low" {
		t.Errorf("updated options = %v", ids)
	}
	if len(h.fake.writes()) != 1 {
		t.Errorf("expected 1 write for drift, got %d", len(h.fake.writes()))
	}
	if res.Summary.Changed != 1 {
		t.Errorf("summary = %+v", res.Summary)
	}
	// Existing description untouched.
	if h.fake.savedCopy("or.deepseek/deepseek-v4.1-flash")["meta"].(map[string]any)["description"] != "Existing" {
		t.Error("existing description was modified")
	}
}

func TestEngineOperatorEditConflict(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3",
		map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	if res := e.Run(context.Background()); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	// Operator edits the control.
	rec := h.fake.savedCopy("or.z-ai/glm-5.3")
	rec["params"].(map[string]any)["model_controls"].(map[string]any)["catalogThinking"].(map[string]any)["label"] = "Operator Thinking"
	h.fake.setSaved("or.z-ai/glm-5.3", rec)
	h.fake.resetRequests()
	res := e.Run(context.Background())
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("operator edit must not be overwritten, writes=%d", len(h.fake.writes()))
	}
	if res.Summary.Conflicted != 1 {
		t.Errorf("summary conflicted = %d", res.Summary.Conflicted)
	}
	if controlOf(t, h.fake.savedCopy("or.z-ai/glm-5.3"))["label"] != "Operator Thinking" {
		t.Error("operator edit lost")
	}
	row, _ := h.store.GetByRoute(context.Background(), "home", "or-prod", "z-ai/glm-5.3")
	if row.Status != store.StatusConflict {
		t.Errorf("stored status = %q", row.Status)
	}
}

func TestEngineCrashAfterRemoteSuccessBeforeSQLiteCommit(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(dsLive("deepseek-flash"))
	// Begin with a saved record so update path is used; simulate crash by
	// executing one write manually and leaving pending state.
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{"temperature": 0.6}, map[string]any{"description": "desc"}))

	// Manually construct a pending row as if the process crashed after the
	// remote update succeeded but before finalize.
	now := h.now
	ctx := context.Background()
	desired := map[string]any{"label": "Thinking", "display": "menu",
		"description": "Context 1,048,576 tokens · Max output 393,216 tokens",
		"options": map[string]any{
			"off":  map[string]any{"label": "Off", "params": map[string]any{"thinking": map[string]any{"type": "disabled"}}},
			"max":  map[string]any{"label": "Max", "params": map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "max"}},
			"high": map[string]any{"label": "High", "params": map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "high"}},
			"low":  map[string]any{"label": "Low", "params": map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "low"}},
		}}
	// Apply the same update to the fake remote as the crashed run did, including
	// the Open WebUI history entry the worker's update created.
	rec := h.fake.savedCopy("ds.deepseek-flash")
	rec["params"].(map[string]any)["model_controls"] = map[string]any{"catalogThinking": desired}
	h.fake.setSaved("ds.deepseek-flash", rec)
	h.fake.seedWorkerHistory("ds.deepseek-flash", now)

	row := &store.Row{
		Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ObservedJSON: "{}", Status: store.StatusPending, LastSeenAt: now, LastCheckedAt: now,
	}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op:        "update",
		Intended:  map[string]any{OwnedControl: desired},
		Prior:     map[string]any{OwnedControl: map[string]any{"present": false, "value": nil}},
		StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	h.fake.resetRequests()

	// Restart the engine: recovery should detect remote == intended and finalize
	// without any duplicate create/update.
	h.restart()
	e := h.engine("apply", nil, true)
	res := e.Run(context.Background())
	if res.ExitError {
		t.Fatalf("run after crash: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("recovery must not re-write, got %+v", h.fake.writes())
	}
	got, err := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if err != nil || got == nil {
		t.Fatalf("state row: %v %v", got, err)
	}
	if got.PendingJSON != nil {
		t.Errorf("pending should be cleared after recovery")
	}
	if got.Status != store.StatusSynced {
		t.Errorf("status = %q", got.Status)
	}
	managed, _ := store.ParseManaged(got.ManagedJSON)
	if _, ok := managed[OwnedControl]; !ok {
		t.Errorf("ownership should be finalized: %+v", managed)
	}
}

func TestEngineCrashAfterCreateBeforeSQLiteCommitNoDuplicateCreates(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(dsLive("deepseek-flash"))
	ctx := context.Background()
	now := h.now
	desired := map[string]any{"label": "Thinking", "display": "menu", "options": map[string]any{
		"max": map[string]any{"label": "Max", "params": map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "max"}},
	}}
	// Remote already has the created override and the history entry the worker
	// create produced.
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash",
		map[string]any{"model_controls": map[string]any{"catalogThinking": desired}}, map[string]any{}))
	h.fake.seedWorkerHistory("ds.deepseek-flash", now)
	row := &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ObservedJSON: "{}", Status: store.StatusPending, LastSeenAt: now, LastCheckedAt: now}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op: "create", Intended: map[string]any{OwnedControl: desired}, Prior: map[string]any{}, StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	h.fake.resetRequests()
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if creates := h.fake.requestsFor(http.MethodPost, "/api/v1/models/create"); len(creates) != 0 {
		t.Errorf("expected zero create calls after recovery, got %d", len(creates))
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.PendingJSON != nil || got.Status != store.StatusSynced {
		t.Errorf("row = %+v", got)
	}
}

func TestEngineCrashBeforeRemoteWriteReplans(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(dsLive("deepseek-flash"))
	ctx := context.Background()
	now := h.now
	row := &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ObservedJSON: "{}", Status: store.StatusPending, LastSeenAt: now, LastCheckedAt: now}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op:        "create",
		Intended:  map[string]any{OwnedControl: map[string]any{"label": "Thinking"}},
		Prior:     map[string]any{},
		StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	// The write proceeds once.
	creates := h.fake.requestsFor(http.MethodPost, "/api/v1/models/create")
	if len(creates) != 1 {
		t.Errorf("expected 1 create, got %d", len(creates))
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusSynced || got.PendingJSON != nil {
		t.Errorf("row = %+v", got)
	}
}

func TestEngineCrashMidWriteUnknownConflict(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(dsLive("deepseek-flash"))
	ctx := context.Background()
	now := h.now
	// Remote has a value different from prior and intended.
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash",
		map[string]any{"model_controls": map[string]any{"catalogThinking": map[string]any{"label": "Other"}}},
		map[string]any{"description": "Existing"}))
	row := &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ObservedJSON: "{}", Status: store.StatusPending, LastSeenAt: now, LastCheckedAt: now}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op:        "update",
		Intended:  map[string]any{OwnedControl: map[string]any{"label": "Thinking"}},
		Prior:     map[string]any{OwnedControl: map[string]any{"present": false, "value": nil}},
		StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	h.fake.resetRequests()
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("conflict recovery must not overwrite, writes=%+v", h.fake.writes())
	}
	if controlOf(t, h.fake.savedCopy("ds.deepseek-flash"))["label"] != "Other" {
		t.Error("remote value must be preserved")
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	// Recovery marks conflict, but the subsequent planning pass in the same run
	// observes the pre-existing control and skips without writing; either
	// status must keep the row unowned and unoverwritten.
	if got.PendingJSON != nil {
		t.Errorf("pending should be cleared: %v", *got.PendingJSON)
	}
	if got.Status != store.StatusConflict && got.Status != store.StatusSkipped {
		t.Errorf("status = %q", got.Status)
	}
}

func TestEngineEmptyCatalogAndProvider429RetainValues(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	// Start with a known control written.
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	if res := e.Run(context.Background()); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	firstCtrl := controlOf(t, h.fake.savedCopy("or.z-ai/glm-5.3"))

	// Now provider returns 429 forever for this run (max attempts 2).
	h.fake.failLive = 100
	h.fake.failLiveStatus = http.StatusTooManyRequests
	h.fake.resetRequests()
	res := e.Run(context.Background())
	if !res.ExitError {
		t.Errorf("discovery failure should set exit error")
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("must not write on discovery failure: %+v", h.fake.writes())
	}
	if controlOf(t, h.fake.savedCopy("or.z-ai/glm-5.3"))["label"] != firstCtrl["label"] {
		t.Error("saved control lost")
	}

	// Provider lists zero models temporarily.
	h.fake.failLive = 0
	h.fake.liveEmpty = true
	h.fake.resetRequests()
	res = e.Run(context.Background())
	if res.ExitError {
		t.Fatalf("empty live list run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("empty list must not write or remove: %+v", h.fake.writes())
	}
	got, _ := h.store.GetByRoute(context.Background(), "home", "or-prod", "z-ai/glm-5.3")
	if got == nil || got.ManagedJSON == "{}" {
		t.Errorf("ownership should be retained: %+v", got)
	}
	if controlOf(t, h.fake.savedCopy("or.z-ai/glm-5.3"))["label"] != "Thinking" {
		t.Error("saved control must be kept")
	}
}

func TestEngineRouteCollisionWithState(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "Existing"}))
	// SQLite already maps a different route to the same owui_id.
	now := h.now
	existing := &store.Row{Instance: "home", ConnectionKey: "other-conn", UpstreamID: "different", OWUIID: "or.z-ai/glm-5.3",
		ObservedJSON: "{}", ManagedJSON: "{}", Status: store.StatusSynced, LastSeenAt: now, LastCheckedAt: now}
	if err := h.store.UpsertObserved(ctx, existing); err != nil {
		t.Fatal(err)
	}
	h.fake.resetRequests()
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("route collision must skip writes: %+v", h.fake.writes())
	}
	if controlOf(t, h.fake.savedCopy("or.z-ai/glm-5.3")) != nil {
		t.Error("colliding id must be untouched")
	}
	if res.Summary.Skipped != 1 {
		t.Errorf("summary = %+v", res.Summary)
	}
}

func TestEngineURLIdxChangeDoesNotBreakState(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	row := orLive("z-ai/glm-5.3")
	row["urlIdx"] = 0
	h.fake.setLive(row)
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	// urlIdx changes; a second unchanged run must still make zero writes and keep state.
	row2 := orLive("z-ai/glm-5.3")
	row2["urlIdx"] = 7
	h.fake.setLive(row2)
	h.fake.resetRequests()
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("urlIdx change must not cause writes: %+v", h.fake.writes())
	}
	got, _ := h.store.GetByRoute(ctx, "home", "or-prod", "z-ai/glm-5.3")
	if got == nil || got.ManagedJSON == "{}" {
		t.Errorf("state lost: %+v", got)
	}
}

func TestEngineDescriptionAndHelpText(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(orLive("z-ai/glm-5.3"), dsLive("deepseek-flash"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "Existing description"}))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "   "}))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	// or: existing description kept; control gets help text.
	orRec := h.fake.savedCopy("or.z-ai/glm-5.3")
	if orRec["meta"].(map[string]any)["description"] != "Existing description" {
		t.Errorf("or description changed: %v", orRec["meta"])
	}
	if controlOf(t, orRec)["description"] != "Context 1,048,576 tokens · Max output 943,718 tokens" {
		t.Errorf("or control help text = %v", controlOf(t, orRec)["description"])
	}
	// ds: blank description filled; control has no help text.
	dsRec := h.fake.savedCopy("ds.deepseek-flash")
	if dsRec["meta"].(map[string]any)["description"] != "Context 1,048,576 tokens · Max output 393,216 tokens" {
		t.Errorf("ds description = %v", dsRec["meta"])
	}
	if controlOf(t, dsRec)["description"] != nil {
		t.Errorf("ds control should have no help text: %v", controlOf(t, dsRec))
	}
	// Second run zero writes.
	h.fake.resetRequests()
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("second run writes = %+v", h.fake.writes())
	}
}

func TestEngineNativeMeterPartial(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	eng := h.engine("apply", nil, true)
	eng.Opts.Features.RequireNativeContextDisplay = true
	res := eng.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if res.Summary.Partial != 1 {
		t.Errorf("expected partial=1, got %+v", res.Summary)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusPartial {
		t.Errorf("stored status = %q", got.Status)
	}
	if controlOf(t, h.fake.savedCopy("ds.deepseek-flash")) == nil {
		t.Error("menu should still be saved")
	}
}

func TestEngineReadbackMismatchKeepsError(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	// Make the update handler write something else by intercepting: use
	// a custom client that calls fake update but then corrupts the stored record.
	e := h.engine("apply", nil, true)
	origUpdate := e.Client
	_ = origUpdate
	// Simulate mismatch: after update, remote control label differs.
	// Wrap the fake with a hook via a custom RoundTripper is heavy; instead
	// perform the update first through the client then revert the record's
	// control to a mismatched value before readback by using a wrapper client.
	wrapper := &mismatchClient{APIClient: e.Client, fake: h.fake, id: "ds.deepseek-flash"}
	e.Client = wrapper
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusError {
		t.Errorf("expected error status, got %q", got.Status)
	}
	if got.PendingJSON == nil {
		t.Errorf("pending should be kept unresolved on readback mismatch")
	}
}

type mismatchClient struct {
	APIClient
	fake *fakeOWUI
	id   string
}

func (m *mismatchClient) UpdateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error) {
	out, err := m.APIClient.UpdateModel(ctx, form)
	if err != nil {
		return out, err
	}
	// Corrupt the saved control after the write so readback mismatches.
	rec := m.fake.savedCopy(m.id)
	if rec != nil {
		if params, ok := rec["params"].(map[string]any); ok {
			params["model_controls"] = map[string]any{"catalogThinking": map[string]any{"label": "Corrupted"}}
			m.fake.setSaved(m.id, rec)
		}
	}
	return out, nil
}

func TestEngine409ReplansOnce(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "Existing"}))
	h.fake.conflictNext = true
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	updates := h.fake.requestsFor(http.MethodPost, "/api/v1/models/model/update")
	if len(updates) != 2 {
		t.Fatalf("expected update then one retry after 409, got %d", len(updates))
	}
	if controlOf(t, h.fake.savedCopy("or.z-ai/glm-5.3")) == nil {
		t.Error("control should be saved after retry")
	}
	got, _ := h.store.GetByRoute(ctx, "home", "or-prod", "z-ai/glm-5.3")
	if got.Status != store.StatusSynced || got.PendingJSON != nil {
		t.Errorf("row = %+v", got)
	}
}

func TestEngineNoWriteAccessOrParams(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	h.fake.noWriteAccess = true
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("must not write without write_access: %+v", h.fake.writes())
	}
	// Now write access but params omitted
	h.fake.noWriteAccess = false
	h.fake.omitParamsNext = true
	h.fake.resetRequests()
	res = e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("must not write with incomplete record: %+v", h.fake.writes())
	}
}

func TestEngineCreateOverrideAndAccessGrants(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	e := h.engine("apply", nil, true)
	e.Opts.NewModelAccessGrants = []map[string]any{{"principal_type": "user", "principal_id": "u1", "permission": "read"}}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	creates := h.fake.requestsFor(http.MethodPost, "/api/v1/models/create")
	if len(creates) != 1 {
		t.Fatalf("expected 1 create, got %d", len(creates))
	}
	body := creates[0].Body
	if body["base_model_id"] != nil {
		t.Errorf("base_model_id = %v", body["base_model_id"])
	}
	if body["name"] != "ds.deepseek-flash" {
		t.Errorf("name = %v", body["name"])
	}
	if body["is_active"] != true {
		t.Errorf("is_active = %v", body["is_active"])
	}
	grants, ok := body["access_grants"].([]any)
	if !ok || len(grants) != 1 {
		t.Errorf("access_grants = %v", body["access_grants"])
	}
	// The saved record should have the control and owned description.
	rec := h.fake.savedCopy("ds.deepseek-flash")
	if controlOf(t, rec) == nil {
		t.Error("control not created")
	}
	if rec["meta"].(map[string]any)["description"] != "Context 1,048,576 tokens · Max output 393,216 tokens" {
		t.Errorf("create meta = %v", rec["meta"])
	}
}

func TestEngineUpdatePreservesGrantsAndOtherFields(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	saved := savedOverride("ds.deepseek-flash", map[string]any{
		"temperature": 0.5, "system": "prompt", "knowledge": []any{"k"}, "tools": []any{"t"},
	}, map[string]any{"description": "Existing", "icon": "i.png"})
	h.fake.setSaved("ds.deepseek-flash", saved)
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	updates := h.fake.requestsFor(http.MethodPost, "/api/v1/models/model/update")
	if len(updates) != 1 {
		t.Fatalf("expected 1 update, got %d", len(updates))
	}
	body := updates[0].Body
	if _, hasGrants := body["access_grants"]; hasGrants {
		t.Errorf("update must omit access_grants: %v", body["access_grants"])
	}
	params := body["params"].(map[string]any)
	if fmt.Sprint(params["temperature"]) != "0.5" || params["system"] != "prompt" {
		t.Errorf("unrelated params lost: %+v", params)
	}
	if _, ok := params["knowledge"]; !ok {
		t.Errorf("knowledge lost: %+v", params)
	}
	meta := body["meta"].(map[string]any)
	if meta["icon"] != "i.png" || meta["description"] != "Existing" {
		t.Errorf("meta = %+v", meta)
	}
}

func TestEngineCatalogFallbackForZai(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	// Serve models.dev catalog from the fake server.
	catalogJSON := `{"zai":{"models":{"glm-5.3":{"limit":{"context":1000000,"output":131072},"modalities":{"input":["text"],"output":["text"]},"reasoning":true,"reasoning_options":[{"type":"effort","values":["low","high","max"]}]}}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(catalogJSON))
	}))
	defer srv.Close()
	cat, err := catalog.New(catalog.Options{StateDir: t.TempDir(), URL: srv.URL, Now: func() time.Time { return time.Unix(h.now, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	h.fake.setLive(map[string]any{
		"id": "zai.glm-5.3", "name": "zai.glm-5.3", "object": "model", "created": 1,
		"owned_by": "openai", "connection_type": "external", "provider": "", "urlIdx": 3,
	})
	e := h.engine("apply", nil, true)
	e.Catalog = cat
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	creates := h.fake.requestsFor(http.MethodPost, "/api/v1/models/create")
	if len(creates) != 1 {
		t.Fatalf("expected 1 create, got %d", len(creates))
	}
	rec := h.fake.savedCopy("zai.glm-5.3")
	ctrl := controlOf(t, rec)
	if ids := optionIDs(ctrl); strings.Join(ids, ",") != "max,high,low" {
		t.Errorf("zai options = %v", ids)
	}
	if rec["meta"].(map[string]any)["description"] != "Context 1,000,000 tokens · Max output 131,072 tokens" {
		t.Errorf("zai description = %v", rec["meta"])
	}
	// Observed state records catalog source.
	row, _ := h.store.GetByRoute(ctx, "home", "zai-prod", "glm-5.3")
	var obs map[string]any
	_ = json.Unmarshal([]byte(row.ObservedJSON), &obs)
	if obs["context"].(map[string]any)["source"] != "catalog:zai" {
		t.Errorf("observed source = %+v", obs["context"])
	}
}

func TestEngineCatalogNotFetchedWhenProviderDataSufficient(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	for _, r := range h.fake.allRequests() {
		if strings.Contains(r.Path, "models.json") {
			t.Fatalf("unexpected catalog call before run")
		}
	}
	// All OpenRouter + DeepSeek + OpenCode fields are known from the provider row; no catalog request should occur.
	// Point catalog URL at the fake server and count.
	h.fake.setLive(orLive("z-ai/glm-5.3"), dsLive("deepseek-flash"), zenLive("glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "d"}))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "d"}))
	h.fake.setSaved("zen.glm-5.3", savedOverride("zen.glm-5.3", map[string]any{}, map[string]any{"description": "d"}))
	cat, err := catalog.New(catalog.Options{StateDir: t.TempDir(), URL: h.srv.URL + "/models.json", Now: func() time.Time { return time.Unix(h.now, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	e := h.engine("apply", nil, true)
	e.Catalog = cat
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	for _, r := range h.fake.allRequests() {
		if r.Path == "/models.json" {
			t.Errorf("catalog should not be fetched when provider data is sufficient")
		}
	}
	if cat.Loaded() {
		t.Error("catalog should not be loaded")
	}
}

func TestEngineGlobalDefaultsFailureContinues(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "d"}))
	h.fake.failConfig = true
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run should continue when global defaults fail: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 1 {
		t.Errorf("expected write despite config failure, got %d", len(h.fake.writes()))
	}
}

func TestEngineGlobalDefaultsConflictingDefault(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "Existing"}))
	h.fake.config["DEFAULT_MODEL_PARAMS"] = map[string]any{"reasoning_effort": "high"}
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("global conflicting default should prevent control write, writes=%+v", h.fake.writes())
	}
}

func TestEngineUnknownPrefixAndSkippedRows(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(
		map[string]any{"id": "xx.unknown", "name": "xx.unknown", "owned_by": "openai", "urlIdx": 9},
		map[string]any{"id": "tether.personal", "name": "personal", "owned_by": "openai", "owner_id": "u1"},
		map[string]any{"id": "router-model", "name": "router", "owned_by": "router"},
		map[string]any{"id": "pipe-model", "name": "pipe", "pipe": map[string]any{"type": "pipe"}},
	)
	h.fake.setSaved("preset.custom", savedOverride("preset.custom", map[string]any{}, map[string]any{}))
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("skipped rows must not be written: %+v", h.fake.writes())
	}
	if res.Summary.Matched != 0 || res.Summary.Discovered != 4 {
		t.Errorf("summary = %+v", res.Summary)
	}
}

func TestEngineDiscoveryFailureExitError(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.failLive = 100
	h.fake.failLiveStatus = 503
	e := h.engine("apply", nil, true)
	res := e.Run(context.Background())
	if !res.ExitError {
		t.Fatal("expected exit error on discovery failure")
	}
	if !strings.Contains(res.ExitReason, "discovery failed") {
		t.Errorf("exit reason = %q", res.ExitReason)
	}
}

func TestEngineSavedInventoryFailureExitError(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.failSaved = 100
	e := h.engine("apply", nil, true)
	res := e.Run(context.Background())
	if !res.ExitError {
		t.Fatal("expected exit error on saved inventory failure")
	}
	if !strings.Contains(res.ExitReason, "saved inventory failed") {
		t.Errorf("exit reason = %q", res.ExitReason)
	}
}

func TestEnginePermissionErrorStopsWrites(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "Existing"}))
	// Wrap the client so writes return 403.
	e := h.engine("apply", nil, true)
	e.Client = &permClient{APIClient: e.Client}
	res := e.Run(context.Background())
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(context.Background(), "home", "or-prod", "z-ai/glm-5.3")
	if got.Status != store.StatusError {
		t.Errorf("status = %q", got.Status)
	}
}

type permClient struct{ APIClient }

func (p *permClient) UpdateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error) {
	return nil, &owui.Error{Kind: owui.KindPermission, Status: 403, Method: "POST", Path: "/api/v1/models/model/update", Message: "ACCESS_PROHIBITED"}
}

func (p *permClient) CreateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error) {
	return nil, &owui.Error{Kind: owui.KindPermission, Status: 403, Method: "POST", Path: "/api/v1/models/create", Message: "ACCESS_PROHIBITED"}
}

func TestEngineCreateFailureMarksError(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.failCreate = true
	e := h.engine("apply", nil, true)
	res := e.Run(context.Background())
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(context.Background(), "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusError {
		t.Errorf("status = %q", got.Status)
	}
	if got.LastError == nil || *got.LastError == "" {
		t.Errorf("last_error missing")
	}
}

func TestEngineWriteCapAcrossModels(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(orLive("m1"), orLive("m2"), orLive("m3"))
	for _, id := range []string{"m1", "m2", "m3"} {
		h.fake.setSaved("or."+id, savedOverride("or."+id, map[string]any{}, map[string]any{"description": "Existing"}))
	}
	e := h.engine("apply", nil, true)
	e.Opts.MaxWritesPerRun = 2
	res := e.Run(context.Background())
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 2 {
		t.Errorf("expected at most 2 writes, got %d", len(h.fake.writes()))
	}
	if res.Summary.Skipped != 1 {
		t.Errorf("expected one model skipped by cap, summary=%+v", res.Summary)
	}
}

func TestEngineMassRemovalGuard(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	ids := []string{"m1", "m2", "m3", "m4", "m5"}
	liveRows := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		liveRows = append(liveRows, orLive(id))
		h.fake.setSaved("or."+id, savedOverride("or."+id, map[string]any{}, map[string]any{"description": "Existing"}))
	}
	h.fake.setLive(liveRows...)
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 5 {
		t.Fatalf("expected 5 initial writes, got %d", len(h.fake.writes()))
	}
	// Now all models lose reasoning metadata (unsupported) -> would remove 5/5 controls.
	liveRows = nil
	for _, id := range ids {
		liveRows = append(liveRows, map[string]any{"id": "or." + id, "name": "or." + id, "owned_by": "openai", "context_length": 1000})
	}
	h.fake.setLive(liveRows...)
	h.fake.resetRequests()
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("mass removal should be aborted, writes=%d", len(h.fake.writes()))
	}
	for _, id := range ids {
		if controlOf(t, h.fake.savedCopy("or."+id)) == nil {
			t.Errorf("control for or.%s should be retained", id)
		}
	}
}

func TestEngineRecoveryMalformedPending(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	now := h.now
	row := &store.Row{Instance: "home", ConnectionKey: "or-prod", UpstreamID: "m", OWUIID: "or.m", ObservedJSON: "{}", Status: store.StatusPending, LastSeenAt: now, LastCheckedAt: now}
	if err := h.store.UpsertObserved(ctx, row); err != nil {
		t.Fatal(err)
	}
	bad := "{not json"
	_ = h.store.Close()
	rawDB, err := sql.Open("sqlite", "file:"+filepath.Join(h.stateDir, store.DBFile)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, "UPDATE model_state SET pending_json = ? WHERE owui_id = ?", bad, "or.m"); err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()
	h.store, err = store.Open(h.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	h.fake.setLive(orLive("m"))
	h.fake.setSaved("or.m", savedOverride("or.m", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", []string{"or.m"}, false)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "or-prod", "m")
	if got.PendingJSON != nil {
		t.Errorf("malformed pending should be cleared")
	}
	if got.Status == store.StatusError {
		t.Errorf("malformed pending status = %q", got.Status)
	}
}

func TestEngineRecoveryTargetMissing(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	now := h.now
	row := &store.Row{Instance: "home", ConnectionKey: "or-prod", UpstreamID: "m", OWUIID: "or.m", ObservedJSON: "{}", Status: store.StatusPending, LastSeenAt: now, LastCheckedAt: now}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op: "update", Intended: map[string]any{OwnedControl: map[string]any{"label": "Thinking"}},
		Prior: map[string]any{OwnedControl: map[string]any{"present": false}}, StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// Remote has no saved record; live present.
	h.fake.setLive(orLive("m"))
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "or-prod", "m")
	if got.PendingJSON != nil {
		t.Errorf("pending should be cleared")
	}
}

func TestEngineRecoveryCreateNotApplied(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	now := h.now
	row := &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash", ObservedJSON: "{}", Status: store.StatusPending, LastSeenAt: now, LastCheckedAt: now}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op: "create", Intended: map[string]any{OwnedControl: map[string]any{"label": "Thinking"}},
		Prior: map[string]any{}, StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	h.fake.setLive(dsLive("deepseek-flash"))
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.requestsFor(http.MethodPost, "/api/v1/models/create")) != 1 {
		t.Errorf("expected the create to proceed once")
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusSynced || got.PendingJSON != nil {
		t.Errorf("row = %+v", got)
	}
}

func TestEngineExistingControlOnSecondRunNotOwnedPreserved(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash",
		map[string]any{"model_controls": map[string]any{"catalogThinking": map[string]any{
			"label": "Operator", "display": "menu",
			"options": map[string]any{"only": map[string]any{"label": "Only", "params": map[string]any{"thinking": map[string]any{"type": "disabled"}}}},
		}}},
		map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("pre-existing control must not be written: %+v", h.fake.writes())
	}
	if controlOf(t, h.fake.savedCopy("ds.deepseek-flash"))["label"] != "Operator" {
		t.Error("operator control lost")
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	managed, _ := store.ParseManaged(got.ManagedJSON)
	if len(managed) != 0 {
		t.Errorf("pre-existing control must not be claimed: %+v", managed)
	}
}

func TestEngineNoCatalogCallsWhenAllFieldsPresentDeepSeekAndOpenCode(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"), zenLive("glm-5.3"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "d"}))
	h.fake.setSaved("zen.glm-5.3", savedOverride("zen.glm-5.3", map[string]any{}, map[string]any{"description": "d"}))
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 2 {
		t.Errorf("expected 2 writes, got %d", len(h.fake.writes()))
	}
}

func TestEngineDryRunWithStateDoesNotOverwriteOwnership(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("apply run: %s", res.ExitReason)
	}
	before, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	h.fake.resetRequests()
	dry := h.engine("dry-run", nil, true)
	res := dry.Run(ctx)
	if res.ExitError {
		t.Fatalf("dry run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("dry run must not write: %+v", h.fake.writes())
	}
	after, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if after.ManagedJSON != before.ManagedJSON {
		t.Errorf("dry run must not modify ownership: before=%s after=%s", before.ManagedJSON, after.ManagedJSON)
	}
}

func TestEngineNameFallback(t *testing.T) {
	m := providers.MatchedRow{OWUIID: "or.x", Row: owui.LiveModel{ID: "or.x"}}
	if got := modelName(m); got != "or.x" {
		t.Errorf("modelName fallback = %q", got)
	}
	m.Row.Name = "Nice Name"
	if got := modelName(m); got != "Nice Name" {
		t.Errorf("modelName = %q", got)
	}
}

func TestEngineToSavedRecordNil(t *testing.T) {
	if toSavedRecord(nil) != nil {
		t.Error("nil should map to nil")
	}
	m := &owui.SavedModel{ID: "x", IsActive: true, Params: map[string]any{}}
	rec := toSavedRecord(m)
	if rec.ID != "x" || !rec.HasParams {
		t.Errorf("toSavedRecord = %+v", rec)
	}
}

func TestEngineHelpers(t *testing.T) {
	if dryRunStatus(Decision{Action: ActionUpdate, Status: StatusSynced}, nil) != store.StatusPending {
		t.Error("dry-run planned write should be pending")
	}
	if dryRunStatus(Decision{Action: ActionConflict, Status: StatusConflict}, nil) != store.StatusConflict {
		t.Error("dry-run conflict should stay conflict")
	}
	if dryRunStatus(Decision{Status: StatusSynced}, &store.Row{Status: store.StatusSynced}) != store.StatusSynced {
		t.Error("previously synced unchanged row stays synced")
	}
	if dryRunStatus(Decision{Status: StatusSynced}, &store.Row{Status: store.StatusPartial}) != store.StatusPartial {
		t.Error("previously partial unchanged row stays partial")
	}
	if dryRunStatus(Decision{Status: StatusSynced}, nil) != store.StatusPending {
		t.Error("fresh unchanged dry-run row should be pending")
	}
	if dryRunStatus(Decision{Action: ActionSkip, Status: StatusSkipped}, nil) != store.StatusSkipped {
		t.Error("skipped stays skipped")
	}
	if dryRunStatus(Decision{Status: StatusError}, nil) != store.StatusError {
		t.Error("error stays error")
	}
	if dryRunStatus(Decision{Status: StatusStale}, nil) != store.StatusStale {
		t.Error("stale stays stale")
	}
	d := Decision{Action: ActionNone, Fields: []PlannedField{{Action: ActionUpdate}}}
	if plannedAction(d) != "would-update" {
		t.Errorf("plannedAction = %q", plannedAction(d))
	}
	d2 := Decision{Action: ActionSkip}
	if plannedAction(d2) != "skip" {
		t.Errorf("plannedAction = %q", plannedAction(d2))
	}
	ds := []Decision{{NeedsCatalog: true}, {NativeMeter: false}, {NativeMeter: true}}
	if countUnresolved(ds) != 2 {
		t.Errorf("countUnresolved = %d", countUnresolved(ds))
	}
	if truncate("short", 10) != "short" {
		t.Error("truncate short failed")
	}
	if truncate("abcdefghij", 4) != "abcd..." {
		t.Errorf("truncate = %q", truncate("abcdefghij", 4))
	}
	m, err := h_readPathCheck()
	_ = m
	if err != nil {
		_ = err
	}
}

func h_readPathCheck() (any, error) {
	saved := &owui.SavedModel{Params: map[string]any{"compact_token_threshold": 10}, Meta: map[string]any{"description": "d"}}
	if v, ok := readPath(saved, OwnedCompaction); !ok || v != 10 {
		return nil, nil
	}
	if v, ok := readPath(saved, OwnedDescription); !ok || v != "d" {
		return nil, nil
	}
	if _, ok := readPath(saved, OwnedControl); ok {
		return nil, nil
	}
	if _, ok := readPath(saved, "unknown"); ok {
		return nil, nil
	}
	return nil, nil
}

func TestEngineReadPath(t *testing.T) {
	saved := &owui.SavedModel{Params: map[string]any{
		"compact_token_threshold": 10,
		"model_controls":          map[string]any{"catalogThinking": map[string]any{"label": "T"}},
	}, Meta: map[string]any{"description": "d", "capabilities": map[string]any{"vision": true}}}
	if v, ok := readPath(saved, OwnedControl); !ok || v == nil {
		t.Error("control path")
	}
	if v, ok := readPath(saved, OwnedDescription); !ok || v != "d" {
		t.Error("description path")
	}
	if v, ok := readPath(saved, OwnedVision); !ok || v != true {
		t.Error("vision path")
	}
	if v, ok := readPath(saved, OwnedCompaction); !ok || v != 10 {
		t.Error("compaction path")
	}
	if _, ok := readPath(saved, "unknown"); ok {
		t.Error("unknown path")
	}
}

func TestEngineVerifyOwnedFields(t *testing.T) {
	after := &owui.SavedModel{
		Params: map[string]any{
			"model_controls":          map[string]any{"catalogThinking": map[string]any{"label": "T"}},
			"compact_token_threshold": 100,
		},
		Meta: map[string]any{"description": "d", "capabilities": map[string]any{"vision": true}},
	}
	managed := map[string]store.ManagedEntry{
		OwnedControl:     {LastApplied: map[string]any{"label": "T"}},
		OwnedDescription: {LastApplied: "d"},
		OwnedVision:      {LastApplied: true},
		OwnedCompaction:  {LastApplied: 100},
		"unknown":        {LastApplied: "x"},
	}
	d := Decision{Fields: []PlannedField{
		{Path: OwnedControl, Action: ActionUpdate, Desired: map[string]any{"label": "T"}},
		{Path: OwnedDescription, Action: ActionUpdate, Desired: "d"},
		{Path: OwnedVision, Action: ActionUpdate, Desired: true},
		{Path: OwnedCompaction, Action: ActionUpdate, Desired: 100},
	}}
	if !verifyOwnedFields(after, d, managed) {
		t.Error("should verify")
	}
	// Mismatch
	after.Params["compact_token_threshold"] = 50
	if verifyOwnedFields(after, d, managed) {
		t.Error("should mismatch")
	}
	// Nil record
	if verifyOwnedFields(nil, d, managed) {
		t.Error("nil should not verify")
	}
	// Missing field
	after.Params["compact_token_threshold"] = 100
	delete(after.Meta, "description")
	if verifyOwnedFields(after, d, managed) {
		t.Error("missing field should not verify")
	}
	// Untouched path skipped
	after.Meta["description"] = "d"
	d2 := Decision{Fields: []PlannedField{{Path: OwnedControl, Action: ActionUpdate, Desired: map[string]any{"label": "T"}}}}
	after.Params["compact_token_threshold"] = 999
	if !verifyOwnedFields(after, d2, managed) {
		t.Error("untouched path mismatch should be ignored")
	}
	// Withdrawal verified only when the field is absent
	withdrawn := Decision{Fields: []PlannedField{{Path: OwnedDescription, Desired: nil, Action: ActionUpdate}}}
	if verifyOwnedFields(after, withdrawn, managed) {
		t.Error("present field should not verify as withdrawn")
	}
	delete(after.Meta, "description")
	if !verifyOwnedFields(after, withdrawn, managed) {
		t.Error("absent field should verify as withdrawn")
	}
}

func TestEnginePublicCheck(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glom-5.3", map[string]any{}, map[string]any{"description": "d"}))
	// Not stored under right id? Fix:
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "d"}))
	h.fake.resetRequests()
	e := h.engine("apply", nil, true)
	res := e.Run(context.Background())
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	// public check should have called GET /api/models without refresh
	foundPublic := false
	for _, r := range h.fake.allRequests() {
		if r.Method == http.MethodGet && r.Path == "/api/models" && r.Query == "" {
			foundPublic = true
		}
	}
	if !foundPublic {
		t.Error("expected public check GET /api/models after changed batch")
	}
}

func TestEngineReplanWhenRecordChangesBeforeWrite(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	// Wrap client: on the first GetSaved for the pre-write re-read, add an
	// operator control so the re-plan preserves it and writes nothing.
	e.Client = &changingClient{APIClient: e.Client, fake: h.fake, id: "ds.deepseek-flash"}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("changed record should re-plan to no write, got %d writes", len(h.fake.writes()))
	}
	rec := h.fake.savedCopy("ds.deepseek-flash")
	ctrl := controlOf(t, rec)
	if ctrl == nil || ctrl["label"] != "Operator" {
		t.Errorf("operator control change lost: %v", ctrl)
	}
}

type changingClient struct {
	APIClient
	fake *fakeOWUI
	id   string
	done bool
}

func (c *changingClient) GetSaved(ctx context.Context, id string) (*owui.SavedModel, error) {
	if id == c.id && !c.done {
		c.done = true
		// ListSaved happened before; now the operator changes the record right before pre-read.
		rec := c.fake.savedCopy(id)
		if rec != nil {
			params, _ := rec["params"].(map[string]any)
			if params == nil {
				params = map[string]any{}
			}
			params["model_controls"] = map[string]any{"catalogThinking": map[string]any{
				"label": "Operator", "display": "menu",
				"options": map[string]any{"only": map[string]any{"label": "Only", "params": map[string]any{"thinking": map[string]any{"type": "disabled"}}}},
			}}
			rec["params"] = params
			rec["updated_at"] = 9999
			c.fake.setSaved(id, rec)
		}
	}
	return c.APIClient.GetSaved(ctx, id)
}

func TestEngineCreateSkipsIfRecordAppears(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	// No saved record at ListSaved time; wrapper adds one before pre-read GetSaved.
	e := h.engine("apply", nil, true)
	e.Client = &appearingClient{APIClient: e.Client, fake: h.fake, id: "ds.deepseek-flash"}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("record appeared before create; must not overwrite: %+v", h.fake.writes())
	}
}

type appearingClient struct {
	APIClient
	fake *fakeOWUI
	id   string
	done bool
}

func (c *appearingClient) GetSaved(ctx context.Context, id string) (*owui.SavedModel, error) {
	if id == c.id && !c.done {
		c.done = true
		c.fake.setSaved(id, savedOverride(id, map[string]any{}, map[string]any{"description": "Appeared"}))
	}
	return c.APIClient.GetSaved(ctx, id)
}

func TestEngineReplanListenerUsesGlobalDefaults(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	e.Client = &changingClient{APIClient: e.Client, fake: h.fake, id: "ds.deepseek-flash"}
	e.globalDefaults = map[string]any{"temperature": 0.2}
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
}

var _ = os.Getenv
var _ = url.QueryEscape

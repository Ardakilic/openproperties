package reconcile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ardakilic/openproperties/internal/catalog"
	"github.com/Ardakilic/openproperties/internal/owui"
	"github.com/Ardakilic/openproperties/internal/providers"
	"github.com/Ardakilic/openproperties/internal/store"
)

func TestEngineMissingModelMarkedStaleAfterRepeatedPolls(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	e.Opts.MinStalePolls = 3
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	// Provider now lists zero models (temporarily).
	h.fake.liveEmpty = true
	for i := 0; i < 2; i++ {
		res := e.Run(ctx)
		if res.ExitError {
			t.Fatalf("run %d: %s", i+2, res.ExitReason)
		}
		got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
		if got.Status == store.StatusStale {
			t.Errorf("should not be stale before %d polls", 3)
		}
		if got.ManagedJSON == "{}" {
			t.Error("ownership must be retained")
		}
	}
	// Third missing poll -> stale.
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run4: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusStale {
		t.Errorf("status = %q", got.Status)
	}
	if len(h.fake.writes()) != 1 {
		t.Errorf("missing models must not trigger writes, writes=%d", len(h.fake.writes()))
	}
	// Model reappears -> missing counter resets (not stale) and zero writes.
	h.fake.liveEmpty = false
	res = e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run5: %s", res.ExitReason)
	}
	got, _ = h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status == store.StatusStale {
		t.Errorf("reappeared model should not stay stale: %q", got.Status)
	}
}

func TestEngineExtraListConnectionsFillsUnknownFields(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	// Live row has only id/name/urlIdx (like an auto-discovered stub), and the
	// connection is in extra_list_connections. GET /openai/models/{url_idx}
	// supplies the raw upstream row fields.
	h.fake.setLive(map[string]any{
		"id": "or.z-ai/glm-5.3", "name": "or.z-ai/glm-5.3", "object": "model",
		"owned_by": "openai", "connection_type": "external", "provider": "", "urlIdx": 0,
	})
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "d"}))

	// Custom server wrapper for the connection models endpoint with real data.
	origHandler := h.fake.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/openai/models/") {
			h.fake.mu.Lock()
			h.fake.requests = append(h.fake.requests, requestLog{Method: r.Method, Path: r.URL.Path})
			h.fake.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{
					"id": "z-ai/glm-5.3", "context_length": 1048576,
					"top_provider": map[string]any{"max_completion_tokens": 943718},
					"architecture": map[string]any{"input_modalities": []any{"text"}},
					"reasoning":    map[string]any{"mandatory": true, "supported_efforts": []any{"max", "high", "low"}, "default_effort": "max"},
				},
			}})
			return
		}
		origHandler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	h.client, _ = owui.New(srv.URL, "test-key",
		owui.WithSleep(func(ctx context.Context, d time.Duration) error { return nil }),
		owui.WithMaxAttempts(1),
	)
	e := h.engine("apply", nil, true)
	e.Opts.ExtraListConnections = []string{"or-prod"}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	found := false
	for _, r := range h.fake.allRequests() {
		if r.Path == "/openai/models/0" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected extra list call /openai/models/0")
	}
	rec := h.fake.savedCopy("or.z-ai/glm-5.3")
	ctrl := controlOf(t, rec)
	if ctrl == nil || strings.Join(optionIDs(ctrl), ",") != "max,high,low" {
		t.Errorf("control from extra list = %v", ctrl)
	}
}

func TestEngineExtraListConnectionsSkippedWhenProviderFieldsPresent(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "d"}))
	e := h.engine("apply", nil, true)
	e.Opts.ExtraListConnections = []string{"or-prod"}
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	for _, r := range h.fake.allRequests() {
		if strings.HasPrefix(r.Path, "/openai/models/") {
			t.Errorf("extra list should not be called when provider fields are present")
		}
	}
}

func TestEngineExtraListConnectionErrorContinues(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(map[string]any{
		"id": "or.z-ai/glm-5.3", "name": "or.z-ai/glm-5.3", "owned_by": "openai", "urlIdx": 0,
	})
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "d"}))
	// Fake /openai/models/ returns empty data by default.
	e := h.engine("apply", nil, true)
	e.Opts.ExtraListConnections = []string{"or-prod"}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	// No control can be generated (unknown reasoning), no writes.
	if len(h.fake.writes()) != 0 {
		t.Errorf("unknown fields must not write, writes=%+v", h.fake.writes())
	}
}

func TestEngineOwnedControlRetainedWhenMetadataUnknown(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	// First sync with known OpenRouter data.
	h.fake.setLive(orLive("z-ai/glm-5.3"))
	h.fake.setSaved("or.z-ai/glm-5.3", savedOverride("or.z-ai/glm-5.3", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	beforeCtrl := controlOf(t, h.fake.savedCopy("or.z-ai/glm-5.3"))

	// Now provider returns a row with metadata missing entirely (no reasoning).
	// Reasoning is absent for OpenRouter, which is an explicit provider answer
	// ("no reasoning key"), so the owned control would be removed. To test the
	// unknown-metadata retention path, use a DeepSeek row whose effort metadata
	// disappears and whose catalog is unavailable.
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	dsCtrl := controlOf(t, h.fake.savedCopy("ds.deepseek-flash"))
	if dsCtrl == nil {
		t.Fatal("DeepSeek control should be created")
	}
	// Row loses effort metadata, catalog has nothing -> reasoning unknown.
	h.fake.setLive(map[string]any{
		"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "owned_by": "openai", "urlIdx": 2,
		"context_window": 1048576, "max_output_tokens": 393216, "input_modalities": []any{"text"},
	})
	h.fake.resetRequests()
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run3: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("unknown metadata must not remove or write control: %+v", h.fake.writes())
	}
	if controlOf(t, h.fake.savedCopy("ds.deepseek-flash")) == nil {
		t.Error("owned control should be retained")
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusStale {
		t.Errorf("status = %q, want stale", got.Status)
	}
	_ = beforeCtrl
}

func TestPlannerUnknownMetadataRetainsOwnedControl(t *testing.T) {
	dsSpec := deepSeekSpec()
	lastApplied := map[string]any{"label": "Thinking", "display": "menu", "options": map[string]any{
		"high": map[string]any{"label": "High", "params": map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "high"}},
	}}
	managed := map[string]store.ManagedEntry{OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: lastApplied, Source: "provider:deepseek", VerifiedAt: 1}}
	row := liveFromMap(t, `{"id":"ds.x","context_window":1000}`)
	facts := providers.ParseLiveRow(dsSpec, row)
	if facts.Reasoning.Supported != providers.StatusUnknown {
		t.Fatalf("expected unknown reasoning, got %q", facts.Reasoning.Supported)
	}
	in := baseInput(t, facts, dsSpec, "ds.x")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "ds.x", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"model_controls": map[string]any{"catalogThinking": lastApplied}},
		Meta:   map[string]any{"description": "d"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: dsSpec.Key, UpstreamID: "x", OWUIID: "ds.x", ManagedJSON: string(mustMarshal(managed))}
	in.Policy = applyPolicy("ds.x")
	d := Plan(in)
	if d.RemovesControl {
		t.Error("unknown reasoning must not remove control")
	}
	if d.Action == ActionUpdate {
		t.Errorf("unknown metadata must not write: %+v", d)
	}
	if d.Status != StatusStale {
		t.Errorf("status = %q, want stale", d.Status)
	}
}

func TestEngineSourceChangeRefreshesProvenanceWithoutWrite(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	// First run: the DeepSeek row has context fields but no effort metadata, so
	// models.dev supplies reasoning -> the managed control records catalog provenance.
	row := map[string]any{
		"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "owned_by": "openai", "urlIdx": 2,
		"context_window": 1048576, "max_output_tokens": 393216, "input_modalities": []any{"text"},
	}
	h.fake.setLive(row)
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	catJSON := `{"deepseek":{"models":{"deepseek-flash":{"limit":{"context":1048576,"output":393216},"modalities":{"input":["text"],"output":["text"]},"reasoning":true,"reasoning_options":[{"type":"effort","values":["low","high","max"]}]}}}}`
	catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(catJSON))
	}))
	defer catSrv.Close()
	cat, err := catalog.New(catalog.Options{StateDir: t.TempDir(), URL: catSrv.URL, Now: func() time.Time { return time.Unix(h.now, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	e := h.engine("apply", nil, true)
	e.Catalog = cat
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	managed, _ := store.ParseManaged(got.ManagedJSON)
	if managed[OwnedControl].Source != "catalog:deepseek" {
		t.Fatalf("source after run1 = %q", managed[OwnedControl].Source)
	}
	// Second run: the provider supplies the same levels directly -> no catalog
	// use, identical effective control, so no write and provenance refreshes.
	row2 := dsLive("deepseek-flash")
	h.fake.setLive(row2)
	h.fake.resetRequests()
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("source change with same effective value must not write, got %d", len(h.fake.writes()))
	}
	got, _ = h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	managed, _ = store.ParseManaged(got.ManagedJSON)
	if managed[OwnedControl].Source != "provider:deepseek" {
		t.Errorf("source after run2 = %q, want provider:deepseek", managed[OwnedControl].Source)
	}
}

func TestEngineProviderDescriptionWithdrawsGeneratedDescription(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": ""}))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	rec := h.fake.savedCopy("ds.deepseek-flash")
	if rec["meta"].(map[string]any)["description"] != "Context 1,048,576 tokens · Max output 393,216 tokens" {
		t.Fatalf("run1 description = %v", rec["meta"])
	}
	// Provider now supplies its own description.
	live := dsLive("deepseek-flash")
	live["description"] = "Provider supplied description"
	h.fake.setLive(live)
	h.fake.resetRequests()
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 1 {
		t.Fatalf("expected 1 write to withdraw generated description, got %d", len(h.fake.writes()))
	}
	rec = h.fake.savedCopy("ds.deepseek-flash")
	if _, ok := rec["meta"].(map[string]any)["description"]; ok {
		t.Errorf("generated description should be withdrawn: %v", rec["meta"])
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	managed, _ := store.ParseManaged(got.ManagedJSON)
	if _, owned := managed[OwnedDescription]; owned {
		t.Errorf("description ownership should be removed: %+v", managed)
	}
}

func TestEngineProviderDescriptionPreservesOperatorEditedGenerated(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": ""}))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	// Operator edits the generated description.
	rec := h.fake.savedCopy("ds.deepseek-flash")
	rec["meta"].(map[string]any)["description"] = "Operator edited"
	h.fake.setSaved("ds.deepseek-flash", rec)
	live := dsLive("deepseek-flash")
	live["description"] = "Provider supplied description"
	h.fake.setLive(live)
	h.fake.resetRequests()
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("edited generated description must not be overwritten, writes=%d", len(h.fake.writes()))
	}
	if h.fake.savedCopy("ds.deepseek-flash")["meta"].(map[string]any)["description"] != "Operator edited" {
		t.Error("operator edit lost")
	}
	if res.Summary.Conflicted != 1 {
		t.Errorf("expected conflict, summary=%+v", res.Summary)
	}
}

type reconcileAPIClient = APIClient

type failOnceClient struct {
	reconcileAPIClient
	failures int
	mu       sync.Mutex
}

func (f *failOnceClient) UpdateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error) {
	f.mu.Lock()
	if f.failures > 0 {
		f.failures--
		f.mu.Unlock()
		return nil, &owui.Error{Kind: owui.KindNetwork, Method: "POST", Path: "/api/v1/models/model/update", Message: "connection reset"}
	}
	f.mu.Unlock()
	return f.reconcileAPIClient.UpdateModel(ctx, form)
}

func TestEngineAmbiguousWriteFailureLeavesPendingAndRecovers(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	e.Client = &failOnceClient{reconcileAPIClient: e.Client, failures: 1}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.PendingJSON == nil {
		t.Fatal("ambiguous failure must leave pending_json for recovery")
	}
	if got.Status != store.StatusError {
		t.Errorf("status = %q", got.Status)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("no remote write should have succeeded: %+v", h.fake.writes())
	}
	// Next run: recovery sees remote unchanged, clears pending, re-plans and writes once.
	h.fake.resetRequests()
	res = e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 1 {
		t.Errorf("expected one write after recovery, got %d", len(h.fake.writes()))
	}
	got, _ = h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.PendingJSON != nil || got.Status != store.StatusSynced {
		t.Errorf("row = %+v", got)
	}
}

func TestEngineEmptyCatalogContinuesWithoutControl(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	// A Z.ai row gets all facts from the catalog; the catalog server returns an
	// empty provider map, which must be rejected and leave the model unresolved
	// with no writes and no crash.
	h.fake.setLive(map[string]any{"id": "zai.glm-5.3", "name": "zai.glm-5.3", "owned_by": "openai", "urlIdx": 3})
	h.fake.setSaved("zai.glm-5.3", savedOverride("zai.glm-5.3", map[string]any{}, map[string]any{"description": "Existing"}))
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer emptySrv.Close()
	cat, err := catalog.New(catalog.Options{StateDir: t.TempDir(), URL: emptySrv.URL, Now: func() time.Time { return time.Unix(h.now, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	e := h.engine("apply", nil, true)
	e.Catalog = cat
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("empty catalog should not fail the run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("empty catalog must not write, writes=%+v", h.fake.writes())
	}
	if cat.Loaded() {
		t.Error("empty catalog must not be loaded")
	}
	got, _ := h.store.GetByRoute(ctx, "home", "zai-prod", "glm-5.3")
	if got == nil || got.ManagedJSON != "{}" {
		t.Errorf("state = %+v", got)
	}
	if res.Summary.Unresolved != 1 {
		t.Errorf("summary = %+v", res.Summary)
	}
}

type publicListClient struct {
	reconcileAPIClient
	public []owui.LiveModel
}

func (c *publicListClient) ListPublic(ctx context.Context) ([]owui.LiveModel, error) {
	if c.public != nil {
		return c.public, nil
	}
	return c.reconcileAPIClient.ListPublic(ctx)
}

func TestEnginePublicCheckMismatchesAreLoggedNotFatal(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	// Public list returns a row with no control -> mismatch warning path.
	e.Client = &publicListClient{reconcileAPIClient: e.Client, public: []owui.LiveModel{
		{ID: "ds.deepseek-flash", Info: map[string]any{"params": map[string]any{}}},
	}}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("public mismatch should not fail the run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 1 {
		t.Errorf("write should still happen, got %d", len(h.fake.writes()))
	}

	// Wrong label and missing option branches.
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	h.fake.resetRequests()
	e2 := h.engine("apply", nil, true)
	e2.Client = &publicListClient{reconcileAPIClient: e2.Client, public: []owui.LiveModel{
		{ID: "ds.deepseek-flash", Info: map[string]any{"params": map[string]any{
			"model_controls": map[string]any{"catalogThinking": map[string]any{
				"label": "Wrong",
				"options": map[string]any{
					"max":  map[string]any{"label": "Max"},
					"high": map[string]any{"label": "Wrong"},
				},
			}},
		}}},
	}}
	res = e2.Run(ctx)
	if res.ExitError {
		t.Fatalf("public mismatch should not fail: %s", res.ExitReason)
	}
	// Model missing from public list.
	h.fake.resetRequests()
	e3 := h.engine("apply", nil, true)
	e3.Client = &publicListClient{reconcileAPIClient: e3.Client, public: []owui.LiveModel{}}
	res = e3.Run(ctx)
	if res.ExitError {
		t.Fatalf("missing public model should not fail: %s", res.ExitReason)
	}
}

func TestEngineDiscoveryFailureMarksOwnedStaleAndRetainsValues(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	before, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	beforeManaged := before.ManagedJSON
	if beforeManaged == "{}" {
		t.Fatal("expected ownership")
	}
	// Discovery now fails (503 forever).
	h.fake.failLive = 100
	h.fake.failLiveStatus = http.StatusServiceUnavailable
	h.fake.resetRequests()
	res := e.Run(ctx)
	if !res.ExitError {
		t.Fatal("discovery failure should set exit error")
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusStale {
		t.Errorf("status = %q, want stale", got.Status)
	}
	if got.ManagedJSON != beforeManaged {
		t.Errorf("managed_json must be retained")
	}
	if got.LastError == nil || !strings.Contains(*got.LastError, "discovery failed") {
		t.Errorf("last_error = %v", got.LastError)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("no writes on discovery failure: %+v", h.fake.writes())
	}
	if controlOf(t, h.fake.savedCopy("ds.deepseek-flash")) == nil {
		t.Error("saved control must be retained")
	}
	// Recovery on next healthy run: still zero writes, status goes back to synced.
	h.fake.failLive = 0
	h.fake.resetRequests()
	res = e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run3: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("healthy run after outage should not write: %+v", h.fake.writes())
	}
	got, _ = h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusSynced {
		t.Errorf("status after recovery = %q", got.Status)
	}
}

func TestEngineDryRunOnExistingStatePreservesOwnershipAndStatus(t *testing.T) {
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
		t.Errorf("dry run must not change ownership")
	}
	if after.Status != store.StatusSynced {
		t.Errorf("unchanged dry run over synced state should keep synced, got %q", after.Status)
	}
}

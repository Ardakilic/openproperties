package reconcile

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	catJSON := `{"deepseek":{"models":{"deepseek-flash":{"limit":{"context":1048576,"output":393216},"modalities":{"input":["text"],"output":["text"]},"reasoning":true,"reasoning_options":[{"type":"toggle"},{"type":"effort","values":["low","high","max"]}]}}}}`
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

func TestEngineExtraListFetchedOncePerURLIdx(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	// Two live rows on the same connection/urlIdx with no provider fields.
	h.fake.setLive(
		map[string]any{"id": "or.a", "name": "or.a", "owned_by": "openai", "urlIdx": 0},
		map[string]any{"id": "or.b", "name": "or.b", "owned_by": "openai", "urlIdx": 0},
	)
	h.fake.setSaved("or.a", savedOverride("or.a", map[string]any{}, map[string]any{"description": "d"}))
	h.fake.setSaved("or.b", savedOverride("or.b", map[string]any{}, map[string]any{"description": "d"}))
	origHandler := h.fake.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/openai/models/") {
			h.fake.mu.Lock()
			h.fake.requests = append(h.fake.requests, requestLog{Method: r.Method, Path: r.URL.Path})
			h.fake.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{
					"id": "a", "context_length": 1048576,
					"architecture": map[string]any{"input_modalities": []any{"text"}},
					"reasoning":    map[string]any{"mandatory": true, "supported_efforts": []any{"max", "high"}, "default_effort": "max"},
				},
				map[string]any{
					"id": "b", "context_length": 1048576,
					"architecture": map[string]any{"input_modalities": []any{"text"}},
					"reasoning":    map[string]any{"mandatory": true, "supported_efforts": []any{"max", "high"}, "default_effort": "max"},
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
	count := 0
	for _, r := range h.fake.allRequests() {
		if r.Path == "/openai/models/0" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("ListConnectionModels called %d times for urlIdx 0, want 1", count)
	}
	// Both models enriched and written.
	for _, id := range []string{"or.a", "or.b"} {
		if ctrl := controlOf(t, h.fake.savedCopy(id)); ctrl == nil {
			t.Errorf("model %s was not enriched/written", id)
		}
	}
}

func TestEngineExtraListDoesNotAddUnknownModels(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(map[string]any{"id": "or.a", "name": "or.a", "owned_by": "openai", "urlIdx": 0})
	h.fake.setSaved("or.a", savedOverride("or.a", map[string]any{}, map[string]any{"description": "d"}))
	origHandler := h.fake.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/openai/models/") {
			h.fake.mu.Lock()
			h.fake.requests = append(h.fake.requests, requestLog{Method: r.Method, Path: r.URL.Path})
			h.fake.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{"id": "not-in-live", "context_length": 99},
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
	if h.fake.savedCopy("or.not-in-live") != nil {
		t.Error("extra list must not create models absent from the live inventory")
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("unknown upstream row must not write: %+v", h.fake.writes())
	}
}

func TestEngineMissingOwnedRecordDoesNotCreate(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	// First apply creates an owned record.
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	// Now the saved record disappears before the pre-write re-read.
	// Force a desired change by changing provider levels, and remove the record
	// right before the pre-write GET.
	live := dsLive("deepseek-flash")
	live["effort"] = map[string]any{"supported_levels": []any{"low", "high"}}
	h.fake.setLive(live)
	h.fake.resetRequests()
	e.Client = &removeOnGetSavedClient{reconcileAPIClient: e.Client, fake: h.fake, id: "ds.deepseek-flash"}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if creates := h.fake.requestsFor(http.MethodPost, "/api/v1/models/create"); len(creates) != 0 {
		t.Errorf("missing record for owned model must not create, got %d creates", len(creates))
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("missing record for owned model must not write: %+v", h.fake.writes())
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.ManagedJSON == "{}" {
		t.Error("ownership must be preserved")
	}
}

type removeOnGetSavedClient struct {
	reconcileAPIClient
	fake *fakeOWUI
	id   string
	done bool
}

func (c *removeOnGetSavedClient) GetSaved(ctx context.Context, id string) (*owui.SavedModel, error) {
	if id == c.id && !c.done {
		c.done = true
		c.fake.setSaved(id, nil)
	}
	return c.reconcileAPIClient.GetSaved(ctx, id)
}

func TestEngineUnownedLiveModelStillCreates(t *testing.T) {
	// Initial creation for an unowned live model remains supported (covered by
	// TestEngineCreateOverrideAndAccessGrants); verify a 404 pre-read does not block it.
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.requestsFor(http.MethodPost, "/api/v1/models/create")) != 1 {
		t.Errorf("expected initial create")
	}
}

func TestEngineRecoveryWithdrawalRemovesOwnership(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	// Start with a blank description so the first apply takes ownership of it.
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": ""}))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	got1, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	managed1, _ := store.ParseManaged(got1.ManagedJSON)
	if _, owned := managed1[OwnedDescription]; !owned {
		t.Fatalf("description must be owned after run1: %+v", managed1)
	}
	// Provider now supplies its own description so the planner does not refill
	// the withdrawn generated description.
	liveWithDesc := dsLive("deepseek-flash")
	liveWithDesc["description"] = "Provider description"
	h.fake.setLive(liveWithDesc)
	// Simulate a pending withdrawal that was applied remotely (description removed)
	// but not finalized in SQLite. The worker's update created a history entry.
	rec := h.fake.savedCopy("ds.deepseek-flash")
	delete(rec["meta"].(map[string]any), "description")
	h.fake.setSaved("ds.deepseek-flash", rec)
	h.fake.seedWorkerHistory("ds.deepseek-flash", 1)
	row, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	_ = h.store.Close()
	rawDB, err := sql.Open("sqlite", "file:"+filepath.Join(h.stateDir, store.DBFile)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, "UPDATE model_state SET pending_json = ? WHERE owui_id = ?",
		`{"op":"update","intended":{"meta.description":null},"prior":{"meta.description":{"present":true,"value":"Context 1,048,576 tokens · Max output 393,216 tokens"}},"started_at":1}`,
		"ds.deepseek-flash"); err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()
	h.store, err = store.Open(h.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	// Restart engine so recovery runs.
	h.restart()
	e2 := h.engine("apply", nil, true)
	res := e2.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.PendingJSON != nil {
		t.Errorf("pending should be cleared")
	}
	managed, _ := store.ParseManaged(got.ManagedJSON)
	if _, owned := managed[OwnedDescription]; owned {
		t.Errorf("withdrawn field ownership should be removed: %+v", managed)
	}
	if _, owned := managed[OwnedControl]; !owned {
		t.Errorf("other ownership should remain: %+v", managed)
	}
	_ = row
}

func TestEngineRecoveryUpdatesExistingEntryPreservingOriginal(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	// Seed ownership for control with original value and old last_applied.
	managed := map[string]store.ManagedEntry{
		OwnedControl: {
			Original:    store.OriginalValue{Present: true, Value: map[string]any{"label": "Original"}},
			LastApplied: map[string]any{"label": "Old"},
			Source:      "provider:deepseek",
			VerifiedAt:  1,
		},
	}
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash",
		map[string]any{"model_controls": map[string]any{"catalogThinking": map[string]any{"label": "New"}}},
		map[string]any{"description": "Existing"}))
	h.fake.seedWorkerHistory("ds.deepseek-flash", 1)
	row := &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ObservedJSON: "{}", ManagedJSON: string(mustMarshal(managed)), Status: store.StatusPending, LastSeenAt: 1, LastCheckedAt: 1}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op:        "update",
		Intended:  map[string]any{OwnedControl: map[string]any{"label": "New"}},
		Prior:     map[string]any{OwnedControl: map[string]any{"present": false, "value": nil}},
		StartedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	h.restart()
	e := h.engine("apply", nil, true)
	if err := e.recoverPending(ctx, h.now); err != nil {
		t.Fatalf("recoverPending: %v", err)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	parsed, _ := store.ParseManaged(got.ManagedJSON)
	entry := parsed[OwnedControl]
	if !equalJSON(entry.LastApplied, map[string]any{"label": "New"}) {
		t.Errorf("LastApplied should be updated to intended: %+v", entry)
	}
	if entry.VerifiedAt != h.now {
		t.Errorf("VerifiedAt should be updated: %+v", entry)
	}
	if !entry.Original.Present || !equalJSON(entry.Original.Value, map[string]any{"label": "Original"}) {
		t.Errorf("Original must be preserved: %+v", entry.Original)
	}
}

func TestEngineReadbackFailurePersistsErrorAndKeepsPending(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	e.Client = &failReadbackClient{reconcileAPIClient: e.Client}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusError {
		t.Errorf("status = %q, want error", got.Status)
	}
	if got.PendingJSON == nil {
		t.Errorf("pending_json must be retained after readback failure")
	}
	if got.LastError == nil || !strings.Contains(*got.LastError, "readback failed") {
		t.Errorf("last_error = %v", got.LastError)
	}
}

type failReadbackClient struct {
	reconcileAPIClient
	updates int
}

func (c *failReadbackClient) UpdateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error) {
	c.updates++
	return c.reconcileAPIClient.UpdateModel(ctx, form)
}

func (c *failReadbackClient) CreateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error) {
	c.updates++
	return c.reconcileAPIClient.CreateModel(ctx, form)
}

func (c *failReadbackClient) GetSaved(ctx context.Context, id string) (*owui.SavedModel, error) {
	if c.updates > 0 {
		return nil, &owui.Error{Kind: owui.KindNetwork, Method: "GET", Path: "/api/v1/models/model", Message: "connection reset"}
	}
	return c.reconcileAPIClient.GetSaved(ctx, id)
}

func TestEnginePreWriteErrorUpsertsObservationWithoutRow(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	// No saved record -> create path, no state row exists yet.
	// The pre-create GetSaved fails with a network error before BeginPending runs,
	// so executeWrite returns an error without ever committing pending_json. The
	// run-level error handler must still upsert an error observation row.
	e := h.engine("apply", nil, true)
	e.Client = &failCreateClient{reconcileAPIClient: e.Client}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, err := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if err != nil || got == nil {
		t.Fatalf("expected an error observation row, got %v %v", got, err)
	}
	if got.Status != store.StatusError {
		t.Errorf("status = %q, want error", got.Status)
	}
	if got.LastError == nil || *got.LastError == "" {
		t.Errorf("last_error missing")
	}
	if got.LastCheckedAt != h.now {
		t.Errorf("last_checked_at = %d, want %d", got.LastCheckedAt, h.now)
	}
}

type failCreateClient struct{ reconcileAPIClient }

// GetSaved fails with a network error on the pre-create record check, before
// BeginPending is called.
func (c *failCreateClient) GetSaved(ctx context.Context, id string) (*owui.SavedModel, error) {
	return nil, &owui.Error{Kind: owui.KindNetwork, Method: "GET", Path: "/api/v1/models/model", Message: "connection reset"}
}

func (c *failCreateClient) CreateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error) {
	return nil, &owui.Error{Kind: owui.KindNetwork, Method: "POST", Path: "/api/v1/models/create", Message: "connection reset"}
}

func TestEnginePreCreateConflictUpsertsRow(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	// No saved record at ListSaved; record appears before create -> conflict,
	// and the state row must exist even though none existed before.
	e := h.engine("apply", nil, true)
	e.Client = &appearingClient{APIClient: e.Client, fake: h.fake, id: "ds.deepseek-flash"}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("must not write over appeared record")
	}
	got, err := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if err != nil || got == nil {
		t.Fatalf("expected conflict observation row, got %v %v", got, err)
	}
	if got.Status != store.StatusConflict {
		t.Errorf("status = %q, want conflict", got.Status)
	}
}

func TestEngineMissingModelsCountedInSummary(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	e.Opts.MinStalePolls = 1
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	// Model disappears from live list.
	h.fake.liveEmpty = true
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if res.Summary.Stale < 1 {
		t.Errorf("missing model marked stale should be counted in summary: %+v", res.Summary)
	}
	if len(h.fake.writes()) != 1 {
		t.Errorf("trackMissing must not trigger writes: %d", len(h.fake.writes()))
	}
}

func TestEngineNonWriteUpdateDoesNotModifyManaged(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", []string{"ds.deepseek-flash"}, false)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	before, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	beforeVerified := *before.LastVerifiedAt
	// Restrict the allowlist to another ID so planned updates are not written.
	e.Opts.ApplyAllowlist = []string{"other.model"}
	// Provider changes levels, but model is not allowlisted -> planned update not written.
	live := dsLive("deepseek-flash")
	live["effort"] = map[string]any{"supported_levels": []any{"low", "high"}}
	h.fake.setLive(live)
	h.fake.resetRequests()
	// Advance the clock so an overwrite of last_verified_at would be detected.
	h.now += 3600
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("not allowlisted must not write")
	}
	after, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if after.ManagedJSON != before.ManagedJSON {
		t.Errorf("non-written update must not change managed_json:\\nbefore=%s\\nafter=%s", before.ManagedJSON, after.ManagedJSON)
	}
	if after.LastVerifiedAt == nil || *after.LastVerifiedAt != beforeVerified {
		t.Errorf("verification timestamp must be preserved: before=%d after=%v", beforeVerified, after.LastVerifiedAt)
	}
}

func TestRefreshManagedOnlyUpdatesUnchangedFields(t *testing.T) {
	prev := map[string]store.ManagedEntry{
		OwnedControl:     {Original: store.OriginalValue{Present: false}, LastApplied: "c1", Source: "catalog:x", VerifiedAt: 10},
		OwnedDescription: {Original: store.OriginalValue{Present: false}, LastApplied: "d1", Source: "generated", VerifiedAt: 11},
	}
	d := Decision{Fields: []PlannedField{
		{Path: OwnedControl, Action: ActionNone, Source: "provider:x"},
		{Path: OwnedDescription, Action: ActionUpdate, Source: "provider", Desired: nil},
	}}
	out := RefreshManaged(prev, d)
	if out[OwnedControl].Source != "provider:x" || out[OwnedControl].LastApplied != "c1" || out[OwnedControl].VerifiedAt != 10 {
		t.Errorf("unchanged field source should refresh only: %+v", out[OwnedControl])
	}
	if out[OwnedDescription] != prev[OwnedDescription] {
		t.Errorf("non-none field must be untouched: %+v", out[OwnedDescription])
	}
}

func TestEngineNonWriteWithdrawalDoesNotModifyManaged(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": ""}))
	e := h.engine("apply", []string{"ds.deepseek-flash"}, false)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	before, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	beforeVerified := *before.LastVerifiedAt
	beforeSavedDesc := h.fake.savedCopy("ds.deepseek-flash")["meta"].(map[string]any)["description"]
	// Provider now supplies a description -> the planner wants to withdraw the
	// generated one. The model is no longer allowlisted, so no write may happen
	// and managed_json must stay byte-for-byte identical.
	live := dsLive("deepseek-flash")
	live["description"] = "Provider description"
	h.fake.setLive(live)
	e.Opts.ApplyAllowlist = []string{"other.model"}
	h.fake.resetRequests()
	// Advance the clock so an overwrite of last_verified_at would be detected.
	h.now += 3600
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("not allowlisted must not write: %+v", h.fake.writes())
	}
	after, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if after.ManagedJSON != before.ManagedJSON {
		t.Errorf("non-written withdrawal must not change managed_json:\nbefore=%s\nafter=%s", before.ManagedJSON, after.ManagedJSON)
	}
	if after.LastVerifiedAt == nil || *after.LastVerifiedAt != beforeVerified {
		t.Errorf("verification timestamp must be preserved")
	}
	if got := h.fake.savedCopy("ds.deepseek-flash")["meta"].(map[string]any)["description"]; got != beforeSavedDesc {
		t.Errorf("saved description must not be modified without a write: got %v, want %v", got, beforeSavedDesc)
	}
}

func TestEngineRecoveryDoesNotClaimOperatorValueWithoutWorkerHistory(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	// Existing saved record; the worker planned a first fill and committed pending_json,
	// then crashed before sending the POST.
	rec := savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"})
	h.fake.setSaved("ds.deepseek-flash", rec)
	desired := map[string]any{"label": "Thinking", "display": "menu", "options": map[string]any{
		"max": map[string]any{"label": "Max", "params": map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "max"}},
	}}
	row := &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ObservedJSON: "{}", Status: store.StatusPending, LastSeenAt: 1, LastCheckedAt: 1}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op: "update", Intended: map[string]any{OwnedControl: desired},
		Prior: map[string]any{OwnedControl: map[string]any{"present": false, "value": nil}}, StartedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	// An administrator independently saves the same control value. There is no
	// worker history entry.
	rec["params"].(map[string]any)["model_controls"] = map[string]any{"catalogThinking": desired}
	h.fake.setSaved("ds.deepseek-flash", rec)
	h.restart()
	e := h.engine("apply", nil, true)
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.PendingJSON != nil {
		t.Errorf("pending should be resolved")
	}
	// Recovery records conflict; the planning pass in the same run then treats
	// the unowned value as pre-existing and preserves it (skip).
	if got.Status != store.StatusConflict && got.Status != store.StatusSkipped {
		t.Errorf("status = %q, want conflict or skipped", got.Status)
	}
	managed, _ := store.ParseManaged(got.ManagedJSON)
	if _, owned := managed[OwnedControl]; owned {
		t.Errorf("operator value must not be claimed as worker-owned: %+v", managed)
	}
	// The operator's value must remain untouched, and a second run must not overwrite it.
	if len(h.fake.writes()) != 0 {
		t.Errorf("must not write on unproven match: %+v", h.fake.writes())
	}
	h.fake.resetRequests()
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("second run must not overwrite: %+v", h.fake.writes())
	}
	if controlOf(t, h.fake.savedCopy("ds.deepseek-flash"))["label"] != "Thinking" {
		t.Error("operator value lost")
	}
}

func TestEngineRecoveryHistoryLookupFailureLeavesPending(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	rec := savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"})
	rec["params"].(map[string]any)["model_controls"] = map[string]any{"catalogThinking": map[string]any{"label": "Thinking"}}
	h.fake.setSaved("ds.deepseek-flash", rec)
	row := &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ObservedJSON: "{}", Status: store.StatusPending, LastSeenAt: 1, LastCheckedAt: 1}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op: "update", Intended: map[string]any{OwnedControl: map[string]any{"label": "Thinking"}},
		Prior: map[string]any{OwnedControl: map[string]any{"present": false, "value": nil}}, StartedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	h.restart()
	e := h.engine("apply", nil, true)
	e.Client = &failHistoryClient{reconcileAPIClient: e.Client}
	if err := e.recoverPending(ctx, h.now); err != nil {
		t.Fatalf("recoverPending: %v", err)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.PendingJSON == nil {
		t.Error("pending must be retained when the history lookup fails")
	}
	managed, _ := store.ParseManaged(got.ManagedJSON)
	if len(managed) != 0 {
		t.Errorf("must not claim ownership when provenance cannot be checked: %+v", managed)
	}
}

type failHistoryClient struct{ reconcileAPIClient }

func (c *failHistoryClient) GetModelHistory(ctx context.Context, id string, page int) ([]owui.ModelHistoryEntry, error) {
	return nil, &owui.Error{Kind: owui.KindNetwork, Method: "GET", Path: "/api/v1/models/model/history", Message: "connection reset"}
}

func TestEngineAmbiguousThenPermissionKeepsPending(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	e.Client = &ambiguousThenPermissionClient{reconcileAPIClient: e.Client}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.PendingJSON == nil {
		t.Error("pending_json must be preserved after an ambiguous attempt followed by a permission rejection")
	}
	if got.Status != store.StatusError {
		t.Errorf("status = %q, want error", got.Status)
	}
}

type ambiguousThenPermissionClient struct{ reconcileAPIClient }

func (c *ambiguousThenPermissionClient) UpdateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error) {
	return nil, &owui.Error{Kind: owui.KindPermission, Status: 403, Method: "POST", Path: "/api/v1/models/model/update", Message: "ACCESS_PROHIBITED", Attempts: 2, AfterAmbiguous: true}
}

func (c *ambiguousThenPermissionClient) CreateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error) {
	return nil, &owui.Error{Kind: owui.KindPermission, Status: 403, Method: "POST", Path: "/api/v1/models/create", Message: "ACCESS_PROHIBITED", Attempts: 2, AfterAmbiguous: true}
}

type postFailTransport struct {
	base   roundTrip
	failed atomic.Bool
}

type roundTrip interface {
	RoundTrip(*http.Request) (*http.Response, error)
}

func (t *postFailTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/model/update") {
		if t.failed.CompareAndSwap(false, true) {
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Body:       io.NopCloser(strings.NewReader(`{"detail":"ACCESS_PROHIBITED"}`)),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	}
	return t.base.RoundTrip(req)
}

func TestEngineAmbiguousNetworkThenPermissionThroughRealClientKeepsPending(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	transport := &postFailTransport{base: http.DefaultTransport}
	client, err := owui.New(h.srv.URL, "test-key",
		owui.WithHTTPClient(&http.Client{Transport: transport, Timeout: 5 * time.Second}),
		owui.WithMaxAttempts(2),
		owui.WithBaseDelay(time.Millisecond),
		owui.WithSleep(func(ctx context.Context, d time.Duration) error { return nil }),
	)
	if err != nil {
		t.Fatal(err)
	}
	e := h.engine("apply", nil, true)
	e.Client = client
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got == nil || got.PendingJSON == nil {
		t.Fatalf("pending_json must be preserved after ambiguous attempt followed by 403: %+v", got)
	}
	if got.Status != store.StatusError {
		t.Errorf("status = %q, want error", got.Status)
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("no write should have reached the server: %+v", h.fake.writes())
	}
}

func TestEngineWritePayloadPreservesOptionOrder(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	// Create path: raw JSON body must list options in off,max,high,low order.
	h.fake.setLive(dsLive("deepseek-flash"))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("create run: %s", res.ExitReason)
	}
	creates := h.fake.requestsFor(http.MethodPost, "/api/v1/models/create")
	if len(creates) != 1 {
		t.Fatalf("expected 1 create, got %d", len(creates))
	}
	assertOptionOrder(t, creates[0].RawBody, []string{"off", "max", "high", "low"})

	// Update path: raw JSON body must also preserve order.
	h.fake.resetRequests()
	live := dsLive("deepseek-flash")
	live["effort"] = map[string]any{"supported_levels": []any{"minimal", "low", "high", "max"}}
	h.fake.setLive(live)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("update run: %s", res.ExitReason)
	}
	updates := h.fake.requestsFor(http.MethodPost, "/api/v1/models/model/update")
	if len(updates) != 1 {
		t.Fatalf("expected 1 update, got %d", len(updates))
	}
	assertOptionOrder(t, updates[0].RawBody, []string{"off", "max", "high", "low", "minimal"})
}

func assertOptionOrder(t *testing.T, rawBody string, want []string) {
	t.Helper()
	var envelope struct {
		Params struct {
			ModelControls map[string]json.RawMessage `json:"model_controls"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(rawBody), &envelope); err != nil {
		t.Fatalf("decode raw body: %v", err)
	}
	ctrlRaw := string(envelope.Params.ModelControls["catalogThinking"])
	prev := -1
	for _, id := range want {
		idx := strings.Index(ctrlRaw, `"`+id+`":`)
		if idx < 0 {
			t.Fatalf("option %q missing from raw body: %s", id, ctrlRaw)
		}
		if idx <= prev {
			t.Errorf("option %q not serialized in declared order %v: %s", id, want, ctrlRaw)
		}
		prev = idx
	}
}

func TestEngineReplansOnContentChangeWithSameTimestamp(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	if res := e.Run(ctx); res.ExitError {
		t.Fatalf("run1: %s", res.ExitReason)
	}
	// Force a desired change and have an operator change the record in the pre-write re-read,
	// WITHOUT changing UpdatedAt (same second).
	live := dsLive("deepseek-flash")
	live["effort"] = map[string]any{"supported_levels": []any{"low", "high"}}
	h.fake.setLive(live)
	h.fake.resetRequests()
	e.Client = &sameTimestampEditClient{reconcileAPIClient: e.Client, fake: h.fake, id: "ds.deepseek-flash"}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run2: %s", res.ExitReason)
	}
	// The operator edit (a pre-existing control) must be preserved, not overwritten.
	rec := h.fake.savedCopy("ds.deepseek-flash")
	if controlOf(t, rec)["label"] != "Operator" {
		t.Errorf("operator edit overwritten: %+v", controlOf(t, rec))
	}
	if len(h.fake.writes()) != 0 {
		t.Errorf("no write should overwrite the operator edit: %d %+v", len(h.fake.writes()), h.fake.writes())
	}
}

type sameTimestampEditClient struct {
	reconcileAPIClient
	fake *fakeOWUI
	id   string
	done bool
}

func (c *sameTimestampEditClient) GetSaved(ctx context.Context, id string) (*owui.SavedModel, error) {
	if id == c.id && !c.done {
		c.done = true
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
			// Note: updated_at intentionally unchanged.
			c.fake.setSaved(id, rec)
		}
	}
	return c.reconcileAPIClient.GetSaved(ctx, id)
}

func TestEngineReadbackTreatsOmittedDisplayMenuAsEqual(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	e := h.engine("apply", nil, true)
	// Simulate Open WebUI's ModelControl.exclude_if: display:menu is omitted on readback.
	e.Client = &omitDisplayClient{reconcileAPIClient: e.Client}
	res := e.Run(ctx)
	if res.ExitError {
		t.Fatalf("run: %s", res.ExitReason)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.Status != store.StatusSynced {
		t.Errorf("status = %q, want synced", got.Status)
	}
	if got.PendingJSON != nil {
		t.Errorf("pending should be cleared")
	}
	if len(h.fake.writes()) != 1 {
		t.Errorf("expected 1 write, got %d", len(h.fake.writes()))
	}
}

type omitDisplayClient struct{ reconcileAPIClient }

func (c *omitDisplayClient) GetSaved(ctx context.Context, id string) (*owui.SavedModel, error) {
	m, err := c.reconcileAPIClient.GetSaved(ctx, id)
	if err != nil || m == nil {
		return m, err
	}
	if m.Params != nil {
		if controls, ok := m.Params["model_controls"].(map[string]any); ok {
			if ctrl, ok := controls[ControlKey].(map[string]any); ok {
				if ctrl["display"] == "menu" {
					delete(ctrl, "display")
				}
			}
		}
	}
	return m, nil
}

func TestEngineRecoveryTreatsOmittedDisplayMenuAsEqual(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	ctx := context.Background()
	h.fake.setLive(dsLive("deepseek-flash"))
	h.fake.setSaved("ds.deepseek-flash", savedOverride("ds.deepseek-flash", map[string]any{}, map[string]any{"description": "Existing"}))
	// Last applied control has display:menu; the remote record (as Open WebUI reads it back) omits display.
	lastApplied := map[string]any{"label": "Thinking", "display": "menu", "options": map[string]any{
		"max": map[string]any{"label": "Max", "params": map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "max"}},
	}}
	savedControl := map[string]any{"label": "Thinking", "options": map[string]any{
		"max": map[string]any{"label": "Max", "params": map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "max"}},
	}}
	rec := h.fake.savedCopy("ds.deepseek-flash")
	rec["params"].(map[string]any)["model_controls"] = map[string]any{ControlKey: savedControl}
	h.fake.setSaved("ds.deepseek-flash", rec)
	managed := map[string]store.ManagedEntry{OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: lastApplied, VerifiedAt: 1}}
	row := &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ObservedJSON: "{}", ManagedJSON: string(mustMarshal(managed)), Status: store.StatusPending, LastSeenAt: 1, LastCheckedAt: 1}
	if err := h.store.BeginPending(ctx, row, store.PendingWrite{
		Op: "update", Intended: map[string]any{OwnedControl: lastApplied},
		Prior: map[string]any{OwnedControl: map[string]any{"present": false, "value": nil}}, StartedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	h.fake.seedWorkerHistory("ds.deepseek-flash", 1)
	h.restart()
	e := h.engine("apply", nil, true)
	if err := e.recoverPending(ctx, h.now); err != nil {
		t.Fatalf("recoverPending: %v", err)
	}
	got, _ := h.store.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.PendingJSON != nil {
		t.Errorf("pending should be cleared")
	}
	if got.Status != store.StatusSynced {
		t.Errorf("status = %q, want synced", got.Status)
	}
	managed2, _ := store.ParseManaged(got.ManagedJSON)
	if _, ok := managed2[OwnedControl]; !ok {
		t.Errorf("ownership should be finalized: %+v", managed2)
	}
}

package providers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ardakilic/openproperties/internal/owui"
)

func readJSONMap(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return m
}

func liveFromMap(m map[string]any) owui.LiveModel {
	b, _ := json.Marshal(m)
	rows, err := owui.DecodeLiveModels([]json.RawMessage{b})
	if err != nil || len(rows) != 1 {
		panic("bad live row")
	}
	return rows[0]
}

func readCatalog(t *testing.T, provider, model string) CatalogModel {
	t.Helper()
	m := readJSONMap(t, "models_dev_entries.json")
	prov, ok := m[provider].(map[string]any)
	if !ok {
		t.Fatalf("missing provider %s", provider)
	}
	models := prov["models"].(map[string]any)
	raw, ok := models[model]
	if !ok {
		t.Fatalf("missing model %s/%s", provider, model)
	}
	b, _ := json.Marshal(raw)
	var cm CatalogModel
	if err := json.Unmarshal(b, &cm); err != nil {
		t.Fatalf("decode catalog model: %v", err)
	}
	return cm
}

func TestOpenRouterMandatoryGLM53(t *testing.T) {
	spec := ConnectionSpec{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}
	row := liveFromMap(readJSONMap(t, "openrouter_glm53.json"))
	facts := ParseLiveRow(spec, row)
	if v, ok := facts.Context.Int(); !ok || v != 1048576 {
		t.Errorf("context = %v %v", v, ok)
	}
	if v, ok := facts.OutputLimit.Int(); !ok || v != 943718 {
		t.Errorf("output = %v %v", v, ok)
	}
	if !facts.NativeContextLength {
		t.Error("OpenRouter top-level context_length should report native meter")
	}
	if facts.Reasoning.OffAllowed {
		t.Error("mandatory reasoning must not allow Off")
	}
	if got := strings.Join(facts.Reasoning.Levels, ","); got != "max,high,low" {
		t.Errorf("levels = %q", got)
	}
	if facts.Reasoning.DefaultLevel != "max" || facts.Reasoning.DefaultEnabled == nil || !*facts.Reasoning.DefaultEnabled {
		t.Errorf("defaults = %+v", facts.Reasoning)
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil {
		t.Fatal("expected control")
	}
	if ids := strings.Join(ctrl.OptionIDs(), ","); ids != "max,high,low" {
		t.Errorf("option ids = %q", ids)
	}
	if ctrl.Options[0].Label != "Max" || ctrl.Options[1].Label != "High" || ctrl.Options[2].Label != "Low" {
		t.Errorf("labels = %+v", ctrl.Options)
	}
	ordered := ctrl.OrderedJSON()
	idxMax := strings.Index(ordered, `"max"`)
	idxHigh := strings.Index(ordered, `"high"`)
	idxLow := strings.Index(ordered, `"low"`)
	if idxMax >= idxHigh || idxHigh >= idxLow {
		t.Errorf("option order not preserved in OrderedJSON: %s", ordered)
	}
	if !strings.Contains(ordered, `"reasoning":{"effort":"max"}`) {
		t.Errorf("params missing reasoning.effort: %s", ordered)
	}
}

func TestOpenRouterOffFromEffortList(t *testing.T) {
	spec := ConnectionSpec{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}
	row := liveFromMap(readJSONMap(t, "openrouter_deepseek.json"))
	facts := ParseLiveRow(spec, row)
	if !facts.Reasoning.OffAllowed {
		t.Fatal("Off should be allowed when none is listed and mandatory is false")
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil {
		t.Fatal("expected control")
	}
	if got := strings.Join(ctrl.OptionIDs(), ","); got != "off,max,high,low" {
		t.Errorf("option ids = %q", got)
	}
	if got := ctrl.Options[0].Params["reasoning"]; !jsonEqual(got, map[string]any{"enabled": false}) {
		t.Errorf("off params = %v", got)
	}
	for _, opt := range ctrl.Options[1:] {
		if _, hasThinking := opt.Params["reasoning"]; !hasThinking {
			t.Errorf("level option missing reasoning: %+v", opt)
		}
		if _, hasBudget := opt.Params["reasoning_max_tokens"]; hasBudget {
			t.Errorf("must not combine level with budget: %+v", opt)
		}
	}
	if !facts.VisionKnown || !facts.VisionSupported {
		t.Errorf("image modality not detected: %+v", facts)
	}
}

func TestOpenRouterSupportedEffortsNullAndOmitted(t *testing.T) {
	spec := ConnectionSpec{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}

	// null -> all documented levels, Off allowed when not mandatory.
	row := liveFromMap(map[string]any{"id": "or.x", "reasoning": map[string]any{"mandatory": false, "supported_efforts": nil}})
	facts := ParseLiveRow(spec, row)
	if !facts.Reasoning.OffAllowed {
		t.Error("null efforts: Off should be allowed when not mandatory")
	}
	if got := strings.Join(facts.Reasoning.Levels, ","); got != "max,xhigh,high,medium,low,minimal" {
		t.Errorf("null efforts levels = %q", got)
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil || len(ctrl.Options) != 7 {
		t.Errorf("null efforts control = %+v", ctrl)
	}

	// null + mandatory -> no Off
	row = liveFromMap(map[string]any{"id": "or.x", "reasoning": map[string]any{"mandatory": true, "supported_efforts": nil}})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.OffAllowed {
		t.Error("null efforts + mandatory: Off must be disallowed")
	}
	ctrl = CompileControl(spec, facts)
	if ctrl == nil || len(ctrl.Options) != 6 {
		t.Errorf("null mandatory control = %+v", ctrl)
	}

	// omitted -> no effort options, no Off
	row = liveFromMap(map[string]any{"id": "or.x", "reasoning": map[string]any{"mandatory": true}})
	facts = ParseLiveRow(spec, row)
	if !facts.Reasoning.OmittedEfforts {
		t.Error("omitted efforts should be flagged")
	}
	if len(facts.Reasoning.Levels) != 0 || facts.Reasoning.OffAllowed {
		t.Errorf("omitted efforts should not synthesize options: %+v", facts.Reasoning)
	}
	if ctrl := CompileControl(spec, facts); ctrl != nil {
		t.Errorf("omitted efforts should produce no control, got %+v", ctrl)
	}

	// wrong type for supported_efforts -> treated as omitted
	row = liveFromMap(map[string]any{"id": "or.x", "reasoning": map[string]any{"supported_efforts": "max"}})
	facts = ParseLiveRow(spec, row)
	if !facts.Reasoning.OmittedEfforts || len(facts.Reasoning.Levels) != 0 {
		t.Errorf("wrong type efforts: %+v", facts.Reasoning)
	}

	// reasoning absent -> unsupported
	row = liveFromMap(map[string]any{"id": "or.x", "context_length": 100})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("absent reasoning should be unsupported, got %q", facts.Reasoning.Supported)
	}
	// reasoning null -> unsupported
	row = liveFromMap(map[string]any{"id": "or.x", "reasoning": nil})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("null reasoning should be unsupported, got %q", facts.Reasoning.Supported)
	}
	// reasoning wrong type (e.g. "unavailable") -> error, not unsupported, so
	// reconciliation retains the last verified control as stale.
	row = liveFromMap(map[string]any{"id": "or.x", "reasoning": "unavailable"})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusError {
		t.Errorf("malformed reasoning should be error, got %q", facts.Reasoning.Supported)
	}
	if !strings.Contains(strings.Join(facts.Notes, ";"), "malformed reasoning") {
		t.Errorf("expected malformed reasoning note, got %v", facts.Notes)
	}
}

func TestDeepSeekChatCompletions(t *testing.T) {
	spec := ConnectionSpec{Key: "ds-prod", Prefix: "ds", Adapter: AdapterDeepSeek, Catalog: CatalogDeepSeek}
	row := liveFromMap(readJSONMap(t, "deepseek_docs.json"))
	facts := ParseLiveRow(spec, row)
	if v, ok := facts.Context.Int(); !ok || v != 1048576 {
		t.Errorf("context = %v %v", v, ok)
	}
	if v, ok := facts.OutputLimit.Int(); !ok || v != 393216 {
		t.Errorf("output = %v %v", v, ok)
	}
	if facts.Reasoning.DefaultLevel != "high" {
		t.Errorf("default level = %q", facts.Reasoning.DefaultLevel)
	}
	if facts.NativeContextLength {
		t.Error("DeepSeek context_window is not the native meter")
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil {
		t.Fatal("expected control")
	}
	if ids := strings.Join(ctrl.OptionIDs(), ","); ids != "off,max,high,low" {
		t.Errorf("ids = %q", ids)
	}
	if !jsonEqual(ctrl.Options[0].Params, map[string]any{"thinking": map[string]any{"type": "disabled"}}) {
		t.Errorf("off params = %v", ctrl.Options[0].Params)
	}
	if !jsonEqual(ctrl.Options[3].Params, map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "low"}) {
		t.Errorf("low params = %v", ctrl.Options[3].Params)
	}
}

func TestDeepSeekCatalogToggle(t *testing.T) {
	spec := ConnectionSpec{Key: "ds-prod", Prefix: "ds", Adapter: AdapterDeepSeek, Catalog: CatalogDeepSeek}
	// Row with no effort metadata -> catalog fill
	row := liveFromMap(map[string]any{"id": "ds.deepseek-flash", "context_window": 1048576, "max_output_tokens": 393216})
	facts := ParseLiveRow(spec, row)
	if !facts.Reasoning.NeedsCatalog {
		t.Fatal("expected catalog need for reasoning")
	}
	cat := readCatalog(t, "deepseek", "deepseek-flash")
	facts = facts.ApplyCatalog(cat, CatalogDeepSeek)
	if !facts.Reasoning.OffAllowed {
		t.Error("catalog toggle should allow Off")
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil || ctrl.OptionIDs()[0] != "off" {
		t.Fatalf("control = %+v", ctrl)
	}
	if !jsonEqual(ctrl.Options[0].Params, map[string]any{"thinking": map[string]any{"type": "disabled"}}) {
		t.Errorf("off params = %v", ctrl.Options[0].Params)
	}
	// Provider unknown effort object (no supported_levels) -> catalog
	row = liveFromMap(map[string]any{"id": "ds.deepseek-flash", "effort": map[string]any{"default_level": "high"}})
	facts = ParseLiveRow(spec, row)
	if !facts.Reasoning.NeedsCatalog {
		t.Error("effort without levels should need catalog")
	}
	// Provider lists none level -> off allowed directly
	row = liveFromMap(map[string]any{"id": "ds.deepseek-flash", "effort": map[string]any{"supported_levels": []string{"none", "low", "high"}}})
	facts = ParseLiveRow(spec, row)
	if !facts.Reasoning.OffAllowed {
		t.Error("none level should allow Off")
	}
}

func TestOpenCodeChatCompletions(t *testing.T) {
	spec := ConnectionSpec{Key: "zen-prod", Prefix: "zen", Adapter: AdapterOpenCode, Catalog: CatalogOpenCode}
	row := liveFromMap(readJSONMap(t, "opencode_glm53.json"))
	facts := ParseLiveRow(spec, row)
	if v, ok := facts.Context.Int(); !ok || v != 1000000 {
		t.Errorf("context = %v %v", v, ok)
	}
	if v, ok := facts.OutputLimit.Int(); !ok || v != 131072 {
		t.Errorf("output = %v %v", v, ok)
	}
	if facts.Reasoning.OffAllowed {
		t.Error("OpenCode forced model must not allow Off")
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil || strings.Join(ctrl.OptionIDs(), ",") != "max,high,low" {
		t.Fatalf("control = %+v", ctrl)
	}
	if ctrl.Options[0].Params["reasoning_effort"] != "max" {
		t.Errorf("params = %v", ctrl.Options[0].Params)
	}
}

func TestOpenCodeToggleAndIDOnly(t *testing.T) {
	spec := ConnectionSpec{Key: "zen-prod", Prefix: "zen", Adapter: AdapterOpenCode, Catalog: CatalogOpenCode}
	row := liveFromMap(readJSONMap(t, "opencode_toggle.json"))
	facts := ParseLiveRow(spec, row)
	if !facts.Reasoning.OffAllowed {
		t.Error("toggle=true should allow Off")
	}
	if facts.Reasoning.DefaultLevel != "high" {
		t.Errorf("default level = %q", facts.Reasoning.DefaultLevel)
	}
	if !facts.VisionSupported {
		t.Error("image/png should imply vision")
	}
	if v, ok := facts.InputLimit.Int(); !ok || v != 900000 {
		t.Errorf("input limit = %v", v)
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil || ctrl.OptionIDs()[0] != "off" {
		t.Fatalf("control = %+v", ctrl)
	}
	if !jsonEqual(ctrl.Options[0].Params, map[string]any{"reasoning_effort": "none"}) {
		t.Errorf("off params = %v", ctrl.Options[0].Params)
	}

	// ID-only listing -> metadata outage, reasoning unknown, needs catalog
	row = liveFromMap(readJSONMap(t, "opencode_id_only.json"))
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported == StatusUnsupported {
		t.Error("ID-only must not mark reasoning unsupported")
	}
	if !facts.Reasoning.NeedsCatalog {
		t.Error("ID-only should request catalog")
	}
	hasNote := false
	for _, n := range facts.Notes {
		if strings.Contains(n, "id-only") {
			hasNote = true
		}
	}
	if !hasNote {
		t.Errorf("expected id-only note, got %v", facts.Notes)
	}
	// Catalog apply after ID-only should still not fabricate if no catalog data
	facts = facts.ApplyCatalog(CatalogModel{}, CatalogOpenCode)
	if facts.Reasoning.Supported == StatusKnown {
		t.Error("empty catalog must not make reasoning known")
	}
}

func TestOpenCodeUnsupportedTypesAndProtocols(t *testing.T) {
	spec := ConnectionSpec{Key: "zen-prod", Prefix: "zen", Adapter: AdapterOpenCode, Catalog: CatalogOpenCode}
	// embedding type
	row := liveFromMap(readJSONMap(t, "opencode_embedding.json"))
	facts := ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("embedding should be unsupported, got %q", facts.Reasoning.Supported)
	}
	if CompileControl(spec, facts) != nil {
		t.Error("embedding must not get a control")
	}
	if len(facts.Notes) == 0 || !strings.Contains(facts.Notes[0], "unsupported model type") {
		t.Errorf("notes = %v", facts.Notes)
	}
	// missing api object
	row = liveFromMap(map[string]any{"id": "zen.x", "type": "chat", "limit": map[string]any{"context": 100}})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusUnsupported || len(facts.Notes) == 0 {
		t.Errorf("missing api should be unsupported: %+v", facts)
	}
	// api without chat-completions
	row = liveFromMap(map[string]any{"id": "zen.x", "type": "chat", "limit": map[string]any{"context": 100}, "api": map[string]any{"messages": map[string]any{}}})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("missing chat-completions should be unsupported: %+v", facts)
	}
	// chat-completions null
	row = liveFromMap(map[string]any{"id": "zen.x", "type": "chat", "limit": map[string]any{"context": 100}, "api": map[string]any{"chat-completions": nil}})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("null chat-completions should be unsupported: %+v", facts)
	}
	// capabilities without reasoning map -> catalog
	row = liveFromMap(map[string]any{"id": "zen.x", "type": "chat", "limit": map[string]any{"context": 100}, "capabilities": map[string]any{}, "api": map[string]any{"chat-completions": map[string]any{}}})
	facts = ParseLiveRow(spec, row)
	if !facts.Reasoning.NeedsCatalog {
		t.Error("missing capabilities.reasoning should need catalog")
	}
	// reasoning.supported false -> unsupported
	row = liveFromMap(map[string]any{"id": "zen.x", "type": "chat", "limit": map[string]any{"context": 100}, "capabilities": map[string]any{"reasoning": map[string]any{"supported": false}}, "api": map[string]any{"chat-completions": map[string]any{}}})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("reasoning.supported=false should be unsupported: %+v", facts)
	}
	// capabilities.reasoning without supported key -> catalog
	row = liveFromMap(map[string]any{"id": "zen.x", "type": "chat", "limit": map[string]any{"context": 100}, "capabilities": map[string]any{"reasoning": map[string]any{"toggle": true}}, "api": map[string]any{"chat-completions": map[string]any{}}})
	facts = ParseLiveRow(spec, row)
	if !facts.Reasoning.NeedsCatalog {
		t.Error("reasoning without supported should need catalog")
	}
	// no capabilities at all -> catalog
	row = liveFromMap(map[string]any{"id": "zen.x", "type": "chat", "limit": map[string]any{"context": 100}, "api": map[string]any{"chat-completions": map[string]any{}}})
	facts = ParseLiveRow(spec, row)
	if !facts.Reasoning.NeedsCatalog {
		t.Error("missing capabilities should need catalog")
	}
	// supported true with neither effort nor toggle -> no control
	row = liveFromMap(map[string]any{"id": "zen.x", "type": "chat", "limit": map[string]any{"context": 100}, "capabilities": map[string]any{"reasoning": map[string]any{"supported": true}}, "api": map[string]any{"chat-completions": map[string]any{}}})
	facts = ParseLiveRow(spec, row)
	if ctrl := CompileControl(spec, facts); ctrl != nil {
		t.Errorf("no effort/toggle should produce no control, got %+v", ctrl)
	}
}

func TestZaiCatalogFamilies(t *testing.T) {
	spec := ConnectionSpec{Key: "zai-prod", Prefix: "zai", Adapter: AdapterZai, Catalog: CatalogZai}
	for _, model := range []string{"glm-5.3", "glm-5.3-flash", "glm-5.4"} {
		t.Run(model, func(t *testing.T) {
			row := liveFromMap(map[string]any{"id": "zai." + model})
			facts := ParseLiveRow(spec, row)
			if !facts.Reasoning.NeedsCatalog {
				t.Fatal("zai should need catalog for reasoning")
			}
			facts = facts.ApplyCatalog(readCatalog(t, "zai", model), CatalogZai)
			if facts.Reasoning.OffAllowed {
				t.Errorf("%s must not allow Off (forced thinking)", model)
			}
			if got := strings.Join(facts.Reasoning.Levels, ","); got != "max,high,low" {
				t.Errorf("%s levels = %q", model, got)
			}
			ctrl := CompileControl(spec, facts)
			if ctrl == nil || strings.Join(ctrl.OptionIDs(), ",") != "max,high,low" {
				t.Errorf("%s control = %+v", model, ctrl)
			}
		})
	}
	// GLM-5.2: toggle + high/max
	row := liveFromMap(map[string]any{"id": "zai.glm-5.2"})
	facts := ParseLiveRow(spec, row).ApplyCatalog(readCatalog(t, "zai", "glm-5.2"), CatalogZai)
	if !facts.Reasoning.OffAllowed || strings.Join(facts.Reasoning.Levels, ",") != "max,high" {
		t.Errorf("glm-5.2 reasoning = %+v", facts.Reasoning)
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil || strings.Join(ctrl.OptionIDs(), ",") != "off,max,high" {
		t.Fatalf("glm-5.2 control = %+v", ctrl)
	}
	if !jsonEqual(ctrl.Options[0].Params, map[string]any{"thinking": map[string]any{"type": "disabled"}}) {
		t.Errorf("glm-5.2 off params = %v", ctrl.Options[0].Params)
	}
	if ctrl.Options[1].Params["reasoning_effort"] != "max" {
		t.Errorf("glm-5.2 max params = %v", ctrl.Options[1].Params)
	}
	// GLM-4.7: toggle only -> only Off option; control has one option
	row = liveFromMap(map[string]any{"id": "zai.glm-4.7"})
	facts = ParseLiveRow(spec, row).ApplyCatalog(readCatalog(t, "zai", "glm-4.7"), CatalogZai)
	if !facts.Reasoning.OffAllowed || len(facts.Reasoning.Levels) != 0 {
		t.Errorf("glm-4.7 reasoning = %+v", facts.Reasoning)
	}
	ctrl = CompileControl(spec, facts)
	if ctrl == nil || strings.Join(ctrl.OptionIDs(), ",") != "off" {
		t.Fatalf("glm-4.7 control = %+v", ctrl)
	}
	// Context differs per route for same model name.
	row = liveFromMap(map[string]any{"id": "zai.glm-5.3"})
	factsZai := ParseLiveRow(spec, row).ApplyCatalog(readCatalog(t, "zai", "glm-5.3"), CatalogZai)
	if v, _ := factsZai.Context.Int(); v != 1000000 {
		t.Errorf("zai glm-5.3 context = %d", v)
	}
	// zai-coding-plan resolves only its own provider key
	specCP := ConnectionSpec{Key: "zai-cp", Prefix: "zaicp", Adapter: AdapterZai, Catalog: CatalogZaiCoding}
	row = liveFromMap(map[string]any{"id": "zaicp.glm-5.3"})
	factsCP := ParseLiveRow(specCP, row).ApplyCatalog(readCatalog(t, CatalogZaiCoding, "glm-5.3"), CatalogZaiCoding)
	if v, _ := factsCP.Context.Int(); v != 1000000 {
		t.Errorf("coding plan glm-5.3 context = %d", v)
	}
	if factsCP.CatalogProvider != CatalogZaiCoding {
		t.Errorf("catalog provider = %q", factsCP.CatalogProvider)
	}
	// zai row with explicit provider limit overrides catalog
	row = liveFromMap(map[string]any{"id": "zai.glm-5.3", "limit": map[string]any{"context": 500000, "output": 1000}})
	facts = ParseLiveRow(spec, row).ApplyCatalog(readCatalog(t, "zai", "glm-5.3"), CatalogZai)
	if v, _ := facts.Context.Int(); v != 500000 {
		t.Errorf("provider limit should win, got %d", v)
	}
	if v, _ := facts.OutputLimit.Int(); v != 1000 {
		t.Errorf("provider output should win, got %d", v)
	}
}

func TestProviderProhibitionWinsOverCatalog(t *testing.T) {
	spec := ConnectionSpec{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}
	// Provider marks mandatory with no supported_efforts; catalog lists efforts + none.
	row := liveFromMap(map[string]any{"id": "or.z-ai/glm-5.3", "context_length": 1048576, "reasoning": map[string]any{"mandatory": true}})
	facts := ParseLiveRow(spec, row)
	facts = facts.ApplyCatalog(readCatalog(t, "openrouter", "z-ai/glm-5.3"), CatalogOpenRouter)
	if facts.Reasoning.OffAllowed {
		t.Error("catalog must not add Off when provider says mandatory")
	}
	if ctrl := CompileControl(spec, facts); ctrl != nil && ctrl.OptionIDs()[0] == "off" {
		t.Errorf("catalog must not enable Off: %+v", ctrl)
	}
	// Context still filled from catalog since provider omitted it? OpenRouter row has context known here;
	// use a row without context to verify catalog fill of unknown context.
	row = liveFromMap(map[string]any{"id": "or.z-ai/glm-5.3", "reasoning": map[string]any{"mandatory": true}})
	facts = ParseLiveRow(spec, row)
	if facts.Context.Status != StatusUnknown {
		t.Fatalf("expected unknown context before catalog, got %q", facts.Context.Status)
	}
	facts = facts.ApplyCatalog(readCatalog(t, "openrouter", "z-ai/glm-5.3"), CatalogOpenRouter)
	if v, ok := facts.Context.Int(); !ok || v != 1048576 {
		t.Errorf("catalog context = %v %v", v, ok)
	}
	if !facts.CatalogUsed || facts.CatalogProvider != CatalogOpenRouter {
		t.Errorf("catalog provenance not recorded: %+v", facts)
	}
}

func TestCatalogNeverOverridesUnsupported(t *testing.T) {
	facts := ModelFacts{Context: Unsupported("provider:test"), InputLimit: Unknown(), OutputLimit: Unknown(), InputModalities: Unsupported("provider:test"), Reasoning: Reasoning{Supported: StatusUnsupported}}
	facts = facts.ApplyCatalog(CatalogModel{Limit: &CatalogLimit{Context: 100, Input: 50, Output: 10}, Modalities: &CatalogModalities{Input: []string{"text"}}}, "test")
	if facts.Context.Status != StatusUnsupported || facts.InputModalities.Status != StatusUnsupported {
		t.Errorf("catalog overrode unsupported fields: %+v", facts)
	}
	if v, ok := facts.InputLimit.Int(); !ok || v != 50 {
		t.Errorf("unknown input limit should be filled, got %v", v)
	}
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("catalog overrode unsupported reasoning: %+v", facts.Reasoning)
	}
}

func TestCatalogReasoningUnsupportedWhenFalse(t *testing.T) {
	facts := ModelFacts{Context: Known(1, "p"), Reasoning: Reasoning{Supported: StatusUnknown, NeedsCatalog: true}}
	cat := CatalogModel{Reasoning: new(bool)}
	facts = facts.ApplyCatalog(cat, "zai")
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("reasoning=false should yield unsupported, got %q", facts.Reasoning.Supported)
	}
	// Catalog with no reasoning data leaves unknown
	facts = ModelFacts{Reasoning: Reasoning{Supported: StatusUnknown, NeedsCatalog: true}}
	facts = facts.ApplyCatalog(CatalogModel{}, "zai")
	if facts.Reasoning.Supported != StatusUnknown {
		t.Errorf("empty catalog reasoning should stay unknown, got %q", facts.Reasoning.Supported)
	}
}

func TestCatalogHelper(t *testing.T) {
	if !(CatalogModel{Modalities: &CatalogModalities{Input: []string{"text", "image/png"}}}).HasImageInput() {
		t.Error("image/png should be detected")
	}
	if (CatalogModel{Modalities: &CatalogModalities{Input: []string{"text"}}}).HasImageInput() {
		t.Error("text only should not be image")
	}
	if (CatalogModel{}).HasImageInput() {
		t.Error("nil modalities should not be image")
	}
}

func TestNeedsCatalog(t *testing.T) {
	complete := ModelFacts{Context: Known(1, "p"), InputLimit: Known(1, "p"), OutputLimit: Known(1, "p"), InputModalities: Known([]string{"text"}, "p"), Reasoning: Reasoning{Supported: StatusKnown}}
	if complete.NeedsCatalog() {
		t.Error("complete facts should not need catalog")
	}
	if !(ModelFacts{}).NeedsCatalog() {
		t.Error("empty facts should need catalog")
	}
	unknownReasoning := complete
	unknownReasoning.Reasoning = Reasoning{Supported: StatusUnknown}
	if !unknownReasoning.NeedsCatalog() {
		t.Error("unknown reasoning should need catalog")
	}
}

func TestPrefixMappingAndCollisions(t *testing.T) {
	specs := []ConnectionSpec{
		{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter},
		{Key: "o-prod", Prefix: "o", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter},
	}
	rows := []owui.LiveModel{
		{ID: "or.z-ai/glm-5.3", Name: "n"},
		{ID: "or", Name: "bare"},
		{ID: "or.", Name: "trailing"},
		{ID: "xx.unknown", Name: "u"},
		{ID: "noprefix", Name: "p"},
		{ID: "tether.personal", OwnerID: "u1"},
		{ID: "router-model", OwnedBy: "router"},
		{ID: "pipe-model", Pipe: true},
		{ID: "preset-model", Preset: true},
	}
	res := MapLiveRows(rows, specs)
	// "or.z-ai/glm-5.3" matches both "or" and "o"? StripPrefix("or.z-ai/glm-5.3","o") -> not "o." prefix (it's "or."), so only or-prod.
	if len(res.Collisions) != 0 {
		t.Errorf("unexpected collisions: %+v", res.Collisions)
	}
	if len(res.Matched) != 1 {
		t.Fatalf("matched = %+v", res.Matched)
	}
	m := res.Matched[0]
	if m.Spec.Key != "or-prod" || m.UpstreamID != "z-ai/glm-5.3" || m.OWUIID != "or.z-ai/glm-5.3" {
		t.Errorf("matched = %+v", m)
	}
	if len(res.UnknownPrefixes) != 1 || res.UnknownPrefixes[0] != "xx" {
		t.Errorf("unknown prefixes = %v", res.UnknownPrefixes)
	}
	if res.Skipped != 8 {
		t.Errorf("skipped = %d", res.Skipped)
	}

	// Two connections producing the same Open WebUI ID.
	same := []ConnectionSpec{
		{Key: "a", Prefix: "p", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter},
		{Key: "b", Prefix: "p", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter},
	}
	res = MapLiveRows([]owui.LiveModel{{ID: "p.m1"}}, same)
	if len(res.Matched) != 0 || len(res.Collisions) != 1 || !res.CollidingIDs["p.m1"] {
		t.Errorf("expected collision, got %+v", res)
	}

	// Duplicate open webui IDs across distinct connections impossible with distinct prefixes
	// unless the rows themselves are duplicated.
	dup := []ConnectionSpec{{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}}
	res = MapLiveRows([]owui.LiveModel{{ID: "or.m1"}, {ID: "or.m1"}}, dup)
	if len(res.Matched) != 0 || len(res.Collisions) != 1 {
		t.Errorf("expected duplicate-row collision, got %+v", res)
	}
}

func TestStripPrefix(t *testing.T) {
	tests := []struct {
		id, prefix, want string
		ok               bool
	}{
		{"or.z-ai/glm-5.3", "or", "z-ai/glm-5.3", true},
		{"or.a.b.c", "or", "a.b.c", true},
		{"or.", "or", "", false},
		{"or", "or", "", false},
		{"orr.x", "or", "", false},
		{"x.or.y", "or", "", false},
		{"or.free:free", "or", "free:free", true},
		{"or.model-2026-01-01", "or", "model-2026-01-01", true},
		{"or.foo", "", "", false},
	}
	for _, tc := range tests {
		got, ok := StripPrefix(tc.id, tc.prefix)
		if got != tc.want || ok != tc.ok {
			t.Errorf("StripPrefix(%q,%q) = %q,%v want %q,%v", tc.id, tc.prefix, got, ok, tc.want, tc.ok)
		}
	}
	if p, ok := SplitDiscoveredPrefix("xx.model"); !ok || p != "xx" {
		t.Errorf("SplitDiscoveredPrefix = %q,%v", p, ok)
	}
	if _, ok := SplitDiscoveredPrefix("nodot"); ok {
		t.Error("no-dot id should not have prefix")
	}
	if _, ok := SplitDiscoveredPrefix("trailing."); ok {
		t.Error("trailing dot should not have prefix")
	}
}

func TestNestedOpenAIRowFacts(t *testing.T) {
	row := liveFromMap(map[string]any{
		"id": "or.z-ai/glm-5.3",
		"openai": map[string]any{
			"context_length": 1048576,
			"reasoning":      map[string]any{"mandatory": true, "supported_efforts": []any{"max", "high", "low"}, "default_effort": "max"},
			"architecture":   map[string]any{"input_modalities": []any{"text"}},
			"top_provider":   map[string]any{"max_completion_tokens": 943718},
		},
	})
	spec := ConnectionSpec{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}
	facts := ParseLiveRow(spec, row)
	if v, ok := facts.Context.Int(); !ok || v != 1048576 {
		t.Errorf("nested context = %v %v", v, ok)
	}
	if !facts.NativeContextLength {
		t.Error("nested openai.context_length should be detected as native meter fallback")
	}
	if facts.NativeMeterSource != "openai.context_length" {
		t.Errorf("native source = %q", facts.NativeMeterSource)
	}
	if ctrl := CompileControl(spec, facts); ctrl == nil || strings.Join(ctrl.OptionIDs(), ",") != "max,high,low" {
		t.Errorf("nested control = %+v", ctrl)
	}
}

func TestMissingFieldsStatuses(t *testing.T) {
	spec := ConnectionSpec{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}
	row := liveFromMap(map[string]any{"id": "or.empty"})
	facts := ParseLiveRow(spec, row)
	if facts.Context.Status != StatusUnknown {
		t.Errorf("context status = %q", facts.Context.Status)
	}
	if facts.InputLimit.Status != StatusUnknown || facts.OutputLimit.Status != StatusUnknown {
		t.Errorf("limits should be unknown: %+v", facts)
	}
	if facts.InputModalities.Status != StatusUnknown {
		t.Errorf("modalities should be unknown: %+v", facts.InputModalities)
	}
	if facts.VisionKnown {
		t.Error("vision should not be known")
	}
	// Failed field helper
	f := Failed("provider:openrouter")
	if f.Status != StatusError {
		t.Errorf("failed status = %q", f.Status)
	}
	if _, ok := f.Int(); ok {
		t.Error("failed field should not return int")
	}
	// Unsupported field and numeric conversion helpers
	if _, ok := Unsupported("x").Int(); ok {
		t.Error("unsupported should not return int")
	}
	if _, ok := Known("not-int", "x").Int(); ok {
		t.Error("non-numeric should not convert")
	}
	for _, v := range []any{int64(7), float64(8), json.Number("9"), 10} {
		if i, ok := Known(v, "x").Int(); !ok {
			t.Errorf("value %T should convert", v)
		} else if i < 7 || i > 10 {
			t.Errorf("unexpected int %d", i)
		}
	}
	if _, ok := Known("not-a-slice", "x").Strings(); ok {
		t.Error("non-slice should not convert to strings")
	}
	if _, ok := Unsupported("x").Strings(); ok {
		t.Error("unsupported should not convert to strings")
	}
	if v, ok := Known([]string{"a"}, "x").Strings(); !ok || len(v) != 1 {
		t.Error("string slice should convert")
	}
}

func TestUnknownAdapter(t *testing.T) {
	spec := ConnectionSpec{Key: "k", Prefix: "p", Adapter: "nonexistent"}
	facts := ParseLiveRow(spec, liveFromMap(map[string]any{"id": "p.m"}))
	if len(facts.Notes) == 0 || facts.Notes[0] != "unknown adapter" {
		t.Errorf("notes = %v", facts.Notes)
	}
	if CompileControl(spec, facts) != nil {
		t.Error("unknown adapter should produce no control")
	}
	// Known reasoning but unknown adapter -> compile returns nil
	spec2 := ConnectionSpec{Key: "k", Prefix: "p", Adapter: "nonexistent"}
	facts2 := ModelFacts{Reasoning: Reasoning{Supported: StatusKnown, Levels: []string{"high"}}}
	if CompileControl(spec2, facts2) != nil {
		t.Error("unknown adapter compile should return nil")
	}
}

func TestCompileNoOptions(t *testing.T) {
	spec := ConnectionSpec{Key: "k", Prefix: "p", Adapter: AdapterDeepSeek}
	facts := ModelFacts{Reasoning: Reasoning{Supported: StatusKnown}}
	if CompileControl(spec, facts) != nil {
		t.Error("no levels and no off should produce no control")
	}
	facts.Reasoning.Supported = StatusUnsupported
	if CompileControl(spec, facts) != nil {
		t.Error("unsupported reasoning should produce no control")
	}
}

func TestCatalogReasoningTrueWithoutOptions(t *testing.T) {
	facts := ModelFacts{Reasoning: Reasoning{Supported: StatusUnknown, NeedsCatalog: true}}
	tr := true
	facts = facts.ApplyCatalog(CatalogModel{Reasoning: &tr}, "zai")
	if facts.Reasoning.Supported != StatusKnown {
		t.Errorf("reasoning true should make supported known, got %q", facts.Reasoning.Supported)
	}
	if len(facts.Reasoning.Levels) != 0 || facts.Reasoning.OffAllowed {
		t.Errorf("no options should be generated: %+v", facts.Reasoning)
	}
}

func TestControlHelpers(t *testing.T) {
	a := &Control{Label: "Thinking", Options: []Option{
		{ID: "off", Label: "Off", Params: map[string]any{"a": 1}},
		{ID: "high", Label: "High", Params: map[string]any{"b": 2}},
	}}
	b := &Control{Label: "Thinking", Options: []Option{
		{ID: "off", Label: "Off", Params: map[string]any{"a": 1}},
		{ID: "high", Label: "High", Params: map[string]any{"b": 2}},
	}}
	if !a.Equal(b) {
		t.Error("equal controls should match")
	}
	b.Options[0], b.Options[1] = b.Options[1], b.Options[0]
	if a.Equal(b) {
		t.Error("reordered options should not be equal")
	}
	if a.Equal(nil) || (*Control)(nil).Equal(a) {
		t.Error("nil comparison wrong")
	}
	if (*Control)(nil).ToMap() != nil {
		t.Error("nil ToMap should be nil")
	}
	if (*Control)(nil).OrderedJSON() != "null" {
		t.Error("nil OrderedJSON should be null")
	}
	a.Description = "desc"
	if !strings.Contains(a.OrderedJSON(), `"description":"desc"`) {
		t.Errorf("description missing from OrderedJSON: %s", a.OrderedJSON())
	}
	m := a.ToMap()
	if m["label"] != "Thinking" || m["display"] != "menu" {
		t.Errorf("ToMap = %v", m)
	}
}

func TestLevelHelpers(t *testing.T) {
	got := LevelsDescending([]string{"low", "max", "none", "high", "low", "off", "", "minimal", "xhigh", "medium"})
	want := []string{"max", "xhigh", "high", "medium", "low", "minimal"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("LevelsDescending = %v", got)
	}
	for level, label := range map[string]string{
		"off": "Off", "minimal": "Minimal", "low": "Low", "medium": "Medium",
		"high": "High", "xhigh": "Extra high", "max": "Max", "custom": "custom",
	} {
		if got := LevelLabel(level); got != label {
			t.Errorf("LevelLabel(%q) = %q, want %q", level, got, label)
		}
	}
}

func TestJSONHelpers(t *testing.T) {
	if _, ok := asInt("x"); ok {
		t.Error("string should not be int")
	}
	if _, ok := asInt(int64(3)); !ok {
		t.Error("int64 should be int")
	}
	if _, ok := asInt(float64(3)); !ok {
		t.Error("float64 should be int")
	}
	if _, ok := asInt(json.Number("3")); !ok {
		t.Error("json.Number should be int")
	}
	if _, ok := asInt(json.Number("3.5")); !ok {
		t.Error("float json.Number should be int")
	}
	if _, ok := asInt(true); ok {
		t.Error("bool should not be int")
	}
	if _, ok := asString(1); ok {
		t.Error("int should not be string")
	}
	if _, ok := asBool("true"); ok {
		t.Error("string should not be bool")
	}
	if _, ok := asMap("x"); ok {
		t.Error("string should not be map")
	}
	if _, ok := asSlice("x"); ok {
		t.Error("string should not be slice")
	}
	if _, ok := stringSlice("x"); ok {
		t.Error("string should not be []string")
	}
	if out, ok := stringSlice([]any{"a", 1, "b"}); !ok || len(out) != 2 {
		t.Errorf("stringSlice = %v %v", out, ok)
	}
	if out, ok := stringSlice([]string{"a"}); !ok || len(out) != 1 {
		t.Errorf("stringSlice []string = %v %v", out, ok)
	}
	l := newLookup(map[string]any{"s": "v", "i": json.Number("2"), "b": true, "m": map[string]any{"x": 1}, "l": []any{"a"}})
	if v, ok := l.getString("s"); !ok || v != "v" {
		t.Error("getString failed")
	}
	if v, ok := l.getInt("i"); !ok || v != 2 {
		t.Error("getInt failed")
	}
	if v, ok := l.getBool("b"); !ok || !v {
		t.Error("getBool failed")
	}
	if _, ok := l.getMap("m"); !ok {
		t.Error("getMap failed")
	}
	if v, ok := l.getStrings("l"); !ok || len(v) != 1 {
		t.Error("getStrings failed")
	}
	if _, ok := l.getString("missing"); ok {
		t.Error("missing key should not be ok")
	}
	if _, ok := l.getString("m"); ok {
		t.Error("non-string should not be ok")
	}
	if _, ok := l.getInt("missing"); ok {
		t.Error("missing int should not be ok")
	}
	if _, ok := l.getBool("missing"); ok {
		t.Error("missing bool should not be ok")
	}
	if _, ok := l.getStrings("missing"); ok {
		t.Error("missing strings should not be ok")
	}
	if _, ok := l.getMap("missing"); ok {
		t.Error("missing map should not be ok")
	}
	if _, ok := newLookup(nil).get("x"); ok {
		t.Error("nil lookup should not find")
	}
}

func TestSortedKeysProvider(t *testing.T) {
	keys := sortedKeys(map[string]any{"b": 1, "a": 2})
	if strings.Join(keys, ",") != "a,b" {
		t.Errorf("sortedKeys = %v", keys)
	}
}

func TestZaiProviderFieldsAndFallbacks(t *testing.T) {
	spec := ConnectionSpec{Key: "zai-prod", Prefix: "zai", Adapter: AdapterZai, Catalog: CatalogZai}
	// Provider limit object wins
	row := liveFromMap(map[string]any{"id": "zai.glm-5.3", "limit": map[string]any{"context": 500000, "input": 400000, "output": 1000}})
	facts := ParseLiveRow(spec, row)
	if v, _ := facts.Context.Int(); v != 500000 {
		t.Errorf("context = %d", v)
	}
	if v, _ := facts.InputLimit.Int(); v != 400000 {
		t.Errorf("input = %d", v)
	}
	if v, _ := facts.OutputLimit.Int(); v != 1000 {
		t.Errorf("output = %d", v)
	}
	// context_window and max_output_tokens fallback
	row = liveFromMap(map[string]any{"id": "zai.glm-5.3", "context_window": 700, "max_output_tokens": 70})
	facts = ParseLiveRow(spec, row)
	if v, _ := facts.Context.Int(); v != 700 {
		t.Errorf("context_window = %d", v)
	}
	if v, _ := facts.OutputLimit.Int(); v != 70 {
		t.Errorf("max_output_tokens = %d", v)
	}
	// modalities object and input_modalities array
	row = liveFromMap(map[string]any{"id": "zai.glm-5.3", "modalities": map[string]any{"input": []any{"text"}}})
	facts = ParseLiveRow(spec, row)
	if !facts.VisionKnown || facts.VisionSupported {
		t.Errorf("modalities text-only: %+v", facts)
	}
	row = liveFromMap(map[string]any{"id": "zai.glm-5.3", "input_modalities": []any{"text", "image"}})
	facts = ParseLiveRow(spec, row)
	if !facts.VisionKnown || !facts.VisionSupported {
		t.Errorf("input_modalities image: %+v", facts)
	}
}

func TestOpenCodeInputLimitAbsentAndDefaultIgnored(t *testing.T) {
	spec := ConnectionSpec{Key: "zen-prod", Prefix: "zen", Adapter: AdapterOpenCode, Catalog: CatalogOpenCode}
	row := liveFromMap(map[string]any{
		"id": "zen.x", "type": "chat",
		"limit":        map[string]any{"context": 1000, "output": 100},
		"capabilities": map[string]any{"reasoning": map[string]any{"supported": true, "toggle": true, "default": map[string]any{"type": "budget", "value": 100}}},
		"api":          map[string]any{"chat-completions": map[string]any{}},
	})
	facts := ParseLiveRow(spec, row)
	if _, ok := facts.InputLimit.Int(); ok {
		t.Error("input limit should be unknown when absent")
	}
	if facts.Reasoning.DefaultLevel != "" {
		t.Errorf("non-effort default should be ignored: %q", facts.Reasoning.DefaultLevel)
	}
	if !facts.Reasoning.OffAllowed || len(facts.Reasoning.Levels) != 0 {
		t.Errorf("toggle only reasoning: %+v", facts.Reasoning)
	}
}

func TestDeepSeekNoEffortNoCatalogData(t *testing.T) {
	spec := ConnectionSpec{Key: "ds-prod", Prefix: "ds", Adapter: AdapterDeepSeek, Catalog: CatalogDeepSeek}
	row := liveFromMap(map[string]any{"id": "ds.x", "context_window": 1000})
	facts := ParseLiveRow(spec, row)
	if !facts.Reasoning.NeedsCatalog {
		t.Error("missing effort should request catalog")
	}
	facts = facts.ApplyCatalog(CatalogModel{}, CatalogDeepSeek)
	if facts.Reasoning.Supported == StatusKnown {
		t.Error("empty catalog must leave reasoning unknown")
	}
	// Effort object with empty levels -> catalog
	row = liveFromMap(map[string]any{"id": "ds.x", "context_window": 1000, "effort": map[string]any{"supported_levels": []any{}}})
	facts = ParseLiveRow(spec, row)
	if !facts.Reasoning.NeedsCatalog {
		t.Error("empty levels should request catalog")
	}
}

func TestPrefixHelperSort(t *testing.T) {
	res := MapLiveRows([]owui.LiveModel{
		{ID: "zz.m"},
		{ID: "aa.m"},
		{ID: "mm.m"},
	}, []ConnectionSpec{{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}})
	if strings.Join(res.UnknownPrefixes, ",") != "aa,mm,zz" {
		t.Errorf("unknown prefixes not sorted: %v", res.UnknownPrefixes)
	}
}

func TestJSONEqualDeepCases(t *testing.T) {
	if !jsonEqual(map[string]any{"a": []any{1, 2}}, map[string]any{"a": []any{1, 2}}) {
		t.Error("equal nested should match")
	}
	if jsonEqual(map[string]any{"a": []any{1}}, map[string]any{"a": []any{1, 2}}) {
		t.Error("different slice length should not match")
	}
	if jsonEqual(map[string]any{"a": 1}, map[string]any{"a": 1, "b": 2}) {
		t.Error("different map length should not match")
	}
	if jsonEqual(map[string]any{"a": 1}, "not-a-map") {
		t.Error("map vs scalar should not match")
	}
	if jsonEqual([]any{1}, map[string]any{"a": 1}) {
		t.Error("slice vs map should not match")
	}
	if jsonEqual(func() {}, func() {}) {
		t.Error("unmarshalable should not match")
	}
	if !deepEqual("a", "a") || deepEqual(1, 2) {
		t.Error("scalar deepEqual wrong")
	}
}

func TestDeepSeekResponsesAPITypeRejected(t *testing.T) {
	spec := ConnectionSpec{Key: "ds-prod", Prefix: "ds", Adapter: AdapterDeepSeek, Catalog: CatalogDeepSeek, APIType: "responses"}
	row := liveFromMap(map[string]any{"id": "ds.deepseek-flash", "context_window": 1048576, "effort": map[string]any{"supported_levels": []any{"low", "high", "max"}}})
	facts := ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("responses api should be unsupported, got %q", facts.Reasoning.Supported)
	}
	if CompileControl(spec, facts) != nil {
		t.Error("responses api must not get a control")
	}
	if len(facts.Notes) == 0 || !strings.Contains(facts.Notes[0], "responses") {
		t.Errorf("notes = %v", facts.Notes)
	}
	// Chat completions (default/empty) accepted.
	spec.APIType = "chat-completions"
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusKnown {
		t.Errorf("chat completions should be known, got %q", facts.Reasoning.Supported)
	}
}

func TestProviderDescriptionExtracted(t *testing.T) {
	spec := ConnectionSpec{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}
	row := liveFromMap(map[string]any{"id": "or.x", "context_length": 100, "description": "Provider text"})
	facts := ParseLiveRow(spec, row)
	if facts.ProviderDescription != "Provider text" {
		t.Errorf("description = %q", facts.ProviderDescription)
	}
	row = liveFromMap(map[string]any{"id": "or.x", "context_length": 100, "description": "   "})
	if ParseLiveRow(spec, row).ProviderDescription != "" {
		t.Error("blank provider description should be ignored")
	}
}

func TestNeedsCatalogForAdapterWithOptions(t *testing.T) {
	m := ModelFacts{
		Context: Known(1, "p"), OutputLimit: Known(1, "p"), InputModalities: Known([]string{"text"}, "p"),
		Reasoning: Reasoning{Supported: StatusUnknown},
	}
	if !NeedsCatalogForAdapterWithOptions(AdapterOpenRouter, m, true) {
		t.Error("unknown reasoning should need catalog when reasoning controls enabled")
	}
	if NeedsCatalogForAdapterWithOptions(AdapterOpenRouter, m, false) {
		t.Error("unknown reasoning should not need catalog when reasoning controls disabled")
	}
	if !NeedsCatalogForAdapter(AdapterOpenRouter, m) {
		t.Error("NeedsCatalogForAdapter should default to reasoning controls enabled")
	}
	m.Context = Unknown()
	if !NeedsCatalogForAdapterWithOptions(AdapterOpenRouter, m, false) {
		t.Error("unknown context should still need catalog when reasoning controls disabled")
	}
	if !NeedsCatalogForAdapter("unknown-adapter", ModelFacts{}) {
		t.Error("unknown adapter fallback should need catalog for empty facts")
	}
}

func TestProviderLevelsWithCatalogToggleAndViceVersa(t *testing.T) {
	spec := ConnectionSpec{Key: "zen-prod", Prefix: "zen", Adapter: AdapterOpenCode, Catalog: CatalogOpenCode}
	// Provider supplies effort only; catalog supplies toggle.
	row := liveFromMap(map[string]any{
		"id": "zen.x", "type": "chat",
		"limit":        map[string]any{"context": 1000000, "output": 131072},
		"capabilities": map[string]any{"reasoning": map[string]any{"supported": true, "effort": []any{"low", "high"}}},
		"api":          map[string]any{"chat-completions": map[string]any{}},
	})
	facts := ParseLiveRow(spec, row)
	if !facts.Reasoning.LevelsKnown || facts.Reasoning.OffKnown {
		t.Fatalf("expected levels known and off unknown: %+v", facts.Reasoning)
	}
	cat := CatalogModel{
		Reasoning:  boolPtr(true),
		Modalities: &CatalogModalities{Input: []string{"text", "image"}, Output: []string{"text"}},
		ReasoningOptions: []CatalogReasoningOption{
			{Type: "toggle"}, {Type: "effort", Values: []string{"max", "low", "high"}},
		},
	}
	facts = facts.ApplyCatalog(cat, CatalogOpenCode)
	if strings.Join(facts.Reasoning.Levels, ",") != "high,low" {
		t.Errorf("provider levels must win over catalog: %v", facts.Reasoning.Levels)
	}
	if !facts.Reasoning.OffAllowed || !facts.Reasoning.OffKnown {
		t.Errorf("off should be filled from catalog: %+v", facts.Reasoning)
	}
	// Vision derived from catalog modalities too (adapter.finishFacts called after ApplyCatalog).
	if !facts.VisionKnown || !facts.VisionSupported {
		t.Errorf("catalog modalities should update vision facts: %+v", facts)
	}

	// Provider supplies toggle only; catalog supplies efforts.
	row = liveFromMap(map[string]any{
		"id": "zen.y", "type": "chat",
		"limit":        map[string]any{"context": 1000000, "output": 131072},
		"capabilities": map[string]any{"reasoning": map[string]any{"toggle": true}},
		"api":          map[string]any{"chat-completions": map[string]any{}},
	})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.OffKnown != true || facts.Reasoning.LevelsKnown {
		t.Fatalf("expected toggle known, levels unknown: %+v", facts.Reasoning)
	}
	facts = facts.ApplyCatalog(cat, CatalogOpenCode)
	if !facts.Reasoning.OffAllowed {
		t.Error("provider toggle must be preserved")
	}
	if strings.Join(facts.Reasoning.Levels, ",") != "max,high,low" {
		t.Errorf("catalog levels should fill: %v", facts.Reasoning.Levels)
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil || strings.Join(ctrl.OptionIDs(), ",") != "off,max,high,low" {
		t.Errorf("control = %+v", ctrl)
	}

	// Provider supplies supported=true only -> catalog fills both levels and toggle.
	row = liveFromMap(map[string]any{
		"id": "zen.z", "type": "chat",
		"limit":        map[string]any{"context": 1000000, "output": 131072},
		"capabilities": map[string]any{"reasoning": map[string]any{"supported": true}},
		"api":          map[string]any{"chat-completions": map[string]any{}},
	})
	facts = ParseLiveRow(spec, row)
	facts = facts.ApplyCatalog(cat, CatalogOpenCode)
	if !facts.Reasoning.OffAllowed || strings.Join(facts.Reasoning.Levels, ",") != "max,high,low" {
		t.Errorf("catalog should fill both: %+v", facts.Reasoning)
	}

	// supported=false is an early rejection, catalog never fills.
	row = liveFromMap(map[string]any{
		"id": "zen.no", "type": "chat",
		"limit":        map[string]any{"context": 1000000, "output": 131072},
		"capabilities": map[string]any{"reasoning": map[string]any{"supported": false, "toggle": true}},
		"api":          map[string]any{"chat-completions": map[string]any{}},
	})
	facts = ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Fatalf("supported=false should be unsupported")
	}
	facts = facts.ApplyCatalog(cat, CatalogOpenCode)
	if facts.Reasoning.Supported != StatusUnsupported || len(facts.Reasoning.Levels) != 0 || facts.Reasoning.OffAllowed {
		t.Errorf("catalog must not override explicit prohibition: %+v", facts.Reasoning)
	}
}

func TestDeepSeekOffForcedToggleFalse(t *testing.T) {
	spec := ConnectionSpec{Key: "ds-prod", Prefix: "ds", Adapter: AdapterDeepSeek, Catalog: CatalogDeepSeek}
	// Explicit toggle=false -> forced thinking, no Off.
	row := liveFromMap(map[string]any{
		"id": "ds.forced", "context_window": 1048576,
		"effort": map[string]any{"supported_levels": []any{"low", "high", "max"}, "default_level": "high", "toggle": false},
	})
	facts := ParseLiveRow(spec, row)
	if facts.Reasoning.OffAllowed {
		t.Error("effort.toggle=false should forbid Off")
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil || strings.Join(ctrl.OptionIDs(), ",") != "max,high,low" {
		t.Errorf("forced control = %+v", ctrl)
	}
	// Default (no toggle field) allows Off even when none is absent from levels.
	row = liveFromMap(map[string]any{
		"id": "ds.deepseek-flash", "context_window": 1048576,
		"effort": map[string]any{"supported_levels": []any{"low", "high", "max"}},
	})
	facts = ParseLiveRow(spec, row)
	if !facts.Reasoning.OffAllowed {
		t.Error("DeepSeek Chat Completions default should allow Off independently of supported_levels")
	}
	ctrl = CompileControl(spec, facts)
	if ctrl == nil || strings.Join(ctrl.OptionIDs(), ",") != "off,max,high,low" {
		t.Errorf("default control = %+v", ctrl)
	}
}

func TestCatalogFillsMissingOnlyAndPreservesError(t *testing.T) {
	// Status error must never be overridden by catalog.
	facts := ModelFacts{Reasoning: Reasoning{Supported: StatusError, LevelsKnown: true, OffKnown: true}}
	facts = facts.ApplyCatalog(CatalogModel{Reasoning: boolPtr(true), ReasoningOptions: []CatalogReasoningOption{{Type: "effort", Values: []string{"low", "high"}}}}, "openrouter")
	if facts.Reasoning.Supported != StatusError || len(facts.Reasoning.Levels) != 0 {
		t.Errorf("error status must be preserved: %+v", facts.Reasoning)
	}
	// Provider gives levels and off known; catalog doesn't change them.
	facts = ModelFacts{Reasoning: Reasoning{Supported: StatusKnown, Levels: []string{"high"}, LevelsKnown: true, OffAllowed: false, OffKnown: true}}
	facts = facts.ApplyCatalog(CatalogModel{Reasoning: boolPtr(true), ReasoningOptions: []CatalogReasoningOption{{Type: "toggle"}, {Type: "effort", Values: []string{"low", "high", "max"}}}}, "openrouter")
	if strings.Join(facts.Reasoning.Levels, ",") != "high" || facts.Reasoning.OffAllowed {
		t.Errorf("provider values must win: %+v", facts.Reasoning)
	}
	// Reasoning=false from catalog applies only when no provider evidence exists.
	facts = ModelFacts{Reasoning: Reasoning{Supported: StatusUnknown}}
	tr := false
	facts = facts.ApplyCatalog(CatalogModel{Reasoning: &tr}, "zai")
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("catalog reasoning=false should mark unsupported: %+v", facts.Reasoning)
	}
	// If provider supplied levels, catalog reasoning=false must not override.
	facts = ModelFacts{Reasoning: Reasoning{Supported: StatusUnknown, Levels: []string{"high"}, LevelsKnown: true}}
	facts = facts.ApplyCatalog(CatalogModel{Reasoning: &tr}, "zai")
	if facts.Reasoning.Supported == StatusUnsupported {
		t.Errorf("catalog negative must not override provider effort evidence: %+v", facts.Reasoning)
	}
}

func boolPtr(b bool) *bool { return &b }

func TestOpenRouterOmittedEffortsNotFilledByCatalog(t *testing.T) {
	spec := ConnectionSpec{Key: "or-prod", Prefix: "or", Adapter: AdapterOpenRouter, Catalog: CatalogOpenRouter}
	row := liveFromMap(map[string]any{
		"id":        "or.z-ai/glm-5.3",
		"reasoning": map[string]any{"mandatory": true},
	})
	facts := ParseLiveRow(spec, row)
	if !facts.Reasoning.OmittedEfforts {
		t.Errorf("omitted supported_efforts should be flagged: %+v", facts.Reasoning)
	}
	if ctrl := CompileControl(spec, facts); ctrl != nil {
		t.Fatalf("omitted efforts should produce no control before catalog, got %+v", ctrl)
	}
	facts = facts.ApplyCatalog(CatalogModel{
		Reasoning:        boolPtr(true),
		ReasoningOptions: []CatalogReasoningOption{{Type: "toggle"}, {Type: "effort", Values: []string{"low", "high", "max"}}},
	}, CatalogOpenRouter)
	if len(facts.Reasoning.Levels) != 0 || facts.Reasoning.OffAllowed {
		t.Errorf("catalog must not add options when OpenRouter omits supported_efforts: %+v", facts.Reasoning)
	}
	if ctrl := CompileControl(spec, facts); ctrl != nil {
		t.Errorf("omitted efforts must still produce no control, got %+v", ctrl)
	}
}

func TestCatalogReasoningFalsePreservesProviderKnownSupport(t *testing.T) {
	// Provider-known reasoning support must not be turned into unsupported by catalog reasoning:false.
	facts := ModelFacts{Reasoning: Reasoning{Supported: StatusKnown, NeedsCatalog: true}}
	tr := false
	facts = facts.ApplyCatalog(CatalogModel{Reasoning: &tr}, "opencode")
	if facts.Reasoning.Supported != StatusKnown {
		t.Errorf("provider-known support was overridden: %q", facts.Reasoning.Supported)
	}
	if facts.Reasoning.OffAllowed || facts.Reasoning.LevelsKnown || facts.Reasoning.OffKnown {
		t.Errorf("catalog reasoning:false must not set options when provider support is known: %+v", facts.Reasoning)
	}
	// Unknown provider support still accepts the catalog negative answer.
	facts = ModelFacts{Reasoning: Reasoning{Supported: StatusUnknown}}
	facts = facts.ApplyCatalog(CatalogModel{Reasoning: &tr}, "opencode")
	if facts.Reasoning.Supported != StatusUnsupported {
		t.Errorf("unknown support should adopt catalog reasoning:false, got %q", facts.Reasoning.Supported)
	}
}

func TestCatalogProvenanceRecordedForPartialReasoningFill(t *testing.T) {
	spec := ConnectionSpec{Key: "zen-prod", Prefix: "zen", Adapter: AdapterOpenCode, Catalog: CatalogOpenCode}
	// Provider says reasoning is supported but gives no effort/toggle; catalog fills both.
	row := liveFromMap(map[string]any{
		"id": "zen.x", "type": "chat",
		"limit":        map[string]any{"context": 1000000, "output": 131072},
		"capabilities": map[string]any{"reasoning": map[string]any{"supported": true}},
		"api":          map[string]any{"chat-completions": map[string]any{}},
	})
	facts := ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != StatusKnown || facts.Reasoning.FromCatalog {
		t.Fatalf("expected provider-known support before catalog: %+v", facts.Reasoning)
	}
	facts = facts.ApplyCatalog(CatalogModel{
		Reasoning:        boolPtr(true),
		ReasoningOptions: []CatalogReasoningOption{{Type: "toggle"}, {Type: "effort", Values: []string{"low", "high"}}},
	}, CatalogOpenCode)
	if !facts.Reasoning.FromCatalog {
		t.Error("FromCatalog must be set when catalog fills levels/off")
	}
	if !facts.CatalogUsed || facts.CatalogProvider != CatalogOpenCode {
		t.Errorf("catalog provenance not recorded: used=%v provider=%q", facts.CatalogUsed, facts.CatalogProvider)
	}
	if facts.Reasoning.Source != "provider:opencode" {
		t.Errorf("support source should remain provider, got %q", facts.Reasoning.Source)
	}
	ctrl := CompileControl(spec, facts)
	if ctrl == nil || strings.Join(ctrl.OptionIDs(), ",") != "off,high,low" {
		t.Fatalf("control = %+v", ctrl)
	}
	// Provider-only facts do not set FromCatalog.
	row2 := liveFromMap(readJSONMap(t, "opencode_glm53.json"))
	facts2 := ParseLiveRow(spec, row2)
	if facts2.Reasoning.FromCatalog || facts2.CatalogUsed {
		t.Errorf("provider-only facts must not record catalog provenance: %+v", facts2)
	}
}

func TestEqualControlTreatsOmittedDisplayMenuAsEqual(t *testing.T) {
	withDisplay := map[string]any{
		"label": "Thinking", "display": "menu",
		"options": map[string]any{
			"off":  map[string]any{"label": "Off", "params": map[string]any{"thinking": map[string]any{"type": "disabled"}}},
			"high": map[string]any{"label": "High", "params": map[string]any{"reasoning_effort": "high"}},
		},
	}
	withoutDisplay := map[string]any{
		"label": "Thinking",
		"options": map[string]any{
			"off":  map[string]any{"label": "Off", "params": map[string]any{"thinking": map[string]any{"type": "disabled"}}},
			"high": map[string]any{"label": "High", "params": map[string]any{"reasoning_effort": "high"}},
		},
	}
	if !EqualControl(withDisplay, withoutDisplay) {
		t.Error("omitted display should equal display:menu")
	}
	if !EqualControl(withoutDisplay, withDisplay) {
		t.Error("comparison should be symmetric")
	}
	// Non-default display must still differ.
	slider := map[string]any{
		"label": "Thinking", "display": "slider",
		"options": map[string]any{
			"off":  map[string]any{"label": "Off", "params": map[string]any{"thinking": map[string]any{"type": "disabled"}}},
			"high": map[string]any{"label": "High", "params": map[string]any{"reasoning_effort": "high"}},
		},
	}
	if EqualControl(slider, withoutDisplay) {
		t.Error("slider must not equal menu")
	}
	// Labels, option IDs and option params still compared.
	if EqualControl(withDisplay, map[string]any{"label": "Other", "options": withDisplay["options"]}) {
		t.Error("label difference must be detected")
	}
	if EqualControl(withDisplay, map[string]any{"label": "Thinking", "options": map[string]any{
		"off": map[string]any{"label": "Off", "params": map[string]any{"thinking": map[string]any{"type": "disabled"}}},
	}}) {
		t.Error("missing option must be detected")
	}
	if EqualControl(withDisplay, map[string]any{"label": "Thinking", "options": map[string]any{
		"off":  map[string]any{"label": "Off", "params": map[string]any{"thinking": map[string]any{"type": "disabled"}}},
		"high": map[string]any{"label": "High", "params": map[string]any{"reasoning_effort": "low"}},
	}}) {
		t.Error("option param difference must be detected")
	}
	// Non-control values pass through unchanged.
	if NormalizeControlMap("x") != "x" {
		t.Error("non-map should be unchanged")
	}
	if nm, ok := NormalizeControlMap(map[string]any{"display": "menu"}).(map[string]any); !ok || nm["display"] != "menu" {
		t.Error("map without options should be unchanged")
	}
	if NormalizeControlMap(nil) != nil {
		t.Error("nil should be unchanged")
	}
	if s, ok := NormalizeControlMap(withDisplay).(map[string]any); !ok || s["display"] != nil {
		t.Errorf("display:menu should be removed: %+v", s)
	}
	// If display is non-string, it is kept.
	if nm, ok := NormalizeControlMap(map[string]any{"display": 1, "options": map[string]any{}}).(map[string]any); !ok || nm["display"] != 1 {
		t.Error("non-string display should be preserved")
	}
}

package reconcile

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Ardakilic/openproperties/internal/owui"
	"github.com/Ardakilic/openproperties/internal/providers"
	"github.com/Ardakilic/openproperties/internal/store"
)

func openRouterSpec() providers.ConnectionSpec {
	return providers.ConnectionSpec{Key: "or-prod", Prefix: "or", Adapter: providers.AdapterOpenRouter, Catalog: providers.CatalogOpenRouter}
}

func deepSeekSpec() providers.ConnectionSpec {
	return providers.ConnectionSpec{Key: "ds-prod", Prefix: "ds", Adapter: providers.AdapterDeepSeek, Catalog: providers.CatalogDeepSeek}
}

func openCodeSpec() providers.ConnectionSpec {
	return providers.ConnectionSpec{Key: "zen-prod", Prefix: "zen", Adapter: providers.AdapterOpenCode, Catalog: providers.CatalogOpenCode}
}

func applyPolicy(allow ...string) Policy {
	p := Policy{Apply: true, ApplyAllowlist: map[string]bool{}, MaxWritesPerRun: 25}
	for _, a := range allow {
		p.ApplyAllowlist[a] = true
	}
	return p
}

func dryPolicy() Policy {
	return Policy{Apply: false, ApplyAllowlist: map[string]bool{}, MaxWritesPerRun: 25}
}

func defaultFeatures() Features {
	return Features{
		ReasoningControls:            true,
		ContextDescriptionIfEmpty:    true,
		ContextHelpOnManagedControls: true,
		ReplyReserve:                 32768,
		SafetyMargin:                 8192,
		CompactionGlobalCap:          80000,
	}
}

func openRouterFacts(t *testing.T) providers.ModelFacts {
	t.Helper()
	row := liveFromMap(t, `{
		"id":"or.z-ai/glm-5.3",
		"context_length":1048576,
		"top_provider":{"max_completion_tokens":943718},
		"architecture":{"input_modalities":["text"]},
		"reasoning":{"mandatory":true,"default_enabled":true,"supported_efforts":["max","high","low"],"default_effort":"max"}
	}`)
	return providers.ParseLiveRow(openRouterSpec(), row)
}

func liveFromMap(t *testing.T, raw string) owui.LiveModel {
	t.Helper()
	rows, err := owui.DecodeLiveModels([]json.RawMessage{json.RawMessage(raw)})
	if err != nil || len(rows) != 1 {
		t.Fatalf("bad live row %q: %v", raw, err)
	}
	return rows[0]
}

func baseInput(t *testing.T, facts providers.ModelFacts, spec providers.ConnectionSpec, owuiID string) Input {
	t.Helper()
	return Input{
		Instance:      "home",
		ConnectionKey: spec.Key,
		UpstreamID:    strings.TrimPrefix(owuiID, spec.Prefix+"."),
		OWUIID:        owuiID,
		ModelName:     owuiID,
		Name:          owuiID,
		Spec:          spec,
		Facts:         facts,
		Now:           1_800_000_000,
		Policy:        dryPolicy(),
		Features:      defaultFeatures(),
	}
}

func TestFirstSyncFillsOnlyAbsent(t *testing.T) {
	facts := openRouterFacts(t)
	in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{
		ID: "or.z-ai/glm-5.3", Name: "n", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{
			"temperature": 0.7,
			"system":      "keep me",
			"knowledge":   []any{},
			"tools":       []any{"t"},
		},
		Meta: map[string]any{"tags": []any{"x"}, "description": "Existing"},
	}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	if d.Action != ActionUpdate {
		t.Fatalf("action = %q reasons=%v", d.Action, d.Reasons)
	}
	params, meta := ApplyDecision(in.Saved, d)
	if fmt.Sprint(params["temperature"]) != "0.7" || params["system"] != "keep me" {
		t.Errorf("unrelated params damaged: %+v", params)
	}
	if meta["description"] != "Existing" {
		t.Errorf("existing description changed: %+v", meta)
	}
	// Control option order preserved
	ctrl := params["model_controls"].(map[string]any)["catalogThinking"].(map[string]any)
	if ctrl["label"] != "Thinking" || ctrl["display"] != "menu" {
		t.Errorf("control = %+v", ctrl)
	}
	opts := ctrl["options"].(map[string]any)
	if len(opts) != 3 {
		t.Errorf("options = %+v", opts)
	}
	if _, hasOff := opts["off"]; hasOff {
		t.Error("mandatory model must not have off")
	}
	if _, hasDefault := ctrl["default"]; hasDefault {
		t.Error("default must be omitted")
	}
	// Help text placed on managed control because description exists
	if ctrl["description"] != "Context 1,048,576 tokens · Max output 943,718 tokens" {
		t.Errorf("control description = %v", ctrl["description"])
	}
	// Original field state recorded
	foundControl := false
	for _, f := range d.Fields {
		if f.Path == OwnedControl {
			foundControl = true
			if f.Present || f.Original.Present {
				t.Errorf("original should be absent: %+v", f)
			}
		}
	}
	if !foundControl {
		t.Error("control field not planned")
	}
}

func TestPreExistingControlPreserved(t *testing.T) {
	facts := openRouterFacts(t)
	in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{
		ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"model_controls": map[string]any{"catalogThinking": map[string]any{"label": "Mine", "options": map[string]any{"x": map[string]any{"label": "X", "params": map[string]any{}}}}}},
		Meta:   map[string]any{"description": "desc"},
	}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	for _, f := range d.Fields {
		if f.Path == OwnedControl {
			if f.Action != ActionSkip {
				t.Errorf("pre-existing control should be skipped, got %q", f.Action)
			}
		}
	}
	if d.Action == ActionUpdate {
		t.Errorf("should not update pre-existing control: %+v", d)
	}
}

func TestPreExistingReasoningParamsPreserved(t *testing.T) {
	facts := openRouterFacts(t)
	for _, key := range []string{"reasoning", "reasoning_effort", "thinking"} {
		in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
		in.HasSaved = true
		in.Saved = &SavedRecord{
			ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
			Params: map[string]any{key: map[string]any{"effort": "high"}},
		}
		in.Policy = applyPolicy("or.z-ai/glm-5.3")
		d := Plan(in)
		for _, f := range d.Fields {
			if f.Path == OwnedControl && f.Action != ActionSkip {
				t.Errorf("pre-existing %s should skip control, got %q", key, f.Action)
			}
		}
	}
	// custom_params variant
	in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"custom_params": map[string]any{"reasoning": map[string]any{"effort": "high"}}}}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	for _, f := range d.Fields {
		if f.Path == OwnedControl && f.Action != ActionSkip {
			t.Errorf("custom_params reasoning should skip control, got %q", f.Action)
		}
	}
	// Global defaults variant
	in = baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true}
	in.GlobalDefaults = map[string]any{"reasoning_effort": "high"}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d = Plan(in)
	for _, f := range d.Fields {
		if f.Path == OwnedControl && f.Action != ActionSkip {
			t.Errorf("global default reasoning should skip control, got %q", f.Action)
		}
	}
}

func TestSameIDProviderDriftUpdatesOwned(t *testing.T) {
	facts := openRouterFacts(t)
	spec := openRouterSpec()
	first := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	first.HasSaved = true
	first.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true}
	first.Policy = applyPolicy("or.z-ai/glm-5.3")
	d1 := Plan(first)
	if d1.Action != ActionUpdate {
		t.Fatalf("first action = %q", d1.Action)
	}
	// Simulate written control
	params, meta := ApplyDecision(first.Saved, d1)
	writtenControl := params["model_controls"].(map[string]any)["catalogThinking"]
	_ = meta
	managed := map[string]store.ManagedEntry{
		OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: writtenControl, Source: "provider:openrouter", VerifiedAt: first.Now},
	}
	managedJSON, _ := json.Marshal(managed)
	prev := &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3", ManagedJSON: string(managedJSON), Status: store.StatusSynced}

	// Provider now reports only low and high
	row := liveFromMap(t, `{"id":"or.z-ai/glm-5.3","context_length":1048576,"reasoning":{"mandatory":true,"supported_efforts":["high","low"],"default_effort":"high"}}`)
	newFacts := providers.ParseLiveRow(spec, row)
	second := baseInput(t, newFacts, spec, "or.z-ai/glm-5.3")
	second.HasSaved = true
	second.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Params: map[string]any{
		"model_controls": map[string]any{"catalogThinking": writtenControl},
	}, Meta: map[string]any{"description": "Existing"}}
	second.Prev = prev
	second.Policy = applyPolicy("or.z-ai/glm-5.3")
	d2 := Plan(second)
	if d2.Action != ActionUpdate {
		t.Fatalf("drift action = %q reasons=%v", d2.Action, d2.Reasons)
	}
	if !d2.RemovesOption {
		t.Error("removing max should set RemovesOption")
	}
	params2, _ := ApplyDecision(second.Saved, d2)
	ctrl2 := params2["model_controls"].(map[string]any)["catalogThinking"].(map[string]any)
	opts2 := ctrl2["options"].(map[string]any)
	if _, hasMax := opts2["max"]; hasMax {
		t.Error("max should be removed")
	}
	if len(opts2) != 2 {
		t.Errorf("options = %+v", opts2)
	}
}

func TestUnchangedSecondRunZeroWrites(t *testing.T) {
	facts := openRouterFacts(t)
	spec := openRouterSpec()
	first := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	first.HasSaved = true
	first.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{"description": "Existing"}}
	first.Policy = applyPolicy("or.z-ai/glm-5.3")
	d1 := Plan(first)
	params, meta := ApplyDecision(first.Saved, d1)
	writtenControl := params["model_controls"].(map[string]any)["catalogThinking"]
	managed := map[string]store.ManagedEntry{
		OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: writtenControl, Source: "provider:openrouter", VerifiedAt: first.Now},
	}
	managedJSON, _ := json.Marshal(managed)
	prev := &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3", ManagedJSON: string(managedJSON), Status: store.StatusSynced}

	second := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	second.HasSaved = true
	second.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Params: params, Meta: meta}
	second.Prev = prev
	second.Policy = applyPolicy("or.z-ai/glm-5.3")
	d2 := Plan(second)
	if d2.Action != ActionNone {
		t.Fatalf("second run should be none, got %q fields=%+v reasons=%v", d2.Action, d2.Fields, d2.Reasons)
	}
	for _, f := range d2.Fields {
		if f.Action == ActionUpdate || f.Action == ActionCreate {
			t.Errorf("unexpected write field: %+v", f)
		}
	}
}

func TestSourceChangeSameEffectiveValueNoWrite(t *testing.T) {
	spec := openRouterSpec()
	facts := openRouterFacts(t)
	first := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	first.HasSaved = true
	first.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{"description": "Existing"}}
	first.Policy = applyPolicy("or.z-ai/glm-5.3")
	d1 := Plan(first)
	params, meta := ApplyDecision(first.Saved, d1)
	writtenControl := params["model_controls"].(map[string]any)["catalogThinking"]
	managed := map[string]store.ManagedEntry{
		OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: writtenControl, Source: "catalog:openrouter", VerifiedAt: first.Now},
	}
	managedJSON, _ := json.Marshal(managed)
	prev := &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3", ManagedJSON: string(managedJSON), Status: store.StatusSynced}

	// Now provider supplies same control; source changes from catalog to provider.
	second := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	second.HasSaved = true
	second.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Params: params, Meta: meta}
	second.Prev = prev
	second.Policy = applyPolicy("or.z-ai/glm-5.3")
	d2 := Plan(second)
	if d2.Action != ActionNone {
		t.Fatalf("source change with same effective value should not write, got %q", d2.Action)
	}
	for _, f := range d2.Fields {
		if f.Path == OwnedControl {
			if f.Action != ActionNone {
				t.Errorf("control field action = %q", f.Action)
			}
			if f.Source != "provider:openrouter" {
				t.Errorf("source should refresh to provider, got %q", f.Source)
			}
		}
	}
}

func TestOperatorEditConflict(t *testing.T) {
	facts := openRouterFacts(t)
	spec := openRouterSpec()
	in := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{
		ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"model_controls": map[string]any{"catalogThinking": map[string]any{
			"label": "Thinking", "display": "menu",
			"options": map[string]any{"custom": map[string]any{"label": "Custom", "params": map[string]any{"reasoning_effort": "low"}}},
		}}},
		Meta: map[string]any{"description": "Existing"},
	}
	managed := map[string]store.ManagedEntry{
		OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: map[string]any{"label": "Thinking"}, VerifiedAt: 1},
	}
	managedJSON, _ := json.Marshal(managed)
	in.Prev = &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3", ManagedJSON: string(managedJSON)}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	if d.Action != ActionConflict || d.Status != StatusConflict {
		t.Fatalf("expected conflict, got action=%q status=%q", d.Action, d.Status)
	}
	for _, f := range d.Fields {
		if f.Path == OwnedControl && f.Action != ActionConflict {
			t.Errorf("control field should conflict, got %q", f.Action)
		}
	}
	// Operator removed owned control
	in.Saved.Params = map[string]any{}
	d = Plan(in)
	if d.Action != ActionConflict {
		t.Fatalf("removed owned control should conflict, got %q", d.Action)
	}
}

func TestOwnedControlExplicitlyUnsupportedRemoved(t *testing.T) {
	spec := openRouterSpec()
	managed := map[string]store.ManagedEntry{
		OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: map[string]any{"label": "Thinking", "options": map[string]any{"high": map[string]any{"label": "High", "params": map[string]any{"reasoning": map[string]any{"effort": "high"}}}}}, VerifiedAt: 1},
	}
	managedJSON, _ := json.Marshal(managed)
	// Saved has the last applied control
	savedCtrl := managed[OwnedControl].LastApplied
	// Provider now says reasoning unsupported
	row := liveFromMap(t, `{"id":"or.z-ai/glm-5.3","context_length":1048576}`)
	facts := providers.ParseLiveRow(spec, row)
	in := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"model_controls": map[string]any{"catalogThinking": savedCtrl}},
		Meta:   map[string]any{"description": "Existing"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3", ManagedJSON: string(managedJSON)}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	if !d.RemovesControl || d.Action != ActionUpdate {
		t.Fatalf("expected removal update, got action=%q removes=%v reasons=%v", d.Action, d.RemovesControl, d.Reasons)
	}
	params, _ := ApplyDecision(in.Saved, d)
	if _, ok := params["model_controls"]; ok {
		t.Errorf("model_controls should be removed: %+v", params)
	}
}

func TestDisappearingEffortReported(t *testing.T) {
	spec := openRouterSpec()
	lastApplied := map[string]any{"label": "Thinking", "display": "menu", "options": map[string]any{
		"max":  map[string]any{"label": "Max", "params": map[string]any{"reasoning": map[string]any{"effort": "max"}}},
		"high": map[string]any{"label": "High", "params": map[string]any{"reasoning": map[string]any{"effort": "high"}}},
		"low":  map[string]any{"label": "Low", "params": map[string]any{"reasoning": map[string]any{"effort": "low"}}},
	}}
	managed := map[string]store.ManagedEntry{OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: lastApplied, VerifiedAt: 1}}
	managedJSON, _ := json.Marshal(managed)
	row := liveFromMap(t, `{"id":"or.z-ai/glm-5.3","context_length":1048576,"reasoning":{"mandatory":true,"supported_efforts":["high","low"]}}`)
	facts := providers.ParseLiveRow(spec, row)
	in := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"model_controls": map[string]any{"catalogThinking": lastApplied}},
		Meta:   map[string]any{"description": "Existing"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3", ManagedJSON: string(managedJSON)}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	if !d.RemovesOption {
		t.Error("disappearing max should mark RemovesOption")
	}
	if d.Action != ActionUpdate {
		t.Fatalf("action = %q", d.Action)
	}
}

func TestDryRunPlansWithoutOwnership(t *testing.T) {
	facts := openRouterFacts(t)
	in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true}
	in.Policy = dryPolicy()
	d := Plan(in)
	if d.WriteAllowed {
		t.Error("dry-run must not allow writes")
	}
	if d.Action != ActionUpdate {
		t.Errorf("dry-run should still plan update, got %q", d.Action)
	}
	// Summary in dry-run reports 0 writes but changed plans
	s := Summarize([]Decision{d}, true)
	if s.Writes != 0 {
		t.Errorf("dry-run summary writes = %d", s.Writes)
	}
	if s.Updates != 1 || s.Changed != 1 {
		t.Errorf("dry-run summary = %+v", s)
	}
}

func TestAllowlistVsAllMapped(t *testing.T) {
	facts := openRouterFacts(t)
	in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true}
	// allowlist without this id -> skip
	in.Policy = applyPolicy("ds.deepseek-flash")
	d := Plan(in)
	if d.Action != ActionSkip || d.Status != StatusSkipped {
		t.Fatalf("not allowlisted should skip: %q %q", d.Action, d.Status)
	}
	// allowlisted -> update
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d = Plan(in)
	if d.Action != ActionUpdate || !d.WriteAllowed {
		t.Fatalf("allowlisted should update: %+v", d)
	}
	// all mapped -> update
	in.Policy = Policy{Apply: true, ApplyAllMapped: true, MaxWritesPerRun: 25}
	d = Plan(in)
	if d.Action != ActionUpdate || !d.WriteAllowed {
		t.Fatalf("all mapped should update: %+v", d)
	}
	// empty allowlist with all mapped false -> skip
	in.Policy = applyPolicy()
	d = Plan(in)
	if d.Action != ActionSkip {
		t.Fatalf("empty allowlist should skip: %+v", d)
	}
}

func TestWriteCap(t *testing.T) {
	var decisions []Decision
	for i := 0; i < 5; i++ {
		decisions = append(decisions, Decision{OWUIID: "m" + string(rune('a'+i)), Action: ActionUpdate, WriteAllowed: true, Status: StatusSynced})
	}
	decisions = append(decisions, Decision{OWUIID: "skip", Action: ActionSkip, Status: StatusSkipped})
	allowed := ApplyWriteCap(decisions, 2)
	if allowed != 2 {
		t.Fatalf("allowed = %d", allowed)
	}
	writes := 0
	for _, d := range decisions {
		if d.Action == ActionUpdate {
			writes++
		}
	}
	if writes != 2 {
		t.Errorf("writes after cap = %d", writes)
	}
	if decisions[2].Action != ActionSkip || decisions[2].Status != StatusSkipped {
		t.Errorf("third should be skipped: %+v", decisions[2])
	}
	if !strings.Contains(strings.Join(decisions[2].Reasons, ";"), "max_writes_per_run") {
		t.Errorf("reason missing: %v", decisions[2].Reasons)
	}
	// maxWrites <= 0 defaults to 25
	decisions2 := []Decision{{Action: ActionUpdate, WriteAllowed: true}}
	if ApplyWriteCap(decisions2, 0) != 1 {
		t.Error("default cap should allow 1 write")
	}
}

func TestMassRemovalAbort(t *testing.T) {
	var decisions []Decision
	for i := 0; i < 6; i++ {
		decisions = append(decisions, Decision{
			OWUIID: "m" + string(rune('a'+i)), Action: ActionUpdate, WriteAllowed: true,
			RemovesOption: i < 4, Managed: map[string]store.ManagedEntry{OwnedControl: {}},
		})
	}
	if !ShouldAbortMassChange(decisions, Policy{Apply: true}) {
		t.Error("4/6 removals should trigger mass-change guard")
	}
	// Below min models (4 models) -> no abort
	fewer := decisions[:4]
	if ShouldAbortMassChange(fewer, Policy{Apply: true}) {
		t.Error("fewer than 5 owned should not trigger guard")
	}
	// Below half (2/6) -> no abort
	for i := range decisions {
		decisions[i].RemovesOption = i < 2
	}
	if ShouldAbortMassChange(decisions, Policy{Apply: true}) {
		t.Error("2/6 removals should not trigger guard")
	}
	// None removing -> no abort
	for i := range decisions {
		decisions[i].RemovesOption = false
	}
	if ShouldAbortMassChange(decisions, Policy{Apply: true}) {
		t.Error("no removals should not trigger guard")
	}
	// Write not allowed -> not counted
	for i := range decisions {
		decisions[i].RemovesOption = true
		decisions[i].WriteAllowed = false
	}
	if ShouldAbortMassChange(decisions, Policy{Apply: true}) {
		t.Error("non-writable removals should not trigger guard")
	}
}

func TestContextTextFormatting(t *testing.T) {
	tests := []struct {
		context, output int
		want            string
	}{
		{1048576, 393216, "Context 1,048,576 tokens · Max output 393,216 tokens"},
		{1000000, 0, "Context 1,000,000 tokens"},
		{0, 131072, "Max output 131,072 tokens"},
		{0, 0, ""},
		{999, 1000, "Context 999 tokens · Max output 1,000 tokens"},
	}
	for _, tc := range tests {
		if got := FormatContextText(tc.context, tc.output); got != tc.want {
			t.Errorf("FormatContextText(%d,%d) = %q, want %q", tc.context, tc.output, got, tc.want)
		}
	}
}

func TestDescriptionFilledOnlyWhenEmpty(t *testing.T) {
	// DeepSeek facts: context + output known, mandatory-ish with no off
	row := liveFromMap(t, `{"id":"ds.deepseek-flash","context_window":1048576,"max_output_tokens":393216,"effort":{"supported_levels":["low","high","max"]}}`)
	facts := providers.ParseLiveRow(deepSeekSpec(), row)

	// Absent description -> fill
	in := baseInput(t, facts, deepSeekSpec(), "ds.deepseek-flash")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "ds.deepseek-flash", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{}}
	in.Policy = applyPolicy("ds.deepseek-flash")
	d := Plan(in)
	if d.Description != "Context 1,048,576 tokens · Max output 393,216 tokens" {
		t.Errorf("description = %q", d.Description)
	}
	_, meta := ApplyDecision(in.Saved, d)
	if meta["description"] != "Context 1,048,576 tokens · Max output 393,216 tokens" {
		t.Errorf("applied meta = %+v", meta)
	}
	// Blank whitespace description -> fill
	in.Saved.Meta = map[string]any{"description": "   "}
	d = Plan(in)
	if d.Description == "" {
		t.Error("blank description should be filled")
	}
	// Non-empty description -> preserved, help text on control
	in.Saved.Meta = map[string]any{"description": "My custom description"}
	d = Plan(in)
	if d.Description != "" {
		t.Errorf("non-empty description should not be overwritten: %q", d.Description)
	}
	if d.Control == nil || d.Control.Description != "Context 1,048,576 tokens · Max output 393,216 tokens" {
		t.Errorf("help text not placed on control: %+v", d.Control)
	}
	if d.ControlHelpText == "" {
		t.Error("ControlHelpText should be recorded")
	}
	// Feature disabled -> no description written
	in.Features.ContextDescriptionIfEmpty = false
	in.Saved.Meta = map[string]any{}
	d = Plan(in)
	if d.Description != "" {
		t.Errorf("disabled description feature must not write: %q", d.Description)
	}
}

func TestOnlyContextKnownDescription(t *testing.T) {
	row := liveFromMap(t, `{"id":"ds.deepseek-flash","context_window":1000000,"effort":{"supported_levels":["high"]}}`)
	facts := providers.ParseLiveRow(deepSeekSpec(), row)
	in := baseInput(t, facts, deepSeekSpec(), "ds.deepseek-flash")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "ds.deepseek-flash", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{}}
	in.Policy = applyPolicy("ds.deepseek-flash")
	d := Plan(in)
	if d.Description != "Context 1,000,000 tokens" {
		t.Errorf("description = %q", d.Description)
	}
}

func TestOperatorEditedDescriptionConflict(t *testing.T) {
	row := liveFromMap(t, `{"id":"ds.deepseek-flash","context_window":1048576,"effort":{"supported_levels":["low","high","max"]}}`)
	facts := providers.ParseLiveRow(deepSeekSpec(), row)
	managed := map[string]store.ManagedEntry{
		OwnedDescription: {Original: store.OriginalValue{Present: false}, LastApplied: "Context 1,000,000 tokens", VerifiedAt: 1},
	}
	managedJSON, _ := json.Marshal(managed)
	in := baseInput(t, facts, deepSeekSpec(), "ds.deepseek-flash")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "ds.deepseek-flash", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Meta: map[string]any{"description": "Operator wrote this"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash", ManagedJSON: string(managedJSON)}
	in.Policy = applyPolicy("ds.deepseek-flash")
	d := Plan(in)
	for _, f := range d.Fields {
		if f.Path == OwnedDescription && f.Action != ActionConflict {
			t.Errorf("operator-edited description should conflict, got %q", f.Action)
		}
	}
}

func TestOwnedDescriptionUpdatedAndUnchanged(t *testing.T) {
	row := liveFromMap(t, `{"id":"ds.deepseek-flash","context_window":1048576,"effort":{"supported_levels":["low","high","max"]}}`)
	facts := providers.ParseLiveRow(deepSeekSpec(), row)
	// Same value -> no write
	managed := map[string]store.ManagedEntry{
		OwnedDescription: {Original: store.OriginalValue{Present: false}, LastApplied: "Context 1,048,576 tokens", VerifiedAt: 1},
	}
	managedJSON, _ := json.Marshal(managed)
	in := baseInput(t, facts, deepSeekSpec(), "ds.deepseek-flash")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "ds.deepseek-flash", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Meta: map[string]any{"description": "Context 1,048,576 tokens"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash", ManagedJSON: string(managedJSON)}
	in.Policy = applyPolicy("ds.deepseek-flash")
	d := Plan(in)
	for _, f := range d.Fields {
		if f.Path == OwnedDescription && f.Action != ActionNone {
			t.Errorf("unchanged description action = %q", f.Action)
		}
	}
	// Changed capacity -> update (saved still equals last applied, provider changed desired)
	in.Saved.Meta = map[string]any{"description": "Context 999 tokens"}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ManagedJSON: string(mustMarshal(map[string]store.ManagedEntry{OwnedDescription: {Original: store.OriginalValue{Present: false}, LastApplied: "Context 999 tokens", VerifiedAt: 1}}))}
	d = Plan(in)
	found := false
	for _, f := range d.Fields {
		if f.Path == OwnedDescription {
			found = true
			if f.Action != ActionUpdate {
				t.Errorf("changed capacity should update, got %q", f.Action)
			}
		}
	}
	if !found {
		t.Error("description field missing")
	}
	// Operator removed owned description -> conflict
	in.Saved.Meta = map[string]any{}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ManagedJSON: string(mustMarshal(map[string]store.ManagedEntry{OwnedDescription: {Original: store.OriginalValue{Present: false}, LastApplied: "Context 1,048,576 tokens", VerifiedAt: 1}}))}
	d = Plan(in)
	for _, f := range d.Fields {
		if f.Path == OwnedDescription && f.Action != ActionConflict {
			t.Errorf("removed owned description should conflict, got %q", f.Action)
		}
	}
}

func TestNoReasoningNoManagedControlDescriptionNotAvailable(t *testing.T) {
	// OpenRouter model with reasoning absent (unsupported), existing description -> no display field
	row := liveFromMap(t, `{"id":"or.m","context_length":1000}`)
	facts := providers.ParseLiveRow(openRouterSpec(), row)
	in := baseInput(t, facts, openRouterSpec(), "or.m")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.m", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Meta: map[string]any{"description": "Existing"}}
	in.Policy = applyPolicy("or.m")
	d := Plan(in)
	hasDisplay := false
	for _, r := range d.Reasons {
		if strings.Contains(r, "no display field available") {
			hasDisplay = true
		}
	}
	if !hasDisplay {
		t.Errorf("expected no-display reason, got %v", d.Reasons)
	}
	if d.Action == ActionUpdate {
		t.Errorf("nothing to write, got %q", d.Action)
	}
}

func TestNativeMeterAvailableAndMissing(t *testing.T) {
	// OpenRouter has top-level context_length -> native meter true
	orFacts := openRouterFacts(t)
	in := baseInput(t, orFacts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{"description": "d"}}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	in.Features.RequireNativeContextDisplay = true
	d := Plan(in)
	if d.Status == StatusPartial {
		t.Error("OpenRouter native meter present should not be partial")
	}
	if !d.NativeMeter {
		t.Error("native meter should be true for OpenRouter")
	}

	// DeepSeek has context_window -> native meter missing -> partial with require flag
	dsRow := liveFromMap(t, `{"id":"ds.deepseek-flash","context_window":1048576,"effort":{"supported_levels":["low","high","max"]}}`)
	dsFacts := providers.ParseLiveRow(deepSeekSpec(), dsRow)
	in2 := baseInput(t, dsFacts, deepSeekSpec(), "ds.deepseek-flash")
	in2.HasSaved = true
	in2.Saved = &SavedRecord{ID: "ds.deepseek-flash", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{"description": "d"}}
	in2.Policy = applyPolicy("ds.deepseek-flash")
	in2.Features.RequireNativeContextDisplay = true
	d2 := Plan(in2)
	if d2.Status != StatusPartial {
		t.Errorf("missing native meter with require flag should be partial, got %q", d2.Status)
	}
	if d2.NativeMeter {
		t.Error("DeepSeek native meter should be false")
	}
	// Without require flag -> synced
	in2.Features.RequireNativeContextDisplay = false
	d2 = Plan(in2)
	if d2.Status == StatusPartial {
		t.Errorf("without require flag should not be partial, got %q", d2.Status)
	}
}

func TestVisionAndCompactionFlags(t *testing.T) {
	// OpenCode row with vision and context
	row := liveFromMap(t, `{
		"id":"zen.glm-5.3","type":"chat","limit":{"context":1000000,"input":900000,"output":131072},
		"modalities":{"input":["text","image/png"]},
		"capabilities":{"reasoning":{"supported":true,"effort":["low","high","max"]}},
		"api":{"chat-completions":{}}
	}`)
	facts := providers.ParseLiveRow(openCodeSpec(), row)
	// Flags off -> no vision/compaction fields
	in := baseInput(t, facts, openCodeSpec(), "zen.glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "zen.glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{"description": "d"}}
	in.Policy = applyPolicy("zen.glm-5.3")
	d := Plan(in)
	if d.Vision != nil || d.Compaction != nil {
		t.Errorf("flags off should not plan vision/compaction: %+v %+v", d.Vision, d.Compaction)
	}
	// Flags on -> vision true, compaction = min(input 900000, context 1000000 - 32768 - 8192 = 959040) capped 80000
	in.Features.ManageVision = true
	in.Features.ManageCompaction = true
	d = Plan(in)
	if d.Vision == nil || !*d.Vision {
		t.Errorf("vision = %v", d.Vision)
	}
	if d.Compaction == nil || *d.Compaction != 80000 {
		t.Errorf("compaction = %v", d.Compaction)
	}
	// Without cap: input 900000 -> 900000-32768-8192 = 859040, capped by 100000
	in.Features.CompactionGlobalCap = 100000
	in.Saved.Params = map[string]any{}
	d = Plan(in)
	if d.Compaction == nil || *d.Compaction != 100000 {
		t.Errorf("compaction = %v", d.Compaction)
	}
	// Smaller context: input 200000 -> 200000-32768-8192 = 159040 capped by 200000 -> 159040
	small := liveFromMap(t, `{"id":"zen.glm-5.3","type":"chat","limit":{"context":200000,"input":200000,"output":131072},"modalities":{"input":["text","image/png"]},"capabilities":{"reasoning":{"supported":true,"effort":["low","high","max"]}},"api":{"chat-completions":{}}}`)
	savedFacts := in.Facts
	in.Facts = providers.ParseLiveRow(openCodeSpec(), small)
	in.Features.CompactionGlobalCap = 200000
	d = Plan(in)
	if d.Compaction == nil || *d.Compaction != 159040 {
		t.Errorf("compaction small = %v", d.Compaction)
	}
	in.Facts = savedFacts
	in.Features.CompactionGlobalCap = 100000
	// Non-positive threshold -> skipped
	in.Features.ReplyReserve = 1000000
	in.Features.SafetyMargin = 1000000
	d = Plan(in)
	if d.Compaction != nil {
		t.Errorf("non-positive compaction should be skipped, got %v", *d.Compaction)
	}
	// Vision false known (text only)
	textOnly := liveFromMap(t, `{"id":"zen.t","type":"chat","limit":{"context":1000},"modalities":{"input":["text"]},"capabilities":{"reasoning":{"supported":true,"effort":["high"]}},"api":{"chat-completions":{}}}`)
	facts2 := providers.ParseLiveRow(openCodeSpec(), textOnly)
	in2 := baseInput(t, facts2, openCodeSpec(), "zen.t")
	in2.HasSaved = true
	in2.Saved = &SavedRecord{ID: "zen.t", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{"description": "d"}}
	in2.Policy = applyPolicy("zen.t")
	in2.Features.ManageVision = true
	d2 := Plan(in2)
	if d2.Vision == nil || *d2.Vision {
		t.Errorf("text-only vision should be false, got %v", d2.Vision)
	}
	// Existing vision preserved when not owned
	in2.Saved.Meta = map[string]any{"description": "d", "capabilities": map[string]any{"vision": true}}
	d2 = Plan(in2)
	if d2.Vision != nil {
		t.Errorf("existing vision should be preserved, got %v", *d2.Vision)
	}
	// Owned vision unchanged -> no update; changed -> update; conflict -> conflict
	managed := map[string]store.ManagedEntry{OwnedVision: {Original: store.OriginalValue{Present: false}, LastApplied: true, VerifiedAt: 1}}
	in2.Prev = &store.Row{Instance: "home", ConnectionKey: "zen-prod", UpstreamID: "t", OWUIID: "zen.t", ManagedJSON: string(mustMarshal(managed))}
	in2.Features.ManageCompaction = false
	// saved has vision true, last applied true, desired false -> update
	d2 = Plan(in2)
	if d2.Vision == nil || *d2.Vision {
		t.Errorf("owned vision should update to false, got %v", d2.Vision)
	}
	// saved vision true, last applied false -> conflict
	managed = map[string]store.ManagedEntry{OwnedVision: {Original: store.OriginalValue{Present: false}, LastApplied: false, VerifiedAt: 1}}
	in2.Prev.ManagedJSON = string(mustMarshal(managed))
	d2 = Plan(in2)
	if d2.Vision != nil {
		t.Errorf("conflicted vision should not write, got %v", *d2.Vision)
	}
	hasConflictField := false
	for _, f := range d2.Fields {
		if f.Path == OwnedVision && f.Action == ActionConflict {
			hasConflictField = true
		}
	}
	if !hasConflictField {
		t.Errorf("expected vision conflict, fields=%+v", d2.Fields)
	}
	// Owned vision unchanged (saved false, last applied false, desired false)
	in2.Saved.Meta = map[string]any{"description": "d", "capabilities": map[string]any{"vision": false}}
	managed = map[string]store.ManagedEntry{OwnedVision: {Original: store.OriginalValue{Present: false}, LastApplied: false, VerifiedAt: 1}}
	in2.Prev.ManagedJSON = string(mustMarshal(managed))
	d2 = Plan(in2)
	for _, f := range d2.Fields {
		if f.Path == OwnedVision && f.Action != ActionNone {
			t.Errorf("unchanged owned vision action = %q", f.Action)
		}
	}
	// Compaction owned update/conflict/unchanged
	in2.Features.ManageCompaction = true
	in2.Saved.Meta = map[string]any{"description": "d"}
	in2.Saved.Params = map[string]any{"compact_token_threshold": 50000}
	managed = map[string]store.ManagedEntry{OwnedCompaction: {Original: store.OriginalValue{Present: false}, LastApplied: 50000, VerifiedAt: 1}}
	in2.Prev.ManagedJSON = string(mustMarshal(managed))
	// Desired = 200000-32768-8192 = 159040, capped by CompactionGlobalCap 80000.
	textOnly = liveFromMap(t, `{"id":"zen.t","type":"chat","limit":{"context":200000},"modalities":{"input":["text"]},"capabilities":{"reasoning":{"supported":true,"effort":["high"]}},"api":{"chat-completions":{}}}`)
	in2.Facts = providers.ParseLiveRow(openCodeSpec(), textOnly)
	in2.Saved.Params = map[string]any{"compact_token_threshold": 50000}
	d2 = Plan(in2)
	// desired = 200000-32768-8192=159040 capped 100000 -> 100000; changed
	hasUpdate := false
	for _, f := range d2.Fields {
		if f.Path == OwnedCompaction && f.Action == ActionUpdate {
			hasUpdate = true
		}
	}
	if !hasUpdate {
		t.Errorf("compaction should update: %+v", d2.Fields)
	}
	// operator edit -> conflict
	managed = map[string]store.ManagedEntry{OwnedCompaction: {Original: store.OriginalValue{Present: false}, LastApplied: 11111, VerifiedAt: 1}}
	in2.Prev.ManagedJSON = string(mustMarshal(managed))
	d2 = Plan(in2)
	hasConflictField = false
	for _, f := range d2.Fields {
		if f.Path == OwnedCompaction && f.Action == ActionConflict {
			hasConflictField = true
		}
	}
	if !hasConflictField {
		t.Errorf("compaction operator edit should conflict: %+v", d2.Fields)
	}
	// unchanged -> none
	managed = map[string]store.ManagedEntry{OwnedCompaction: {Original: store.OriginalValue{Present: false}, LastApplied: 80000, VerifiedAt: 1}}
	in2.Prev.ManagedJSON = string(mustMarshal(managed))
	in2.Saved.Params = map[string]any{"compact_token_threshold": 80000}
	d2 = Plan(in2)
	for _, f := range d2.Fields {
		if f.Path == OwnedCompaction && f.Action != ActionNone {
			t.Errorf("unchanged compaction action = %q", f.Action)
		}
	}
}

func TestSkipPresetsDisabledAndPermissions(t *testing.T) {
	facts := openRouterFacts(t)
	base := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	base.HasSaved = true
	base.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{"description": "d"}}
	base.Policy = applyPolicy("or.z-ai/glm-5.3")

	// Preset
	preset := base
	preset.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, BaseModelID: strPtr("base"), WriteAccess: boolPtr(true), HasParams: true}
	d := Plan(preset)
	if d.Action != ActionSkip || d.Status != StatusSkipped {
		t.Errorf("preset should skip: %+v", d)
	}
	// Disabled
	disabled := base
	disabled.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: false, WriteAccess: boolPtr(true), HasParams: true}
	d = Plan(disabled)
	if d.Action != ActionSkip || d.Status != StatusSkipped {
		t.Errorf("disabled should skip: %+v", d)
	}
	// No write access
	noWrite := base
	noWrite.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(false), HasParams: true, Meta: map[string]any{"description": "d"}}
	d = Plan(noWrite)
	if d.Action != ActionSkip || d.Status != StatusError {
		t.Errorf("no write access should skip with error: %+v", d)
	}
	// No params
	noParams := base
	noParams.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: false, Meta: map[string]any{"description": "d"}}
	d = Plan(noParams)
	if d.Action != ActionSkip || d.Status != StatusError {
		t.Errorf("no params should skip with error: %+v", d)
	}
}

func TestCreateWhenNoSaved(t *testing.T) {
	facts := openRouterFacts(t)
	in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = false
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	if d.Action != ActionCreate {
		t.Fatalf("action = %q reasons=%v", d.Action, d.Reasons)
	}
	payload := BuildPayload(nil, d, "or.z-ai/glm-5.3", "or.Z.ai: GLM 5.3")
	if payload["base_model_id"] != nil {
		t.Errorf("base_model_id should be nil")
	}
	if payload["is_active"] != true {
		t.Errorf("is_active should be true")
	}
	if payload["name"] != "or.Z.ai: GLM 5.3" {
		t.Errorf("name = %v", payload["name"])
	}
	if _, hasGrants := payload["access_grants"]; hasGrants {
		t.Error("access_grants should be omitted by default")
	}
	params := payload["params"].(map[string]any)
	if _, ok := params["model_controls"]; !ok {
		t.Errorf("params should contain model_controls: %+v", params)
	}
	if _, hasTemp := params["temperature"]; hasTemp {
		t.Errorf("create should not include unrelated params: %+v", params)
	}
	meta := payload["meta"].(map[string]any)
	if _, ok := meta["description"]; !ok || len(meta) != 1 {
		t.Errorf("create meta should contain only the owned description, got %+v", meta)
	}
}

func TestNoCreateWhenNoNativeField(t *testing.T) {
	row := liveFromMap(t, `{"id":"or.no-reasoning","context_length":1000}`)
	facts := providers.ParseLiveRow(openRouterSpec(), row)
	in := baseInput(t, facts, openRouterSpec(), "or.no-reasoning")
	in.HasSaved = false
	in.Features.ContextDescriptionIfEmpty = false
	in.Policy = applyPolicy("or.no-reasoning")
	d := Plan(in)
	if d.Action == ActionCreate {
		t.Errorf("should skip creation when no eligible native field: %+v", d)
	}
}

func TestBuildPayloadPreservesUnrelated(t *testing.T) {
	facts := openRouterFacts(t)
	in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{
		ID: "or.z-ai/glm-5.3", Name: "Saved name", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"system": "prompt", "temperature": 0.5, "knowledge": []any{"k1"}, "tools": []any{"t1"}},
		Meta:   map[string]any{"tags": []any{"tag1"}, "icon": "icon.png"},
	}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	payload := BuildPayload(in.Saved, d, "or.z-ai/glm-5.3", "Live name")
	if _, hasGrants := payload["access_grants"]; hasGrants {
		t.Error("update must omit access_grants")
	}
	if payload["name"] != "Saved name" {
		t.Errorf("update should preserve saved name, got %v", payload["name"])
	}
	params := payload["params"].(map[string]any)
	if params["system"] != "prompt" || fmt.Sprint(params["temperature"]) != "0.5" {
		t.Errorf("unrelated params lost: %+v", params)
	}
	meta := payload["meta"].(map[string]any)
	if meta["icon"] != "icon.png" {
		t.Errorf("unrelated meta lost: %+v", meta)
	}
	// Description filled (was absent) because description feature on
	if meta["description"] == nil {
		t.Errorf("description should be filled: %+v", meta)
	}
}

func TestApplyDecisionPaths(t *testing.T) {
	saved := &SavedRecord{
		Params: map[string]any{"keep": true},
		Meta:   map[string]any{"other": "x"},
	}
	d := Decision{Fields: []PlannedField{
		{Path: OwnedControl, Desired: map[string]any{"label": "Thinking"}, Action: ActionUpdate},
		{Path: OwnedDescription, Desired: "desc", Action: ActionUpdate},
		{Path: OwnedVision, Desired: true, Action: ActionUpdate},
		{Path: OwnedCompaction, Desired: 1234, Action: ActionUpdate},
	}}
	params, meta := ApplyDecision(saved, d)
	if params["keep"] != true || meta["other"] != "x" {
		t.Errorf("unrelated data lost: %+v %+v", params, meta)
	}
	if meta["description"] != "desc" {
		t.Errorf("description not applied: %+v", meta)
	}
	if meta["capabilities"].(map[string]any)["vision"] != true {
		t.Errorf("vision not applied: %+v", meta)
	}
	if params["compact_token_threshold"] != 1234 {
		t.Errorf("compaction not applied: %+v", params)
	}
	// Nil-desired deletion
	d2 := Decision{Fields: []PlannedField{
		{Path: OwnedControl, Desired: nil, Action: ActionUpdate},
		{Path: OwnedDescription, Desired: nil, Action: ActionUpdate},
	}}
	params2, meta2 := ApplyDecision(&SavedRecord{Params: map[string]any{"model_controls": map[string]any{"catalogThinking": map[string]any{"label": "T"}}}},
		d2)
	_, _ = params, meta
	if _, ok := params2["model_controls"]; ok {
		t.Errorf("control should be deleted: %+v", params2)
	}
	_ = meta2
	// DeletePath with existing meta description
	d3 := Decision{Fields: []PlannedField{{Path: OwnedDescription, Desired: nil, Action: ActionUpdate}}}
	_, meta3 := ApplyDecision(&SavedRecord{Meta: map[string]any{"description": "d", "other": 1}}, d3)
	if _, ok := meta3["description"]; ok {
		t.Errorf("description should be deleted: %+v", meta3)
	}
	if fmt.Sprint(meta3["other"]) != "1" {
		t.Errorf("other meta lost: %+v", meta3)
	}
}

func TestSetAndDeletePath(t *testing.T) {
	m := map[string]any{}
	SetPath(m, "v", "a", "b", "c")
	if m["a"].(map[string]any)["b"].(map[string]any)["c"] != "v" {
		t.Errorf("SetPath failed: %+v", m)
	}
	DeletePath(m, "a", "b", "c")
	if _, ok := m["a"]; ok {
		t.Errorf("empty parents should be pruned: %+v", m)
	}
	DeletePath(m, "missing", "path")
	DeletePath(nil, "a")
	if v, ok := getPath(map[string]any{"a": map[string]any{"b": 1}}, "a", "b"); !ok || v != 1 {
		t.Errorf("getPath = %v %v", v, ok)
	}
	if _, ok := getPath(map[string]any{"a": 1}, "a", "b"); ok {
		t.Error("getPath through non-map should fail")
	}
	if _, ok := getPath(nil, "a"); ok {
		t.Error("getPath nil should fail")
	}
	// Non-empty parent not pruned
	m2 := map[string]any{"a": map[string]any{"b": "x", "keep": true}}
	DeletePath(m2, "a", "b")
	if _, ok := m2["a"]; !ok {
		t.Errorf("parent with keep should remain: %+v", m2)
	}
	// Deleting through non-map path is a no-op
	m3 := map[string]any{"a": "scalar"}
	DeletePath(m3, "a", "b")
	if m3["a"] != "scalar" {
		t.Errorf("m3 changed: %+v", m3)
	}
}

func TestDesiredManaged(t *testing.T) {
	prev := map[string]store.ManagedEntry{
		OwnedControl:     {Original: store.OriginalValue{Present: false}, LastApplied: "old", Source: "catalog:openrouter", VerifiedAt: 1},
		OwnedDescription: {Original: store.OriginalValue{Present: false}, LastApplied: "desc", Source: "generated", VerifiedAt: 1},
	}
	d := Decision{Fields: []PlannedField{
		{Path: OwnedControl, Action: ActionNone, Desired: "new-effective", Source: "provider:openrouter"},
		{Path: OwnedDescription, Action: ActionUpdate, Desired: "desc2", Source: "generated", Original: store.OriginalValue{Present: true, Value: "orig"}},
	}}
	out := DesiredManaged(prev, d, "", 12345)
	if out[OwnedControl].Source != "provider:openrouter" {
		t.Errorf("source should refresh: %+v", out[OwnedControl])
	}
	if out[OwnedControl].LastApplied != "old" || out[OwnedControl].VerifiedAt != 1 {
		t.Errorf("unchanged entry's last_applied/verified_at should stay: %+v", out[OwnedControl])
	}
	if out[OwnedDescription].LastApplied != "desc2" || out[OwnedDescription].VerifiedAt != 12345 {
		t.Errorf("updated entry wrong: %+v", out[OwnedDescription])
	}
	if !out[OwnedDescription].Original.Present || out[OwnedDescription].Original.Value != "orig" {
		t.Errorf("original not preserved: %+v", out[OwnedDescription].Original)
	}
}

func TestSummarizeAndSummaryString(t *testing.T) {
	decisions := []Decision{
		{Action: ActionCreate, Status: StatusSynced, WriteAllowed: true},
		{Action: ActionUpdate, Status: StatusSynced, WriteAllowed: true},
		{Action: ActionSkip, Status: StatusSkipped},
		{Action: ActionConflict, Status: StatusConflict},
		{Action: ActionNone, Status: StatusStale},
		{Action: ActionUpdate, Status: StatusPartial, WriteAllowed: true},
		{Action: ActionSkip, Status: StatusError},
	}
	s := Summarize(decisions, false)
	if s.Changed != 3 || s.Skipped != 1 || s.Conflicted != 1 || s.Stale != 1 || s.Partial != 1 || s.Failed != 1 {
		t.Errorf("summary = %+v", s)
	}
	if s.Creates != 1 || s.Updates != 2 || s.Writes != 3 {
		t.Errorf("creates/updates/writes = %+v", s)
	}
	dry := Summarize(decisions, true)
	if dry.Writes != 0 || !dry.DryRun {
		t.Errorf("dry summary = %+v", dry)
	}
	str := s.String()
	for _, want := range []string{"discovered=", "matched=", "changed=3", "skipped=1", "conflicted=1", "stale=1", "failed=1", "partial=1", "writes=3", "dry_run=false"} {
		if !strings.Contains(str, want) {
			t.Errorf("summary string %q missing %q", str, want)
		}
	}
	p := Policy{}
	if p.IsAllowed("x") {
		t.Error("non-apply policy allows nothing")
	}
	p = Policy{Apply: true, ApplyAllowlist: map[string]bool{"x": true}}
	if !p.IsAllowed("x") || p.IsAllowed("y") {
		t.Error("allowlist policy wrong")
	}
	p = Policy{Apply: true, ApplyAllMapped: true}
	if !p.IsAllowed("anything") {
		t.Error("all-mapped should allow anything")
	}
}

func TestEqualJSONAndDeepEqual(t *testing.T) {
	if !equalJSON(map[string]any{"a": 1}, map[string]any{"a": float64(1)}) {
		t.Error("numbers should compare equal after JSON round trip")
	}
	if equalJSON(map[string]any{"a": 1}, map[string]any{"a": 2}) {
		t.Error("different maps should not be equal")
	}
	if !equalJSON([]any{1, 2}, []any{1, 2}) {
		t.Error("slices should compare equal")
	}
	if equalJSON([]any{1}, []any{1, 2}) {
		t.Error("different slices should not be equal")
	}
	if !deepEqual("a", "a") || deepEqual("a", "b") {
		t.Error("scalar compare wrong")
	}
	if equalJSON(func() {}, func() {}) {
		t.Error("unmarshalable should not be equal")
	}
	// deepEqual mismatched types
	if deepEqual(map[string]any{"a": 1}, "not-map") || deepEqual([]any{1}, "not-slice") {
		t.Error("type mismatch should be false")
	}
	if deepEqual(map[string]any{"a": 1}, map[string]any{"b": 1}) {
		t.Error("map key mismatch should be false")
	}
}

func TestControlFromAny(t *testing.T) {
	c := providers.ControlFromMap(map[string]any{
		"label": "Thinking", "description": "d",
		"options": map[string]any{
			"low":  map[string]any{"label": "Low", "params": map[string]any{"reasoning_effort": "low"}},
			"off":  map[string]any{"label": "Off", "params": map[string]any{"reasoning_effort": "none"}},
			"max":  map[string]any{"label": "Max", "params": map[string]any{"reasoning_effort": "max"}},
			"high": map[string]any{"label": "High", "params": map[string]any{"reasoning_effort": "high"}},
		},
	})
	if c.Label != "Thinking" || c.Description != "d" {
		t.Errorf("control = %+v", c)
	}
	if len(c.Options) != 4 {
		t.Fatalf("options = %+v", c.Options)
	}
	if c.Options[0].ID != "off" || c.Options[1].ID != "max" || c.Options[2].ID != "high" || c.Options[3].ID != "low" {
		t.Errorf("canonical order wrong: %v", c.OptionIDs())
	}
	if providers.ControlFromMap("not a map") != nil {
		t.Error("non-map should return nil")
	}
	if providers.ControlFromMap(nil) != nil {
		t.Error("nil should return nil")
	}
	c2 := providers.ControlFromMap(map[string]any{"label": "L"})
	if c2.Label != "L" || len(c2.Options) != 0 {
		t.Errorf("no options control = %+v", c2)
	}
	// Option with bad type skipped
	c3 := providers.ControlFromMap(map[string]any{"options": map[string]any{"x": "bad", "y": map[string]any{"label": "Y"}}})
	if len(c3.Options) != 1 || c3.Options[0].ID != "y" {
		t.Errorf("bad option not skipped: %+v", c3.Options)
	}
	// Unknown option id rank 100 still included
	c4 := providers.ControlFromMap(map[string]any{"options": map[string]any{"zzz": map[string]any{"label": "Z"}}})
	if len(c4.Options) != 1 || c4.Options[0].ID != "zzz" {
		t.Errorf("unknown option missing: %+v", c4.Options)
	}
}

func TestHelpers(t *testing.T) {
	if providers.OptionRank("off") != 0 || providers.OptionRank("max") != 1 || providers.OptionRank("minimal") != 6 || providers.OptionRank("other") != 100 {
		t.Error("optionRank wrong")
	}
	if formatInt(0) != "0" || formatInt(1234567) != "1,234,567" || formatInt(-1234) != "-1,234" {
		t.Errorf("formatInt wrong: %q %q %q", formatInt(0), formatInt(1234567), formatInt(-1234))
	}
	if hasConflictingProviderParams(nil) {
		t.Error("nil params should not conflict")
	}
	if hasConflictingProviderParams(map[string]any{"temperature": 1}) {
		t.Error("temperature should not conflict")
	}
	if !hasConflictingProviderParams(map[string]any{"thinking": map[string]any{"type": "enabled"}}) {
		t.Error("thinking should conflict")
	}
	s := []string{"b", "a"}
	sortStrings(s)
	if strings.Join(s, ",") != "a,b" {
		t.Error("sortStrings wrong")
	}
	if allFieldsNone([]PlannedField{{Action: ActionNone}}) != true || allFieldsNone([]PlannedField{{Action: ActionUpdate}}) != false {
		t.Error("allFieldsNone wrong")
	}
	if !hasConflict([]PlannedField{{Action: ActionConflict}}) || hasConflict([]PlannedField{{Action: ActionNone}}) {
		t.Error("hasConflict wrong")
	}
	// deepCopy
	m := map[string]any{"a": map[string]any{"b": 1}}
	c := deepCopyMap(m)
	c["a"].(map[string]any)["b"] = 2
	if m["a"].(map[string]any)["b"] != 1 {
		t.Error("deepCopyMap is not deep")
	}
	if len(deepCopyMap(nil)) != 0 {
		t.Error("nil map copy should be empty")
	}
	if deepCopyAny(func() {}) != nil {
		_ = deepCopyAny
	}
}

func TestControlHelpOnExistingDescription(t *testing.T) {
	// OpenRouter model mandatory, existing description -> control help text, description untouched
	facts := openRouterFacts(t)
	in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Meta: map[string]any{"description": "Existing description"}}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	if d.Control == nil || d.Control.Description != "Context 1,048,576 tokens · Max output 943,718 tokens" {
		t.Fatalf("control help text missing: %+v", d.Control)
	}
	// Help feature disabled -> control has no description
	in.Features.ContextHelpOnManagedControls = false
	d = Plan(in)
	if d.Control != nil && d.Control.Description != "" {
		t.Errorf("help text should be disabled: %+v", d.Control)
	}
}

func TestDescriptionDisabledNoDisplayWhenControlManaged(t *testing.T) {
	// Description blank, description feature off, help feature on, control generated -> help text on control
	facts := openRouterFacts(t)
	in := baseInput(t, facts, openRouterSpec(), "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{}}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	in.Features.ContextDescriptionIfEmpty = false
	d := Plan(in)
	if d.Description != "" {
		t.Errorf("description should not be written: %q", d.Description)
	}
	if d.Control == nil || d.Control.Description == "" {
		t.Errorf("help text should be on control: %+v", d.Control)
	}
}

func boolPtr(b bool) *bool { return &b }

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestConflictCountIndependentOfPartial(t *testing.T) {
	// A decision with StatusPartial and ActionConflict must count both once.
	decisions := []Decision{
		{Action: ActionConflict, Status: StatusPartial},
		{Action: ActionConflict, Status: StatusConflict},
		{Action: ActionUpdate, Status: StatusPartial, WriteAllowed: true},
	}
	s := Summarize(decisions, false)
	if s.Conflicted != 2 {
		t.Errorf("conflicted = %d, want 2", s.Conflicted)
	}
	if s.Partial != 2 {
		t.Errorf("partial = %d, want 2", s.Partial)
	}
	// Planner: conflict + missing native meter keeps StatusPartial, ActionConflict.
	row := liveFromMap(t, `{"id":"ds.deepseek-flash","context_window":1048576,"effort":{"supported_levels":["low","high","max"]}}`)
	facts := providers.ParseLiveRow(deepSeekSpec(), row)
	managed := map[string]store.ManagedEntry{OwnedDescription: {LastApplied: "Context 1 tokens", VerifiedAt: 1}}
	in := baseInput(t, facts, deepSeekSpec(), "ds.deepseek-flash")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "ds.deepseek-flash", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{}, Meta: map[string]any{"description": "Operator changed"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash", ManagedJSON: string(mustMarshal(managed))}
	in.Policy = applyPolicy("ds.deepseek-flash")
	in.Features.RequireNativeContextDisplay = true
	d := Plan(in)
	if d.Action != ActionConflict {
		t.Fatalf("action = %q", d.Action)
	}
	if d.Status != StatusPartial {
		t.Errorf("conflict with partial must keep StatusPartial, got %q", d.Status)
	}
	sum := Summarize([]Decision{d}, false)
	if sum.Conflicted != 1 || sum.Partial != 1 {
		t.Errorf("summary = %+v, want conflicted=1 partial=1", sum)
	}
}

func TestHelpTextChangePromotesOwnedControlToUpdate(t *testing.T) {
	spec := openRouterSpec()
	facts := openRouterFacts(t)
	// Saved record has an existing description and an owned control WITHOUT help text.
	// The worker manages description? No: owned control only. Help text should be added.
	controlNoHelp := map[string]any{
		"label": "Thinking", "display": "menu",
		"options": map[string]any{
			"max":  map[string]any{"label": "Max", "params": map[string]any{"reasoning": map[string]any{"effort": "max"}}},
			"high": map[string]any{"label": "High", "params": map[string]any{"reasoning": map[string]any{"effort": "high"}}},
			"low":  map[string]any{"label": "Low", "params": map[string]any{"reasoning": map[string]any{"effort": "low"}}},
		},
	}
	managed := map[string]store.ManagedEntry{OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: controlNoHelp, VerifiedAt: 1}}
	in := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"model_controls": map[string]any{"catalogThinking": controlNoHelp}},
		Meta:   map[string]any{"description": "Existing description"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3", ManagedJSON: string(mustMarshal(managed))}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	if d.Action != ActionUpdate {
		t.Fatalf("help text change should promote to update, got %q fields=%+v", d.Action, d.Fields)
	}
	params, _ := ApplyDecision(in.Saved, d)
	ctrl := params["model_controls"].(map[string]any)["catalogThinking"].(map[string]any)
	if ctrl["description"] != "Context 1,048,576 tokens · Max output 943,718 tokens" {
		t.Errorf("control description = %v", ctrl["description"])
	}
	// A second plan against the saved record with the help text now makes no writes.
	in.Saved.Params = params
	managed[OwnedControl] = store.ManagedEntry{Original: store.OriginalValue{Present: false}, LastApplied: ctrl, VerifiedAt: 2}
	in.Prev.ManagedJSON = string(mustMarshal(managed))
	d2 := Plan(in)
	if d2.Action != ActionNone {
		t.Errorf("unchanged second plan should not write, got %q fields=%+v", d2.Action, d2.Fields)
	}
}

func TestReasoningControlsDisabledRetainsOwnedControl(t *testing.T) {
	spec := openRouterSpec()
	// Provider row with no reasoning key -> normally Unsupported -> removal.
	row := liveFromMap(t, `{"id":"or.x","context_length":1000}`)
	facts := providers.ParseLiveRow(spec, row)
	lastApplied := map[string]any{"label": "Thinking", "display": "menu", "options": map[string]any{
		"high": map[string]any{"label": "High", "params": map[string]any{"reasoning": map[string]any{"effort": "high"}}},
	}}
	managed := map[string]store.ManagedEntry{OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: lastApplied, VerifiedAt: 1}}
	in := baseInput(t, facts, spec, "or.x")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.x", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"model_controls": map[string]any{"catalogThinking": lastApplied}},
		Meta:   map[string]any{"description": "Existing"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "x", OWUIID: "or.x", ManagedJSON: string(mustMarshal(managed))}
	in.Policy = applyPolicy("or.x")
	in.Features.ReasoningControls = false
	d := Plan(in)
	if d.RemovesControl || d.Action == ActionUpdate {
		t.Fatalf("reasoning_controls=false must retain control, got action=%q removes=%v", d.Action, d.RemovesControl)
	}
	if d.Action != ActionNone {
		t.Errorf("action = %q", d.Action)
	}
	// With reasoning_controls enabled, explicit unsupported still removes.
	in.Features.ReasoningControls = true
	d = Plan(in)
	if !d.RemovesControl || d.Action != ActionUpdate {
		t.Errorf("reasoning_controls=true + unsupported should remove, got action=%q removes=%v", d.Action, d.RemovesControl)
	}
}

func TestOtherControlsOptionParamsConflictDetection(t *testing.T) {
	spec := openRouterSpec()
	facts := openRouterFacts(t)
	otherControl := func(optionParams map[string]any) map[string]any {
		return map[string]any{
			"model_controls": map[string]any{
				"myControl": map[string]any{
					"label": "Other", "display": "menu",
					"options": map[string]any{
						"a": map[string]any{"label": "A", "params": optionParams},
					},
				},
			},
		}
	}
	for _, key := range []string{"reasoning", "reasoning_effort", "thinking"} {
		params := otherControl(map[string]any{key: map[string]any{"x": 1}})
		in := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
		in.HasSaved = true
		in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Params: params,
			Meta: map[string]any{"description": "Existing"}}
		in.Policy = applyPolicy("or.z-ai/glm-5.3")
		d := Plan(in)
		for _, f := range d.Fields {
			if f.Path == OwnedControl && f.Action != ActionSkip {
				t.Errorf("other control params with %q should block claiming, got %q", key, f.Action)
			}
		}
		// Same via global defaults
		in.Saved.Params = map[string]any{}
		in.GlobalDefaults = params
		d = Plan(in)
		for _, f := range d.Fields {
			if f.Path == OwnedControl && f.Action != ActionSkip {
				t.Errorf("global defaults control params with %q should block claiming, got %q", key, f.Action)
			}
		}
	}
	// Unrelated control option params stay compatible: the worker manages catalogThinking.
	in := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: otherControl(map[string]any{"temperature": 0.2}),
		Meta:   map[string]any{"description": "Existing"}}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	if d.Action != ActionUpdate {
		t.Fatalf("unrelated control should not conflict, got %q fields=%+v", d.Action, d.Fields)
	}
	ctrl := d.Control
	if ctrl == nil {
		t.Fatal("expected desired control")
	}
	params, _ := ApplyDecision(in.Saved, d)
	if _, ok := params["model_controls"].(map[string]any)["myControl"]; !ok {
		t.Error("unrelated control must be preserved")
	}
}

func TestCompactionFormulaUsesMinOfBudgetInputAndCap(t *testing.T) {
	spec := providers.ConnectionSpec{Key: "zen-prod", Prefix: "zen", Adapter: providers.AdapterOpenCode, Catalog: providers.CatalogOpenCode}
	row := liveFromMap(t, `{
		"id":"zen.x","type":"chat","limit":{"context":1000000,"input":50000,"output":1000},
		"modalities":{"input":["text"]},
		"capabilities":{"reasoning":{"supported":true,"effort":["high"]}},
		"api":{"chat-completions":{}}
	}`)
	facts := providers.ParseLiveRow(spec, row)
	in := Input{
		Instance: "home", ConnectionKey: "zen-prod", UpstreamID: "x", OWUIID: "zen.x",
		Spec: spec, Facts: facts, Now: 1, Policy: applyPolicy("zen.x"),
		Features: Features{ReasoningControls: true, ManageCompaction: true, ReplyReserve: 32768, SafetyMargin: 8192, CompactionGlobalCap: 80000},
	}
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "zen.x", IsActive: true, WriteAccess: boolPtr(true), HasParams: true, Meta: map[string]any{"description": "d"}}
	d := Plan(in)
	// budget = 1000000-32768-8192 = 959040; min(budget, input 50000) = 50000; cap 80000 -> 50000.
	if d.Compaction == nil || *d.Compaction != 50000 {
		t.Fatalf("compaction = %v, want 50000", d.Compaction)
	}
	// Context 60000: budget = 19040, input 50000 -> 19040.
	row2 := liveFromMap(t, `{
		"id":"zen.x","type":"chat","limit":{"context":60000,"input":50000,"output":1000},
		"modalities":{"input":["text"]},
		"capabilities":{"reasoning":{"supported":true,"effort":["high"]}},
		"api":{"chat-completions":{}}
	}`)
	in.Facts = providers.ParseLiveRow(spec, row2)
	d = Plan(in)
	if d.Compaction == nil || *d.Compaction != 19040 {
		t.Fatalf("compaction = %v, want 19040", d.Compaction)
	}
	// Cap lower than both: cap 10000 -> 10000.
	in.Features.CompactionGlobalCap = 10000
	d = Plan(in)
	if d.Compaction == nil || *d.Compaction != 10000 {
		t.Fatalf("compaction = %v, want 10000", d.Compaction)
	}
}

func TestMalformedOpenRouterReasoningRetainsOwnedControlStale(t *testing.T) {
	spec := openRouterSpec()
	row := liveFromMap(t, `{"id":"or.x","context_length":1048576,"reasoning":"unavailable"}`)
	facts := providers.ParseLiveRow(spec, row)
	if facts.Reasoning.Supported != providers.StatusError {
		t.Fatalf("malformed reasoning status = %q, want error", facts.Reasoning.Supported)
	}
	lastApplied := map[string]any{"label": "Thinking", "display": "menu", "options": map[string]any{
		"high": map[string]any{"label": "High", "params": map[string]any{"reasoning": map[string]any{"effort": "high"}}},
	}}
	managed := map[string]store.ManagedEntry{OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: lastApplied, VerifiedAt: 1}}
	in := baseInput(t, facts, spec, "or.x")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.x", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"model_controls": map[string]any{"catalogThinking": lastApplied}},
		Meta:   map[string]any{"description": "Existing"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "x", OWUIID: "or.x", ManagedJSON: string(mustMarshal(managed))}
	in.Policy = applyPolicy("or.x")
	d := Plan(in)
	if d.RemovesControl || d.Action == ActionUpdate {
		t.Fatalf("malformed metadata must not remove/write control: action=%q removes=%v", d.Action, d.RemovesControl)
	}
	if d.Status != StatusStale {
		t.Errorf("status = %q, want stale", d.Status)
	}
	// Catalog must not fill an error reasoning field.
	tr := true
	facts = facts.ApplyCatalog(providers.CatalogModel{
		Reasoning:        &tr,
		ReasoningOptions: []providers.CatalogReasoningOption{{Type: "effort", Values: []string{"low", "high", "max"}}},
	}, providers.CatalogOpenRouter)
	if facts.Reasoning.Supported != providers.StatusError {
		t.Errorf("catalog overrode error reasoning: %q", facts.Reasoning.Supported)
	}
}

func TestHelpTextSuppressionFollowsPlannedDescription(t *testing.T) {
	spec := openRouterSpec()
	facts := openRouterFacts(t)
	lastControl := map[string]any{"label": "Thinking", "display": "menu", "options": map[string]any{
		"max": map[string]any{"label": "Max", "params": map[string]any{"reasoning": map[string]any{"effort": "max"}}},
	}}
	newInput := func(savedDesc string, managed map[string]store.ManagedEntry) Input {
		in := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
		in.HasSaved = true
		in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
			Params: map[string]any{"model_controls": map[string]any{"catalogThinking": lastControl}},
			Meta:   map[string]any{"description": savedDesc}}
		if managed != nil {
			in.Prev = &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3", ManagedJSON: string(mustMarshal(managed))}
		}
		in.Policy = applyPolicy("or.z-ai/glm-5.3")
		return in
	}
	// 1) Generated description actively maintained -> no duplicate help text.
	managedGen := map[string]store.ManagedEntry{
		OwnedControl:     {Original: store.OriginalValue{Present: false}, LastApplied: lastControl, VerifiedAt: 1},
		OwnedDescription: {Original: store.OriginalValue{Present: false}, LastApplied: "Context 1,048,576 tokens · Max output 943,718 tokens", VerifiedAt: 1},
	}
	d := Plan(newInput("Context 1,048,576 tokens · Max output 943,718 tokens", managedGen))
	if d.Control == nil || d.Control.Description != "" {
		t.Errorf("maintained generated description should suppress help text: %+v", d.Control)
	}
	// 2) Description writes disabled -> help text shown on the control.
	in := newInput("Existing description", managedGen)
	in.Features.ContextDescriptionIfEmpty = false
	d = Plan(in)
	if d.Control == nil || d.Control.Description != "Context 1,048,576 tokens · Max output 943,718 tokens" {
		t.Errorf("disabled description writes should show help text: %+v", d.Control)
	}
	// 3) Owned generated description withdrawn because provider text appeared -> help text shown.
	in = newInput("Context 1,048,576 tokens · Max output 943,718 tokens", managedGen)
	in.Facts.ProviderDescription = "Provider description"
	d = Plan(in)
	withdrawn := false
	for _, f := range d.Fields {
		if f.Path == OwnedDescription && f.Action == ActionUpdate {
			withdrawn = true
		}
	}
	if !withdrawn {
		t.Errorf("expected owned generated description withdrawal: %+v", d.Fields)
	}
	if d.Control == nil || d.Control.Description != "Context 1,048,576 tokens · Max output 943,718 tokens" {
		t.Errorf("withdrawn description should show help text on control: %+v", d.Control)
	}
	// 4) Empty description will be filled with capacity text -> no help text.
	managedControlOnly := map[string]store.ManagedEntry{
		OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: lastControl, VerifiedAt: 1},
	}
	in = newInput("", managedControlOnly)
	d = Plan(in)
	if d.Description == "" {
		t.Errorf("expected description fill: %+v", d)
	}
	if d.Control == nil || d.Control.Description != "" {
		t.Errorf("filled description should suppress help text: %+v", d.Control)
	}
}

func TestControlSourceUsesCatalogWhenControlDependsOnCatalog(t *testing.T) {
	spec := providers.ConnectionSpec{Key: "zen-prod", Prefix: "zen", Adapter: providers.AdapterOpenCode, Catalog: providers.CatalogOpenCode}
	row := liveFromMap(t, `{
		"id":"zen.x","type":"chat","limit":{"context":1000000,"output":131072},
		"capabilities":{"reasoning":{"supported":true}},
		"api":{"chat-completions":{}}
	}`)
	facts := providers.ParseLiveRow(spec, row)
	facts = facts.ApplyCatalog(providers.CatalogModel{
		Reasoning:        boolPtr(true),
		ReasoningOptions: []providers.CatalogReasoningOption{{Type: "effort", Values: []string{"low", "high"}}},
	}, providers.CatalogOpenCode)
	ctrl := providers.CompileControl(spec, facts)
	in := Input{Spec: spec, Facts: facts}
	if got := controlSource(ctrl, in); got != "catalog:opencode" {
		t.Errorf("catalog-dependent control attributed to %q, want catalog:opencode", got)
	}
	// Provider-only facts stay attributed to the provider.
	row2 := liveFromMap(t, `{
		"id":"zen.x","type":"chat","limit":{"context":1000000,"output":131072},
		"capabilities":{"reasoning":{"supported":true,"effort":["low","high"]}},
		"api":{"chat-completions":{}}
	}`)
	facts2 := providers.ParseLiveRow(spec, row2)
	if got := controlSource(providers.CompileControl(spec, facts2), Input{Spec: spec, Facts: facts2}); got != "provider:opencode" {
		t.Errorf("provider-only control attributed to %q", got)
	}
}

func TestPlannerOwnershipCheckTreatsOmittedDisplayAsEqual(t *testing.T) {
	spec := openRouterSpec()
	facts := openRouterFacts(t)
	// The worker wrote a control with display:menu (stored in managed_json).
	lastApplied := map[string]any{"label": "Thinking", "display": "menu", "options": map[string]any{
		"max": map[string]any{"label": "Max", "params": map[string]any{"reasoning": map[string]any{"effort": "max"}}},
	}}
	// Open WebUI omits display:menu on readback, so the saved control has no display key.
	savedControl := map[string]any{"label": "Thinking", "options": map[string]any{
		"max": map[string]any{"label": "Max", "params": map[string]any{"reasoning": map[string]any{"effort": "max"}}},
	}}
	managed := map[string]store.ManagedEntry{OwnedControl: {Original: store.OriginalValue{Present: false}, LastApplied: lastApplied, VerifiedAt: 1}}
	in := baseInput(t, facts, spec, "or.z-ai/glm-5.3")
	in.HasSaved = true
	in.Saved = &SavedRecord{ID: "or.z-ai/glm-5.3", IsActive: true, WriteAccess: boolPtr(true), HasParams: true,
		Params: map[string]any{"model_controls": map[string]any{"catalogThinking": savedControl}},
		Meta:   map[string]any{"description": "Existing"}}
	in.Prev = &store.Row{Instance: "home", ConnectionKey: spec.Key, UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3", ManagedJSON: string(mustMarshal(managed))}
	in.Policy = applyPolicy("or.z-ai/glm-5.3")
	d := Plan(in)
	if d.Action == ActionConflict {
		t.Fatalf("omitted display:menu must not be treated as operator edit: %+v", d.Fields)
	}
	for _, f := range d.Fields {
		if f.Path == OwnedControl && f.Action == ActionConflict {
			t.Errorf("control should not conflict: %+v", f)
		}
	}
}

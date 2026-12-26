package reconcile

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Ardakilic/openproperties/internal/providers"
	"github.com/Ardakilic/openproperties/internal/store"
)

// optionIDsOfDesired returns the option IDs of a planned control field value.
func (f PlannedField) optionIDsOfDesired() []string {
	m, ok := f.Desired.(map[string]any)
	if !ok {
		return nil
	}
	opts, ok := m["options"].(map[string]any)
	if !ok {
		return nil
	}
	ids := make([]string, 0, len(opts))
	for id := range opts {
		ids = append(ids, id)
	}
	sort.SliceStable(ids, func(i, j int) bool { return optionRank(ids[i]) < optionRank(ids[j]) })
	return ids
}

// syncControlField updates the planned control field's desired value after the
// help text was attached to the control.
func syncControlField(d *Decision) {
	if d.Control == nil {
		return
	}
	desired := d.Control.ToMap()
	for i := range d.Fields {
		if d.Fields[i].Path == OwnedControl {
			d.Fields[i].Desired = desired
		}
	}
}

// FormatContextText renders "Context X tokens · Max output Y tokens" with only
// known parts.
func FormatContextText(context, output int) string {
	parts := make([]string, 0, 2)
	if context > 0 {
		parts = append(parts, "Context "+formatInt(context)+" tokens")
	}
	if output > 0 {
		parts = append(parts, "Max output "+formatInt(output)+" tokens")
	}
	return strings.Join(parts, " · ")
}

func formatInt(n int) string {
	s := strconv.Itoa(n)
	neg := ""
	if strings.HasPrefix(s, "-") {
		neg, s = "-", s[1:]
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return neg + b.String()
}

// Plan computes the decision for one model. It is pure: it performs no I/O.
func Plan(in Input) Decision {
	d := Decision{
		OWUIID:        in.OWUIID,
		ConnectionKey: in.ConnectionKey,
		UpstreamID:    in.UpstreamID,
		Action:        ActionNone,
		Managed:       map[string]store.ManagedEntry{},
		NativeMeter:   in.Facts.NativeContextLength,
		Notes:         append([]string(nil), in.Facts.Notes...),
	}
	var managed map[string]store.ManagedEntry
	if in.Prev != nil {
		if parsed, err := store.ParseManaged(in.Prev.ManagedJSON); err == nil {
			managed = parsed
		}
	}
	for k, v := range managed {
		d.Managed[k] = v
	}

	// Skip presets
	if in.Saved != nil && in.Saved.BaseModelID != nil {
		d.Reasons = append(d.Reasons, "saved record is a preset (base_model_id set)")
		d.Action = ActionSkip
		d.Status = StatusSkipped
		return d
	}
	// Skip if live row is marked disabled? Live rows don't carry is_active; saved record does.
	if in.HasSaved && in.Saved != nil && !in.Saved.IsActive {
		d.Reasons = append(d.Reasons, "saved record is disabled")
		d.Action = ActionSkip
		d.Status = StatusSkipped
		return d
	}
	// Saved-record permission / completeness checks for potential writes.
	// The bulk saved inventory omits write_access, so it is only treated as a
	// denial when explicitly false; the pre-write GET re-read enforces both.
	writeAccess := true
	paramsComplete := true
	if in.HasSaved && in.Saved != nil {
		if in.Saved.WriteAccess != nil {
			writeAccess = *in.Saved.WriteAccess
		}
		paramsComplete = in.Saved.Params != nil || in.Saved.HasParams
	}

	// Determine desired control.
	var desiredControl *providers.Control
	if in.Features.ReasoningControls {
		desiredControl = providers.CompileControl(in.Spec, in.Facts)
	}
	explicitlyUnsupported := in.Facts.Reasoning.Supported == providers.StatusUnsupported
	// Determine desired description text.
	contextVal, _ := in.Facts.Context.Int()
	outputVal, _ := in.Facts.OutputLimit.Int()
	capacityText := FormatContextText(contextVal, outputVal)

	// Conflict checks / first-encounter protections.
	preexistingControl := false
	preexistingReasoning := false
	if in.HasSaved && in.Saved != nil {
		if v, ok := getPath(in.Saved.Params, "model_controls", ControlKey); ok && v != nil {
			preexistingControl = true
		}
		if hasConflictingProviderParams(in.Saved.Params) {
			preexistingReasoning = true
		}
	}
	if in.GlobalDefaults != nil && hasConflictingProviderParams(in.GlobalDefaults) {
		preexistingReasoning = true
	}

	// Decide control field.
	if desiredControl != nil {
		if !in.Features.ReasoningControls {
			desiredControl = nil
		}
	}
	planControl(&d, in, desiredControl, managed, preexistingControl, preexistingReasoning, explicitlyUnsupported)

	// Decide help text on control: when the model description is already
	// populated or description writes are disabled, the capacity text goes in
	// the managed control's description help text instead.
	existingDesc, hasDesc := getPath(in.SavedMeta(), "description")
	descText := ""
	if s, ok := existingDesc.(string); ok {
		descText = s
	}
	descNonEmpty := (hasDesc && strings.TrimSpace(descText) != "") || in.Facts.ProviderDescription != ""
	descriptionAvailable := in.Features.ContextDescriptionIfEmpty && !descNonEmpty
	// A description generated and still owned by the worker already displays the
	// capacity, so it does not also trigger help text on the control. Existing
	// human/provider descriptions do.
	descOwnedUnchanged := false
	if prevDesc, owned := d.Managed[OwnedDescription]; owned {
		if cur, ok := getPathOrNil(in.SavedMeta(), "description"); ok && equalJSON(cur, prevDesc.LastApplied) {
			descOwnedUnchanged = true
		}
	}
	helpTextOnControl := in.Features.ContextHelpOnManagedControls && capacityText != "" && !descriptionAvailable && !descOwnedUnchanged

	if helpTextOnControl && d.Control != nil {
		d.Control.Description = capacityText
		d.ControlHelpText = capacityText
	}
	if d.Control != nil {
		// Keep each planned field's Desired in step with the final control.
		syncControlField(&d)
	}
	// The final control may differ from the saved one only in generated help
	// text (for example when a description appears or disappears). Promote an
	// otherwise unchanged owned control to an update before counting writes.
	for i := range d.Fields {
		f := &d.Fields[i]
		if f.Path != OwnedControl || f.Action != ActionNone {
			continue
		}
		if f.Present && !equalJSON(f.Desired, f.Current) {
			f.Action = ActionUpdate
			f.Reason = "desired control changed"
			var optionsChanged bool
			if prev := controlFromAny(f.LastApplied); prev != nil {
				newIDs := map[string]bool{}
				for _, id := range f.optionIDsOfDesired() {
					newIDs[id] = true
				}
				for _, id := range prev.OptionIDs() {
					if !newIDs[id] {
						optionsChanged = true
						break
					}
				}
			}
			if optionsChanged {
				d.RemovesOption = true
			}
		}
	}

	// Decide description field.
	if in.Features.ContextDescriptionIfEmpty {
		planDescription(&d, in, capacityText, descText)
	}
	if capacityText != "" && d.Description == "" && (d.Control == nil || d.Control.Description == "") && d.ControlHelpText == "" {
		d.Reasons = append(d.Reasons, "no display field available for context; retained in state")
	}

	// Vision
	if in.Features.ManageVision && in.Facts.VisionKnown {
		planVision(&d, in)
	}
	// Compaction
	if in.Features.ManageCompaction {
		planCompaction(&d, in, in.Features)
	}

	// Native meter requirement
	if in.Features.RequireNativeContextDisplay && !in.Facts.NativeContextLength {
		d.Status = StatusPartial
		d.Reasons = append(d.Reasons, "native context meter missing")
	}

	// Determine action for changing fields.
	hasWrite := false
	for _, f := range d.Fields {
		if f.Action == ActionCreate || f.Action == ActionUpdate {
			hasWrite = true
		}
	}
	// A conflict on any owned field preserves the model: no write happens,
	// but the reason is reported and the model is counted as conflicted.
	if hasConflict(d.Fields) {
		if d.Status != StatusPartial {
			d.Status = StatusConflict
		}
		d.Action = ActionConflict
		d.WriteAllowed = false
		return d
	}
	if !hasWrite {
		d.Action = ActionNone
		if d.Status == "" {
			if anyFieldAction(d.Fields, ActionSkip) {
				d.Status = StatusSkipped
			} else {
				d.Status = StatusSynced
			}
		}
		return d
	}

	// Write permission / completeness
	if in.HasSaved && (!writeAccess || !paramsComplete) {
		d.Reasons = append(d.Reasons, "saved record lacks write_access or params")
		d.Action = ActionSkip
		d.Status = StatusError
		d.Fields = nil
		return d
	}

	// Allowlist policy. Dry-run plans (ActionCreate/ActionUpdate) are kept for
	// reporting but WriteAllowed stays false so nothing is written or owned.
	if !in.Policy.Apply {
		d.WriteAllowed = false
		if in.HasSaved {
			d.Action = ActionUpdate
		} else {
			d.Action = ActionCreate
		}
		if d.Status == "" {
			d.Status = StatusSynced
		}
		return d
	}
	allowed := in.Policy.ApplyAllMapped || in.Policy.ApplyAllowlist[in.OWUIID]
	if !allowed {
		d.Action = ActionSkip
		d.Status = StatusSkipped
		d.Reasons = append(d.Reasons, "not in apply_allowlist")
		return d
	}
	d.WriteAllowed = true
	if in.HasSaved {
		d.Action = ActionUpdate
	} else {
		d.Action = ActionCreate
	}
	if d.Status == "" {
		d.Status = StatusSynced
	}
	return d
}

func (in Input) SavedMeta() map[string]any {
	if in.Saved != nil && in.Saved.Meta != nil {
		return in.Saved.Meta
	}
	return map[string]any{}
}

// allFieldsNone is kept for tests.
func allFieldsNone(fields []PlannedField) bool {
	for _, f := range fields {
		if f.Action != ActionNone {
			return false
		}
	}
	return true
}

func anyFieldAction(fields []PlannedField, action Action) bool {
	for _, f := range fields {
		if f.Action == action {
			return true
		}
	}
	return false
}

func hasConflict(fields []PlannedField) bool {
	for _, f := range fields {
		if f.Action == ActionConflict {
			return true
		}
	}
	return false
}

// planControl handles the owned control field. explicitlyUnsupported is true
// only when the provider/protocol said reasoning is not supported; unknown or
// failed metadata must never remove an owned control.
func planControl(d *Decision, in Input, desired *providers.Control, managed map[string]store.ManagedEntry, preexistingControl, preexistingReasoning, explicitlyUnsupported bool) {
	current, present := getPathOrNil(in.SavedParams(), "model_controls", ControlKey)
	prev, owned := managed[OwnedControl]
	var lastApplied *providers.Control
	lastAppliedRaw := any(nil)
	if owned {
		lastAppliedRaw = prev.LastApplied
		lastApplied = controlFromAny(prev.LastApplied)
	}
	if desired == nil {
		// No desired control.
		if !owned {
			if preexistingControl {
				d.Reasons = append(d.Reasons, "pre-existing catalogThinking control preserved")
				if d.Status == "" {
					d.Status = StatusSkipped
				}
			}
			return
		}
		if present && equalJSON(current, lastAppliedRaw) {
			if !explicitlyUnsupported || !in.Features.ReasoningControls {
				// Unknown/failed metadata or feature disabled: keep the last
				// verified value; never remove on failure or when reasoning
				// controls are turned off.
				d.Fields = append(d.Fields, PlannedField{
					Path: OwnedControl, Desired: lastAppliedRaw, Present: true, Current: current, HasCurrent: true,
					Action: ActionNone, Reason: "desired unknown; keeping previous verified value",
					Original: prev.Original, LastApplied: prev.LastApplied, Source: prev.Source,
				})
				d.Reasons = append(d.Reasons, "owned control retained: provider metadata unavailable")
				if d.Status == "" {
					d.Status = StatusStale
				}
				return
			}
			// Provider now explicitly unsupported: remove owned control.
			d.RemovesControl = true
			d.Fields = append(d.Fields, PlannedField{
				Path: OwnedControl, Desired: nil, Present: present, Current: current, HasCurrent: true,
				Action: ActionUpdate, Reason: "desired control no longer available", Original: prev.Original,
				LastApplied: prev.LastApplied, Source: "providers",
			})
			d.Reasons = append(d.Reasons, "owned control removed: no longer supported")
			return
		}
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedControl, Desired: nil, Present: present, Current: current, HasCurrent: present,
			Action: ActionConflict, Reason: "owned control changed by operator and now unsupported",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		d.Reasons = append(d.Reasons, "owned control modified by operator")
		return
	}
	desiredMap := desired.ToMap()
	if !owned {
		if preexistingControl {
			d.Fields = append(d.Fields, PlannedField{
				Path: OwnedControl, Desired: desiredMap, Present: present, Current: current, HasCurrent: present,
				Action: ActionSkip, Reason: "pre-existing control never claimed",
			})
			d.Reasons = append(d.Reasons, "pre-existing control preserved")
			return
		}
		if preexistingReasoning {
			d.Fields = append(d.Fields, PlannedField{
				Path: OwnedControl, Desired: desiredMap, Present: present, Current: current, HasCurrent: present,
				Action: ActionSkip, Reason: "pre-existing reasoning params never claimed",
			})
			d.Reasons = append(d.Reasons, "pre-existing reasoning params preserved")
			return
		}
		if !present {
			d.Control = desired
			d.Fields = append(d.Fields, PlannedField{
				Path: OwnedControl, Desired: desiredMap, Present: false, HasCurrent: false,
				Action: ActionCreate, Reason: "absent; fill", Original: store.OriginalValue{Present: false},
				Source: controlSource(desired, in),
			})
			return
		}
		// Present but not owned -> preserve, conflict/skip
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedControl, Desired: desiredMap, Present: true, Current: current, HasCurrent: true,
			Action: ActionConflict, Reason: "pre-existing control differs; preserved",
		})
		d.Reasons = append(d.Reasons, "pre-existing control preserved")
		return
	}
	// Owned.
	if !present {
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedControl, Desired: desiredMap, Present: false, HasCurrent: false,
			Action: ActionConflict, Reason: "operator removed owned control",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		d.Reasons = append(d.Reasons, "owned control removed by operator")
		return
	}
	if !equalJSON(current, lastAppliedRaw) {
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedControl, Desired: desiredMap, Present: true, Current: current, HasCurrent: true,
			Action: ActionConflict, Reason: "saved control differs from last applied (operator edit)",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		d.Reasons = append(d.Reasons, "owned control modified by operator")
		return
	}
	// Owned and unmodified: compare the provider-derived options (ignoring the
	// generated help text) so description availability changes do not look
	// like provider changes.
	withoutDesc := func(c *providers.Control) *providers.Control {
		if c == nil {
			return nil
		}
		cp := *c
		cp.Description = ""
		return &cp
	}
	if lastApplied != nil && withoutDesc(lastApplied).Equal(withoutDesc(desired)) {
		effective := *desired
		effective.Description = lastApplied.Description
		d.Control = &effective
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedControl, Desired: desiredMap, Present: true, Current: current, HasCurrent: true,
			Action: ActionNone, Reason: "unchanged",
			Original: prev.Original, LastApplied: prev.LastApplied, Source: controlSource(desired, in),
		})
		return
	}
	// Desired changed.
	d.Control = desired
	// Detect option/control removal for mass-change guard.
	if lastApplied != nil {
		newIDs := map[string]bool{}
		for _, id := range desired.OptionIDs() {
			newIDs[id] = true
		}
		for _, id := range lastApplied.OptionIDs() {
			if !newIDs[id] {
				d.RemovesOption = true
				break
			}
		}
	}
	d.Fields = append(d.Fields, PlannedField{
		Path: OwnedControl, Desired: desiredMap, Present: true, Current: current, HasCurrent: true,
		Action: ActionUpdate, Reason: "desired control changed",
		Original: prev.Original, LastApplied: prev.LastApplied, Source: controlSource(desired, in),
	})
}

func controlSource(c *providers.Control, in Input) string {
	if in.Facts.Reasoning.FromCatalog {
		return "catalog:" + in.Facts.CatalogProvider
	}
	return "provider:" + in.Spec.Adapter
}

func (in Input) SavedParams() map[string]any {
	if in.Saved != nil && in.Saved.Params != nil {
		return in.Saved.Params
	}
	return map[string]any{}
}

// planDescription fills only an empty meta.description.
func planDescription(d *Decision, in Input, capacityText, currentDesc string) {
	current, present := getPath(in.SavedMeta(), "description")
	if capacityText == "" && in.Facts.ProviderDescription == "" {
		return
	}
	prev, owned := d.Managed[OwnedDescription]
	if in.Facts.ProviderDescription != "" {
		// A provider-supplied description wins over generated capacity text.
		if !owned {
			d.Reasons = append(d.Reasons, "provider description preserved")
			return
		}
		if present && equalJSON(current, prev.LastApplied) {
			// Unchanged generated override: withdraw it so the provider text shows.
			// Only restore the original when it was non-empty; a blank original
			// was an empty description and is restored by removing the key.
			var desired any
			if prev.Original.Present {
				if s, ok := prev.Original.Value.(string); ok && strings.TrimSpace(s) == "" {
					desired = nil
				} else {
					desired = prev.Original.Value
				}
			}
			d.Description = ""
			d.Fields = append(d.Fields, PlannedField{
				Path: OwnedDescription, Desired: desired, Present: present, Current: current, HasCurrent: true,
				Action: ActionUpdate, Reason: "provider supplies description; withdrawing generated override",
				Original: prev.Original, LastApplied: prev.LastApplied, Source: "provider",
			})
			return
		}
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedDescription, Desired: capacityText, Present: present, Current: current, HasCurrent: present,
			Action: ActionConflict, Reason: "generated description changed by operator and provider now supplies one",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		return
	}
	if capacityText == "" {
		return
	}
	if !owned {
		if present && strings.TrimSpace(currentDesc) != "" {
			// Existing non-empty description: preserve.
			d.Reasons = append(d.Reasons, "existing description preserved")
			return
		}
		if !present || strings.TrimSpace(currentDesc) == "" {
			d.Description = capacityText
			d.Fields = append(d.Fields, PlannedField{
				Path: OwnedDescription, Desired: capacityText, Present: present, Current: current, HasCurrent: present,
				Action: ActionCreate, Reason: "empty description; fill",
				Original: store.OriginalValue{Present: present, Value: current}, Source: "generated",
			})
		}
		return
	}
	// Owned description.
	if !present {
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedDescription, Desired: capacityText, Present: false,
			Action: ActionConflict, Reason: "operator removed generated description",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		return
	}
	if !equalJSON(current, prev.LastApplied) {
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedDescription, Desired: capacityText, Present: true, Current: current, HasCurrent: true,
			Action: ActionConflict, Reason: "saved description differs from last applied (operator edit)",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		d.Reasons = append(d.Reasons, "owned description modified by operator")
		return
	}
	if s, ok := prev.LastApplied.(string); ok && s == capacityText {
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedDescription, Desired: capacityText, Present: true, Current: current, HasCurrent: true,
			Action: ActionNone, Reason: "unchanged",
			Original: prev.Original, LastApplied: prev.LastApplied, Source: "generated",
		})
		return
	}
	d.Description = capacityText
	d.Fields = append(d.Fields, PlannedField{
		Path: OwnedDescription, Desired: capacityText, Present: true, Current: current, HasCurrent: true,
		Action: ActionUpdate, Reason: "capacity text changed",
		Original: prev.Original, LastApplied: prev.LastApplied, Source: "generated",
	})
}

func planVision(d *Decision, in Input) {
	desired := in.Facts.VisionSupported
	current, present := getPathOrNil(in.SavedMeta(), "capabilities", "vision")
	prev, owned := d.Managed[OwnedVision]
	if !owned {
		if present {
			d.Reasons = append(d.Reasons, "existing vision capability preserved")
			return
		}
		d.Vision = &desired
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedVision, Desired: desired, Present: false,
			Action: ActionCreate, Reason: "vision capability absent; fill",
			Original: store.OriginalValue{Present: false}, Source: "provider",
		})
		return
	}
	if !present || !equalJSON(current, prev.LastApplied) {
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedVision, Desired: desired, Present: present, Current: current, HasCurrent: present,
			Action: ActionConflict, Reason: "vision capability changed by operator",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		return
	}
	if equalJSON(prev.LastApplied, desired) {
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedVision, Desired: desired, Present: true, Current: current, HasCurrent: true,
			Action: ActionNone, Reason: "unchanged",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		return
	}
	d.Vision = &desired
	d.Fields = append(d.Fields, PlannedField{
		Path: OwnedVision, Desired: desired, Present: true, Current: current, HasCurrent: true,
		Action: ActionUpdate, Reason: "vision capability changed",
		Original: prev.Original, LastApplied: prev.LastApplied,
	})
}

func planCompaction(d *Decision, in Input, f Features) {
	contextVal, _ := in.Facts.Context.Int()
	if contextVal <= 0 {
		return
	}
	inputLimit, ok := in.Facts.InputLimit.Int()
	if !ok || inputLimit <= 0 {
		inputLimit = contextVal
	}
	// Documented formula: min(input_limit or context, context - reply_reserve -
	// safety_margin), then capped by the configured global cap.
	budget := contextVal - f.ReplyReserve - f.SafetyMargin
	threshold := budget
	if inputLimit < threshold {
		threshold = inputLimit
	}
	if f.CompactionGlobalCap > 0 && threshold > f.CompactionGlobalCap {
		threshold = f.CompactionGlobalCap
	}
	if threshold <= 0 {
		d.Reasons = append(d.Reasons, "compaction threshold non-positive; skipped")
		return
	}
	current, present := getPathOrNil(in.SavedParams(), "compact_token_threshold")
	prev, owned := d.Managed[OwnedCompaction]
	if !owned {
		if present {
			d.Reasons = append(d.Reasons, "existing compact_token_threshold preserved")
			return
		}
		d.Compaction = &threshold
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedCompaction, Desired: threshold, Present: false,
			Action: ActionCreate, Reason: "compaction threshold absent; fill",
			Original: store.OriginalValue{Present: false}, Source: "computed",
		})
		return
	}
	if !present || !equalJSON(current, prev.LastApplied) {
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedCompaction, Desired: threshold, Present: present, Current: current, HasCurrent: present,
			Action: ActionConflict, Reason: "compact_token_threshold changed by operator",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		return
	}
	if equalJSON(prev.LastApplied, threshold) {
		d.Fields = append(d.Fields, PlannedField{
			Path: OwnedCompaction, Desired: threshold, Present: true, Current: current, HasCurrent: true,
			Action: ActionNone, Reason: "unchanged",
			Original: prev.Original, LastApplied: prev.LastApplied,
		})
		return
	}
	d.Compaction = &threshold
	d.Fields = append(d.Fields, PlannedField{
		Path: OwnedCompaction, Desired: threshold, Present: true, Current: current, HasCurrent: true,
		Action: ActionUpdate, Reason: "compaction threshold changed",
		Original: prev.Original, LastApplied: prev.LastApplied,
	})
}

// reasoningKeys are the request parameters that drive provider reasoning.
var reasoningKeys = []string{"reasoning", "reasoning_effort", "thinking"}

func mapHasReasoningKeys(m map[string]any) bool {
	for _, key := range reasoningKeys {
		if v, ok := m[key]; ok && v != nil {
			return true
		}
	}
	return false
}

// hasConflictingProviderParams reports whether params contain reasoning-driving
// keys (reasoning, reasoning_effort, thinking), directly or in custom_params,
// or another model_controls entry whose option params drive the same provider
// setting. Controls that drive unrelated parameters are compatible.
func hasConflictingProviderParams(params map[string]any) bool {
	if params == nil {
		return false
	}
	if mapHasReasoningKeys(params) {
		return true
	}
	if cp, ok := params["custom_params"].(map[string]any); ok && mapHasReasoningKeys(cp) {
		return true
	}
	controls, ok := params["model_controls"].(map[string]any)
	if !ok {
		return false
	}
	for key, ctrlRaw := range controls {
		if key == ControlKey {
			continue
		}
		ctrl, ok := ctrlRaw.(map[string]any)
		if !ok {
			continue
		}
		opts, ok := ctrl["options"].(map[string]any)
		if !ok {
			continue
		}
		for _, optRaw := range opts {
			opt, ok := optRaw.(map[string]any)
			if !ok {
				continue
			}
			optParams, ok := opt["params"].(map[string]any)
			if ok && mapHasReasoningKeys(optParams) {
				return true
			}
		}
	}
	return false
}

// getPathOrNil reads a nested map path, treating an explicit null as absent.
func getPathOrNil(m map[string]any, keys ...string) (any, bool) {
	v, ok := getPath(m, keys...)
	if !ok || v == nil {
		return nil, false
	}
	return v, true
}

// getPath reads a nested map path.
func getPath(m map[string]any, keys ...string) (any, bool) {
	if m == nil {
		return nil, false
	}
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		v, ok := mm[k]
		if !ok {
			return nil, false
		}
		cur = v
	}
	return cur, true
}

// SetPath sets a nested map path, creating maps as needed.
func SetPath(m map[string]any, value any, keys ...string) {
	if len(keys) == 0 {
		return
	}
	cur := m
	for _, k := range keys[:len(keys)-1] {
		next, ok := cur[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[k] = next
		}
		cur = next
	}
	cur[keys[len(keys)-1]] = value
}

// DeletePath removes a nested map path, pruning empty parent maps only along the path.
func DeletePath(m map[string]any, keys ...string) {
	if len(keys) == 0 || m == nil {
		return
	}
	var stack []map[string]any
	cur := m
	for _, k := range keys[:len(keys)-1] {
		next, ok := cur[k].(map[string]any)
		if !ok {
			return
		}
		stack = append(stack, cur)
		cur = next
	}
	delete(cur, keys[len(keys)-1])
	// Prune empty parents along the path (but never remove unrelated keys).
	for i := len(keys) - 2; i >= 0; i-- {
		if len(cur) == 0 {
			delete(stack[i], keys[i])
			cur = stack[i]
		} else {
			break
		}
	}
}

// equalJSON compares two values semantically after JSON round-trip.
func equalJSON(a, b any) bool {
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	if err1 != nil || err2 != nil {
		return false
	}
	var av, bv any
	if err := json.Unmarshal(ab, &av); err != nil {
		return false
	}
	if err := json.Unmarshal(bb, &bv); err != nil {
		return false
	}
	return deepEqual(av, bv)
}

func deepEqual(a, b any) bool {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, v := range av {
			if !deepEqual(v, bv[k]) {
				return false
			}
		}
		return true
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !deepEqual(av[i], bv[i]) {
				return false
			}
		}
		return true
	default:
		return a == b
	}
}

// controlFromAny reconstructs a Control from a stored map.
func controlFromAny(v any) *providers.Control {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	c := &providers.Control{}
	if s, ok := m["label"].(string); ok {
		c.Label = s
	}
	if s, ok := m["description"].(string); ok {
		c.Description = s
	}
	opts, ok := m["options"].(map[string]any)
	if !ok {
		return c
	}
	ids := make([]string, 0, len(opts))
	for k := range opts {
		ids = append(ids, k)
	}
	// Stable canonical order: off first, then descending levels.
	sort.SliceStable(ids, func(i, j int) bool { return optionRank(ids[i]) < optionRank(ids[j]) })
	for _, id := range ids {
		om, ok := opts[id].(map[string]any)
		if !ok {
			continue
		}
		label, _ := om["label"].(string)
		params, _ := om["params"].(map[string]any)
		c.Options = append(c.Options, providers.Option{ID: id, Label: label, Params: params})
	}
	return c
}

func optionRank(id string) int {
	switch id {
	case "off":
		return 0
	case "max":
		return 1
	case "xhigh":
		return 2
	case "high":
		return 3
	case "medium":
		return 4
	case "low":
		return 5
	case "minimal":
		return 6
	default:
		return 100
	}
}

// ApplyDecision builds the full update payload map from the saved record,
// modifying only owned paths, and returns the updated params/meta copies.
func ApplyDecision(saved *SavedRecord, d Decision) (params map[string]any, meta map[string]any) {
	params = deepCopyMap(nil)
	if saved != nil && saved.Params != nil {
		params = deepCopyMap(saved.Params)
	}
	meta = deepCopyMap(nil)
	if saved != nil && saved.Meta != nil {
		meta = deepCopyMap(saved.Meta)
	}
	for _, f := range d.Fields {
		if f.Action != ActionCreate && f.Action != ActionUpdate {
			continue
		}
		switch f.Path {
		case OwnedControl:
			if f.Desired == nil {
				DeletePath(params, "model_controls", ControlKey)
			} else {
				m, _ := f.Desired.(map[string]any)
				SetPath(params, deepCopyAny(m), "model_controls", ControlKey)
			}
		case OwnedDescription:
			if f.Desired == nil {
				DeletePath(meta, "description")
			} else {
				SetPath(meta, f.Desired, "description")
			}
		case OwnedVision:
			if f.Desired == nil {
				DeletePath(meta, "capabilities", "vision")
			} else {
				SetPath(meta, f.Desired, "capabilities", "vision")
			}
		case OwnedCompaction:
			if f.Desired == nil {
				DeletePath(params, "compact_token_threshold")
			} else {
				SetPath(params, f.Desired, "compact_token_threshold")
			}
		}
	}
	return params, meta
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return map[string]any{}
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func deepCopyAny(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

// RefreshManaged refreshes source provenance for unchanged (ActionNone) owned
// fields only. It never changes LastApplied, ownership or verification times,
// so it is safe to call for decisions that performed no HTTP write, including
// updates and withdrawals that were skipped or dry-run.
func RefreshManaged(prev map[string]store.ManagedEntry, d Decision) map[string]store.ManagedEntry {
	out := map[string]store.ManagedEntry{}
	for k, v := range prev {
		out[k] = v
	}
	for _, f := range d.Fields {
		if f.Action != ActionNone {
			continue
		}
		if existing, ok := out[f.Path]; ok && f.Source != "" && existing.Source != f.Source {
			existing.Source = f.Source
			out[f.Path] = existing
		}
	}
	return out
}

// DesiredManaged builds the new managed entries after a successful write/verify.
func DesiredManaged(prev map[string]store.ManagedEntry, d Decision, source string, verifiedAt int64) map[string]store.ManagedEntry {
	out := map[string]store.ManagedEntry{}
	for k, v := range prev {
		out[k] = v
	}
	for _, f := range d.Fields {
		switch f.Action {
		case ActionCreate, ActionUpdate:
			if f.Desired == nil {
				delete(out, f.Path)
				continue
			}
			entry := store.ManagedEntry{
				Original:    f.Original,
				LastApplied: f.Desired,
				Source:      f.Source,
				VerifiedAt:  verifiedAt,
			}
			out[f.Path] = entry
		case ActionNone:
			if existing, ok := out[f.Path]; ok && f.Source != "" && existing.Source != f.Source {
				existing.Source = f.Source
				out[f.Path] = existing
			}
		}
	}
	return out
}

// BuildPayload returns the create/update ModelForm-like map preserving the full
// saved record.
func BuildPayload(saved *SavedRecord, d Decision, owuiID, name string) map[string]any {
	params, meta := ApplyDecision(saved, d)
	if saved != nil && saved.Params == nil {
		params = map[string]any{}
	}
	if d.Action == ActionCreate {
		payload := map[string]any{
			"id":            owuiID,
			"base_model_id": nil,
			"name":          name,
			"meta":          filterOwnedMeta(meta, d),
			"params":        filterOwnedParams(params, d),
			"is_active":     true,
		}
		return payload
	}
	payload := map[string]any{
		"id":            owuiID,
		"base_model_id": saved.BaseModelID,
		"name":          saved.Name,
		"meta":          meta,
		"params":        params,
		"is_active":     saved.IsActive,
	}
	// access_grants omitted to preserve existing grants.
	return payload
}

func filterOwnedParams(params map[string]any, d Decision) map[string]any {
	out := map[string]any{}
	for _, f := range d.Fields {
		if f.Path == OwnedControl {
			if v, ok := getPath(params, "model_controls", ControlKey); ok {
				SetPath(out, v, "model_controls", ControlKey)
			}
		}
		if f.Path == OwnedCompaction {
			if v, ok := params["compact_token_threshold"]; ok {
				out["compact_token_threshold"] = v
			}
		}
	}
	return out
}

func filterOwnedMeta(meta map[string]any, d Decision) map[string]any {
	out := map[string]any{}
	for _, f := range d.Fields {
		if f.Path == OwnedDescription {
			if v, ok := meta["description"]; ok {
				out["description"] = v
			}
		}
		if f.Path == OwnedVision {
			if v, ok := meta["capabilities"]; ok {
				out["capabilities"] = v
			}
		}
	}
	return out
}

// IsAllowed reports whether the policy permits writing to an Open WebUI ID.
func (p Policy) IsAllowed(owuiID string) bool {
	if !p.Apply {
		return false
	}
	if p.ApplyAllMapped {
		return true
	}
	return p.ApplyAllowlist[owuiID]
}

// ShouldAbortMassChange checks the mass-change guard over all decisions.
func ShouldAbortMassChange(decisions []Decision, policy Policy) bool {
	removing := 0
	ownedTotal := 0
	for _, d := range decisions {
		if _, owned := d.Managed[OwnedControl]; owned {
			ownedTotal++
		}
		if d.RemovesControl || d.RemovesOption {
			if d.WriteAllowed {
				removing++
			}
		}
	}
	minModels := policy.MassChangeMin
	if minModels <= 0 {
		minModels = DefaultMassChangeMin
	}
	ratio := policy.MassChangeRatio
	if ratio <= 0 {
		ratio = DefaultMassChangeRatio
	}
	if removing == 0 || ownedTotal < minModels {
		return false
	}
	return float64(removing) > float64(ownedTotal)*ratio
}

// ApplyWriteCap enforces max_writes_per_run, downgrading later write decisions to skipped.
// Returns the number of writes allowed.
func ApplyWriteCap(decisions []Decision, maxWrites int) int {
	if maxWrites <= 0 {
		maxWrites = 25
	}
	allowed := 0
	for i := range decisions {
		d := &decisions[i]
		if !d.WriteAllowed || (d.Action != ActionCreate && d.Action != ActionUpdate) {
			continue
		}
		if allowed >= maxWrites {
			d.Action = ActionSkip
			d.Status = StatusSkipped
			d.Reasons = append(d.Reasons, "max_writes_per_run reached")
			continue
		}
		allowed++
	}
	return allowed
}

// Summarize computes run summary counts.
func Summarize(decisions []Decision, dryRun bool) Summary {
	s := Summary{DryRun: dryRun}
	for _, d := range decisions {
		switch d.Status {
		case StatusSkipped:
			s.Skipped++
		case StatusStale:
			s.Stale++
		case StatusPartial:
			s.Partial++
		case StatusError:
			s.Failed++
		}
		// A conflict is counted once per decision, independently of a partial
		// status (for example a missing native meter alongside a conflict).
		if d.Status == StatusConflict || d.Action == ActionConflict {
			s.Conflicted++
		}
		if d.Action == ActionCreate {
			s.Creates++
			s.Changed++
		}
		if d.Action == ActionUpdate {
			s.Updates++
			s.Changed++
		}
		if !dryRun && d.WriteAllowed && (d.Action == ActionCreate || d.Action == ActionUpdate) {
			s.Writes++
		}
	}
	return s
}

// SummaryString renders the log-safe summary counts.
func (s Summary) String() string {
	return fmt.Sprintf("discovered=%d matched=%d changed=%d skipped=%d conflicted=%d stale=%d unresolved=%d failed=%d partial=%d writes=%d dry_run=%t",
		s.Discovered, s.Matched, s.Changed, s.Skipped, s.Conflicted, s.Stale, s.Unresolved, s.Failed, s.Partial, s.Writes, s.DryRun)
}

// sortStrings sorts in place.
func sortStrings(s []string) {
	sort.Strings(s)
}

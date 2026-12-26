package providers

import (
	"sort"
	"strings"

	"github.com/Ardakilic/openproperties/internal/owui"
)

// ParseReasoningRow parses per-field facts from a live row for the given adapter.
// The returned facts carry known/unsupported/unknown statuses and never include
// catalog data; call ApplyCatalog to fill unknown fields from models.dev.
func ParseReasoningRow(spec ConnectionSpec, row owui.LiveModel) ModelFacts {
	facts := baseFacts(spec, row)
	l := newLookup(row.ProviderFields)
	if l.fields != nil {
		if desc, ok := l.fields["description"].(string); ok && strings.TrimSpace(desc) != "" {
			facts.ProviderDescription = desc
		}
	}
	if strings.Contains(strings.ToLower(spec.APIType), "responses") {
		// The Responses API uses a different structure; reject it explicitly.
		facts.Reasoning.Supported = StatusUnsupported
		facts.Reasoning.Source = "provider:" + spec.Adapter
		facts.Notes = append(facts.Notes, "unsupported protocol: "+spec.APIType)
		finishFacts(&facts)
		return facts
	}
	switch spec.Adapter {
	case AdapterOpenRouter:
		parseOpenRouter(l, &facts)
	case AdapterDeepSeek:
		parseDeepSeek(l, &facts)
	case AdapterOpenCode:
		parseOpenCode(l, &facts)
	case AdapterZai:
		parseZai(l, &facts)
	default:
		facts.Notes = append(facts.Notes, "unknown adapter")
	}
	finishFacts(&facts)
	return facts
}

func baseFacts(spec ConnectionSpec, row owui.LiveModel) ModelFacts {
	facts := ModelFacts{
		Context:         Unknown(),
		InputLimit:      Unknown(),
		OutputLimit:     Unknown(),
		InputModalities: Unknown(),
		Reasoning: Reasoning{
			Supported: StatusUnknown,
		},
	}
	// Native meter detection: top-level context_length only (the row merge
	// already resolved top-level vs nested openai, so check the raw top-level).
	if row.Raw != nil {
		if _, ok := row.Raw["context_length"]; ok {
			facts.NativeContextLength = true
			facts.NativeMeterSource = "provider:context_length"
		} else if _, ok := row.Raw["openai"]; ok {
			if nested, ok := row.Raw["openai"].(map[string]any); ok {
				if _, ok := nested["context_length"]; ok {
					facts.NativeContextLength = true
					facts.NativeMeterSource = "openai.context_length"
				}
			}
		}
	}
	return facts
}

func finishFacts(facts *ModelFacts) {
	if mods, ok := facts.InputModalities.Strings(); ok {
		facts.VisionKnown = true
		for _, m := range mods {
			if m == "image" || (len(m) > 6 && m[:6] == "image/") {
				facts.VisionSupported = true
			}
		}
	}
	if len(facts.Reasoning.Levels) > 0 {
		facts.Reasoning.Levels = LevelsDescending(facts.Reasoning.Levels)
	}
}

// ParseLiveRow is the adapter-independent parse that applies the adapter.
func ParseLiveRow(spec ConnectionSpec, row owui.LiveModel) ModelFacts {
	return ParseReasoningRow(spec, row)
}

// isUnknownStatus reports whether a status means no data yet (including the
// zero value, which is treated as unknown).
func isUnknownStatus(s Status) bool {
	return s == "" || s == StatusUnknown || s == StatusError
}

// NeedsCatalog reports whether any field is unknown and could be improved by
// the catalog.
func (m ModelFacts) NeedsCatalog() bool {
	if isUnknownStatus(m.Context.Status) || isUnknownStatus(m.InputLimit.Status) ||
		isUnknownStatus(m.OutputLimit.Status) || isUnknownStatus(m.InputModalities.Status) {
		return true
	}
	if m.Reasoning.NeedsCatalog || isUnknownStatus(m.Reasoning.Supported) {
		return true
	}
	return false
}

// NeedsCatalogForAdapter reports whether the catalog is needed for a model
// given the adapter's required fields. Fields an adapter never reads (for
// example OpenRouter has no input limit) do not force a catalog download.
func NeedsCatalogForAdapter(adapter string, m ModelFacts) bool {
	return NeedsCatalogForAdapterWithOptions(adapter, m, true)
}

// NeedsCatalogForAdapterWithOptions reports whether the catalog is needed,
// ignoring reasoning metadata when reasoning controls are disabled.
func NeedsCatalogForAdapterWithOptions(adapter string, m ModelFacts, reasoningControls bool) bool {
	reasoningNeeded := false
	if reasoningControls {
		r := m.Reasoning
		// Never consult the catalog for reasoning when the provider explicitly
		// prohibited it or reported a transient error.
		if r.Supported != StatusUnsupported && r.Supported != StatusError {
			if r.NeedsCatalog || isMissingStatus(r.Supported) || !r.LevelsKnown || !r.OffKnown {
				reasoningNeeded = true
			}
		}
	}
	switch adapter {
	case AdapterOpenRouter, AdapterDeepSeek, AdapterZai:
		return isUnknownStatus(m.Context.Status) || isUnknownStatus(m.OutputLimit.Status) ||
			isUnknownStatus(m.InputModalities.Status) || reasoningNeeded
	case AdapterOpenCode:
		return isUnknownStatus(m.Context.Status) || isUnknownStatus(m.InputLimit.Status) ||
			isUnknownStatus(m.OutputLimit.Status) || isUnknownStatus(m.InputModalities.Status) || reasoningNeeded
	default:
		return m.NeedsCatalog()
	}
}

// ApplyCatalog fills still-unknown fields from the catalog entry.
// Explicit provider prohibitions (unsupported) and provider errors are never
// overridden; reasoning support, effort levels and Off availability are filled
// independently so provider-supplied metadata always wins.
func (m ModelFacts) ApplyCatalog(cat CatalogModel, provider string) ModelFacts {
	r := m.Reasoning
	if r.Supported != StatusUnsupported && r.Supported != StatusError &&
		(r.NeedsCatalog || isMissingStatus(r.Supported) || !r.LevelsKnown || !r.OffKnown) {
		applyCatalogReasoning(&m, cat, provider)
	}
	applyCommonCatalog(&m, cat, provider)
	// Recompute derived facts (vision from catalog modalities, reasoning level order).
	finishFacts(&m)
	return m
}

// CompileControl builds the owned catalogThinking control for the adapter, or
// nil if no control should be generated.
func CompileControl(spec ConnectionSpec, facts ModelFacts) *Control {
	return CompileControlWithDescription(spec, facts, "")
}

// CompileControlWithDescription builds the owned catalogThinking control with
// an optional help text description.
func CompileControlWithDescription(spec ConnectionSpec, facts ModelFacts, description string) *Control {
	if facts.Reasoning.Supported != StatusKnown {
		return nil
	}
	if len(facts.Reasoning.Levels) == 0 && !facts.Reasoning.OffAllowed {
		return nil
	}
	var opts []Option
	switch spec.Adapter {
	case AdapterOpenRouter:
		opts = compileOpenRouterOptions(facts.Reasoning)
	case AdapterDeepSeek:
		opts = compileDeepSeekOptions(facts.Reasoning)
	case AdapterOpenCode:
		opts = compileOpenCodeOptions(facts.Reasoning)
	case AdapterZai:
		opts = compileZaiOptions(facts.Reasoning)
	default:
		return nil
	}
	if len(opts) == 0 {
		return nil
	}
	return &Control{Label: "Thinking", Description: description, Options: opts}
}

func makeOption(id string, params map[string]any) Option {
	return Option{ID: id, Label: LevelLabel(id), Params: params}
}

func offOption(first bool, params map[string]any) Option {
	_ = first
	return makeOption("off", params)
}

// sortedKeys returns sorted keys for deterministic diagnostics.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

package providers

// parseZai reads Z.ai live row fields. The Z.ai model list carries no
// verified metadata, so catalog facts are the normal source.
func parseZai(l fieldLookup, facts *ModelFacts) {
	// If the row carries a limit object, use it; otherwise leave unknown for catalog.
	if limit, ok := l.getMap("limit"); ok {
		if v, ok := asInt(limit["context"]); ok && v > 0 {
			facts.Context = Known(v, "provider:zai")
		}
		if v, ok := asInt(limit["input"]); ok && v > 0 {
			facts.InputLimit = Known(v, "provider:zai")
		}
		if v, ok := asInt(limit["output"]); ok && v > 0 {
			facts.OutputLimit = Known(v, "provider:zai")
		}
	}
	if v, ok := l.getInt("context_window"); ok && v > 0 {
		facts.Context = Known(v, "provider:zai")
	}
	if v, ok := l.getInt("max_output_tokens"); ok && v > 0 {
		facts.OutputLimit = Known(v, "provider:zai")
	}
	if mods, ok := l.getMap("modalities"); ok {
		if in, ok := stringSlice(mods["input"]); ok && len(in) > 0 {
			facts.InputModalities = Known(in, "provider:zai")
		}
	}
	if mods, ok := l.getStrings("input_modalities"); ok && len(mods) > 0 {
		facts.InputModalities = Known(mods, "provider:zai")
	}
	// Reasoning shape comes from the catalog entry.
	facts.Reasoning.NeedsCatalog = true
}

func compileZaiOptions(r Reasoning) []Option {
	var opts []Option
	if r.OffAllowed {
		opts = append(opts, offOption(true, map[string]any{
			"thinking": map[string]any{"type": "disabled"},
		}))
	}
	for _, level := range LevelsDescending(r.Levels) {
		opts = append(opts, makeOption(level, map[string]any{
			"reasoning_effort": level,
		}))
	}
	return opts
}

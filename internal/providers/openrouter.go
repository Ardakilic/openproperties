package providers

// parseOpenRouter reads OpenRouter live row fields.
func parseOpenRouter(l fieldLookup, facts *ModelFacts) {
	if v, ok := l.getInt("context_length"); ok && v > 0 {
		facts.Context = Known(v, "provider:openrouter")
	}
	if tp, ok := l.getMap("top_provider"); ok {
		if v, ok := asInt(tp["max_completion_tokens"]); ok && v > 0 {
			facts.OutputLimit = Known(v, "provider:openrouter")
		}
	}
	if arch, ok := l.getMap("architecture"); ok {
		if mods, ok := stringSlice(arch["input_modalities"]); ok && len(mods) > 0 {
			facts.InputModalities = Known(mods, "provider:openrouter")
		}
	}
	raw, present := l.get("reasoning")
	if !present {
		facts.Reasoning.Supported = StatusUnsupported
		facts.Reasoning.Source = "provider:openrouter"
		return
	}
	if raw == nil {
		facts.Reasoning.Supported = StatusUnsupported
		facts.Reasoning.Source = "provider:openrouter"
		return
	}
	rm, ok := asMap(raw)
	if !ok {
		facts.Reasoning.Supported = StatusUnsupported
		facts.Reasoning.Source = "provider:openrouter"
		return
	}
	facts.Reasoning.Source = "provider:openrouter"
	facts.Reasoning.Supported = StatusKnown
	if b, ok := asBool(rm["mandatory"]); ok {
		facts.Reasoning.Mandatory = &b
	}
	if b, ok := asBool(rm["default_enabled"]); ok {
		facts.Reasoning.DefaultEnabled = &b
	}
	if s, ok := asString(rm["default_effort"]); ok {
		facts.Reasoning.DefaultLevel = s
	}
	mandatory := facts.Reasoning.Mandatory != nil && *facts.Reasoning.Mandatory

	efforts, hasEfforts := rm["supported_efforts"]
	switch {
	case hasEfforts && efforts == nil:
		// Explicit null: gateway accepts all documented levels minus disallowed by mandatory.
		all := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
		if mandatory {
			facts.Reasoning.OffAllowed = false
		} else {
			facts.Reasoning.OffAllowed = true
		}
		facts.Reasoning.Levels = LevelsDescending(all)
	case hasEfforts:
		levels, ok := stringSlice(efforts)
		if !ok {
			facts.Reasoning.OmittedEfforts = true
			facts.Reasoning.Levels = nil
			facts.Reasoning.OffAllowed = false
			return
		}
		hasNone := false
		for _, lv := range levels {
			if lv == "none" {
				hasNone = true
			}
		}
		facts.Reasoning.Levels = LevelsDescending(levels)
		// Off allowed only when mandatory is not true and (none listed or not mandatory).
		facts.Reasoning.OffAllowed = !mandatory && hasNone
	case !hasEfforts:
		// Omitted supported_efforts: no effort selector per OpenRouter docs.
		// Do not synthesize an On/Off control from the boolean alone.
		facts.Reasoning.OmittedEfforts = true
		facts.Reasoning.Levels = nil
		facts.Reasoning.OffAllowed = false
	}
}

func compileOpenRouterOptions(r Reasoning) []Option {
	var opts []Option
	if r.OffAllowed {
		opts = append(opts, offOption(true, map[string]any{
			"reasoning": map[string]any{"enabled": false},
		}))
	}
	for _, level := range LevelsDescending(r.Levels) {
		opts = append(opts, makeOption(level, map[string]any{
			"reasoning": map[string]any{"effort": level},
		}))
	}
	return opts
}

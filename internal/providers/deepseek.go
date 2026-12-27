package providers

// parseDeepSeek reads DeepSeek live row fields (Chat Completions protocol).
func parseDeepSeek(l fieldLookup, facts *ModelFacts) {
	if v, ok := l.getInt("context_window"); ok && v > 0 {
		facts.Context = Known(v, "provider:deepseek")
	}
	if v, ok := l.getInt("max_output_tokens"); ok && v > 0 {
		facts.OutputLimit = Known(v, "provider:deepseek")
	}
	if mods, ok := l.getStrings("input_modalities"); ok && len(mods) > 0 {
		facts.InputModalities = Known(mods, "provider:deepseek")
	}
	if effort, ok := l.getMap("effort"); ok {
		levels, hasLevels := stringSlice(effort["supported_levels"])
		if hasLevels && len(levels) > 0 {
			facts.Reasoning.Supported = StatusKnown
			facts.Reasoning.Source = "provider:deepseek"
			facts.Reasoning.Levels = LevelsDescending(levels)
			facts.Reasoning.LevelsKnown = true
			// Chat Completions supports thinking.type disabled independently of the
			// effort list (DeepSeek docs: none is never listed in supported_levels).
			// An explicit effort.toggle=false signals a forced-thinking model.
			off := true
			if toggle, ok := asBool(effort["toggle"]); ok {
				off = toggle
			}
			facts.Reasoning.OffAllowed = off
			facts.Reasoning.OffKnown = true
			if def, ok := asString(effort["default_level"]); ok {
				facts.Reasoning.DefaultLevel = def
			}
			return
		}
		// Effort object present without levels: rely on catalog for reasoning shape.
		facts.Reasoning.NeedsCatalog = true
		return
	}
	// No effort metadata: catalog may fill reasoning shape.
	facts.Reasoning.NeedsCatalog = true
}

func compileDeepSeekOptions(r Reasoning) []Option {
	var opts []Option
	if r.OffAllowed {
		opts = append(opts, offOption(true, map[string]any{
			"thinking": map[string]any{"type": "disabled"},
		}))
	}
	for _, level := range LevelsDescending(r.Levels) {
		opts = append(opts, makeOption(level, map[string]any{
			"thinking":         map[string]any{"type": "enabled"},
			"reasoning_effort": level,
		}))
	}
	return opts
}

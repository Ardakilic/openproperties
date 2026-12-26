package providers

// parseOpenCode reads OpenCode live row fields.
func parseOpenCode(l fieldLookup, facts *ModelFacts) {
	// Only chat type entries are eligible.
	if t, ok := l.getString("type"); ok && t != "chat" {
		facts.Reasoning.Supported = StatusUnsupported
		facts.Reasoning.Source = "provider:opencode"
		facts.Notes = append(facts.Notes, "unsupported model type: "+t)
		return
	}
	// ID-only listing: no limit, no capabilities and no api means metadata outage.
	// It must not be mistaken for an unsupported protocol or non-reasoning model.
	_, hasLimit := l.getMap("limit")
	capMap, hasCaps := l.getMap("capabilities")
	_, hasAPI := l.getMap("api")
	if !hasLimit && !hasCaps && !hasAPI {
		facts.Reasoning.NeedsCatalog = true
		facts.Notes = append(facts.Notes, "metadata outage: id-only listing")
		return
	}

	// Protocol check: require api object with a non-null chat-completions entry.
	api, _ := l.getMap("api")
	if !hasAPI {
		facts.Reasoning.Supported = StatusUnsupported
		facts.Reasoning.Source = "provider:opencode"
		facts.Notes = append(facts.Notes, "unsupported protocol: missing api object")
		return
	}
	cc, hasCC := api["chat-completions"]
	if !hasCC || cc == nil {
		facts.Reasoning.Supported = StatusUnsupported
		facts.Reasoning.Source = "provider:opencode"
		facts.Notes = append(facts.Notes, "unsupported protocol: no chat-completions")
		return
	}

	if limit, ok := l.getMap("limit"); ok {
		if v, ok := asInt(limit["context"]); ok && v > 0 {
			facts.Context = Known(v, "provider:opencode")
		}
		if v, ok := asInt(limit["input"]); ok && v > 0 {
			facts.InputLimit = Known(v, "provider:opencode")
		}
		if v, ok := asInt(limit["output"]); ok && v > 0 {
			facts.OutputLimit = Known(v, "provider:opencode")
		}
	}
	if mods, ok := l.getMap("modalities"); ok {
		if in, ok := stringSlice(mods["input"]); ok && len(in) > 0 {
			facts.InputModalities = Known(in, "provider:opencode")
		}
	}
	if hasCaps {
		if reasoning, ok := capMap["reasoning"].(map[string]any); ok {
			supported, hasSupported := asBool(reasoning["supported"])
			if hasSupported && !supported {
				// Early rejection: the provider says reasoning is unsupported.
				facts.Reasoning.Supported = StatusUnsupported
				facts.Reasoning.LevelsKnown = true
				facts.Reasoning.OffKnown = true
				facts.Reasoning.Source = "provider:opencode"
				return
			}
			facts.Reasoning.Source = "provider:opencode"
			if hasSupported {
				facts.Reasoning.Supported = StatusKnown
			}
			// Parse effort/toggle/default independently, even when supported is absent.
			if efforts, ok := stringSlice(reasoning["effort"]); ok {
				facts.Reasoning.Levels = LevelsDescending(efforts)
				facts.Reasoning.LevelsKnown = true
				if !hasSupported {
					facts.Reasoning.Supported = StatusKnown
				}
			}
			if toggle, ok := asBool(reasoning["toggle"]); ok {
				facts.Reasoning.OffAllowed = toggle
				facts.Reasoning.OffKnown = true
				if !hasSupported {
					facts.Reasoning.Supported = StatusKnown
				}
			}
			if def, ok := reasoning["default"].(map[string]any); ok {
				if t, ok := asString(def["type"]); ok && t == "effort" {
					if v, ok := asString(def["value"]); ok {
						facts.Reasoning.DefaultLevel = v
					}
				}
			}
			// Use catalog only for fields the provider did not supply.
			if facts.Reasoning.Supported != StatusKnown ||
				!facts.Reasoning.LevelsKnown || !facts.Reasoning.OffKnown {
				facts.Reasoning.NeedsCatalog = true
			}
		} else {
			facts.Reasoning.NeedsCatalog = true
		}
	} else {
		facts.Reasoning.NeedsCatalog = true
	}
}

func compileOpenCodeOptions(r Reasoning) []Option {
	var opts []Option
	if r.OffAllowed {
		opts = append(opts, offOption(true, map[string]any{
			"reasoning_effort": "none",
		}))
	}
	for _, level := range LevelsDescending(r.Levels) {
		opts = append(opts, makeOption(level, map[string]any{
			"reasoning_effort": level,
		}))
	}
	return opts
}

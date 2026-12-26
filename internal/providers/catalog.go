package providers

// CatalogLimit is the models.dev limit object.
type CatalogLimit struct {
	Context int `json:"context"`
	Input   int `json:"input"`
	Output  int `json:"output"`
}

// CatalogModalities is the models.dev modalities object.
type CatalogModalities struct {
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

// CatalogReasoningOption is one entry of models.dev reasoning_options.
type CatalogReasoningOption struct {
	Type   string   `json:"type"`
	Values []string `json:"values"`
	Min    *int     `json:"min"`
	Max    *int     `json:"max"`
}

// CatalogModel is the subset of a models.dev model entry used by the worker.
type CatalogModel struct {
	Limit            *CatalogLimit            `json:"limit"`
	Modalities       *CatalogModalities       `json:"modalities"`
	Reasoning        *bool                    `json:"reasoning"`
	ReasoningOptions []CatalogReasoningOption `json:"reasoning_options"`
}

// HasImageInput reports whether the catalog modalities include an image type.
func (m CatalogModel) HasImageInput() bool {
	if m.Modalities == nil {
		return false
	}
	for _, mod := range m.Modalities.Input {
		if mod == "image" || len(mod) > 6 && mod[:6] == "image/" {
			return true
		}
	}
	return false
}

// applyCommonCatalog fills only still-unknown limit/modality facts.
func applyCommonCatalog(facts *ModelFacts, cat CatalogModel, provider string) bool {
	used := false
	if cat.Limit != nil {
		if cat.Limit.Context > 0 && facts.Context.Status != StatusKnown && facts.Context.Status != StatusUnsupported {
			facts.Context = Known(cat.Limit.Context, "catalog:"+provider)
			used = true
		}
		if cat.Limit.Input > 0 && facts.InputLimit.Status != StatusKnown && facts.InputLimit.Status != StatusUnsupported {
			facts.InputLimit = Known(cat.Limit.Input, "catalog:"+provider)
			used = true
		}
		if cat.Limit.Output > 0 && facts.OutputLimit.Status != StatusKnown && facts.OutputLimit.Status != StatusUnsupported {
			facts.OutputLimit = Known(cat.Limit.Output, "catalog:"+provider)
			used = true
		}
	}
	if cat.Modalities != nil && len(cat.Modalities.Input) > 0 && facts.InputModalities.Status != StatusKnown && facts.InputModalities.Status != StatusUnsupported {
		facts.InputModalities = Known(append([]string(nil), cat.Modalities.Input...), "catalog:"+provider)
		used = true
	}
	if used {
		facts.CatalogUsed = true
		facts.CatalogProvider = provider
	}
	return used
}

// applyCatalogReasoning fills reasoning from models.dev only when the adapter
// signalled that the provider gave no reasoning metadata.
func applyCatalogReasoning(facts *ModelFacts, cat CatalogModel, provider string) bool {
	// Provider evidence always wins: never override a known answer or an
	// explicit prohibition with catalog data.
	if facts.Reasoning.Supported == StatusKnown || facts.Reasoning.Supported == StatusUnsupported {
		return false
	}
	if cat.Reasoning == nil && len(cat.ReasoningOptions) == 0 {
		return false
	}
	facts.Reasoning.NeedsCatalog = false
	facts.Reasoning.FromCatalog = true
	facts.Reasoning.Source = "catalog:" + provider
	if cat.Reasoning != nil && !*cat.Reasoning {
		facts.Reasoning.Supported = StatusUnsupported
		facts.Reasoning.OffAllowed = false
		facts.Reasoning.Levels = nil
		facts.CatalogUsed = true
		facts.CatalogProvider = provider
		return true
	}
	var levels []string
	off := false
	for _, opt := range cat.ReasoningOptions {
		switch opt.Type {
		case "effort":
			levels = append(levels, opt.Values...)
		case "toggle":
			off = true
		}
	}
	facts.Reasoning.Supported = StatusKnown
	facts.Reasoning.Levels = LevelsDescending(levels)
	facts.Reasoning.OffAllowed = off
	facts.CatalogUsed = true
	facts.CatalogProvider = provider
	return true
}

// Fact helper for modalities.
func stringSlice(v any) ([]string, bool) {
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out, true
	}
	return nil, false
}

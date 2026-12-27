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

// applyCatalogReasoning fills only reasoning facts the provider did not supply.
// Provider evidence always wins: statuses other than missing/unknown are never
// overridden, and catalog data never re-enables an explicitly prohibited field.
func applyCatalogReasoning(facts *ModelFacts, cat CatalogModel, provider string) bool {
	r := &facts.Reasoning
	if r.Supported == StatusUnsupported || r.Supported == StatusError {
		return false
	}
	if r.Supported == StatusKnown && r.LevelsKnown && r.OffKnown {
		return false
	}
	if cat.Reasoning == nil && len(cat.ReasoningOptions) == 0 {
		return false
	}
	source := "catalog:" + provider
	// Explicit negative answer from the catalog: apply only when provider-known
	// support is missing and the provider supplied no effort/toggle evidence.
	// Provider StatusKnown is preserved.
	if cat.Reasoning != nil && !*cat.Reasoning {
		if r.Supported == StatusKnown || !isMissingStatus(r.Supported) || r.LevelsKnown || r.OffKnown {
			return false
		}
		r.Supported = StatusUnsupported
		r.OffAllowed = false
		r.OffKnown = true
		r.Levels = nil
		r.LevelsKnown = true
		r.Source = source
		r.FromCatalog = true
		r.NeedsCatalog = false
		facts.CatalogUsed = true
		facts.CatalogProvider = provider
		return true
	}

	var levels []string
	hasEffort := false
	hasToggle := false
	for _, opt := range cat.ReasoningOptions {
		switch opt.Type {
		case "effort":
			hasEffort = true
			levels = append(levels, opt.Values...)
		case "toggle":
			hasToggle = true
		}
	}

	// A positive boolean without options only confirms support.
	if !hasEffort && !hasToggle {
		if cat.Reasoning != nil && *cat.Reasoning && isMissingStatus(r.Supported) {
			r.Supported = StatusKnown
			r.Source = source
			r.FromCatalog = true
			r.NeedsCatalog = false
			facts.CatalogUsed = true
			facts.CatalogProvider = provider
			return true
		}
		return false
	}

	changed := false
	if isMissingStatus(r.Supported) {
		r.Supported = StatusKnown
		r.Source = source
		r.NeedsCatalog = false
		changed = true
	}
	if !r.LevelsKnown && hasEffort {
		r.Levels = LevelsDescending(levels)
		r.LevelsKnown = true
		changed = true
	}
	if !r.OffKnown {
		r.OffAllowed = hasToggle
		r.OffKnown = true
		changed = true
	}
	if changed {
		// Record catalog provenance whenever the catalog fills effort levels or
		// toggle availability too, even if support was already known. `Source`
		// keeps the provider name for the support itself while `FromCatalog`
		// marks that the compiled control depends on catalog data (so
		// controlSource does not attribute it solely to the provider).
		r.FromCatalog = true
		r.NeedsCatalog = false
		facts.CatalogUsed = true
		facts.CatalogProvider = provider
	}
	return changed
}

// isMissingStatus reports whether a status means no provider answer yet.
func isMissingStatus(s Status) bool {
	return s == "" || s == StatusUnknown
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

// Package providers defines provider facts, observation statuses and the
// adapter-specific parsing and control compilation for Open WebUI rows.
package providers

import (
	"encoding/json"
	"sort"
)

// Adapter names.
const (
	AdapterOpenRouter = "openrouter"
	AdapterDeepSeek   = "deepseek"
	AdapterOpenCode   = "opencode"
	AdapterZai        = "zai"
)

// Catalog provider keys.
const (
	CatalogOpenRouter = "openrouter"
	CatalogDeepSeek   = "deepseek"
	CatalogOpenCode   = "opencode"
	CatalogZai        = "zai"
	CatalogZaiCoding  = "zai-coding-plan"
)

// Status is the observation status of one fact.
type Status string

// Observation statuses.
const (
	StatusKnown       Status = "known"
	StatusUnsupported Status = "unsupported"
	StatusUnknown     Status = "unknown"
	StatusError       Status = "error"
)

// Field is one observed fact with its provenance.
type Field struct {
	Status Status `json:"status"`
	Value  any    `json:"value,omitempty"`
	Source string `json:"source,omitempty"`
}

// Known returns a known field value.
func Known(value any, source string) Field {
	return Field{Status: StatusKnown, Value: value, Source: source}
}

// Unsupported returns an explicitly unsupported field.
func Unsupported(source string) Field {
	return Field{Status: StatusUnsupported, Source: source}
}

// Unknown returns a field with no data.
func Unknown() Field {
	return Field{Status: StatusUnknown}
}

// Failed returns a transiently failed field.
func Failed(source string) Field {
	return Field{Status: StatusError, Source: source}
}

// Int returns the integer value when the field is known.
func (f Field) Int() (int, bool) {
	if f.Status != StatusKnown {
		return 0, false
	}
	switch v := f.Value.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return int(i), true
		}
	}
	return 0, false
}

// Strings returns string slice value when known.
func (f Field) Strings() ([]string, bool) {
	if f.Status != StatusKnown {
		return nil, false
	}
	if v, ok := f.Value.([]string); ok {
		return v, true
	}
	return nil, false
}

// FactStore holds named facts with statuses.
type FactStore map[string]Field

// Reasoning is the normalized reasoning description.
type Reasoning struct {
	Supported      Status
	Source         string
	OffAllowed     bool
	OffKnown       bool
	Levels         []string
	LevelsKnown    bool
	DefaultLevel   string
	DefaultEnabled *bool
	Mandatory      *bool
	// OmittedEfforts means the adapter saw a reasoning object without effort metadata.
	OmittedEfforts bool
	// NeedsCatalog means reasoning metadata was absent and may come from models.dev.
	NeedsCatalog bool
	// FromCatalog records that the reasoning shape came from models.dev.
	FromCatalog bool
}

// ModelFacts is the adapter-independent set of observed model facts.
type ModelFacts struct {
	Context         Field
	InputLimit      Field
	OutputLimit     Field
	InputModalities Field
	Reasoning       Reasoning
	// NativeContextLength is true when the live row exposes context_length at top level.
	NativeContextLength bool
	NativeMeterSource   string
	// VisionSupported is true when image input is known.
	VisionSupported bool
	VisionKnown     bool
	// Notes are human-readable diagnostics (never containing secrets).
	Notes []string
	// CatalogUsed records whether catalog data was consulted for provenance.
	CatalogUsed     bool
	CatalogProvider string
	// ProviderDescription is a description supplied by the provider row itself.
	ProviderDescription string
}

// Option is one menu option with ordered params.
type Option struct {
	ID     string         `json:"-"`
	Label  string         `json:"label"`
	Params map[string]any `json:"params"`
}

// Control is the compiled owned catalogThinking control.
type Control struct {
	Label       string
	Description string
	Options     []Option
}

// OptionIDs returns option IDs in order.
func (c *Control) OptionIDs() []string {
	ids := make([]string, 0, len(c.Options))
	for _, o := range c.Options {
		ids = append(ids, o.ID)
	}
	return ids
}

// Equal compares two controls semantically (label, description, options, params)
// ignoring option ordering only if params are equal per option ID; option order
// IS compared because Open WebUI renders options in object order.
func (c *Control) Equal(other *Control) bool {
	if c == nil || other == nil {
		return c == nil && other == nil
	}
	if c.Label != other.Label || c.Description != other.Description {
		return false
	}
	if len(c.Options) != len(other.Options) {
		return false
	}
	for i := range c.Options {
		a, b := c.Options[i], other.Options[i]
		if a.ID != b.ID || a.Label != b.Label {
			return false
		}
		if !jsonEqual(a.Params, b.Params) {
			return false
		}
	}
	return true
}

// ToMap converts the control to a JSON-compatible map (without option order).
func (c *Control) ToMap() map[string]any {
	if c == nil {
		return nil
	}
	opts := map[string]any{}
	for _, o := range c.Options {
		opts[o.ID] = map[string]any{"label": o.Label, "params": o.Params}
	}
	m := map[string]any{
		"label":   c.Label,
		"display": "menu",
		"options": opts,
	}
	if c.Description != "" {
		m["description"] = c.Description
	}
	return m
}

// OrderedControl wraps a Control so JSON encoding preserves the declared option
// order (Go maps sort keys, which would otherwise reorder Open WebUI's menu).
type OrderedControl struct {
	Control *Control
}

// MarshalJSON encodes the control with option keys in declared order.
func (o OrderedControl) MarshalJSON() ([]byte, error) {
	if o.Control == nil {
		return []byte("null"), nil
	}
	return []byte(o.Control.OrderedJSON()), nil
}

// ControlFromMap reconstructs a Control from a decoded JSON map, using the
// canonical option order (off, max, xhigh, high, medium, low, minimal, then
// lexical for unknown IDs). It returns nil for non-map values.
func ControlFromMap(v any) *Control {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	c := &Control{}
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
	sort.SliceStable(ids, func(i, j int) bool {
		ri, rj := OptionRank(ids[i]), OptionRank(ids[j])
		if ri != rj {
			return ri < rj
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids {
		om, ok := opts[id].(map[string]any)
		if !ok {
			continue
		}
		label, _ := om["label"].(string)
		params, _ := om["params"].(map[string]any)
		c.Options = append(c.Options, Option{ID: id, Label: label, Params: params})
	}
	return c
}

// OptionRank returns the canonical display rank of an option ID.
func OptionRank(id string) int {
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

// NormalizeControlMap returns a copy of a control value with Open WebUI's
// default `display: "menu"` normalized to absence. Open WebUI's ModelControl
// excludes display when it equals "menu", so a written control reads back
// without the key. Non-control values are returned unchanged.
func NormalizeControlMap(v any) any {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return v
	}
	if _, hasOptions := m["options"]; !hasOptions {
		return v
	}
	if display, ok := m["display"].(string); ok && display == "menu" {
		cp := make(map[string]any, len(m))
		for k, val := range m {
			if k == "display" {
				continue
			}
			cp[k] = val
		}
		return cp
	}
	return v
}

// EqualControl compares two control values treating an omitted display and
// display: "menu" as equal, while still comparing labels, option IDs, option
// labels and option parameters.
func EqualControl(a, b any) bool {
	return jsonEqual(NormalizeControlMap(a), NormalizeControlMap(b))
}

// OrderedJSON serializes the control with option keys in declared order.
func (c *Control) OrderedJSON() string {
	if c == nil {
		return "null"
	}
	buf := &orderedWriter{}
	buf.WriteString("{")
	buf.WriteString(`"display":"menu"`)
	if c.Description != "" {
		buf.WriteString(",")
		buf.writeKV("description", c.Description)
	}
	buf.WriteString(",")
	buf.writeKV("label", c.Label)
	buf.WriteString(`,"options":{`)
	for i, o := range c.Options {
		if i > 0 {
			buf.WriteString(",")
		}
		buf.writeKV(o.ID, map[string]any{"label": o.Label, "params": o.Params})
	}
	buf.WriteString("}}")
	return buf.String()
}

type orderedWriter struct {
	b []byte
}

func (w *orderedWriter) WriteString(s string) { w.b = append(w.b, s...) }

func (w *orderedWriter) writeKV(key string, value any) {
	w.b = append(w.b, encodeJSON(key)...)
	w.b = append(w.b, ':')
	w.b = append(w.b, encodeJSON(value)...)
}

// String returns the accumulated buffer.
func (w *orderedWriter) String() string { return string(w.b) }

// encodeJSON marshals a value without HTML escaping.
func encodeJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return b
}

// jsonEqual compares two decoded JSON values semantically.
func jsonEqual(a, b any) bool {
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

// NormalizeLevels returns effort levels in the provider's declared order,
// dropping "none"/"off"/empty and duplicates.
func NormalizeLevels(levels []string) []string {
	out := make([]string, 0, len(levels))
	seen := map[string]bool{}
	for _, l := range levels {
		if l == "none" || l == "off" || l == "" || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	return out
}

// LevelsDescending returns levels in canonical descending effort order.
func LevelsDescending(levels []string) []string {
	order := map[string]int{
		"max": 6, "xhigh": 5, "high": 4, "medium": 3, "low": 2, "minimal": 1,
	}
	out := NormalizeLevels(levels)
	sort.SliceStable(out, func(i, j int) bool {
		return order[out[i]] > order[out[j]]
	})
	return out
}

// LevelLabel returns the display label for an effort level.
func LevelLabel(level string) string {
	switch level {
	case "off":
		return "Off"
	case "minimal":
		return "Minimal"
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh":
		return "Extra high"
	case "max":
		return "Max"
	default:
		return level
	}
}

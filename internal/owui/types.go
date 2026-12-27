package owui

import (
	"encoding/json"
	"errors"
	"sort"
)

// LiveModel is one row from GET /api/models or GET /api/models?refresh=true.
// Provider fields are top-level on Open WebUI v0.14.2+; older releases nest
// the raw upstream object under "openai".
type LiveModel struct {
	ID             string
	Name           string
	OwnedBy        string
	Info           map[string]any
	ProviderFields map[string]any
	NestedOpenAI   bool
	URLIdx         int
	HasURLIdx      bool
	OwnerID        string
	Pipe           bool
	Router         bool
	Preset         bool
	Raw            map[string]any
}

// liveReservedKeys are Open WebUI envelope fields that are never provider data.
var liveReservedKeys = map[string]bool{
	"id": true, "object": true, "created": true, "name": true, "owned_by": true,
	"info": true, "urlIdx": true, "connection_type": true, "provider": true,
	"tags": true, "owner_id": true, "base_url": true, "pipe": true, "preset": true,
	"pipeline": true, "router": true, "loaded": true, "actions": true, "filters": true,
	"openai": true, "ollama": true, "tether": true, "provider_url": true, "service": true,
}

// DecodeLiveModels decodes raw live rows, keeping the raw provider data.
func DecodeLiveModels(items []json.RawMessage) ([]LiveModel, error) {
	out := make([]LiveModel, 0, len(items))
	for _, item := range items {
		dec := json.NewDecoder(bytesReader(item))
		dec.UseNumber()
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			return nil, &Error{Kind: KindDecode, Method: "GET", Path: "/api/models", Message: "decode live model: " + err.Error()}
		}
		if m == nil {
			continue
		}
		out = append(out, buildLiveModel(m))
	}
	return out, nil
}

func buildLiveModel(m map[string]any) LiveModel {
	lm := LiveModel{Raw: m}
	lm.ID = stringField(m, "id")
	lm.Name = stringField(m, "name")
	lm.OwnedBy = stringField(m, "owned_by")
	lm.OwnerID = stringField(m, "owner_id")
	if info, ok := m["info"].(map[string]any); ok {
		lm.Info = info
	}
	if v, ok := m["urlIdx"]; ok {
		if idx, ok := toInt(v); ok {
			lm.URLIdx = idx
			lm.HasURLIdx = true
		}
	}
	if _, ok := m["pipe"]; ok {
		lm.Pipe = true
	}
	if v, ok := m["router"].(bool); ok && v {
		lm.Router = true
	}
	if v, ok := m["preset"].(bool); ok && v {
		lm.Preset = true
	}
	fields := map[string]any{}
	for k, v := range m {
		if liveReservedKeys[k] {
			continue
		}
		fields[k] = v
	}
	if nested, ok := m["openai"].(map[string]any); ok {
		lm.NestedOpenAI = true
		// Keep top-level values authoritative; nested only fills absent keys.
		// Nested envelope keys (id, object, owned_by, ...) are metadata, not
		// provider fields, so they are excluded just like top-level ones.
		merged := map[string]any{}
		for k, v := range nested {
			if liveReservedKeys[k] {
				continue
			}
			merged[k] = v
		}
		for k, v := range fields {
			merged[k] = v
		}
		fields = merged
	}
	lm.ProviderFields = fields
	return lm
}

// IsPipe reports whether the row is a pipe or pipeline function model.
func (m LiveModel) IsPipe() bool {
	if m.Pipe {
		return true
	}
	if _, ok := m.Raw["pipeline"]; ok {
		return true
	}
	if _, ok := m.Raw["pipe"]; ok {
		return true
	}
	return false
}

// IsRouter reports whether the row is a router model.
func (m LiveModel) IsRouter() bool {
	return m.Router || m.OwnedBy == "router"
}

// IsPreset reports whether the row is a workspace preset.
func (m LiveModel) IsPreset() bool {
	if m.Preset {
		return true
	}
	return m.Info != nil && m.Info["base_model_id"] != nil
}

// IsPersonal reports whether the row belongs to a personal Tether connection.
func (m LiveModel) IsPersonal() bool {
	return m.OwnerID != "" || m.Raw["tether"] != nil
}

// ProviderValue returns a provider field, preferring top-level and falling back
// to the nested openai object (already merged, with top-level winning).
func (m LiveModel) ProviderValue(key string) (any, bool) {
	if m.ProviderFields == nil {
		return nil, false
	}
	v, ok := m.ProviderFields[key]
	return v, ok
}

// SavedModel is a full editable saved model record (ModelAccessResponse /
// ModelModel in Open WebUI).
type SavedModel struct {
	ID           string         `json:"id"`
	UserID       string         `json:"user_id,omitempty"`
	BaseModelID  *string        `json:"base_model_id"`
	Name         string         `json:"name"`
	Params       map[string]any `json:"params"`
	Meta         map[string]any `json:"meta"`
	AccessGrants []any          `json:"access_grants,omitempty"`
	IsActive     bool           `json:"is_active"`
	UpdatedAt    int64          `json:"updated_at"`
	CreatedAt    int64          `json:"created_at"`
	VersionID    *string        `json:"version_id,omitempty"`
	WriteAccess  *bool          `json:"write_access,omitempty"`
	HasParams    bool           `json:"-"`
}

// RawJSON is a pre-encoded JSON value emitted verbatim by encoding/json. It is
// used to preserve the ordered option keys of a model control.
type RawJSON []byte

// MarshalJSON returns the raw bytes.
func (r RawJSON) MarshalJSON() ([]byte, error) {
	if len(r) == 0 {
		return []byte("null"), nil
	}
	return r, nil
}

// ModelForm is the create/update request payload.
type ModelForm struct {
	ID            string         `json:"id"`
	BaseModelID   *string        `json:"base_model_id"`
	Name          string         `json:"name"`
	Meta          map[string]any `json:"meta"`
	Params        map[string]any `json:"params"`
	AccessGrants  []any          `json:"access_grants,omitempty"`
	IsActive      bool           `json:"is_active"`
	CommitMessage string         `json:"commit_message,omitempty"`
}

// ModelsConfig is the subset of GET /api/v1/configs/models used by the worker.
type ModelsConfig struct {
	DefaultModelParams map[string]any
}

// CanWrite reports whether the saved record was returned with write access.
func (m *SavedModel) CanWrite() bool {
	return m.WriteAccess != nil && *m.WriteAccess
}

// HasCompleteParams reports whether the record has a params object.
func (m *SavedModel) HasCompleteParams() bool {
	return m.Params != nil
}

// IsPreset reports whether the saved record is a preset (non-null base_model_id).
func (m *SavedModel) IsPreset() bool {
	return m.BaseModelID != nil
}

func decodeSaved(raw json.RawMessage) (*SavedModel, error) {
	dec := json.NewDecoder(bytesReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("null saved model")
	}
	out := &SavedModel{}
	out.ID = stringField(m, "id")
	out.UserID = stringField(m, "user_id")
	if v, ok := m["base_model_id"]; ok && v != nil {
		if s, ok := v.(string); ok {
			out.BaseModelID = &s
		}
	}
	out.Name = stringField(m, "name")
	if v, ok := m["params"].(map[string]any); ok {
		out.Params = v
		out.HasParams = true
	}
	if v, ok := m["meta"].(map[string]any); ok {
		out.Meta = v
	}
	if v, ok := m["access_grants"].([]any); ok {
		out.AccessGrants = v
	}
	if v, ok := m["is_active"].(bool); ok {
		out.IsActive = v
	}
	if v, ok := m["updated_at"]; ok {
		if n, ok := toInt64(v); ok {
			out.UpdatedAt = n
		}
	}
	if v, ok := m["created_at"]; ok {
		if n, ok := toInt64(v); ok {
			out.CreatedAt = n
		}
	}
	if v, ok := m["version_id"]; ok && v != nil {
		if s, ok := v.(string); ok {
			out.VersionID = &s
		}
	}
	if v, ok := m["write_access"]; ok {
		if b, ok := v.(bool); ok {
			out.WriteAccess = &b
		}
	}
	return out, nil
}

func stringField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func toInt(v any) (int, bool) {
	n, ok := toInt64(v)
	return int(n), ok
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		if err == nil {
			return i, true
		}
		f, err := n.Float64()
		if err == nil {
			return int64(f), true
		}
	case float64:
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}

// SortedKeys returns map keys in sorted order (helper for deterministic output).
func SortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

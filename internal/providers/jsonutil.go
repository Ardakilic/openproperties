package providers

import (
	"encoding/json"
)

// asInt converts a decoded JSON value to int.
func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		if f, err := n.Float64(); err == nil {
			return int(f), true
		}
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	}
	return 0, false
}

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func asBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asSlice(v any) ([]any, bool) {
	s, ok := v.([]any)
	return s, ok
}

// fieldLookup reads a field from provider data with top-level priority.
type fieldLookup struct {
	fields map[string]any
}

func newLookup(fields map[string]any) fieldLookup {
	return fieldLookup{fields: fields}
}

func (l fieldLookup) get(key string) (any, bool) {
	if l.fields == nil {
		return nil, false
	}
	v, ok := l.fields[key]
	return v, ok
}

func (l fieldLookup) getMap(key string) (map[string]any, bool) {
	v, ok := l.get(key)
	if !ok || v == nil {
		return nil, false
	}
	return asMap(v)
}

func (l fieldLookup) getInt(key string) (int, bool) {
	v, ok := l.get(key)
	if !ok || v == nil {
		return 0, false
	}
	return asInt(v)
}

func (l fieldLookup) getString(key string) (string, bool) {
	v, ok := l.get(key)
	if !ok || v == nil {
		return "", false
	}
	return asString(v)
}

func (l fieldLookup) getBool(key string) (bool, bool) {
	v, ok := l.get(key)
	if !ok || v == nil {
		return false, false
	}
	return asBool(v)
}

func (l fieldLookup) getStrings(key string) ([]string, bool) {
	v, ok := l.get(key)
	if !ok || v == nil {
		return nil, false
	}
	return stringSlice(v)
}

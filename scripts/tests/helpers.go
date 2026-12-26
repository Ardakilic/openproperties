package tests

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func dependsOn(v any, name string) bool {
	switch x := v.(type) {
	case string:
		return x == name
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok && s == name {
				return true
			}
		}
	}
	return false
}

func containsString(v any, want string) bool {
	if s, ok := v.(string); ok {
		return strings.Contains(s, want)
	}
	if list, ok := v.([]any); ok {
		for _, item := range list {
			if s, ok := item.(string); ok && strings.Contains(s, want) {
				return true
			}
		}
	}
	return false
}

func linePresent(content, line string) bool {
	for _, l := range strings.Split(content, "\n") {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}

func yamlMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := yaml.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

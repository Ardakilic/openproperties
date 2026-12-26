package providers

import (
	"strings"

	"github.com/Ardakilic/openproperties/internal/owui"
)

// ConnectionSpec is the provider-side view of a configured connection.
type ConnectionSpec struct {
	Key     string
	Prefix  string
	Adapter string
	Catalog string
	APIType string
}

// MatchedRow is a live row bound to a configured connection.
type MatchedRow struct {
	OWUIID     string
	UpstreamID string
	Spec       ConnectionSpec
	Row        owui.LiveModel
}

// Collision describes an Open WebUI ID claimed by more than one connection.
type Collision struct {
	OWUIID  string
	Sources []string
}

// MapResult is the result of binding live rows to configured connections.
type MapResult struct {
	Matched         []MatchedRow
	Skipped         int
	UnknownPrefixes []string
	Collisions      []Collision
	CollidingIDs    map[string]bool
}

// StripPrefix strips exactly "<prefix>." from an ID.
func StripPrefix(id, prefix string) (string, bool) {
	if prefix == "" {
		return "", false
	}
	p := prefix + "."
	if !strings.HasPrefix(id, p) {
		return "", false
	}
	rest := id[len(p):]
	if rest == "" {
		return "", false
	}
	return rest, true
}

// SplitDiscoveredPrefix returns the text before the first dot, if any.
func SplitDiscoveredPrefix(id string) (string, bool) {
	idx := strings.Index(id, ".")
	if idx <= 0 || idx == len(id)-1 {
		return "", false
	}
	return id[:idx], true
}

// MapLiveRows binds live rows to configured connections by exact prefix.
// Personal, pipe, router and preset rows are skipped without error.
func MapLiveRows(rows []owui.LiveModel, specs []ConnectionSpec) MapResult {
	res := MapResult{CollidingIDs: map[string]bool{}}
	byPrefix := map[string]ConnectionSpec{}
	for _, s := range specs {
		byPrefix[s.Prefix] = s
	}
	claims := map[string][]string{}
	unknown := map[string]bool{}
	matched := make([]MatchedRow, 0, len(rows))
	for _, row := range rows {
		if row.IsPersonal() || row.IsPipe() || row.IsRouter() || row.IsPreset() {
			res.Skipped++
			continue
		}
		// Find every connection whose prefix matches (exact "<prefix>." strip).
		var hits []MatchedRow
		for _, s := range specs {
			upstream, ok := StripPrefix(row.ID, s.Prefix)
			if !ok {
				continue
			}
			hits = append(hits, MatchedRow{OWUIID: row.ID, UpstreamID: upstream, Spec: s, Row: row})
		}
		if len(hits) == 0 {
			if prefix, ok := SplitDiscoveredPrefix(row.ID); ok && !byPrefixHas(byPrefix, prefix) {
				unknown[prefix] = true
			}
			res.Skipped++
			continue
		}
		if len(hits) > 1 {
			names := make([]string, 0, len(hits))
			for _, h := range hits {
				names = append(names, h.Spec.Key)
				claims[row.ID] = append(claims[row.ID], h.Spec.Key)
			}
			res.Collisions = append(res.Collisions, Collision{OWUIID: row.ID, Sources: names})
			res.CollidingIDs[row.ID] = true
			continue
		}
		claims[row.ID] = append(claims[row.ID], hits[0].Spec.Key)
		matched = append(matched, hits[0])
	}
	// Detect duplicate claims across rows (same Open WebUI ID twice).
	seen := map[string]string{}
	for _, m := range matched {
		if prev, dup := seen[m.OWUIID]; dup && !res.CollidingIDs[m.OWUIID] {
			res.Collisions = append(res.Collisions, Collision{OWUIID: m.OWUIID, Sources: []string{prev, m.Spec.Key}})
			res.CollidingIDs[m.OWUIID] = true
		}
		seen[m.OWUIID] = m.Spec.Key
	}
	for _, m := range matched {
		if res.CollidingIDs[m.OWUIID] {
			continue
		}
		res.Matched = append(res.Matched, m)
	}
	for p := range unknown {
		res.UnknownPrefixes = append(res.UnknownPrefixes, p)
	}
	sortStrings(res.UnknownPrefixes)
	return res
}

func byPrefixHas(m map[string]ConnectionSpec, prefix string) bool {
	_, ok := m[prefix]
	return ok
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

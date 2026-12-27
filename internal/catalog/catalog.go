// Package catalog implements the shared, cached models.dev api.json fallback.
package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Ardakilic/openproperties/internal/providers"
)

// DefaultURL is the models.dev catalog endpoint.
const DefaultURL = "https://models.dev/api.json"

// DefaultTTL is the catalog cache lifetime.
const DefaultTTL = 24 * time.Hour

// maxCatalogBytes bounds the accepted catalog response.
const maxCatalogBytes = 64 << 20

// Meta is stored in catalog.meta.json.
type Meta struct {
	FetchedAt    int64  `json:"fetched_at"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	Stale        bool   `json:"stale"`
}

// Provider holds one provider's models.
type Provider struct {
	Models map[string]providers.CatalogModel `json:"models"`
}

// Index is the parsed catalog keyed by provider key.
type Index map[string]Provider

// Options configure a Cache.
type Options struct {
	StateDir string
	TTL      time.Duration
	URL      string
	Client   *http.Client
	Now      func() time.Time
}

// Cache is a disk-backed, TTL-cached models.dev catalog.
type Cache struct {
	stateDir string
	ttl      time.Duration
	url      string
	client   *http.Client
	now      func() time.Time

	mu        sync.Mutex
	index     Index
	meta      Meta
	loaded    bool
	cycleDone bool
	cycleErr  error
}

const (
	catalogFile = "catalog.json"
	metaFile    = "catalog.meta.json"
)

// New creates a Cache, loading any cached catalog from disk.
func New(opts Options) (*Cache, error) {
	if opts.StateDir == "" {
		return nil, errors.New("catalog: state dir is required")
	}
	c := &Cache{
		stateDir: opts.StateDir,
		ttl:      opts.TTL,
		url:      opts.URL,
		client:   opts.Client,
		now:      opts.Now,
	}
	if c.ttl <= 0 {
		c.ttl = DefaultTTL
	}
	if c.url == "" {
		c.url = DefaultURL
	}
	if c.client == nil {
		c.client = &http.Client{Timeout: 60 * time.Second}
	}
	if c.now == nil {
		c.now = time.Now
	}
	if err := c.load(); err != nil {
		// Corrupt local cache is treated as absent; next Ensure downloads fresh.
		c.index = nil
		c.meta = Meta{}
		c.loaded = false
	}
	return c, nil
}

// CatalogPath returns the path of the cached catalog JSON.
func (c *Cache) CatalogPath() string { return filepath.Join(c.stateDir, catalogFile) }

// MetaPath returns the path of the catalog metadata file.
func (c *Cache) MetaPath() string { return filepath.Join(c.stateDir, metaFile) }

func (c *Cache) load() error {
	data, err := os.ReadFile(c.CatalogPath())
	if err != nil {
		return err
	}
	index, err := parseAndValidate(data)
	if err != nil {
		return err
	}
	meta := Meta{}
	if mb, err := os.ReadFile(c.MetaPath()); err == nil {
		if err := json.Unmarshal(mb, &meta); err != nil {
			return err
		}
	}
	c.index = index
	c.meta = meta
	c.loaded = true
	return nil
}

// BeginCycle resets the per-cycle fetch latch so Ensure performs at most one
// HTTP attempt in each cycle.
func (c *Cache) BeginCycle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cycleDone = false
	c.cycleErr = nil
}

// Ensure loads the catalog when needed. Within one cycle at most one HTTP
// request is made regardless of how many models need catalog data. When
// needed is false no network request is made.
func (c *Cache) Ensure(ctx context.Context, needed bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !needed {
		return nil
	}
	if c.cycleDone {
		return c.cycleErr
	}
	c.cycleDone = true
	now := c.now().Unix()
	if c.loaded && !c.meta.Stale && c.meta.FetchedAt > 0 && now-c.meta.FetchedAt < int64(c.ttl.Seconds()) {
		c.cycleErr = nil
		return nil
	}
	c.cycleErr = c.fetch(ctx, now)
	return c.cycleErr
}

func (c *Cache) fetch(ctx context.Context, now int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return fmt.Errorf("catalog: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if c.loaded {
		if c.meta.ETag != "" {
			req.Header.Set("If-None-Match", c.meta.ETag)
		}
		if c.meta.LastModified != "" {
			req.Header.Set("If-Modified-Since", c.meta.LastModified)
		}
	}
	resp, err := c.client.Do(req)
	if err != nil {
		c.markStale()
		return fmt.Errorf("catalog: fetch failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified {
		if !c.loaded {
			c.markStale()
			return errors.New("catalog: unexpected 304 without cached catalog")
		}
		c.meta.FetchedAt = now
		c.meta.Stale = false
		if err := c.saveMeta(); err != nil {
			return fmt.Errorf("catalog: write metadata: %w", err)
		}
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		c.markStale()
		return fmt.Errorf("catalog: unexpected HTTP status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if err != nil {
		c.markStale()
		return fmt.Errorf("catalog: read body: %w", err)
	}
	if len(data) > maxCatalogBytes {
		c.markStale()
		return errors.New("catalog: response too large")
	}
	index, err := parseAndValidate(data)
	if err != nil {
		c.markStale()
		return fmt.Errorf("catalog: invalid response: %w", err)
	}
	if err := atomicWrite(c.CatalogPath(), data); err != nil {
		c.markStale()
		return fmt.Errorf("catalog: write catalog: %w", err)
	}
	newMeta := Meta{
		FetchedAt:    now,
		ETag:         resp.Header.Get("ETag"),
		LastModified: resp.Header.Get("Last-Modified"),
		Stale:        false,
	}
	prevMeta := c.meta
	prevIndex := c.index
	prevLoaded := c.loaded
	c.index = index
	c.meta = newMeta
	c.loaded = true
	if err := c.saveMeta(); err != nil {
		c.index, c.meta, c.loaded = prevIndex, prevMeta, prevLoaded
		return fmt.Errorf("catalog: write metadata: %w", err)
	}
	return nil
}

func (c *Cache) markStale() {
	if !c.loaded {
		return
	}
	if c.meta.Stale {
		return
	}
	c.meta.Stale = true
	// Best-effort: persist the stale flag; failure to write metadata must not
	// discard the in-memory catalog.
	_ = c.saveMeta()
}

func (c *Cache) saveMeta() error {
	data, err := json.MarshalIndent(c.meta, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(c.MetaPath(), append(data, '\n'))
}

// parseAndValidate parses and validates a models.dev api.json document.
func parseAndValidate(data []byte) (Index, error) {
	if len(data) == 0 {
		return nil, errors.New("empty body")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("malformed json: %w", err)
	}
	if raw == nil {
		return nil, errors.New("not a JSON object")
	}
	if len(raw) == 0 {
		return nil, errors.New("empty provider map")
	}
	index := make(Index, len(raw))
	for key, val := range raw {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(val, &obj); err != nil {
			return nil, fmt.Errorf("provider %q is not an object", key)
		}
		if obj == nil {
			return nil, fmt.Errorf("provider %q is null", key)
		}
		modelsRaw, ok := obj["models"]
		if !ok {
			return nil, fmt.Errorf("provider %q has no models object", key)
		}
		var models map[string]json.RawMessage
		if err := json.Unmarshal(modelsRaw, &models); err != nil {
			return nil, fmt.Errorf("provider %q models is not an object", key)
		}
		if models == nil {
			return nil, fmt.Errorf("provider %q models is null", key)
		}
		p := Provider{Models: make(map[string]providers.CatalogModel, len(models))}
		for modelID, modelRaw := range models {
			// Reject JSON null explicitly: unmarshalling null into a struct is
			// a no-op that would silently store a zero-value model.
			if string(bytes.TrimSpace(modelRaw)) == "null" {
				return nil, fmt.Errorf("provider %q model %q is null", key, modelID)
			}
			var m providers.CatalogModel
			if err := json.Unmarshal(modelRaw, &m); err != nil {
				// A single malformed model entry invalidates the catalog: it
				// may be a truncated download.
				return nil, fmt.Errorf("provider %q model %q malformed: %w", key, modelID, err)
			}
			p.Models[modelID] = m
		}
		index[key] = p
	}
	return index, nil
}

// Lookup returns the exact provider/model entry. It never falls back to
// another provider key and never follows any URL in the catalog.
func (c *Cache) Lookup(provider, model string) (providers.CatalogModel, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.index == nil {
		return providers.CatalogModel{}, false
	}
	p, ok := c.index[provider]
	if !ok {
		return providers.CatalogModel{}, false
	}
	m, ok := p.Models[model]
	return m, ok
}

// HasProvider reports whether the provider key exists in the loaded catalog.
func (c *Cache) HasProvider(provider string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.index[provider]
	return ok
}

// ProviderKeys returns the loaded provider keys in sorted order.
func (c *Cache) ProviderKeys() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := make([]string, 0, len(c.index))
	for k := range c.index {
		keys = append(keys, k)
	}
	sortStrings(keys)
	return keys
}

// Meta returns a copy of the current cache metadata.
func (c *Cache) Meta() Meta {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.meta
}

// Stale reports whether the loaded catalog is flagged stale.
func (c *Cache) Stale() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.meta.Stale
}

// Loaded reports whether a validated catalog is available in memory.
func (c *Cache) Loaded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loaded
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// atomicWrite writes data to a temp file in the same directory, fsyncs it and
// atomically renames it over path, so readers never see a partial file.
func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

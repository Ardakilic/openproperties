// Package owui is the typed Open WebUI HTTP client used by the worker.
package owui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Default client tuning.
const (
	DefaultMaxAttempts = 4
	DefaultBaseDelay   = time.Second
	DefaultMaxDelay    = 8 * time.Second
	DefaultHTTPTimeout = 30 * time.Second
	maxErrorBody       = 200
	maxResponseBody    = 64 << 20
)

// Kind classifies client errors for callers.
type Kind string

// Error kinds.
const (
	KindNetwork    Kind = "network"
	KindUpstream   Kind = "upstream"
	KindPermission Kind = "permission"
	KindConflict   Kind = "conflict"
	KindNotFound   Kind = "not_found"
	KindClient     Kind = "client"
	KindDecode     Kind = "decode"
)

// Error is a classified, redacted Open WebUI client error.
type Error struct {
	Kind       Kind
	Status     int
	Method     string
	Path       string
	Message    string
	RetryAfter time.Duration
	Attempts   int
	// AfterAmbiguous is true when an earlier attempt of the same request failed
	// with a network or read error, so the server may already have committed the
	// request even though this final attempt was rejected.
	AfterAmbiguous bool
}

// Error implements error.
func (e *Error) Error() string {
	status := ""
	if e.Status != 0 {
		status = fmt.Sprintf(" HTTP %d", e.Status)
	}
	msg := e.Message
	if msg == "" {
		msg = "request failed"
	}
	return fmt.Sprintf("open webui %s %s%s: %s", e.Method, e.Path, status, msg)
}

// IsPermission reports whether err is an HTTP 401/403 permission error.
func IsPermission(err error) bool { return hasKind(err, KindPermission) }

// IsConflict reports whether err is an HTTP 409 conflict error.
func IsConflict(err error) bool { return hasKind(err, KindConflict) }

// IsNotFound reports whether err is an HTTP 404 error.
func IsNotFound(err error) bool { return hasKind(err, KindNotFound) }

// IsAfterAmbiguous reports whether err is a definitive response received only
// after an earlier attempt whose outcome was unknown (network/read error).
func IsAfterAmbiguous(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.AfterAmbiguous
}

// IsRetryable reports whether err is a transient upstream/network error.
func IsRetryable(err error) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind == KindNetwork || e.Kind == KindUpstream
	}
	return false
}

func hasKind(err error, kind Kind) bool {
	var e *Error
	return errors.As(err, &e) && e.Kind == kind
}

// Client is a typed Open WebUI API client.
type Client struct {
	baseURL     string
	apiKey      string
	httpClient  *http.Client
	now         func() time.Time
	sleep       func(ctx context.Context, d time.Duration) error
	jitter      func(d time.Duration) time.Duration
	maxAttempts int
	baseDelay   time.Duration
	maxDelay    time.Duration
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient overrides the underlying HTTP client.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.httpClient = h } }

// WithClock overrides the clock (used for Retry-After HTTP dates).
func WithClock(now func() time.Time) Option { return func(c *Client) { c.now = now } }

// WithSleep overrides the sleep function used between retries.
func WithSleep(sleep func(ctx context.Context, d time.Duration) error) Option {
	return func(c *Client) { c.sleep = sleep }
}

// WithJitter overrides the backoff jitter function.
func WithJitter(j func(d time.Duration) time.Duration) Option {
	return func(c *Client) { c.jitter = j }
}

// WithMaxAttempts overrides the maximum number of attempts per request.
func WithMaxAttempts(n int) Option { return func(c *Client) { c.maxAttempts = n } }

// WithBaseDelay overrides the initial exponential backoff delay.
func WithBaseDelay(d time.Duration) Option { return func(c *Client) { c.baseDelay = d } }

// WithMaxDelay overrides the maximum exponential backoff delay.
func WithMaxDelay(d time.Duration) Option { return func(c *Client) { c.maxDelay = d } }

// NormalizeBaseURL validates and normalizes an Open WebUI base URL.
func NormalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("open webui url is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid open webui url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid open webui url %q: must be http(s) with a host", raw)
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// New creates a Client for the given Open WebUI base URL and API key.
func New(baseURL, apiKey string, opts ...Option) (*Client, error) {
	normalized, err := NormalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	c := &Client{
		baseURL:     normalized,
		apiKey:      strings.TrimSpace(apiKey),
		httpClient:  &http.Client{Timeout: DefaultHTTPTimeout},
		now:         time.Now,
		sleep:       ContextSleep,
		jitter:      defaultJitter,
		maxAttempts: DefaultMaxAttempts,
		baseDelay:   DefaultBaseDelay,
		maxDelay:    DefaultMaxDelay,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

// ContextSleep waits for d or until ctx is canceled.
func ContextSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func defaultJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	// Add up to 25% random jitter.
	return d + time.Duration(rand.Int64N(int64(d)/4+1))
}

// backoff returns the exponential delay for the given attempt (1-based).
func (c *Client) backoff(attempt int) time.Duration {
	d := c.baseDelay
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= c.maxDelay {
			d = c.maxDelay
			break
		}
	}
	if d > c.maxDelay {
		d = c.maxDelay
	}
	if c.jitter != nil {
		return c.jitter(d)
	}
	return d
}

// ParseRetryAfter parses a Retry-After header value (seconds or HTTP-date).
func ParseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if secs, err := strconv.Atoi(value); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil {
		d := t.Sub(now)
		if d < 0 {
			return 0
		}
		return d
	}
	return 0
}

func (c *Client) sanitize(msg string) string {
	msg = strings.ReplaceAll(msg, c.apiKey, "[redacted]")
	msg = strings.Join(strings.Fields(msg), " ")
	r := []rune(msg)
	if len(r) > maxErrorBody {
		msg = string(r[:maxErrorBody]) + "..."
	}
	return msg
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) ([]byte, error) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode request %s %s: %w", method, path, err)
		}
	}
	maxAttempts := c.maxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
	}
	var lastErr error
	ambiguous := false
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(payload))
		if err != nil {
			return nil, &Error{Kind: KindClient, Method: method, Path: path, Message: "invalid request"}
		}
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, &Error{Kind: KindNetwork, Method: method, Path: path, Message: "request canceled", Attempts: attempt, AfterAmbiguous: ambiguous}
			}
			ambiguous = true
			lastErr = &Error{Kind: KindNetwork, Method: method, Path: path, Message: c.sanitize(err.Error()), Attempts: attempt, AfterAmbiguous: ambiguous}
			if attempt < maxAttempts {
				if serr := c.sleep(ctx, c.backoff(attempt)); serr != nil {
					return nil, lastErr
				}
			}
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
		_ = resp.Body.Close()
		if readErr != nil {
			ambiguous = true
			lastErr = &Error{Kind: KindNetwork, Method: method, Path: path, Message: "read response: " + c.sanitize(readErr.Error()), Attempts: attempt, AfterAmbiguous: ambiguous}
			if attempt < maxAttempts {
				if serr := c.sleep(ctx, c.backoff(attempt)); serr != nil {
					return nil, lastErr
				}
			}
			continue
		}
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			if out != nil && len(bytes.TrimSpace(data)) > 0 {
				dec := json.NewDecoder(bytes.NewReader(data))
				dec.UseNumber()
				if err := dec.Decode(out); err != nil {
					return data, &Error{Kind: KindDecode, Status: resp.StatusCode, Method: method, Path: path, Message: c.sanitize(err.Error()), Attempts: attempt, AfterAmbiguous: ambiguous}
				}
			}
			return data, nil
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			return data, &Error{Kind: KindPermission, Status: resp.StatusCode, Method: method, Path: path, Message: c.sanitize(string(data)), Attempts: attempt, AfterAmbiguous: ambiguous}
		case resp.StatusCode == http.StatusConflict:
			return data, &Error{Kind: KindConflict, Status: resp.StatusCode, Method: method, Path: path, Message: c.sanitize(string(data)), Attempts: attempt, AfterAmbiguous: ambiguous}
		case resp.StatusCode == http.StatusNotFound:
			return data, &Error{Kind: KindNotFound, Status: resp.StatusCode, Method: method, Path: path, Message: c.sanitize(string(data)), Attempts: attempt, AfterAmbiguous: ambiguous}
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			retryAfter := ParseRetryAfter(resp.Header.Get("Retry-After"), c.now())
			lastErr = &Error{Kind: KindUpstream, Status: resp.StatusCode, Method: method, Path: path, Message: c.sanitize(string(data)), RetryAfter: retryAfter, Attempts: attempt, AfterAmbiguous: ambiguous}
			if attempt < maxAttempts {
				wait := c.backoff(attempt)
				if retryAfter > wait {
					wait = retryAfter
				}
				if serr := c.sleep(ctx, wait); serr != nil {
					return nil, lastErr
				}
				// A retried attempt may have been processed even if it returned
				// an error; any later rejection cannot prove it was not.
				ambiguous = true
			}
			continue
		default:
			return data, &Error{Kind: KindClient, Status: resp.StatusCode, Method: method, Path: path, Message: c.sanitize(string(data)), Attempts: attempt, AfterAmbiguous: ambiguous}
		}
	}
	return nil, lastErr
}

// ListLive calls GET /api/models?refresh=true. An empty or whitespace-only body
// is a malformed discovery response, not an empty inventory.
func (c *Client) ListLive(ctx context.Context) ([]LiveModel, error) {
	return c.listModels(ctx, "/api/models?refresh=true")
}

// ListPublic calls GET /api/models without refreshing provider caches.
func (c *Client) ListPublic(ctx context.Context) ([]LiveModel, error) {
	return c.listModels(ctx, "/api/models")
}

func (c *Client) listModels(ctx context.Context, path string) ([]LiveModel, error) {
	var resp struct {
		Data []json.RawMessage `json:"data"`
	}
	data, err := c.do(ctx, http.MethodGet, path, nil, &resp)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, &Error{Kind: KindDecode, Status: http.StatusOK, Method: http.MethodGet, Path: path, Message: "empty response body"}
	}
	return DecodeLiveModels(resp.Data)
}

// ListSaved calls GET /api/v1/models/all.
func (c *Client) ListSaved(ctx context.Context) ([]SavedModel, error) {
	var raw []json.RawMessage
	if _, err := c.do(ctx, http.MethodGet, "/api/v1/models/all", nil, &raw); err != nil {
		return nil, err
	}
	out := make([]SavedModel, 0, len(raw))
	for _, item := range raw {
		m, err := decodeSaved(item)
		if err != nil {
			return nil, &Error{Kind: KindDecode, Method: http.MethodGet, Path: "/api/v1/models/all", Message: c.sanitize(err.Error())}
		}
		out = append(out, *m)
	}
	return out, nil
}

// GetSaved calls GET /api/v1/models/model?id=<id>.
func (c *Client) GetSaved(ctx context.Context, id string) (*SavedModel, error) {
	path := "/api/v1/models/model?id=" + url.QueryEscape(id)
	var raw json.RawMessage
	if _, err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, &Error{Kind: KindNotFound, Status: http.StatusNotFound, Method: http.MethodGet, Path: path, Message: "model not found"}
	}
	m, err := decodeSaved(raw)
	if err != nil {
		return nil, &Error{Kind: KindDecode, Method: http.MethodGet, Path: path, Message: c.sanitize(err.Error())}
	}
	return m, nil
}

// CreateModel calls POST /api/v1/models/create.
func (c *Client) CreateModel(ctx context.Context, form ModelForm) (*SavedModel, error) {
	var raw json.RawMessage
	if _, err := c.do(ctx, http.MethodPost, "/api/v1/models/create", form, &raw); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return &SavedModel{ID: form.ID, Name: form.Name, Params: form.Params, Meta: form.Meta, IsActive: form.IsActive}, nil
	}
	m, err := decodeSaved(raw)
	if err != nil {
		return nil, &Error{Kind: KindDecode, Method: http.MethodPost, Path: "/api/v1/models/create", Message: c.sanitize(err.Error())}
	}
	return m, nil
}

// UpdateModel calls POST /api/v1/models/model/update.
func (c *Client) UpdateModel(ctx context.Context, form ModelForm) (*SavedModel, error) {
	var raw json.RawMessage
	if _, err := c.do(ctx, http.MethodPost, "/api/v1/models/model/update", form, &raw); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return &SavedModel{ID: form.ID, Name: form.Name, Params: form.Params, Meta: form.Meta, IsActive: form.IsActive}, nil
	}
	m, err := decodeSaved(raw)
	if err != nil {
		return nil, &Error{Kind: KindDecode, Method: http.MethodPost, Path: "/api/v1/models/model/update", Message: c.sanitize(err.Error())}
	}
	return m, nil
}

// GetModelsConfig calls GET /api/v1/configs/models.
func (c *Client) GetModelsConfig(ctx context.Context) (*ModelsConfig, error) {
	var raw map[string]json.RawMessage
	if _, err := c.do(ctx, http.MethodGet, "/api/v1/configs/models", nil, &raw); err != nil {
		return nil, err
	}
	cfg := &ModelsConfig{}
	if data, ok := raw["DEFAULT_MODEL_PARAMS"]; ok && len(bytes.TrimSpace(data)) > 0 && string(bytes.TrimSpace(data)) != "null" {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&cfg.DefaultModelParams); err != nil {
			return nil, &Error{Kind: KindDecode, Method: http.MethodGet, Path: "/api/v1/configs/models", Message: c.sanitize(err.Error())}
		}
	}
	return cfg, nil
}

// ModelHistoryEntry is one entry from GET /api/v1/models/model/history.
type ModelHistoryEntry struct {
	ID            string  `json:"id"`
	ModelID       string  `json:"model_id"`
	ParentID      *string `json:"parent_id"`
	UserID        string  `json:"user_id"`
	CommitMessage *string `json:"commit_message"`
	CreatedAt     int64   `json:"created_at"`
}

// GetModelHistory calls GET /api/v1/models/model/history?id=<id>&page=<page>.
func (c *Client) GetModelHistory(ctx context.Context, id string, page int) ([]ModelHistoryEntry, error) {
	if page <= 0 {
		page = 1
	}
	path := "/api/v1/models/model/history?id=" + url.QueryEscape(id) + "&page=" + strconv.Itoa(page)
	var entries []ModelHistoryEntry
	if _, err := c.do(ctx, http.MethodGet, path, nil, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// ListConnectionModels calls GET /openai/models/{url_idx}.
func (c *Client) ListConnectionModels(ctx context.Context, urlIdx int) ([]map[string]any, error) {
	path := "/openai/models/" + strconv.Itoa(urlIdx)
	var resp struct {
		Data []map[string]any `json:"data"`
	}
	if _, err := c.do(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// Package store persists minimal per-model sync state in SQLite.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations
var migrationFS embed.FS

// Statuses stored in model_state.status.
const (
	StatusPending  = "pending"
	StatusSynced   = "synced"
	StatusPartial  = "partial"
	StatusSkipped  = "skipped"
	StatusConflict = "conflict"
	StatusStale    = "stale"
	StatusError    = "error"
)

// DBFile is the SQLite file name inside the state directory.
const DBFile = "sync.sqlite3"

// Row is one model_state row. JSON columns are raw JSON strings.
type Row struct {
	Instance       string
	ConnectionKey  string
	UpstreamID     string
	OWUIID         string
	ObservedJSON   string
	ManagedJSON    string
	PendingJSON    *string
	Status         string
	LastSeenAt     int64
	LastCheckedAt  int64
	LastVerifiedAt *int64
	LastError      *string
}

// ManagedEntry records ownership and provenance of one owned field.
type ManagedEntry struct {
	Original    OriginalValue `json:"original"`
	LastApplied any           `json:"last_applied"`
	Source      string        `json:"source,omitempty"`
	VerifiedAt  int64         `json:"verified_at"`
}

// OriginalValue distinguishes absent from explicit null.
type OriginalValue struct {
	Present bool `json:"present"`
	Value   any  `json:"value,omitempty"`
}

// PendingWrite records an in-flight write.
type PendingWrite struct {
	Op                string         `json:"op"`
	Intended          map[string]any `json:"intended"`
	Prior             map[string]any `json:"prior"`
	ObservedUpdatedAt int64          `json:"observed_updated_at,omitempty"`
	StartedAt         int64          `json:"started_at"`
}

// Store wraps the SQLite database.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens (or creates) the SQLite database in stateDir and applies migrations.
func Open(stateDir string) (*Store, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, errors.New("store: state dir is required")
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, fmt.Errorf("store: create state dir: %w", err)
	}
	path := filepath.Join(stateDir, DBFile)
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	s := &Store{db: db, path: path}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Path returns the database file path.
func (s *Store) Path() string { return s.path }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// migrations returns the sorted embedded migration files.
func migrations() ([]string, error) {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return names, nil
}

func (s *Store) migrate(ctx context.Context) error {
	names, err := migrations()
	if err != nil {
		return fmt.Errorf("store: migrations: %w", err)
	}
	var current int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("store: read user_version: %w", err)
	}
	for i := current; i < len(names); i++ {
		sqlBytes, err := migrationFS.ReadFile("migrations/" + names[i])
		if err != nil {
			return fmt.Errorf("store: read migration %s: %w", names[i], err)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: begin migration: %w", err)
		}
		if _, err := tx.ExecContext(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: apply migration %s: %w", names[i], err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: set user_version: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit migration %s: %w", names[i], err)
		}
	}
	return nil
}

// SchemaVersion returns PRAGMA user_version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v int
	err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v)
	return v, err
}

const selectCols = `instance, connection_key, upstream_id, owui_id, observed_json, managed_json, pending_json, status, last_seen_at, last_checked_at, last_verified_at, last_error`

type scanner interface {
	Scan(dest ...any) error
}

func scanRow(sc scanner) (*Row, error) {
	r := &Row{}
	var pending, lastVerified, lastError sql.NullString
	var lastVerifiedInt sql.NullInt64
	if err := sc.Scan(
		&r.Instance, &r.ConnectionKey, &r.UpstreamID, &r.OWUIID,
		&r.ObservedJSON, &r.ManagedJSON, &pending, &r.Status,
		&r.LastSeenAt, &r.LastCheckedAt, &lastVerifiedInt, &lastError,
	); err != nil {
		return nil, err
	}
	if pending.Valid {
		r.PendingJSON = &pending.String
	}
	if lastVerifiedInt.Valid {
		v := lastVerifiedInt.Int64
		r.LastVerifiedAt = &v
	}
	if lastError.Valid {
		r.LastError = &lastError.String
	}
	_ = lastVerified
	_ = lastError
	return r, nil
}

// GetByRoute returns the row for (instance, connection_key, upstream_id).
func (s *Store) GetByRoute(ctx context.Context, instance, connectionKey, upstreamID string) (*Row, error) {
	q := "SELECT " + selectCols + " FROM model_state WHERE instance = ? AND connection_key = ? AND upstream_id = ?"
	row, err := scanRow(s.db.QueryRowContext(ctx, q, instance, connectionKey, upstreamID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: get by route: %w", err)
	}
	return row, nil
}

// GetByOWUIID returns the row for (instance, owui_id).
func (s *Store) GetByOWUIID(ctx context.Context, instance, owuiID string) (*Row, error) {
	q := "SELECT " + selectCols + " FROM model_state WHERE instance = ? AND owui_id = ?"
	row, err := scanRow(s.db.QueryRowContext(ctx, q, instance, owuiID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: get by owui id: %w", err)
	}
	return row, nil
}

// UpsertObserved inserts or updates observed_json and status for a route
// without touching managed_json or pending_json.
func (s *Store) UpsertObserved(ctx context.Context, r *Row) error {
	if r.ObservedJSON == "" {
		r.ObservedJSON = "{}"
	}
	if r.ManagedJSON == "" {
		r.ManagedJSON = "{}"
	}
	if r.Status == "" {
		r.Status = StatusPending
	}
	q := `INSERT INTO model_state (
			instance, connection_key, upstream_id, owui_id, observed_json, managed_json,
			pending_json, status, last_seen_at, last_checked_at, last_verified_at, last_error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instance, connection_key, upstream_id) DO UPDATE SET
			owui_id = excluded.owui_id,
			observed_json = excluded.observed_json,
			status = excluded.status,
			last_seen_at = excluded.last_seen_at,
			last_checked_at = excluded.last_checked_at,
			last_verified_at = COALESCE(excluded.last_verified_at, model_state.last_verified_at),
			last_error = excluded.last_error`
	_, err := s.db.ExecContext(ctx, q,
		r.Instance, r.ConnectionKey, r.UpstreamID, r.OWUIID, r.ObservedJSON, r.ManagedJSON,
		nullableString(r.PendingJSON), r.Status, r.LastSeenAt, r.LastCheckedAt,
		nullableInt(r.LastVerifiedAt), nullableString(r.LastError),
	)
	if err != nil {
		return fmt.Errorf("store: upsert observed %s: %w", r.OWUIID, err)
	}
	return nil
}

// BeginPending transactionally stores pending_json for a route, creating the
// row if needed. Returns an error if the owui_id is already mapped to a
// different route (unique constraint).
func (s *Store) BeginPending(ctx context.Context, r *Row, pending PendingWrite) error {
	if pending.StartedAt == 0 {
		pending.StartedAt = time.Now().Unix()
	}
	data, err := json.Marshal(pending)
	if err != nil {
		return fmt.Errorf("store: encode pending: %w", err)
	}
	observed := r.ObservedJSON
	if observed == "" {
		observed = "{}"
	}
	managed := r.ManagedJSON
	if managed == "" {
		managed = "{}"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin pending: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Upsert by route updating pending_json and status.
	q := `INSERT INTO model_state (
			instance, connection_key, upstream_id, owui_id, observed_json, managed_json,
			pending_json, status, last_seen_at, last_checked_at, last_verified_at, last_error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instance, connection_key, upstream_id) DO UPDATE SET
			owui_id = excluded.owui_id,
			observed_json = excluded.observed_json,
			pending_json = excluded.pending_json,
			status = excluded.status,
			last_seen_at = excluded.last_seen_at,
			last_checked_at = excluded.last_checked_at,
			last_error = excluded.last_error`
	if _, err := tx.ExecContext(ctx, q,
		r.Instance, r.ConnectionKey, r.UpstreamID, r.OWUIID, observed, managed,
		string(data), StatusPending, r.LastSeenAt, r.LastCheckedAt,
		nullableInt(r.LastVerifiedAt), nullableString(r.LastError),
	); err != nil {
		return fmt.Errorf("store: begin pending %s: %w", r.OWUIID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit pending: %w", err)
	}
	return nil
}

// FinalizeManaged transactionally updates managed_json, clears pending_json
// and sets status and last_verified_at.
func (s *Store) FinalizeManaged(ctx context.Context, instance, connectionKey, upstreamID string, managed map[string]ManagedEntry, status string, verifiedAt int64, lastError *string) error {
	data, err := json.Marshal(managed)
	if err != nil {
		return fmt.Errorf("store: encode managed: %w", err)
	}
	if len(managed) == 0 {
		data = []byte("{}")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin finalize: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`UPDATE model_state SET managed_json = ?, pending_json = NULL, status = ?, last_verified_at = ?, last_error = ?, last_checked_at = ?
		 WHERE instance = ? AND connection_key = ? AND upstream_id = ?`,
		string(data), status, verifiedAt, nullableString(lastError), verifiedAt, instance, connectionKey, upstreamID)
	if err != nil {
		return fmt.Errorf("store: finalize: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("store: finalize: no row for %s/%s", connectionKey, upstreamID)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit finalize: %w", err)
	}
	return nil
}

// UpdateManaged updates managed_json and status without touching pending_json
// or last_verified_at (used to refresh provenance when the source changes but
// the effective value does not).
func (s *Store) UpdateManaged(ctx context.Context, instance, connectionKey, upstreamID string, managed map[string]ManagedEntry, status string, checkedAt int64) error {
	data, err := json.Marshal(managed)
	if err != nil {
		return fmt.Errorf("store: encode managed: %w", err)
	}
	if len(managed) == 0 {
		data = []byte("{}")
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE model_state SET managed_json = ?, status = ?, last_checked_at = ? WHERE instance = ? AND connection_key = ? AND upstream_id = ?`,
		string(data), status, checkedAt, instance, connectionKey, upstreamID); err != nil {
		return fmt.Errorf("store: update managed: %w", err)
	}
	return nil
}

// SetStatus updates status and optional last_error for a route.
func (s *Store) SetStatus(ctx context.Context, instance, connectionKey, upstreamID, status string, lastError *string, checkedAt int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE model_state SET status = ?, last_error = ?, last_checked_at = ? WHERE instance = ? AND connection_key = ? AND upstream_id = ?`,
		status, nullableString(lastError), checkedAt, instance, connectionKey, upstreamID)
	if err != nil {
		return fmt.Errorf("store: set status: %w", err)
	}
	return nil
}

// ClearPending clears pending_json for a route and sets status.
func (s *Store) ClearPending(ctx context.Context, instance, connectionKey, upstreamID, status string, lastError *string, checkedAt int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE model_state SET pending_json = NULL, status = ?, last_error = ?, last_checked_at = ? WHERE instance = ? AND connection_key = ? AND upstream_id = ?`,
		status, nullableString(lastError), checkedAt, instance, connectionKey, upstreamID)
	if err != nil {
		return fmt.Errorf("store: clear pending: %w", err)
	}
	return nil
}

// ListPending returns all rows with a non-null pending_json.
func (s *Store) ListPending(ctx context.Context) ([]*Row, error) {
	q := "SELECT " + selectCols + " FROM model_state WHERE pending_json IS NOT NULL ORDER BY instance, connection_key, upstream_id"
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("store: list pending: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan pending: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListAll returns every row ordered by route.
func (s *Store) ListAll(ctx context.Context) ([]*Row, error) {
	q := "SELECT " + selectCols + " FROM model_state ORDER BY instance, connection_key, upstream_id"
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("store: list all: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ParseManaged decodes managed_json.
func ParseManaged(raw string) (map[string]ManagedEntry, error) {
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "{}" {
		return map[string]ManagedEntry{}, nil
	}
	out := map[string]ManagedEntry{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("store: decode managed_json: %w", err)
	}
	return out, nil
}

// ParsePending decodes pending_json.
func ParsePending(raw *string) (*PendingWrite, error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return nil, nil
	}
	var p PendingWrite
	if err := json.Unmarshal([]byte(*raw), &p); err != nil {
		return nil, fmt.Errorf("store: decode pending_json: %w", err)
	}
	return &p, nil
}

func nullableString(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func nullableInt(i *int64) any {
	if i == nil {
		return nil
	}
	return *i
}

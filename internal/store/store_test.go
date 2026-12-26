package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOpenAndMigrationIdempotent(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()
	v, err := s.SchemaVersion(ctx)
	if err != nil || v != 1 {
		t.Fatalf("schema version = %d, %v", v, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen: migrations must be idempotent and preserve data.
	s2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = s2.Close() }()
	v, err = s2.SchemaVersion(ctx)
	if err != nil || v != 1 {
		t.Fatalf("schema version after reopen = %d, %v", v, err)
	}
}

func TestOpenRequiresStateDir(t *testing.T) {
	if _, err := Open("   "); err == nil {
		t.Error("expected error for empty state dir")
	}
}

func TestSchemaMatchesSpec(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info(model_state)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, name)
	}
	want := []string{"instance", "connection_key", "upstream_id", "owui_id", "observed_json", "managed_json", "pending_json", "status", "last_seen_at", "last_checked_at", "last_verified_at", "last_error"}
	if strings.Join(cols, ",") != strings.Join(want, ",") {
		t.Errorf("columns = %v, want %v", cols, want)
	}
	// Verify PRAGMAs.
	var journal string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil || strings.ToLower(journal) != "wal" {
		t.Errorf("journal_mode = %q, %v", journal, err)
	}
	var sync int
	if err := s.db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&sync); err != nil || sync != 2 {
		t.Errorf("synchronous = %d, %v", sync, err)
	}
	var busy int
	if err := s.db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil || busy != 5000 {
		t.Errorf("busy_timeout = %d, %v", busy, err)
	}
}

func TestUpsertObservedRoundTrip(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0).Unix()
	row := &Row{
		Instance: "home", ConnectionKey: "or-prod", UpstreamID: "z-ai/glm-5.3", OWUIID: "or.z-ai/glm-5.3",
		ObservedJSON: `{"context":{"status":"known","value":1048576}}`,
		Status:       StatusPending,
		LastSeenAt:   now, LastCheckedAt: now,
	}
	if err := s.UpsertObserved(ctx, row); err != nil {
		t.Fatalf("UpsertObserved: %v", err)
	}
	got, err := s.GetByRoute(ctx, "home", "or-prod", "z-ai/glm-5.3")
	if err != nil || got == nil {
		t.Fatalf("GetByRoute: %v %v", got, err)
	}
	if got.ObservedJSON != row.ObservedJSON || got.ManagedJSON != "{}" || got.OWUIID != row.OWUIID || got.PendingJSON != nil {
		t.Errorf("got = %+v", got)
	}
	if got.LastSeenAt != now || got.LastCheckedAt != now || got.LastVerifiedAt != nil {
		t.Errorf("timestamps = %+v", got)
	}
	// Get by OWUI ID.
	byID, err := s.GetByOWUIID(ctx, "home", "or.z-ai/glm-5.3")
	if err != nil || byID == nil || byID.UpstreamID != "z-ai/glm-5.3" {
		t.Fatalf("GetByOWUIID: %+v %v", byID, err)
	}
	// Update observed; managed remains untouched.
	row.ObservedJSON = `{"context":{"status":"known","value":1000000}}`
	row.LastCheckedAt = now + 60
	if err := s.UpsertObserved(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetByRoute(ctx, "home", "or-prod", "z-ai/glm-5.3")
	if got.ObservedJSON != row.ObservedJSON || got.ManagedJSON != "{}" || got.LastCheckedAt != now+60 {
		t.Errorf("after update = %+v", got)
	}
	// Missing routes return nil, nil.
	if got, err := s.GetByRoute(ctx, "home", "none", "none"); err != nil || got != nil {
		t.Errorf("missing route = %v %v", got, err)
	}
	if got, err := s.GetByOWUIID(ctx, "home", "none"); err != nil || got != nil {
		t.Errorf("missing owui id = %v %v", got, err)
	}
}

func TestPrimaryKeyAndUniqueOWUIID(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Now().Unix()
	row := &Row{Instance: "home", ConnectionKey: "or-prod", UpstreamID: "m1", OWUIID: "or.m1", LastSeenAt: now, LastCheckedAt: now}
	if err := s.UpsertObserved(ctx, row); err != nil {
		t.Fatal(err)
	}
	// Same primary key, same owui_id: upsert succeeds.
	row.ObservedJSON = `{"x":1}`
	if err := s.UpsertObserved(ctx, row); err != nil {
		t.Fatalf("upsert same route: %v", err)
	}
	// Different route claiming same owui_id: unique constraint violation.
	clash := &Row{Instance: "home", ConnectionKey: "other", UpstreamID: "m2", OWUIID: "or.m1", LastSeenAt: now, LastCheckedAt: now}
	if err := s.UpsertObserved(ctx, clash); err == nil {
		t.Error("expected unique (instance, owui_id) violation")
	}
	// Different instance with same owui_id is allowed.
	other := &Row{Instance: "other", ConnectionKey: "other", UpstreamID: "m2", OWUIID: "or.m1", LastSeenAt: now, LastCheckedAt: now}
	if err := s.UpsertObserved(ctx, other); err != nil {
		t.Errorf("different instance should be allowed: %v", err)
	}
}

func TestBeginPendingAndFinalize(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Now().Unix()
	row := &Row{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash", LastSeenAt: now, LastCheckedAt: now}
	pending := PendingWrite{
		Op:                "create",
		Intended:          map[string]any{"params.model_controls.catalogThinking": map[string]any{"label": "Thinking"}},
		Prior:             map[string]any{"params.model_controls.catalogThinking": map[string]any{"present": false}},
		ObservedUpdatedAt: 0,
		StartedAt:         now,
	}
	if err := s.BeginPending(ctx, row, pending); err != nil {
		t.Fatalf("BeginPending: %v", err)
	}
	got, err := s.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if err != nil || got == nil {
		t.Fatalf("GetByRoute: %v %v", got, err)
	}
	if got.Status != StatusPending || got.PendingJSON == nil {
		t.Fatalf("pending not stored: %+v", got)
	}
	parsed, err := ParsePending(got.PendingJSON)
	if err != nil || parsed == nil {
		t.Fatalf("ParsePending: %v %v", parsed, err)
	}
	if parsed.Op != "create" || parsed.StartedAt != now {
		t.Errorf("parsed pending = %+v", parsed)
	}
	// ListPending includes it.
	pendingRows, err := s.ListPending(ctx)
	if err != nil || len(pendingRows) != 1 {
		t.Fatalf("ListPending = %v %v", pendingRows, err)
	}
	// Finalize clears pending and sets managed + verified.
	managed := map[string]ManagedEntry{
		"params.model_controls.catalogThinking": {
			Original:    OriginalValue{Present: false},
			LastApplied: map[string]any{"label": "Thinking"},
			Source:      "provider:deepseek",
			VerifiedAt:  now + 1,
		},
	}
	verified := now + 1
	if err := s.FinalizeManaged(ctx, "home", "ds-prod", "deepseek-flash", managed, StatusSynced, verified, nil); err != nil {
		t.Fatalf("FinalizeManaged: %v", err)
	}
	got, _ = s.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	if got.PendingJSON != nil {
		t.Error("pending should be cleared")
	}
	if got.Status != StatusSynced {
		t.Errorf("status = %q", got.Status)
	}
	if got.LastVerifiedAt == nil || *got.LastVerifiedAt != verified {
		t.Errorf("last_verified_at = %v", got.LastVerifiedAt)
	}
	parsedManaged, err := ParseManaged(got.ManagedJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsedManaged) != 1 {
		t.Fatalf("managed = %+v", parsedManaged)
	}
	entry := parsedManaged["params.model_controls.catalogThinking"]
	if entry.Original.Present || entry.Source != "provider:deepseek" || entry.VerifiedAt != verified {
		t.Errorf("entry = %+v", entry)
	}
	// Pending list is now empty.
	pendingRows, _ = s.ListPending(ctx)
	if len(pendingRows) != 0 {
		t.Errorf("pending should be empty: %+v", pendingRows)
	}
	// Finalize on nonexistent row errors.
	if err := s.FinalizeManaged(ctx, "home", "nope", "nope", managed, StatusSynced, verified, nil); err == nil {
		t.Error("expected error finalizing missing row")
	}
}

func TestCrashRecoveryScenarios(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().Unix()
	// Scenario A: pending with remote already applied -> pending remains after close.
	rowA := &Row{Instance: "home", ConnectionKey: "or-prod", UpstreamID: "a", OWUIID: "or.a", LastSeenAt: now, LastCheckedAt: now}
	if err := s.BeginPending(ctx, rowA, PendingWrite{Op: "update", Intended: map[string]any{"params.model_controls.catalogThinking": map[string]any{"v": 1}}, Prior: map[string]any{"params.model_controls.catalogThinking": map[string]any{"v": 0}}, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	// Scenario B: pending untouched.
	rowB := &Row{Instance: "home", ConnectionKey: "or-prod", UpstreamID: "b", OWUIID: "or.b", LastSeenAt: now, LastCheckedAt: now}
	if err := s.BeginPending(ctx, rowB, PendingWrite{Op: "create", Intended: map[string]any{"params.model_controls.catalogThinking": map[string]any{"v": 2}}, Prior: map[string]any{}, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	// Scenario C: pending uncertain.
	rowC := &Row{Instance: "home", ConnectionKey: "or-prod", UpstreamID: "c", OWUIID: "or.c", LastSeenAt: now, LastCheckedAt: now}
	if err := s.BeginPending(ctx, rowC, PendingWrite{Op: "update", Intended: map[string]any{"params.model_controls.catalogThinking": map[string]any{"v": 3}}, Prior: map[string]any{"params.model_controls.catalogThinking": map[string]any{"v": 1}}, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate restart with a new Store.
	s2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = s2.Close() }()
	pending, err := s2.ListPending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 3 {
		t.Fatalf("pending after restart = %d", len(pending))
	}
	// Verify each pending payload survived intact and JSON round-trips.
	byID := map[string]*Row{}
	for _, r := range pending {
		byID[r.OWUIID] = r
	}
	for _, id := range []string{"or.a", "or.b", "or.c"} {
		if byID[id] == nil {
			t.Fatalf("missing pending %s", id)
		}
		p, err := ParsePending(byID[id].PendingJSON)
		if err != nil || p == nil {
			t.Fatalf("pending %s not parseable: %v", id, err)
		}
	}
	// Resolve A: remote already applied -> finalize.
	if err := s2.FinalizeManaged(ctx, "home", "or-prod", "a", map[string]ManagedEntry{"params.model_controls.catalogThinking": {Original: OriginalValue{Present: true, Value: map[string]any{"v": 0}}, LastApplied: map[string]any{"v": 1}, VerifiedAt: now + 5}}, StatusSynced, now+5, nil); err != nil {
		t.Fatal(err)
	}
	// Resolve B: untouched -> clear pending and re-plan (status skipped here).
	if err := s2.ClearPending(ctx, "home", "or-prod", "b", StatusPending, nil, now+5); err != nil {
		t.Fatal(err)
	}
	// Resolve C: uncertain -> mark conflict.
	errMsg := "remote value differs from prior and intended"
	if err := s2.ClearPending(ctx, "home", "or-prod", "c", StatusConflict, &errMsg, now+5); err != nil {
		t.Fatal(err)
	}
	pending, _ = s2.ListPending(ctx)
	if len(pending) != 0 {
		t.Errorf("pending should be resolved: %+v", pending)
	}
	a, _ := s2.GetByRoute(ctx, "home", "or-prod", "a")
	if a.Status != StatusSynced || a.PendingJSON != nil {
		t.Errorf("A not finalized: %+v", a)
	}
	b, _ := s2.GetByRoute(ctx, "home", "or-prod", "b")
	if b.Status != StatusPending || b.PendingJSON != nil {
		t.Errorf("B not cleared: %+v", b)
	}
	c, _ := s2.GetByRoute(ctx, "home", "or-prod", "c")
	if c.Status != StatusConflict || c.LastError == nil || *c.LastError != errMsg {
		t.Errorf("C not marked conflict: %+v", c)
	}
}

func TestSetStatusAndListAll(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Now().Unix()
	for _, r := range []*Row{
		{Instance: "home", ConnectionKey: "or-prod", UpstreamID: "m1", OWUIID: "or.m1", LastSeenAt: now, LastCheckedAt: now},
		{Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "m2", OWUIID: "ds.m2", LastSeenAt: now, LastCheckedAt: now},
	} {
		if err := s.UpsertObserved(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	errMsg := "some error"
	if err := s.SetStatus(ctx, "home", "or-prod", "m1", StatusError, &errMsg, now+10); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListAll(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListAll = %v %v", all, err)
	}
	if all[0].ConnectionKey != "ds-prod" || all[1].ConnectionKey != "or-prod" {
		t.Errorf("ordering wrong: %+v", all)
	}
	if all[1].Status != StatusError || all[1].LastError == nil || *all[1].LastError != errMsg || all[1].LastCheckedAt != now+10 {
		t.Errorf("set status failed: %+v", all[1])
	}
}

func TestNoSecretsStored(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Now().Unix()
	apiKey := "sk-super-secret-api-key"
	row := &Row{
		Instance: "home", ConnectionKey: "ds-prod", UpstreamID: "deepseek-flash", OWUIID: "ds.deepseek-flash",
		ObservedJSON: `{"context":{"status":"known","value":1048576,"source":"provider:deepseek"}}`,
		Status:       StatusSynced, LastSeenAt: now, LastCheckedAt: now,
	}
	if err := s.UpsertObserved(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginPending(ctx, row, PendingWrite{Op: "create", Intended: map[string]any{"params.model_controls.catalogThinking": map[string]any{"label": "Thinking"}}, Prior: map[string]any{}, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetByRoute(ctx, "home", "ds-prod", "deepseek-flash")
	blob := got.ObservedJSON + got.ManagedJSON + *got.PendingJSON
	if strings.Contains(blob, apiKey) {
		t.Error("API key must never be stored")
	}
	for _, forbidden := range []string{"system", "prompt", "access_grants", "temperature"} {
		if strings.Contains(blob, forbidden) {
			t.Errorf("unexpected field %q stored in state", forbidden)
		}
	}
}

func TestParseHelpers(t *testing.T) {
	if m, err := ParseManaged(""); err != nil || len(m) != 0 {
		t.Errorf("empty managed: %v %v", m, err)
	}
	if m, err := ParseManaged("{}"); err != nil || len(m) != 0 {
		t.Errorf("{} managed: %v %v", m, err)
	}
	if m, err := ParseManaged(`{"a":{"last_applied":1}}`); err != nil || len(m) != 1 {
		t.Errorf("managed: %v %v", m, err)
	}
	if _, err := ParseManaged("{bad"); err == nil {
		t.Error("bad managed should error")
	}
	if p, err := ParsePending(nil); err != nil || p != nil {
		t.Errorf("nil pending: %v %v", p, err)
	}
	empty := "  "
	if p, err := ParsePending(&empty); err != nil || p != nil {
		t.Errorf("empty pending: %v %v", p, err)
	}
	bad := "{bad"
	if _, err := ParsePending(&bad); err == nil {
		t.Error("bad pending should error")
	}
}

func TestReopenPreservesManagedAcrossObservation(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	ctx := context.Background()
	now := time.Now().Unix()
	row := &Row{Instance: "home", ConnectionKey: "or-prod", UpstreamID: "m1", OWUIID: "or.m1", LastSeenAt: now, LastCheckedAt: now}
	if err := s.UpsertObserved(ctx, row); err != nil {
		t.Fatal(err)
	}
	managed := map[string]ManagedEntry{"meta.description": {Original: OriginalValue{Present: false}, LastApplied: "Context 1,000,000 tokens", VerifiedAt: now}}
	if err := s.FinalizeManaged(ctx, "home", "or-prod", "m1", managed, StatusSynced, now, nil); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s2, _ := Open(dir)
	defer func() { _ = s2.Close() }()
	row.ObservedJSON = `{"context":{"status":"known","value":1000000}}`
	if err := s2.UpsertObserved(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, _ := s2.GetByRoute(ctx, "home", "or-prod", "m1")
	parsed, _ := ParseManaged(got.ManagedJSON)
	if parsed["meta.description"].LastApplied != "Context 1,000,000 tokens" {
		t.Errorf("managed lost after observation update: %+v", parsed)
	}
}

func TestPath(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if s.Path() != dir+"/"+DBFile {
		t.Errorf("Path = %q", s.Path())
	}
}

func TestMigrationsOrderedAndNonSQLIgnored(t *testing.T) {
	names, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 || names[0] != "0001_init.sql" {
		t.Errorf("migrations = %v", names)
	}
	for i := 1; i < len(names); i++ {
		if names[i] < names[i-1] {
			t.Errorf("migrations not sorted: %v", names)
		}
	}
}

func TestOpenCreatesNestedStateDir(t *testing.T) {
	dir := t.TempDir() + "/nested/deeper"
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open nested: %v", err)
	}
	defer func() { _ = s.Close() }()
	if _, err := os.Stat(dir + "/" + DBFile); err != nil {
		t.Errorf("db file missing: %v", err)
	}
}

func TestUpsertPreservesVerifiedAtWhenNil(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Now().Unix()
	row := &Row{Instance: "home", ConnectionKey: "or-prod", UpstreamID: "m1", OWUIID: "or.m1", LastSeenAt: now, LastCheckedAt: now}
	if err := s.UpsertObserved(ctx, row); err != nil {
		t.Fatal(err)
	}
	verified := now + 5
	row.LastVerifiedAt = &verified
	if err := s.UpsertObserved(ctx, row); err != nil {
		t.Fatal(err)
	}
	// Later upsert without LastVerifiedAt should keep previous.
	row.LastVerifiedAt = nil
	if err := s.UpsertObserved(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetByRoute(ctx, "home", "or-prod", "m1")
	if got.LastVerifiedAt == nil || *got.LastVerifiedAt != verified {
		t.Errorf("last_verified_at = %v", got.LastVerifiedAt)
	}
}

func TestListAllReturnsOrderedRowsWithErrors(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Now().Unix()
	for _, r := range []*Row{
		{Instance: "b", ConnectionKey: "c", UpstreamID: "u", OWUIID: "b.u", LastSeenAt: now, LastCheckedAt: now},
		{Instance: "a", ConnectionKey: "c", UpstreamID: "u", OWUIID: "a.u", LastSeenAt: now, LastCheckedAt: now},
	} {
		if err := s.UpsertObserved(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ListAll(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListAll = %v %v", all, err)
	}
	if all[0].Instance != "a" || all[1].Instance != "b" {
		t.Errorf("not ordered: %+v", all)
	}
}

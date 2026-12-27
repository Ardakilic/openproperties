package reconcile

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Ardakilic/openproperties/internal/catalog"
	"github.com/Ardakilic/openproperties/internal/owui"
	"github.com/Ardakilic/openproperties/internal/providers"
	"github.com/Ardakilic/openproperties/internal/store"
)

// APIClient is the subset of the Open WebUI client used by the engine.
type APIClient interface {
	ListLive(ctx context.Context) ([]owui.LiveModel, error)
	ListPublic(ctx context.Context) ([]owui.LiveModel, error)
	ListSaved(ctx context.Context) ([]owui.SavedModel, error)
	GetSaved(ctx context.Context, id string) (*owui.SavedModel, error)
	CreateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error)
	UpdateModel(ctx context.Context, form owui.ModelForm) (*owui.SavedModel, error)
	GetModelsConfig(ctx context.Context) (*owui.ModelsConfig, error)
	ListConnectionModels(ctx context.Context, urlIdx int) ([]map[string]any, error)
	GetModelHistory(ctx context.Context, id string, page int) ([]owui.ModelHistoryEntry, error)
}

// Catalog is the subset of the catalog cache used by the engine.
type Catalog interface {
	Lookup(provider, model string) (providers.CatalogModel, bool)
	Ensure(ctx context.Context, needed bool) error
	BeginCycle()
	Stale() bool
	Loaded() bool
	Meta() catalog.Meta
}

// EngineOptions configures an Engine.
type EngineOptions struct {
	Instance             string
	Mode                 string
	Connections          map[string]ConnectionConfig
	ExtraListConnections []string
	ApplyAllowlist       []string
	ApplyAllMappedModels bool
	MaxWritesPerRun      int
	NewModelAccessGrants []map[string]any
	Features             Features
	Now                  func() time.Time
	Logger               *slog.Logger
	MinStalePolls        int
}

// CommitMessage is sent with every Open WebUI create/update so the worker's
// own writes can be distinguished in Open WebUI's model history.
const CommitMessage = "model-sync: reconcile owned fields"

// ConnectionConfig mirrors config.Connection.
type ConnectionConfig struct {
	Prefix  string
	Catalog string
	Adapter string
	APIType string
}

// Engine performs one sync cycle.
type Engine struct {
	Client  APIClient
	Catalog Catalog
	Store   *store.Store
	Opts    EngineOptions

	globalDefaults map[string]any
}

// RunResult is the outcome of one cycle.
type RunResult struct {
	Summary        Summary
	ExitError      bool
	ExitReason     string
	ExitPermission bool
	Decisions      []Decision
}

func (e *Engine) now() time.Time {
	if e.Opts.Now != nil {
		return e.Opts.Now()
	}
	return time.Now()
}

func (e *Engine) logger() *slog.Logger {
	if e.Opts.Logger != nil {
		return e.Opts.Logger
	}
	return slog.New(slog.DiscardHandler)
}

func (e *Engine) isApply() bool { return e.Opts.Mode == "apply" }

// Run executes one full sync cycle.
func (e *Engine) Run(ctx context.Context) RunResult {
	log := e.logger()
	res := RunResult{}
	now := e.now().Unix()

	if e.Catalog != nil {
		e.Catalog.BeginCycle()
	}

	// Startup pending recovery (also runs every cycle, idempotently).
	// Dry-run never finalizes pending writes or records ownership.
	if e.isApply() && e.Store != nil {
		if err := e.recoverPending(ctx, now); err != nil {
			log.Error("pending recovery failed", "error", err)
		}
	}

	// 1. Fetch live list (refresh=true) and saved inventory.
	live, err := e.Client.ListLive(ctx)
	if err != nil {
		log.Error("discovery failed", "error", err)
		e.markOwnedStaleOnFailure(ctx, "discovery failed", now)
		res.ExitError = true
		res.ExitPermission = owui.IsPermission(err)
		res.ExitReason = "discovery failed: " + err.Error()
		return res
	}
	saved, err := e.Client.ListSaved(ctx)
	if err != nil {
		log.Error("saved inventory failed", "error", err)
		e.markOwnedStaleOnFailure(ctx, "saved inventory failed", now)
		res.ExitError = true
		res.ExitPermission = owui.IsPermission(err)
		res.ExitReason = "saved inventory failed: " + err.Error()
		return res
	}
	res.Summary.Discovered = len(live)

	// 2. Optional global default params.
	globalDefaults, globalErr := e.loadGlobalDefaults(ctx)
	if globalErr != nil {
		log.Warn("global defaults unavailable; continuing with provider-only planning", "error", globalErr)
	}
	e.globalDefaults = globalDefaults

	savedByID := make(map[string]*owui.SavedModel, len(saved))
	for i := range saved {
		m := saved[i]
		savedByID[m.ID] = &m
	}

	// 3. Optional extra bulk lookup for configured connections that
	// demonstrably benefit from GET /openai/models/{url_idx}. The urlIdx is
	// resolved fresh from this run's live list.
	live = e.enrichExtraListConnections(ctx, live)

	// 4. Map live rows to configured connections.
	specs := make([]providers.ConnectionSpec, 0, len(e.Opts.Connections))
	for key, c := range e.Opts.Connections {
		specs = append(specs, providers.ConnectionSpec{Key: key, Prefix: c.Prefix, Adapter: c.Adapter, Catalog: c.Catalog, APIType: c.APIType})
	}
	mapped := providers.MapLiveRows(live, specs)
	for _, collide := range mapped.Collisions {
		log.Warn("route collision", "owui_id", collide.OWUIID, "connections", strings.Join(collide.Sources, ","))
	}
	if len(mapped.UnknownPrefixes) > 0 {
		log.Warn("unconfigured connections found in discovery", "prefixes", strings.Join(mapped.UnknownPrefixes, ","))
	}
	res.Summary.Matched = len(mapped.Matched)

	// 4. Parse facts and detect catalog need (one shared catalog fetch).
	type prepared struct {
		matched providers.MatchedRow
		saved   *owui.SavedModel
		facts   providers.ModelFacts
	}
	prep := make([]prepared, 0, len(mapped.Matched))
	needCatalog := false
	for _, m := range mapped.Matched {
		facts := providers.ParseLiveRow(m.Spec, m.Row)
		p := prepared{matched: m, saved: savedByID[m.OWUIID], facts: facts}
		if providers.NeedsCatalogForAdapterWithOptions(m.Spec.Adapter, facts, e.Opts.Features.ReasoningControls) {
			needCatalog = true
		}
		// If a field came from the catalog previously, consult it again (the
		// cache is reused while fresh) so provider-supplied values can take over.
		if prev, err := e.Store.GetByRoute(ctx, e.Opts.Instance, m.Spec.Key, m.UpstreamID); err == nil && prev != nil {
			if managed, _ := store.ParseManaged(prev.ManagedJSON); managed != nil {
				for _, entry := range managed {
					if strings.HasPrefix(entry.Source, "catalog:") {
						needCatalog = true
					}
				}
			}
		}
		prep = append(prep, p)
	}

	if e.Catalog != nil && needCatalog {
		if err := e.Catalog.Ensure(ctx, true); err != nil {
			log.Warn("catalog unavailable; continuing with provider data only", "error", err)
		}
	}

	// 5. Apply catalog entries.
	for i := range prep {
		p := &prep[i]
		if e.Catalog == nil {
			continue
		}
		if cat, ok := e.Catalog.Lookup(p.matched.Spec.Catalog, p.matched.UpstreamID); ok {
			p.facts = p.facts.ApplyCatalog(cat, p.matched.Spec.Catalog)
		}
		if p.facts.Reasoning.Supported == providers.StatusUnknown && p.facts.Reasoning.NeedsCatalog {
			log.Debug("unresolved reasoning metadata", "model", p.matched.OWUIID)
		}
	}

	// 6. Build planner inputs and plan.
	policy := Policy{
		Apply:           e.isApply(),
		ApplyAllowlist:  map[string]bool{},
		ApplyAllMapped:  e.Opts.ApplyAllMappedModels,
		MaxWritesPerRun: e.Opts.MaxWritesPerRun,
	}
	for _, id := range e.Opts.ApplyAllowlist {
		policy.ApplyAllowlist[id] = true
	}
	if policy.MaxWritesPerRun <= 0 {
		policy.MaxWritesPerRun = 25
	}
	decisions := make([]Decision, 0, len(prep))
	for _, p := range prep {
		prev, err := e.Store.GetByRoute(ctx, e.Opts.Instance, p.matched.Spec.Key, p.matched.UpstreamID)
		if err != nil {
			log.Warn("state lookup failed", "model", p.matched.OWUIID, "error", err)
		}
		// Route collision in state: different route already mapped to this owui_id.
		if prev == nil {
			if existing, err := e.Store.GetByOWUIID(ctx, e.Opts.Instance, p.matched.OWUIID); err == nil && existing != nil {
				if existing.ConnectionKey != p.matched.Spec.Key || existing.UpstreamID != p.matched.UpstreamID {
					log.Warn("state route collision", "owui_id", p.matched.OWUIID, "existing_connection", existing.ConnectionKey)
					d := Decision{OWUIID: p.matched.OWUIID, ConnectionKey: p.matched.Spec.Key, UpstreamID: p.matched.UpstreamID, Action: ActionSkip, Status: StatusSkipped, Reasons: []string{"owui_id already mapped to another route"}}
					d.NativeMeter = p.facts.NativeContextLength
					decisions = append(decisions, d)
					continue
				}
				prev = existing
			}
		}
		in := Input{
			Instance:       e.Opts.Instance,
			ConnectionKey:  p.matched.Spec.Key,
			UpstreamID:     p.matched.UpstreamID,
			OWUIID:         p.matched.OWUIID,
			ModelName:      p.matched.Row.Name,
			Spec:           p.matched.Spec,
			Name:           modelName(p.matched),
			HasSaved:       p.saved != nil,
			Saved:          toSavedRecord(p.saved),
			Facts:          p.facts,
			Prev:           prev,
			Now:            now,
			Policy:         policy,
			Features:       e.Opts.Features,
			GlobalDefaults: globalDefaults,
		}
		d := Plan(in)
		decisions = append(decisions, d)
	}

	// Track previously owned models that disappeared from the live inventory.
	// Never delete or disable saved records; mark stale only after repeated
	// healthy confirmation.
	missingStale := e.trackMissing(ctx, mapped, decisions, now)

	// 7. Mass-change guard: abort writes that would remove options/controls.
	if ShouldAbortMassChange(decisions, policy) {
		log.Warn("mass change guard triggered; aborting removals")
		for i := range decisions {
			d := &decisions[i]
			if d.RemovesControl || d.RemovesOption {
				if d.WriteAllowed {
					d.Action = ActionSkip
					d.Status = StatusSkipped
					d.Reasons = append(d.Reasons, "mass change guard aborted write")
					d.WriteAllowed = false
				}
			}
		}
	}

	// 8. Enforce max writes per run.
	ApplyWriteCap(decisions, policy.MaxWritesPerRun)

	// 9. Dry-run: persist observations only, no ownership, no posts, never
	// mark anything synced or verified.
	if !e.isApply() {
		for i := range decisions {
			d := decisions[i]
			p := prep[i]
			prev, _ := e.Store.GetByRoute(ctx, e.Opts.Instance, d.ConnectionKey, d.UpstreamID)
			obs := buildObservedJSON(d, p.facts, now)
			row := &store.Row{
				Instance: e.Opts.Instance, ConnectionKey: d.ConnectionKey, UpstreamID: d.UpstreamID, OWUIID: d.OWUIID,
				ObservedJSON: obs, Status: dryRunStatus(d, prev), LastSeenAt: now, LastCheckedAt: now,
			}
			if err := e.Store.UpsertObserved(ctx, row); err != nil {
				log.Warn("state persist failed", "model", d.OWUIID, "error", err)
			}
			log.Info("dry-run plan", "model", d.OWUIID, "action", plannedAction(d), "reasons", strings.Join(d.Reasons, "; "))
		}
		sum := Summarize(decisions, true)
		sum.Discovered = len(live)
		sum.Matched = len(mapped.Matched)
		sum.Unresolved = countUnresolved(decisions)
		sum.Stale += missingStale
		res.Summary = sum
		res.Decisions = decisions
		log.Info("run summary", "summary", res.Summary.String())
		return res
	}

	// 10. Apply mode: execute writes.
	changed := false
	for i := range decisions {
		d := &decisions[i]
		p := prep[i]
		if d.Action != ActionCreate && d.Action != ActionUpdate {
			// Persist state/status for non-written models. When the source of
			// an owned field changed but the effective value did not, refresh
			// provenance in SQLite without issuing a write.
			e.refreshProvenance(ctx, d, now)
			e.persistNonWrite(ctx, d, p.facts, now, p.saved)
			continue
		}
		if !d.WriteAllowed {
			e.refreshProvenance(ctx, d, now)
			e.persistNonWrite(ctx, d, p.facts, now, p.saved)
			continue
		}
		wrote, err := e.executeWrite(ctx, d, p.facts, p.saved, p.matched, now)
		if err != nil {
			log.Error("write failed", "model", d.OWUIID, "error", err)
			if owui.IsPermission(err) {
				res.ExitPermission = true
				res.ExitReason = "permission denied: " + err.Error()
			}
			d.Status = StatusError
			d.Action = ActionSkip
			errText := truncate(err.Error(), 200)
			e.persistOutcome(ctx, d, p.facts, e.now().Unix(), StatusError, &errText)
			continue
		}
		if wrote {
			changed = true
		}
	}

	// 11. Public check after a changed batch.
	if changed {
		if err := e.publicCheck(ctx, decisions, log); err != nil {
			log.Warn("public model check failed", "error", err)
		}
	}

	sum := Summarize(decisions, false)
	sum.Discovered = len(live)
	sum.Matched = len(mapped.Matched)
	sum.Unresolved = countUnresolved(decisions)
	sum.Stale += missingStale
	res.Summary = sum
	res.Decisions = decisions
	log.Info("run summary", "summary", res.Summary.String())
	return res
}

func modelName(m providers.MatchedRow) string {
	if m.Row.Name != "" {
		return m.Row.Name
	}
	return m.OWUIID
}

func toSavedRecord(m *owui.SavedModel) *SavedRecord {
	if m == nil {
		return nil
	}
	return &SavedRecord{
		ID: m.ID, BaseModelID: m.BaseModelID, Name: m.Name, IsActive: m.IsActive,
		Params: m.Params, Meta: m.Meta, UpdatedAt: m.UpdatedAt,
		WriteAccess: m.WriteAccess, HasParams: m.HasCompleteParams(),
	}
}

// dryRunStatus computes the status stored by a dry-run cycle. Dry-run never
// records a verified/synced write or takes ownership.
func dryRunStatus(d Decision, prev *store.Row) string {
	switch {
	case d.Action == ActionConflict || d.Status == StatusConflict:
		return store.StatusConflict
	case d.Status == StatusError:
		return store.StatusError
	case d.Action == ActionSkip || d.Status == StatusSkipped:
		return store.StatusSkipped
	case d.Action == ActionCreate || d.Action == ActionUpdate:
		return store.StatusPending
	case d.Status == StatusStale:
		return store.StatusStale
	case prev != nil && prev.Status != "" && prev.Status != store.StatusSynced:
		return prev.Status
	case prev != nil && prev.Status == store.StatusSynced:
		// An already-synced row observed unchanged stays synced (observation only).
		return store.StatusSynced
	default:
		return store.StatusPending
	}
}

// markOwnedStaleOnFailure flags previously owned rows stale when discovery
// fails, retaining all managed values and ownership. Saved records are never
// touched.
func (e *Engine) markOwnedStaleOnFailure(ctx context.Context, reason string, now int64) {
	if e.Store == nil {
		return
	}
	rows, err := e.Store.ListAll(ctx)
	if err != nil {
		return
	}
	for _, row := range rows {
		if row.Instance != e.Opts.Instance {
			continue
		}
		managed, _ := store.ParseManaged(row.ManagedJSON)
		if len(managed) == 0 {
			continue
		}
		var obs map[string]any
		if err := json.Unmarshal([]byte(row.ObservedJSON), &obs); err == nil {
			obs["last_failure"] = reason
			obs["provider_error"] = true
			if b, err := json.Marshal(obs); err == nil {
				row.ObservedJSON = string(b)
			}
		}
		row.Status = store.StatusStale
		row.LastCheckedAt = now
		msg := reason
		row.LastError = &msg
		if err := e.Store.UpsertObserved(ctx, row); err != nil {
			e.logger().Warn("state persist failed", "model", row.OWUIID, "error", err)
		}
	}
}

func plannedAction(d Decision) string {
	if d.Action == ActionNone && len(d.Fields) > 0 {
		for _, f := range d.Fields {
			if f.Action == ActionCreate || f.Action == ActionUpdate {
				return "would-" + string(f.Action)
			}
		}
	}
	return string(d.Action)
}

func countUnresolved(decisions []Decision) int {
	n := 0
	for _, d := range decisions {
		if d.NeedsCatalog || !d.NativeMeter {
			n++
		}
	}
	return n
}

func (e *Engine) loadGlobalDefaults(ctx context.Context) (map[string]any, error) {
	cfg, err := e.Client.GetModelsConfig(ctx)
	if err != nil {
		return nil, err
	}
	if cfg == nil || cfg.DefaultModelParams == nil {
		return nil, nil
	}
	return cfg.DefaultModelParams, nil
}

func (e *Engine) persistNonWrite(ctx context.Context, d *Decision, facts providers.ModelFacts, now int64, saved *owui.SavedModel) {
	obs := buildObservedJSON(*d, facts, now)
	row := &store.Row{
		Instance: e.Opts.Instance, ConnectionKey: d.ConnectionKey, UpstreamID: d.UpstreamID, OWUIID: d.OWUIID,
		ObservedJSON: obs, Status: d.Status, LastSeenAt: now, LastCheckedAt: now,
	}
	if row.Status == "" {
		row.Status = store.StatusSkipped
	}
	if err := e.Store.UpsertObserved(ctx, row); err != nil {
		e.logger().Warn("state persist failed", "model", d.OWUIID, "error", err)
	}
}

// persistOutcome upserts an observation row with the given status and error,
// creating the row if it does not exist. It never changes managed_json and
// never clears pending_json.
func (e *Engine) persistOutcome(ctx context.Context, d *Decision, facts providers.ModelFacts, now int64, status string, lastError *string) {
	if e.Store == nil {
		return
	}
	obs := buildObservedJSON(*d, facts, now)
	row := &store.Row{
		Instance: e.Opts.Instance, ConnectionKey: d.ConnectionKey, UpstreamID: d.UpstreamID, OWUIID: d.OWUIID,
		ObservedJSON: obs, Status: status, LastSeenAt: now, LastCheckedAt: now, LastError: lastError,
	}
	if err := e.Store.UpsertObserved(ctx, row); err != nil {
		e.logger().Warn("state persist failed", "model", d.OWUIID, "error", err)
	}
}

// buildObservedJSON builds the per-field observation map stored in observed_json.
func buildObservedJSON(d Decision, facts providers.ModelFacts, now int64) string {
	obs := map[string]any{
		"observed_at":           now,
		"context":               fieldToJSON("context", facts.Context, facts.CatalogProvider, now),
		"input":                 fieldToJSON("input", facts.InputLimit, facts.CatalogProvider, now),
		"output":                fieldToJSON("output", facts.OutputLimit, facts.CatalogProvider, now),
		"modalities":            fieldToJSON("modalities", facts.InputModalities, facts.CatalogProvider, now),
		"native_context_length": facts.NativeContextLength,
		"native_meter_source":   facts.NativeMeterSource,
	}
	reasoning := map[string]any{
		"status":      string(facts.Reasoning.Supported),
		"source":      facts.Reasoning.Source,
		"off":         facts.Reasoning.OffAllowed,
		"levels":      facts.Reasoning.Levels,
		"observed_at": now,
	}
	if facts.Reasoning.DefaultLevel != "" {
		reasoning["default_effort"] = facts.Reasoning.DefaultLevel
	}
	if facts.Reasoning.Mandatory != nil {
		reasoning["mandatory"] = *facts.Reasoning.Mandatory
	}
	if facts.Reasoning.DefaultEnabled != nil {
		reasoning["default_enabled"] = *facts.Reasoning.DefaultEnabled
	}
	obs["reasoning"] = reasoning
	if facts.CatalogUsed {
		obs["catalog"] = map[string]any{"provider": facts.CatalogProvider}
	}
	b, err := json.Marshal(obs)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func fieldToJSON(name string, f providers.Field, catalogProvider string, now int64) map[string]any {
	out := map[string]any{
		"status":      string(f.Status),
		"source":      f.Source,
		"observed_at": now,
	}
	if f.Value != nil {
		out["value"] = f.Value
	}
	if strings.HasPrefix(f.Source, "catalog:") && catalogProvider != "" {
		out["catalog_provider"] = catalogProvider
	}
	return out
}

// refreshProvenance updates managed_json when a source change altered provenance
// but the effective owned value is unchanged.
func (e *Engine) refreshProvenance(ctx context.Context, d *Decision, now int64) {
	if d == nil || len(d.Managed) == 0 {
		return
	}
	prevJSON, _ := json.Marshal(d.Managed)
	updated := RefreshManaged(d.Managed, *d)
	newJSON, _ := json.Marshal(updated)
	if string(prevJSON) == string(newJSON) {
		return
	}
	status := d.Status
	if status == "" {
		status = store.StatusSynced
	}
	if err := e.Store.UpdateManaged(ctx, e.Opts.Instance, d.ConnectionKey, d.UpstreamID, updated, status, now); err != nil {
		e.logger().Warn("provenance update failed", "model", d.OWUIID, "error", err)
		return
	}
	d.Managed = updated
}

// executeWrite performs the read-modify-write for one decision with the
// pending-write protocol, 409 re-plan and readback verification.
func (e *Engine) executeWrite(ctx context.Context, d *Decision, facts providers.ModelFacts, saved *owui.SavedModel, matched providers.MatchedRow, now int64) (bool, error) {
	log := e.logger()

	// Re-read full record immediately before write.
	var fresh *owui.SavedModel
	var err error
	if saved != nil && d.Action == ActionUpdate {
		fresh, err = e.Client.GetSaved(ctx, d.OWUIID)
		if err != nil && !owui.IsNotFound(err) {
			return false, fmt.Errorf("re-read %s: %w", d.OWUIID, err)
		}
	}
	if d.Action == ActionCreate {
		// Model may have appeared since the saved inventory read; never
		// create over an existing record.
		fresh, err = e.Client.GetSaved(ctx, d.OWUIID)
		if err == nil && fresh != nil {
			d.Action = ActionSkip
			d.Status = StatusConflict
			d.Reasons = append(d.Reasons, "record appeared before create; preserved")
			e.persistOutcome(ctx, d, facts, now, StatusConflict, nil)
			log.Info("create skipped: record now exists", "model", d.OWUIID)
			return false, nil
		}
		if err != nil && !owui.IsNotFound(err) {
			return false, fmt.Errorf("record check %s: %w", d.OWUIID, err)
		}
	}
	if d.Action == ActionUpdate {
		if fresh == nil {
			// The saved record disappeared after the inventory read. Never turn
			// an owned update into a create: re-plan against the absent record
			// so the planner's ownership checks decide (conflict for owned
			// fields; initial creation stays possible for unowned live models).
			replan := e.replanWith(ctx, d, facts, nil, matched, now)
			*d = replan
			if d.Action == ActionCreate && len(d.Managed) > 0 {
				d.Action = ActionSkip
				d.Status = StatusConflict
				d.Reasons = append(d.Reasons, "owned record missing on re-read; preserved")
			}
			if d.Action != ActionUpdate && d.Action != ActionCreate {
				e.persistNonWrite(ctx, d, facts, now, nil)
				log.Info("record missing on pre-write read; re-planned", "model", d.OWUIID, "action", d.Action, "status", d.Status)
				return false, nil
			}
			if d.Action == ActionCreate {
				// Unowned live model: proceed with initial creation below.
				saved = nil
			} else {
				return false, nil
			}
		} else {
			if !fresh.CanWrite() || !fresh.HasCompleteParams() {
				return false, fmt.Errorf("record %s lacks write_access or params", d.OWUIID)
			}
			// Always re-plan against the fresh record: Open WebUI timestamps have
			// whole-second resolution, so an operator edit within the same second
			// as the inventory read would otherwise be overwritten by the older plan.
			// The update payload is built from that fresh record.
			replan := e.replanWith(ctx, d, facts, fresh, matched, now)
			if replan.Action != ActionUpdate && replan.Action != ActionCreate {
				*d = replan
				e.persistNonWrite(ctx, d, facts, now, fresh)
				log.Info("re-plan after fresh read", "model", d.OWUIID, "action", d.Action, "status", d.Status)
				return false, nil
			}
			*d = replan
			saved = fresh
		}
	}

	payloadParams, payloadMeta := ApplyDecision(toSavedRecord(saved), *d)
	if d.Action == ActionCreate {
		payloadParams = filterOwnedParams(payloadParams, *d)
		payloadMeta = filterOwnedMeta(payloadMeta, *d)
	}
	// Preserve the compiled option order (off, max, high, ...) in the outgoing
	// JSON; Go map serialization would sort the option keys alphabetically.
	encodeOrderedControl(payloadParams, *d)

	// Build pending record.
	intended := map[string]any{}
	prior := map[string]any{}
	for _, f := range d.Fields {
		if f.Action != ActionCreate && f.Action != ActionUpdate {
			continue
		}
		intended[f.Path] = f.Desired
		prior[f.Path] = map[string]any{"present": f.Present, "value": f.Current}
	}
	op := "update"
	if d.Action == ActionCreate {
		op = "create"
	}
	stateRow := &store.Row{
		Instance: e.Opts.Instance, ConnectionKey: d.ConnectionKey, UpstreamID: d.UpstreamID, OWUIID: d.OWUIID,
		ObservedJSON: buildObservedJSON(*d, facts, now), Status: store.StatusPending,
		LastSeenAt: now, LastCheckedAt: now,
	}
	observedUpdated := int64(0)
	if saved != nil {
		observedUpdated = saved.UpdatedAt
	}
	if err := e.Store.BeginPending(ctx, stateRow, store.PendingWrite{
		Op: op, Intended: intended, Prior: prior, ObservedUpdatedAt: observedUpdated, StartedAt: now,
	}); err != nil {
		return false, fmt.Errorf("commit pending %s: %w", d.OWUIID, err)
	}

	log.Info("planned write", "model", d.OWUIID, "op", op, "action", d.Action, "fields", len(intended))

	form := owui.ModelForm{
		ID:            d.OWUIID,
		Name:          modelName(matched),
		Meta:          payloadMeta,
		Params:        payloadParams,
		IsActive:      true,
		CommitMessage: CommitMessage,
	}
	if d.Action == ActionUpdate && saved != nil {
		form.Name = saved.Name
		form.BaseModelID = saved.BaseModelID
		form.IsActive = saved.IsActive
	}
	if d.Action == ActionCreate && len(e.Opts.NewModelAccessGrants) > 0 {
		for _, g := range e.Opts.NewModelAccessGrants {
			form.AccessGrants = append(form.AccessGrants, g)
		}
	}

	var writeErr error
	if d.Action == ActionCreate {
		_, writeErr = e.Client.CreateModel(ctx, form)
	} else {
		_, writeErr = e.Client.UpdateModel(ctx, form)
	}
	if writeErr != nil && owui.IsAfterAmbiguous(writeErr) {
		// An earlier attempt of this request failed with a network/read error,
		// so Open WebUI may already have committed it. This later rejection
		// (including 401/403) proves nothing about that earlier attempt: keep
		// pending_json for recovery instead of clearing it.
		errText := truncate(writeErr.Error(), 200)
		_ = e.Store.SetStatus(ctx, e.Opts.Instance, d.ConnectionKey, d.UpstreamID, StatusError, &errText, now)
		d.Status = StatusError
		return false, writeErr
	}
	if writeErr != nil && owui.IsConflict(writeErr) {
		// 409: re-plan once from a fresh read.
		log.Warn("conflict on write; re-planning", "model", d.OWUIID)
		fresh, getErr := e.Client.GetSaved(ctx, d.OWUIID)
		if getErr != nil {
			return false, fmt.Errorf("re-plan %s: %w", d.OWUIID, getErr)
		}
		replan := e.replanWith(ctx, d, facts, fresh, matched, now)
		if replan.Action != ActionUpdate && replan.Action != ActionCreate {
			*d = replan
			e.persistNonWrite(ctx, d, facts, now, fresh)
			return false, nil
		}
		// Retry once with the fresh record.
		*d = replan
		p2, m2 := ApplyDecision(toSavedRecord(fresh), *d)
		encodeOrderedControl(p2, *d)
		form.Params = p2
		form.Meta = m2
		form.Name = fresh.Name
		form.BaseModelID = fresh.BaseModelID
		form.IsActive = fresh.IsActive
		retryIntended := map[string]any{}
		retryPrior := map[string]any{}
		for _, f := range d.Fields {
			if f.Action != ActionCreate && f.Action != ActionUpdate {
				continue
			}
			retryIntended[f.Path] = f.Desired
			retryPrior[f.Path] = map[string]any{"present": f.Present, "value": f.Current}
		}
		if err := e.Store.BeginPending(ctx, stateRow, store.PendingWrite{
			Op: "update", Intended: retryIntended, Prior: retryPrior,
			ObservedUpdatedAt: fresh.UpdatedAt, StartedAt: e.now().Unix(),
		}); err != nil {
			return false, fmt.Errorf("commit pending after conflict %s: %w", d.OWUIID, err)
		}
		_, writeErr = e.Client.UpdateModel(ctx, form)
	}
	if writeErr != nil && owui.IsPermission(writeErr) {
		// Definitive rejection of the first attempt: no write happened, so clear
		// pending and report.
		errText := truncate(writeErr.Error(), 200)
		_ = e.Store.ClearPending(ctx, e.Opts.Instance, d.ConnectionKey, d.UpstreamID, StatusError, &errText, now)
		d.Status = StatusError
		return false, writeErr
	}
	if writeErr != nil {
		// Ambiguous failure (timeout, 5xx, connection reset): the write may or
		// may not have been applied. Leave pending_json intact so the next
		// startup recovery resolves it by reading the remote record.
		errText := truncate(writeErr.Error(), 200)
		_ = e.Store.SetStatus(ctx, e.Opts.Instance, d.ConnectionKey, d.UpstreamID, StatusError, &errText, now)
		d.Status = StatusError
		return false, writeErr
	}

	// Readback verification.
	after, err := e.Client.GetSaved(ctx, d.OWUIID)
	if err != nil {
		log.Warn("readback failed; leaving pending for recovery", "model", d.OWUIID, "error", err)
		errText := truncate("readback failed: "+err.Error(), 200)
		_ = e.Store.SetStatus(ctx, e.Opts.Instance, d.ConnectionKey, d.UpstreamID, StatusError, &errText, now)
		d.Status = StatusError
		return false, nil
	}
	newManaged := DesiredManaged(d.Managed, *d, "", now)
	if !verifyOwnedFields(after, *d, newManaged) {
		errText := "readback mismatch for owned fields"
		_ = e.Store.SetStatus(ctx, e.Opts.Instance, d.ConnectionKey, d.UpstreamID, StatusError, &errText, now)
		d.Status = StatusError
		log.Error("readback mismatch", "model", d.OWUIID)
		return false, nil
	}
	finalStatus := store.StatusSynced
	if d.Status == StatusPartial || (e.Opts.Features.RequireNativeContextDisplay && !facts.NativeContextLength) {
		finalStatus = store.StatusPartial
		d.Status = StatusPartial
	}
	if err := e.Store.FinalizeManaged(ctx, e.Opts.Instance, d.ConnectionKey, d.UpstreamID, newManaged, finalStatus, now, nil); err != nil {
		return false, fmt.Errorf("finalize %s: %w", d.OWUIID, err)
	}
	d.Managed = newManaged
	if d.Status == "" {
		d.Status = finalStatus
	}
	log.Info("write verified", "model", d.OWUIID, "status", finalStatus)
	return true, nil
}

// replanWith recomputes a decision using a fresh saved record.
func (e *Engine) replanWith(ctx context.Context, current *Decision, facts providers.ModelFacts, fresh *owui.SavedModel, matched providers.MatchedRow, now int64) Decision {
	prev, _ := e.Store.GetByRoute(ctx, e.Opts.Instance, current.ConnectionKey, current.UpstreamID)
	policy := Policy{
		Apply:           true,
		ApplyAllowlist:  map[string]bool{},
		ApplyAllMapped:  e.Opts.ApplyAllMappedModels,
		MaxWritesPerRun: e.Opts.MaxWritesPerRun,
	}
	for _, id := range e.Opts.ApplyAllowlist {
		policy.ApplyAllowlist[id] = true
	}
	if policy.MaxWritesPerRun <= 0 {
		policy.MaxWritesPerRun = 25
	}
	// Preserve already-known original/ownership from the current decision.
	in := Input{
		Instance:       e.Opts.Instance,
		ConnectionKey:  current.ConnectionKey,
		UpstreamID:     current.UpstreamID,
		OWUIID:         current.OWUIID,
		ModelName:      current.OWUIID,
		Spec:           matched.Spec,
		Name:           modelName(matched),
		HasSaved:       fresh != nil,
		Saved:          toSavedRecord(fresh),
		Facts:          facts,
		Prev:           prev,
		Now:            now,
		Policy:         policy,
		Features:       e.Opts.Features,
		GlobalDefaults: e.globalDefaults,
	}
	return Plan(in)
}

// verifyOwnedFields checks that owned fields in the saved record equal the
// managed last_applied values.
func verifyOwnedFields(after *owui.SavedModel, d Decision, managed map[string]store.ManagedEntry) bool {
	if after == nil {
		return false
	}
	for _, f := range d.Fields {
		if f.Action != ActionCreate && f.Action != ActionUpdate {
			continue
		}
		var current any
		var present bool
		switch f.Path {
		case OwnedControl:
			current, present = getPath(after.Params, "model_controls", ControlKey)
		case OwnedDescription:
			current, present = getPath(after.Meta, "description")
		case OwnedVision:
			current, present = getPath(after.Meta, "capabilities", "vision")
		case OwnedCompaction:
			current, present = getPath(after.Params, "compact_token_threshold")
		default:
			continue
		}
		entry, owned := managed[f.Path]
		if f.Desired == nil || !owned {
			// The field was withdrawn: it must be absent from the saved record.
			if present {
				return false
			}
			continue
		}
		if !present {
			return false
		}
		if !pathValueEqual(f.Path, current, entry.LastApplied) {
			return false
		}
	}
	return true
}

// publicCheck verifies, after a changed batch, that the public model list
// shows each written model's control label and option IDs. Option params are
// stripped by Open WebUI's public_model_params and are verified from the
// saved-record readback instead.
func (e *Engine) publicCheck(ctx context.Context, decisions []Decision, log *slog.Logger) error {
	pub, err := e.Client.ListPublic(ctx)
	if err != nil {
		return err
	}
	byID := map[string]*owui.LiveModel{}
	for i := range pub {
		row := pub[i]
		byID[row.ID] = &row
	}
	for _, d := range decisions {
		if d.Action != ActionCreate && d.Action != ActionUpdate {
			continue
		}
		row, ok := byID[d.OWUIID]
		if !ok {
			log.Warn("public model list does not show written model", "model", d.OWUIID)
			continue
		}
		if d.Control == nil || row.Info == nil {
			continue
		}
		params, _ := row.Info["params"].(map[string]any)
		controls, _ := params["model_controls"].(map[string]any)
		ctrl, _ := controls[ControlKey].(map[string]any)
		if ctrl == nil {
			log.Warn("public model list missing control", "model", d.OWUIID, "control", ControlKey)
			continue
		}
		if label, _ := ctrl["label"].(string); label != d.Control.Label {
			log.Warn("public control label mismatch", "model", d.OWUIID, "expected", d.Control.Label, "got", label)
		}
		pubOpts, _ := ctrl["options"].(map[string]any)
		wantIDs := d.Control.OptionIDs()
		if len(pubOpts) != len(wantIDs) {
			log.Warn("public control option count mismatch", "model", d.OWUIID, "expected", len(wantIDs), "got", len(pubOpts))
			continue
		}
		for _, id := range wantIDs {
			opt, _ := pubOpts[id].(map[string]any)
			if opt == nil {
				log.Warn("public control missing option", "model", d.OWUIID, "option", id)
			} else if label, _ := opt["label"].(string); label != providers.LevelLabel(id) {
				log.Warn("public option label mismatch", "model", d.OWUIID, "option", id, "expected", providers.LevelLabel(id), "got", label)
			}
		}
	}
	return nil
}

// recoverPending resolves unfinished pending writes after a crash.
func (e *Engine) recoverPending(ctx context.Context, now int64) error {
	if e.Store == nil {
		return nil
	}
	pending, err := e.Store.ListPending(ctx)
	if err != nil {
		return err
	}
	log := e.logger()
	for _, row := range pending {
		p, err := store.ParsePending(row.PendingJSON)
		if err != nil || p == nil {
			log.Warn("malformed pending entry cleared", "model", row.OWUIID)
			_ = e.Store.ClearPending(ctx, row.Instance, row.ConnectionKey, row.UpstreamID, StatusError, strPtr("malformed pending_json"), now)
			continue
		}
		remote, getErr := e.Client.GetSaved(ctx, row.OWUIID)
		if getErr != nil && !owui.IsNotFound(getErr) {
			log.Warn("pending recovery read failed; leaving pending", "model", row.OWUIID, "error", getErr)
			continue
		}
		if remote == nil {
			// Remote record absent.
			if p.Op == "create" {
				// Never created: clear pending, re-plan next pass.
				_ = e.Store.ClearPending(ctx, row.Instance, row.ConnectionKey, row.UpstreamID, store.StatusPending, nil, now)
				log.Info("pending recovered: create not applied; will re-plan", "model", row.OWUIID)
			} else {
				// Update target disappeared: remote absent -> report conflict, do not recreate.
				_ = e.Store.ClearPending(ctx, row.Instance, row.ConnectionKey, row.UpstreamID, store.StatusConflict, strPtr("pending update target missing on remote"), now)
				log.Warn("pending recovered: update target missing", "model", row.OWUIID)
			}
			continue
		}
		intendedMatch := true
		priorMatch := true
		for path, want := range p.Intended {
			cur, ok := readPath(remote, path)
			if want == nil {
				// An intended withdrawal means the field must be absent.
				if ok {
					intendedMatch = false
				}
				continue
			}
			if !ok || !pathValueEqual(path, cur, want) {
				intendedMatch = false
			}
		}
		for path, priorRaw := range p.Prior {
			priorMap, _ := priorRaw.(map[string]any)
			wantPresent, _ := priorMap["present"].(bool)
			wantVal := priorMap["value"]
			cur, ok := readPath(remote, path)
			if wantPresent {
				if !ok || !pathValueEqual(path, cur, wantVal) {
					priorMatch = false
				}
			} else {
				if ok {
					priorMatch = false
				}
			}
		}
		if intendedMatch && len(p.Intended) > 0 {
			// Remote already applied: finalize ownership.
			managed, _ := store.ParseManaged(row.ManagedJSON)
			if managed == nil {
				managed = map[string]store.ManagedEntry{}
			}
			for path, val := range p.Intended {
				if val == nil {
					// Recovered withdrawal: mirror DesiredManaged by removing
					// the ownership entry for the withdrawn field.
					delete(managed, path)
					continue
				}
				existing, exists := managed[path]
				var orig store.OriginalValue
				source := "recovered"
				if exists {
					orig = existing.Original
					if existing.Source != "" {
						source = existing.Source
					}
				} else if priorRaw, ok := p.Prior[path]; ok {
					if pm, ok := priorRaw.(map[string]any); ok {
						orig.Present, _ = pm["present"].(bool)
						orig.Value = pm["value"]
					}
				}
				// Update LastApplied and verification metadata for every
				// recovered intended value, including existing entries.
				managed[path] = store.ManagedEntry{
					Original: orig, LastApplied: val, Source: source, VerifiedAt: now,
				}
			}
			proven, proofErr := e.proveWorkerWrite(ctx, row.OWUIID, p)
			if proofErr != nil {
				log.Warn("pending recovery: cannot confirm write provenance; leaving pending", "model", row.OWUIID, "error", proofErr)
				continue
			}
			if !proven {
				// The remote value matches the intended value, but there is no
				// evidence the worker's own write produced it (for example an
				// operator saved the same value after pending_json was
				// committed). Never claim a pre-existing value: preserve the
				// remote record and report a conflict.
				errMsg := "remote matches intended but worker write not confirmed"
				_ = e.Store.ClearPending(ctx, row.Instance, row.ConnectionKey, row.UpstreamID, store.StatusConflict, &errMsg, now)
				log.Warn("pending recovered: value match not proven to be a worker write; preserved as conflict", "model", row.OWUIID)
				continue
			}
			if err := e.Store.FinalizeManaged(ctx, row.Instance, row.ConnectionKey, row.UpstreamID, managed, store.StatusSynced, now, nil); err != nil {
				log.Warn("pending recovery finalize failed", "model", row.OWUIID, "error", err)
				continue
			}
			log.Info("pending recovered: remote already applied; finalized", "model", row.OWUIID)
		} else if priorMatch && len(p.Prior) > 0 {
			// Untouched: clear pending, re-plan.
			_ = e.Store.ClearPending(ctx, row.Instance, row.ConnectionKey, row.UpstreamID, store.StatusPending, nil, now)
			log.Info("pending recovered: remote untouched; will re-plan", "model", row.OWUIID)
		} else if len(p.Prior) == 0 && len(p.Intended) == 0 {
			_ = e.Store.ClearPending(ctx, row.Instance, row.ConnectionKey, row.UpstreamID, store.StatusPending, nil, now)
		} else {
			// Neither intended nor prior: conflict, preserve remote.
			_ = e.Store.ClearPending(ctx, row.Instance, row.ConnectionKey, row.UpstreamID, store.StatusConflict, strPtr("remote value differs from prior and intended"), now)
			log.Warn("pending recovered: remote changed to unknown value; conflict", "model", row.OWUIID)
		}
	}
	return nil
}

// pathValueEqual compares a saved value with an expected value for an owned path.
// Control values treat omitted display and display: "menu" as equal because
// Open WebUI omits that default on write.
func pathValueEqual(path string, a, b any) bool {
	if path == OwnedControl {
		return providers.EqualControl(a, b)
	}
	return equalJSON(a, b)
}

// encodeOrderedControl replaces the control map in params with a RawJSON value
// serialized in the declared option order when this decision writes the owned
// control. Other params (including pre-existing unmanaged controls) are left
// untouched.
func encodeOrderedControl(params map[string]any, d Decision) {
	if params == nil {
		return
	}
	writesControl := false
	for _, f := range d.Fields {
		if f.Path == OwnedControl && (f.Action == ActionCreate || f.Action == ActionUpdate) {
			writesControl = true
			break
		}
	}
	if !writesControl {
		return
	}
	controls, ok := params["model_controls"].(map[string]any)
	if !ok {
		return
	}
	raw, ok := controls[ControlKey]
	if !ok || raw == nil {
		return
	}
	ctrl := d.Control
	if ctrl == nil || !providers.EqualControl(ctrl.ToMap(), raw) {
		ctrl = providers.ControlFromMap(raw)
	}
	if ctrl == nil {
		return
	}
	controls[ControlKey] = owui.RawJSON(ctrl.OrderedJSON())
}

// proveWorkerWrite checks Open WebUI's model history for a commit written by
// this worker at or after the pending write started. Equality of the remote
// value alone cannot distinguish a worker write from an operator saving the
// same value. Returns (false, nil) when history proves the worker did not
// write (including when the history API is unavailable), and an error when
// the history lookup itself failed transiently.
func (e *Engine) proveWorkerWrite(ctx context.Context, owuiID string, p *store.PendingWrite) (bool, error) {
	entries, err := e.Client.GetModelHistory(ctx, owuiID, 1)
	if err != nil {
		if owui.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	tolerance := int64(5)
	for _, entry := range entries {
		if entry.CommitMessage == nil || *entry.CommitMessage != CommitMessage {
			continue
		}
		if entry.CreatedAt+tolerance < p.StartedAt {
			continue
		}
		return true, nil
	}
	return false, nil
}

func readPath(m *owui.SavedModel, path string) (any, bool) {
	switch path {
	case OwnedControl:
		return getPath(m.Params, "model_controls", ControlKey)
	case OwnedDescription:
		return getPath(m.Meta, "description")
	case OwnedVision:
		return getPath(m.Meta, "capabilities", "vision")
	case OwnedCompaction:
		return getPath(m.Params, "compact_token_threshold")
	default:
		return nil, false
	}
}

// enrichExtraListConnections performs the optional GET /openai/models/{url_idx}
// for connection keys listed in extra_list_connections. The bulk response is
// fetched and indexed once per urlIdx per cycle, then reused for every
// eligible live row; raw upstream rows are matched by exact upstream ID and
// only enrich rows already present in the live inventory, so enrichment can
// never add models.
func (e *Engine) enrichExtraListConnections(ctx context.Context, live []owui.LiveModel) []owui.LiveModel {
	if len(e.Opts.ExtraListConnections) == 0 {
		return live
	}
	wanted := map[string]bool{}
	for _, key := range e.Opts.ExtraListConnections {
		wanted[key] = true
	}
	specs := make([]providers.ConnectionSpec, 0, len(e.Opts.Connections))
	for key, c := range e.Opts.Connections {
		specs = append(specs, providers.ConnectionSpec{Key: key, Prefix: c.Prefix, Adapter: c.Adapter, Catalog: c.Catalog})
	}
	log := e.logger()
	// Cache per urlIdx within this cycle: index[urlIdx][upstreamID] = raw row.
	indexByURL := map[int]map[string]map[string]any{}
	failedByURL := map[int]error{}
	fetch := func(urlIdx int) (map[string]map[string]any, error) {
		if idx, ok := indexByURL[urlIdx]; ok {
			return idx, nil
		}
		if err, ok := failedByURL[urlIdx]; ok {
			return nil, err
		}
		raw, err := e.Client.ListConnectionModels(ctx, urlIdx)
		if err != nil {
			failedByURL[urlIdx] = err
			return nil, err
		}
		idx := make(map[string]map[string]any, len(raw))
		for _, item := range raw {
			id, _ := item["id"].(string)
			if id != "" {
				idx[id] = item
			}
		}
		indexByURL[urlIdx] = idx
		return idx, nil
	}
	out := make([]owui.LiveModel, 0, len(live))
	for _, row := range live {
		var matched *providers.ConnectionSpec
		for i := range specs {
			if _, ok := providers.StripPrefix(row.ID, specs[i].Prefix); ok {
				matched = &specs[i]
				break
			}
		}
		if matched == nil || !wanted[matched.Key] || !row.HasURLIdx {
			out = append(out, row)
			continue
		}
		if hasAnyProviderFields(row) {
			out = append(out, row)
			continue
		}
		upstreamID, _ := providers.StripPrefix(row.ID, matched.Prefix)
		idx, err := fetch(row.URLIdx)
		if err != nil {
			log.Warn("extra list connection failed", "connection", matched.Key, "urlIdx", row.URLIdx, "error", err)
			out = append(out, row)
			continue
		}
		item, ok := idx[upstreamID]
		if !ok {
			out = append(out, row)
			continue
		}
		merged := map[string]any{}
		for k, v := range row.Raw {
			merged[k] = v
		}
		for k, v := range item {
			if _, exists := merged[k]; !exists {
				merged[k] = v
			}
		}
		if rows, err := owui.DecodeLiveModels([]json.RawMessage{mustJSON(merged)}); err == nil && len(rows) == 1 {
			row = rows[0]
		}
		out = append(out, row)
	}
	return out
}

func hasAnyProviderFields(row owui.LiveModel) bool {
	return len(row.ProviderFields) > 0
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("{}")
	}
	return b
}

// trackMissing marks previously owned models that are absent from the live list
// as stale after MinStalePolls healthy polls. Saved records are never deleted.
// It returns the number of rows reported stale in this cycle.
func (e *Engine) trackMissing(ctx context.Context, mapped providers.MapResult, decisions []Decision, now int64) int {
	if e.Store == nil {
		return 0
	}
	presentRoute := map[string]bool{}
	presentID := map[string]bool{}
	for _, m := range mapped.Matched {
		presentRoute[m.Spec.Key+"\x00"+m.UpstreamID] = true
		presentID[m.OWUIID] = true
	}
	for _, d := range decisions {
		presentRoute[d.ConnectionKey+"\x00"+d.UpstreamID] = true
		presentID[d.OWUIID] = true
	}
	rows, err := e.Store.ListAll(ctx)
	if err != nil {
		return 0
	}
	minPolls := e.Opts.MinStalePolls
	if minPolls <= 0 {
		minPolls = 3
	}
	staleCount := 0
	for _, row := range rows {
		if row.Instance != e.Opts.Instance {
			continue
		}
		if presentRoute[row.ConnectionKey+"\x00"+row.UpstreamID] || presentID[row.OWUIID] {
			continue
		}
		managed, _ := store.ParseManaged(row.ManagedJSON)
		if len(managed) == 0 {
			continue
		}
		// Count consecutive missing observations stored in observed_json.
		missing := 1
		var obs map[string]any
		if err := json.Unmarshal([]byte(row.ObservedJSON), &obs); err == nil {
			if n, ok := obs["missing_polls"].(float64); ok {
				missing = int(n) + 1
			}
		}
		if obs == nil {
			obs = map[string]any{}
		}
		obs["missing_polls"] = missing
		obs["native_context_length"] = false
		encoded, _ := json.Marshal(obs)
		status := row.Status
		if missing >= minPolls {
			status = store.StatusStale
			staleCount++
			e.logger().Warn("owned model missing from provider list; retained and marked stale", "model", row.OWUIID, "missing_polls", missing)
		}
		row.ObservedJSON = string(encoded)
		row.Status = status
		row.LastCheckedAt = now
		if err := e.Store.UpsertObserved(ctx, row); err != nil {
			e.logger().Warn("state persist failed", "model", row.OWUIID, "error", err)
		}
	}
	return staleCount
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func strPtr(s string) *string { return &s }

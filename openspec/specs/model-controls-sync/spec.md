# model-controls-sync Specification

## Purpose

Reconciles desired native Thinking controls and other owned settings against saved Open WebUI model records, writing only targeted changes with readback verification, preserving manual edits, recording ownership and provenance in SQLite, and reporting conflicts, partial results, stale data and errors without damaging unrelated configuration.

## Requirements

### Requirement: Manage one owned control key
The worker SHALL own only `params.model_controls.catalogThinking` initially. It SHALL be a `Thinking` menu with stable option IDs and whitelisted per-adapter params, omitting `default` so existing defaults remain, and SHALL NOT create or modify other controls or params unless a feature flag owns them.

#### Scenario: Direct DeepSeek control shape
- **WHEN** the worker synthesizes the owned control for DeepSeek `deepseek-flash` with levels low, high and max
- **THEN** it writes the `catalogThinking` menu with option `off` = `{"thinking":{"type":"disabled"}}` and `low`/`high`/`max` each `{"thinking":{"type":"enabled"},"reasoning_effort":"<level>"}` under `params.model_controls.catalogThinking`

#### Scenario: Only absent owned field is filled on first sync
- **WHEN** a live eligible model has no saved control at `params.model_controls.catalogThinking` and the desired control is known
- **THEN** the worker fills only that path, preserves all existing params, meta, system prompt, knowledge, tools, access grants, tags and icons, and records the original field state in SQLite

#### Scenario: Existing control is never claimed
- **WHEN** a saved record already has `params.model_controls.catalogThinking`, or an existing control or custom parameter driving the same provider setting, before the worker ever managed it
- **THEN** the worker preserves it untouched and reports it as skipped or conflicted rather than overwriting or taking ownership

### Requirement: Reconcile previous ownership, current value and desired value
Each run SHALL compare the last applied owned value, the current saved Open WebUI value and the new desired value. It SHALL fill absent fields on first sync, skip writes when values still match, update only worker-owned unmodified paths when desired values change, preserve and report conflicts when an operator changed or removed an owned field, retain and flag stale values on failure, and remove an owned choice only after provider evidence that it is unsupported.

#### Scenario: Same-ID provider drift updates the managed control
- **WHEN** the saved control equals the last verified worker value and the provider now reports a different effort list
- **THEN** the worker updates only `params.model_controls.catalogThinking`, re-reads the record, and records the new verified value

#### Scenario: Operator edit is preserved as conflict
- **WHEN** the saved control no longer matches the worker's last applied value because an operator changed or removed it
- **THEN** the worker leaves the saved record untouched and records status `conflict` with the current and desired values

#### Scenario: Unchanged second run makes zero writes
- **WHEN** a second cycle observes the same desired values and the saved record still equals the last verified write
- **THEN** the worker performs zero `create` or `update` requests and reports zero model writes

#### Scenario: Source changes but effective value is unchanged
- **WHEN** the desired value came from models.dev in cycle 1 and from the provider in cycle 2 but the effective control JSON is identical
- **THEN** the worker skips the write and refreshes provenance in SQLite

#### Scenario: A level disappears from the provider
- **WHEN** an owned control previously included `max` and the provider now lists only low and high
- **THEN** the worker updates the owned control to remove `max`, reports the affected model, and does not reinterpret `max` as a higher effort

### Requirement: Read full record before write and verify by readback
Before any write the worker SHALL read `GET /api/v1/models/model?id=<url-encoded id>`, require write access and complete parameters, and preserve the full record when creating via `POST /api/v1/models/create` or updating via `POST /api/v1/models/model/update`. After writes it SHALL verify by readback and SHALL NOT call `POST /api/v1/models/sync`.

#### Scenario: Missing permission or incomplete record blocks write
- **WHEN** `GET /api/v1/models/model?id=...` returns no `write_access` or the record lacks `params`
- **THEN** the worker skips that model, records an error, and does not call create or update

#### Scenario: Unsaved live base model gets a private override
- **WHEN** an eligible live base model has no saved record and needs an owned field
- **THEN** the worker reads the live row's name and calls `POST /api/v1/models/create` with `id` equal to the Open WebUI ID, `base_model_id: null`, the live name, `meta`/`params` containing only owned fields, `is_active: true`, and `access_grants` omitted unless explicitly configured, so the override stays private

#### Scenario: Existing record update preserves unrelated fields
- **WHEN** the saved record has system prompt, knowledge bindings, tools, tags, icon, access grants and unrelated params
- **THEN** the `POST /api/v1/models/model/update` payload is the re-read record with only the owned path changed, and existing access grants are preserved

#### Scenario: Conflict response triggers re-planning
- **WHEN** the record changed between the re-read and the write and Open WebUI answers HTTP 409
- **THEN** the worker re-plans from a fresh read instead of retrying the stale payload

#### Scenario: Write readback mismatch
- **WHEN** the update returns success but the subsequent re-read does not show the intended owned value
- **THEN** the worker records status `error` or `partial`, keeps the pending entry unresolved and does not mark the model synced

#### Scenario: Public control payload strips option params
- **WHEN** the worker checks `GET /api/models` after a batch
- **THEN** it verifies public labels and option IDs only, and verifies actual option params from the saved-record readback rather than the public list

### Requirement: Bound write volume and fail closed
The worker SHALL write at most `max_writes_per_run` (default 25) model records per pass, SHALL abort and report unexpected mass changes (especially disappearing options), and SHALL write in dry-run mode nothing. In apply mode it SHALL write only to models in `apply_allowlist` or, when `apply_all_mapped_models: true`, to all mapped models on configured connections; an empty allowlist with the flag false SHALL fail closed with a non-zero exit.

#### Scenario: Dry run on an empty volume
- **WHEN** the worker runs with `SYNC_MODE=dry-run` and an empty SQLite volume
- **THEN** it logs the planned changes for eligible models, makes no `POST` request to Open WebUI, creates no ownership rows, and exits successfully when the run is healthy

#### Scenario: Empty allowlist in apply mode
- **WHEN** `SYNC_MODE=apply`, `apply_allowlist` is empty and `apply_all_mapped_models` is false
- **THEN** the worker refuses to write any model and exits non-zero with a clear configuration error

#### Scenario: All mapped models policy
- **WHEN** `SYNC_MODE=apply`, `apply_all_mapped_models: true` and a new model appears on one of the configured connections
- **THEN** the new model is eligible for enrollment without adding it to `apply_allowlist`

#### Scenario: Write cap exceeded
- **WHEN** the number of planned writes exceeds `max_writes_per_run`
- **THEN** the worker writes at most the configured cap, reports the remaining models as skipped, and does not exceed the cap

#### Scenario: Unexpected mass removal
- **WHEN** a large fraction of previously owned options would disappear in one pass
- **THEN** the worker aborts writes for those models and reports the suspected mass change

### Requirement: Persist minimal state in SQLite
The worker SHALL store one row per `(instance, connection_key, upstream_id)` in `/data/sync.sqlite3` using the `model_state` table with `observed_json`, `managed_json`, `pending_json`, `status`, UTC epoch timestamps and a unique `(instance, owui_id)`. It SHALL NOT store API keys, prompts, complete Open WebUI records or unrelated metadata, and SHALL NOT use a numeric connection index as a persistent key.

#### Scenario: Restart preserves state and ownership
- **WHEN** the container is removed and rebuilt with the same named volume and a second unchanged run starts
- **THEN** the database, catalog cache, ownership and pending state survive and the second run makes zero model writes

#### Scenario: Route collision for an Open WebUI ID
- **WHEN** SQLite already maps a different `(connection_key, upstream_id)` to the same `owui_id`
- **THEN** the worker skips the write, logs the collision and leaves both records untouched

#### Scenario: Secrets are never stored
- **WHEN** the worker saves observations and managed state
- **THEN** `observed_json`, `managed_json` and `pending_json` contain only owned field values, sources, timestamps and original values, never the Open WebUI API key, prompts or full model records

### Requirement: Commit pending writes before HTTP and recover after crash
The worker SHALL commit `pending_json` (intended value, prior value, owned paths and create-vs-update) before any HTTP write, and after readback SHALL transactionally update `managed_json` and clear `pending_json`. On startup it SHALL resolve every unfinished pending entry by reading the remote record: finalize if the write happened, re-plan if untouched, or surface a conflict. A timeout alone SHALL never prove a create failed.

#### Scenario: Crash after remote success before SQLite commit
- **WHEN** the process exits after Open WebUI accepted a create or update but before SQLite cleared `pending_json`
- **THEN** on restart the worker reads the remote record, confirms the owned fields match the intended pending value, finalizes ownership, clears pending state and performs zero duplicate creates

#### Scenario: Crash before remote write
- **WHEN** the process exits after committing `pending_json` but before the HTTP request was sent
- **THEN** on restart the remote record is unchanged, the worker re-plans the pending entry, and the write proceeds once

#### Scenario: Crash mid-write with unknown result
- **WHEN** on restart the remote record shows a value different from both the prior and intended values
- **THEN** the worker preserves the remote value, records a conflict and does not overwrite it

### Requirement: Report run outcomes and keep accounts private
Each run SHALL log counts for discovered, matched, changed, skipped, conflicted, stale, unresolved and failed entries, redact prompts, credentials and full records, and count a model as synced only when all requested outputs are current and verified. A model missing a required native meter SHALL be `partial`. Missing models SHALL be marked stale only after repeated healthy confirmation, and saved records SHALL never be deleted or disabled automatically.

#### Scenario: Provider outage retains last verified values
- **WHEN** a provider returns HTTP 429 or lists zero models temporarily
- **THEN** the worker keeps the saved control, marks stale only after repeated healthy-confirmed absence, and performs no removal or disabling

#### Scenario: Partial when native meter required
- **WHEN** `features.require_native_context_display: true` and only a text description (not top-level `context_length`) is available
- **THEN** the run reports the model as `partial` rather than `synced`

#### Scenario: Run log has no secrets
- **WHEN** a cycle completes with errors
- **THEN** the log output contains counts and model IDs only, with no API key, prompt text or complete model JSON

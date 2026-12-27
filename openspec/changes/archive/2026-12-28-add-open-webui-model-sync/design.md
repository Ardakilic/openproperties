# Design

## Context

See `proposal.md` for motivation. Current state and constraints that shape the approach:

- This repository is an empty OpenSpec scaffold. `git remote` is `git@github.com:Ardakilic/openproperties.git`, so the Go module path is `github.com/Ardakilic/openproperties` and the GHCR image is `ghcr.io/ardakilic/openproperties` (lowercased). `openspec/config.yaml` uses `schema: spec-driven` with no extra context/rules, and there are no existing specs or changes.
- Target Open WebUI is the latest release `v0.14.3` (published 2026-12-18, verified via the GitHub release API). Native model controls exist since v0.12.0 and the chat context breakdown since v0.14.0.
- Verified Open WebUI v0.14.3 upstream source behavior (tag `v0.14.3`, commit `dd63cdd5ee11`):
  - `GET /api/models?refresh=true` (main.py:870) calls `get_all_models(refresh=True)`, which clears `openai.get_all_models` / `ollama.get_all_models` caches and Redis `BASE_MODELS_CACHE_KEY` (utils/models.py:120-150). OpenAI provider rows are merged in `routers/openai.py:get_merged_models` as `{**model, 'name': ..., 'owned_by': 'openai', 'connection_type': ..., 'provider': ..., 'urlIdx': idx}`, so upstream provider fields are **top-level**. The duplicate nested `openai` object present in v0.14.0/v0.14.1 (`'openai': model`) was removed in v0.14.2 (release note: 211 KB -> 111 KB). Prefix `prefix_id` is prepended to `id` and `name` as `f'{prefix_id}.{id}'` (openai.py:712-715).
  - `public_model_params` (utils/models.py:34-56) keeps only `model_controls` (`label`, `description`, `default`, `display`, and option `label`s), `compact_token_threshold`, `function_calling`. Option `params` are stripped from `GET /api/models` / `/api/v1/models`.
  - `GET /api/v1/models/all` (routers/models.py:361) is admin-only (`get_admin_user`, HTTP 401 for non-admin) and returns `list[ModelModel]` with full `params` and `meta` (`ModelModel` at models/models.py:224).
  - `GET /api/v1/models/model?id=...` (routers/models.py:866) returns `ModelAccessResponse` including `write_access`; for an admin with default `BYPASS_ADMIN_ACCESS_CONTROL=true` it returns full params. `BYPASS_MODEL_ACCESS_CONTROL` defaults to `False` (env.py:879).
  - `POST /api/v1/models/create` (routers/models.py:412) takes `ModelForm`: required `id` (no whitespace, <=256 chars), `name`, `meta`, `params`; optional `base_model_id` (null = override on the live base model with the same ID), `access_grants` (None/[] = private), `is_active` (default True), `commit_message`. `ModelMeta` has `extra='allow'` and fields including `description`, `capabilities`, `i18n`, `knowledge`, `voice_avatar`, `profile_image_url`, `background_image_url`. `ModelControl` requires `label` (non-blank) and `options` (min 1); each option needs non-blank `label` and a `params` dict; `display` is `menu` (default) or `slider` (>=2 options); `default` must name an option ID; control key regex is `^(?!(?:constructor|prototype)$)[a-zA-Z][a-zA-Z0-9_-]*$`.
  - `POST /api/v1/models/model/update` (routers/models.py:1277) takes the same `ModelForm`; `_write_model` excludes `access_grants` from the update data and does not replace existing grants. `_check_model_controls` (routers/models.py:82-94) rejects controls for pipe/router models with HTTP 400. `_write_model` guards on `Model.version_id` and raises HTTP 409 `{"code":"version_conflict"}` on mismatch (models.py:359).
  - `GET /openai/models/{url_idx}` (routers/openai.py:836) is admin-only (401 otherwise), reads `f'{url}/models'` with the stored provider key and returns the raw upstream list without prefix. `GET /openai/config` (routers/openai.py:506) returns `OPENAI_API_KEYS` in plaintext, so routine discovery must not call it.
  - `POST /api/v1/models/sync` (routers/models.py:822) deletes saved models omitted from the request; the worker must not use it.
  - Chat payload: `apply_model_controls` (utils/payload.py:21-35) validates that the selected option exists and merges the option's `params` into `custom_params`; `apply_params_to_form_data` deep-merges `custom_params` into the outgoing body. `reasoning_effort`, `reasoning` and `thinking` are not stripped. A removed selected option returns HTTP 400 (`Model control <key>: the selected option is no longer available.`). `params.model_controls` is stripped by `remove_open_webui_params`.
  - Native context meter: `getContextWindow` in `src/lib/components/chat/Chat.svelte:465` reads `(model?.openai ?? model)?.context_length`; `StatusDetails.svelte:126` displays `context_window` in the chat status breakdown; `ProviderDetails.svelte:25-33` reads `entry.openai ? entry.openai : entry` and `source.context_length` / `provider.context_length`. The server `get_chat_context_usage` (utils/context_compaction.py:291-313) returns no `context_window`. `meta.description` is shown in the model selector as an info icon tooltip (`ModelItem.svelte` via `resolveLocalizedModelDescription`) and on the new-chat placeholder (`Placeholder.svelte:135-137`, 2-line clamp).
  - Compaction threshold: `params.compact_token_threshold` (utils/context_compaction.py:270) is clamped by `token_cap`: `min(configured_threshold or global_threshold, global_cap)`.
  - Admin model config endpoint: `GET /api/v1/configs/models` (routers/configs.py:742, admin-only) returns `ModelsConfigForm` including `DEFAULT_MODEL_PARAMS` (stored at `models.default_params`).
- Verified provider shapes (26 Dec 2026 live public responses; DeepSeek and Z.ai require keys, so official docs and models.dev were used for them):
  - OpenRouter `GET https://openrouter.ai/api/v1/models` (HTTP 200 without auth, 495 models): every entry has `context_length`; 385 have `reasoning` (keys `mandatory`, `default_enabled`, `supported_efforts`, `default_effort`, `persistent`, `supports_max_tokens`); 110 have no `reasoning` key; 280 have `supported_efforts` (descending, subset of `max,xhigh,high,medium,low,minimal,none`); 105 have `reasoning` but omit `supported_efforts`; no live entry has explicit `supported_efforts: null`. `z-ai/glm-5.3`: `context_length 1048576`, `reasoning {mandatory:true, default_enabled:true, supported_efforts:[max,high,low], default_effort:max}`. `deepseek/deepseek-v4.1-flash`: `context_length 1048576`, `reasoning {mandatory:false, default_enabled:true, supported_efforts:[max,high,low,none], default_effort:high}`. `/api/v1/models/{author}/{slug}/endpoints` exists (47 endpoints for glm-5.3) but per-model calls are disabled in release 1.
  - OpenCode `GET https://opencode.ai/inference/v1/models` (HTTP 200, 145 models; same shape on `/inference/openai/v1/models` and legacy `/zen/v1/models`): `type` (93 chat, 12 embedding, 7 image, 6 speech, 7 transcription, 11 video, 7 decision, 2 realtime), `limit.context/input/output`, `capabilities.reasoning` (`supported`, optional `toggle`, `effort`, `default`), `api` map (`chat-completions` for 28 chat models, `messages` for 19, `responses` for 36, `generate-content`/`interactions` for 10), `recommended_api`, `modalities`. 49 models have `reasoning.supported=true` with no controls, 13 have `toggle=true` without effort, 82 have `effort`. Docs: `https://opencode.ai/docs/console/api/models.md` and `https://opencode.ai/docs/console/api/inference.md` (every API serves every paid/Go text model; Console translates otherwise).
  - DeepSeek `GET https://api.deepseek.com/models` (401 without key). Official docs `https://api-docs.deepseek.com/api/list-models/`: `context_window` 1048576, `max_output_tokens` 393216, `input_modalities`, `output_modalities`, `effort.supported_levels` `[low,high,max]`, `effort.default_level` `high`; Chat Completions uses `thinking.type` (`enabled`/`disabled`) and `reasoning_effort` (`none` disables; `low`/`high`/`max`; default `high`); the Responses API uses `reasoning.effort` (`none/low/high/max`), a different structure.
  - Z.ai `GET https://api.z.ai/api/paas/v4/models` and the coding-plan path return 401 without a key (every path does). Official docs `https://docs.z.ai/api-reference/llm/chat-completion` and `https://docs.z.ai/guides/capabilities/thinking`: GLM-5.3, GLM-5.3-Flash and GLM-5.4 force thinking (`thinking.type: disabled` errors) and accept `reasoning_effort` `low|high|max` (default `max`); GLM-5.2 supports the toggle and `reasoning_effort` `high|max`; GLM-4.7 forces thinking. models.dev has provider keys `zai` and `zai-coding-plan` (the latter has glm-5.3, glm-5.3-flash, glm-5.4 with identical limits and efforts).
  - models.dev `https://models.dev/api.json` (HTTP 200, ~7.2 MB raw, ~0.8 MB gzip, 330 providers, ETag with `If-None-Match` -> 304 supported): provider map `{id,name,api,doc,env,npm,models}`; model fields include `id`, `name`, `description`, `reasoning` (bool), `reasoning_options` (`[{type: "toggle"|"effort"|"budget_tokens", values?, min?, max?}]`), `modalities`, `limit.context/input/output`, `status` (`active`/`beta`/`deprecated`), `provider` (OpenCode entries have `{npm, api}`), `release_date`, `last_updated`. Example: `openrouter` `z-ai/glm-5.3` limit 1,048,576 vs `zai` `glm-5.3` limit 1,000,000; `deepseek` has `deepseek-flash` and `deepseek-v4-pro` active; OpenCode models in models.dev have no top-level `api` field, while the live inference list carries `api`.
- Verified tooling:
  - Go latest stable is `go1.27.5` (downloaded into a temp dir for experiments because Go is not installed locally). `modernc.org/sqlite v1.64.0` (requires Go >= 1.26.0) built and ran pure-Go (`CGO_ENABLED=0`) for `linux/amd64` and `linux/arm64`, and created/SELECTed a SQLite DB via `file:...?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)`. `golang.org/x/tools v0.54.0` and `gopkg.in/yaml.v3 v3.0.1` are available; `go.yaml.in/yaml/v4 v4.0.0` also exists.
  - `go tool cover -func` formats totals with `%.1f` and `percent()` returns `100.0*covered/total` with `total=1` when zero (verified in Go 1.27.5 source and by running it): 8,999/10,000 prints `90.0%`, confirming that text summaries cannot drive the gate.
  - `golang.org/x/tools/cover.ParseProfiles` merges duplicate source ranges and sums counts (verified: duplicate `1.1,2.2 5 1` + `5 0` became one block with NumStmt 5 and Count 1).
  - `go test -coverpkg=./...` includes packages with no test files as zero-count blocks, but expected-package presence should still be checked against `go list` because a package with no statements test coverage would otherwise be invisible.
  - Docker: Docker 29.10.2 (OrbStack, arm64), Compose v5.8.1, buildx v0.39.1, `linux/amd64` and `linux/arm64` builders available; `golang:1.27.5-alpine` and `alpine:3.25` images exist. Local Go, golangci-lint and actionlint binaries are not installed on this developer machine.
  - Latest GitHub Action releases verified on 26 Dec 2026 (pin to full SHAs with version comments): `actions/checkout v7.0.1` `3d3c42e5aac5ba805825da76410c181273ba90b1`; `actions/setup-go v7.1.0` `d8cbb8045d7f43706b9177cceb36c1f91a6644d5`; `docker/setup-buildx-action v4.4.1` `f87e5991a6d7451dcb8d9637bfbc97413f497069`; `docker/build-push-action v7.4.0` `c3c9e263c25d99ce0380d002d59b67737d91b0dc`; `docker/login-action v4.8.0` `8aa5831fb8d48d8f76594c7ddde61ae58019f550`; `docker/metadata-action v6.2.0` `dc802804100637a589fabce1cb79ff13a1411302`; `golangci/golangci-lint-action v10.0.0` `7ea8a6a1a5d2fe712d3dd4b2c555144a110eb5b6`; `rhysd/actionlint v1.7.12` `914e7df21a07ef503a81201c76d2b11c789d3fca`; `actions/upload-artifact v7.0.2` `cf430e030ddbb5b0abf93d22962f4752f3646cd9`. `golangci-lint v2.16.0` is the latest release.
  - OpenSpec CLI 2.4.2 is installed; schema `spec-driven`; strict validation requires a `## Purpose` of at least 50 characters per new capability, requirement text of at most 500 characters, and at least one scenario with `WHEN`/`GIVEN` and `THEN` steps.
- Not verified in this environment: the actual deployed Open WebUI version and connection prefixes (no running instance was reachable at `http://localhost:8080`, and no deployment config exists in this repository or sibling repos); live DeepSeek/Z.ai model list payloads without credentials; and the contents of `open-webui-model-sync-prompt.md`, which is not in the repository.

## Goals / Non-Goals

**Goals:**
- Deliver a single Go worker (`github.com/Ardakilic/openproperties`) with separated packages so every behavior is testable without a live Open WebUI instance: config, Open WebUI client, provider adapters, catalog cache, reconciliation, SQLite store, scheduler, CLI.
- Provider-first field resolution; catalog fallback only for unknown fields, with a 24-hour cached `api.json`.
- Native `params.model_controls.catalogThinking` menu management with safe read-modify-write, readback verification, ownership records and manual-conflict preservation.
- Context display via empty `meta.description` or managed control help text, while honestly reporting native meter limitations.
- Multi-platform Docker image, hardened Compose deployment, two workflows (`ci.yml`, `publish-ghcr.yml`), and an exact aggregate 90% Go statement coverage gate with its own tested checker.
- Complete documentation for installation, configuration, troubleshooting and rollback.

**Non-Goals:**
- Any change to the chat request path, mounting Open WebUI's database, or a reverse-proxy response transformer for the native meter.
- Per-model upstream provider requests or storing upstream provider credentials (disabled in release 1).
- Multiple replicas, Redis queue, webhook receiver, or a four-table audit schema.
- Managing vision or compaction unless their feature flags are explicitly enabled.
- Actual publication to GHCR from this planning/implementation session (workflows are created and tested locally; real publication happens on an authorized push to `main`).
- Automatic access-control changes for created overrides beyond an explicit configuration option.

## Decisions

### D1. Module layout and entry point
- One module `github.com/Ardakilic/openproperties` at the repository root with these packages:
  - `cmd/model-sync/main.go` — minimal `main` calling `os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))`.
  - `internal/cli` — commands `serve`, `run`, `health`; flag parsing, exit codes, wiring dependencies.
  - `internal/config` — YAML loading, env overrides, validation, defaults, secret reading (`OWUI_KEY` / `OWUI_KEY_FILE`).
  - `internal/owui` — typed Open WebUI HTTP client for `GET /api/models?refresh=true`, `GET /api/v1/models/all`, `GET /api/v1/models/model?id=`, `POST /api/v1/models/create`, `POST /api/v1/models/model/update`, `GET /api/models`, `GET /api/v1/configs/models`, and the optional `GET /openai/models/{url_idx}`; retry/backoff, `Retry-After`, redaction, error classification.
  - `internal/providers` — adapter registry (`openrouter`, `opencode`, `deepseek`, `zai`) parsing live rows and catalog facts into a `ModelFacts` struct; per-adapter control compilation with strict whitelisted parameter shapes; embedded sanitized fixtures under `internal/providers/testdata/` and `internal/owui/testdata/`.
  - `internal/catalog` — models.dev `api.json` cache: 24-hour TTL, conditional GET (`ETag`/`If-None-Match`), validation, atomic temp-file-plus-rename replacement, in-memory lookup, stale flag.
  - `internal/reconcile` — pure planner: joins live inventory, saved records and SQLite state into per-model decisions (create/update/skip/conflict/stale/partial/error), apply allowlist/all-mapped policy, max writes, mass-change guard, description/help-text generation, canonical JSON fingerprints, run summary counts.
  - `internal/store` — SQLite (`modernc.org/sqlite`) with the `model_state` schema, embedded migrations, pending-write protocol, queries.
  - `internal/scheduler` — timer loop, run coalescing, heartbeat file, graceful shutdown.
  - `internal/covercheck` and `cmd/covercheck` — coverage checker and its tests.
- Rationale: thin entry point, pure planning separated from IO, deterministic testability, no web framework.
- Alternatives: a single `main` package (rejected: harder to test and violates the requested separation); an ORM (rejected: one table, `database/sql` is simpler and reduces dependencies).

### D2. Open WebUI API contracts (v0.14.3)
- Discovery: `GET /api/models?refresh=true` once per cycle, then `GET /api/v1/models/all` once per cycle. Do not call `/openai/config`. Optional secondary `GET /openai/models/{url_idx}` only for connection keys in `extra_list_connections`; resolve `urlIdx` fresh each run from the live list, and intersect raw upstream IDs with the live eligible inventory.
- Saved-record pre-read: `GET /api/v1/models/model?id=<urlencoded>` immediately before any write; require `write_access == true` and complete `params`. Build the full payload from the re-read record preserving `id`, `base_model_id`, `name`, `meta` and `params` (changing only owned paths), `is_active`; omit `access_grants` on update so grants stay untouched; add `commit_message` (for example `model-sync: update catalogThinking`) to help history.
- Creation: `POST /api/v1/models/create` with `id`, `base_model_id: null`, `name` = live row `name` (or ID), `meta` with only owned description if applicable (else `{}`), `params` with only owned `model_controls.catalogThinking` (and owned description), `is_active: true`. Omit `access_grants` unless the config field `new_model_access_grants` (default `[]`) is non-empty; include it only when non-empty. Skip creation when no eligible native field is to be set.
- Verification: after write, `GET /api/v1/models/model?id=...` and compare owned fields to intended canonical values; after a changed batch, `GET /api/models` to check public control label and option IDs (option `params` are stripped by `public_model_params`).
- Auth: `Authorization: Bearer <key>` with the trimmed key from `OWUI_KEY` if set, else the content of `OWUI_KEY_FILE`.
- Error handling: HTTP 401/403 -> permission error for the run, no writes, report; HTTP 409 -> re-plan from a fresh read once; HTTP 429/5xx/network errors -> retry with exponential backoff and jitter, honoring `Retry-After` (seconds or HTTP-date), max 4 attempts, then mark run error and retain prior data. Error messages are truncated and never include request headers or keys.
- Rationale: matches verified v0.14.3 routes, payload fields and error codes, and avoids the destructive `/api/v1/models/sync`.

### D3. Provider-first resolution and precedence
- Join key: for each live row whose ID starts with `<prefix>.`, strip exactly `<prefix>.` and key by `(connection_key, upstream_id)`. Collisions (two connections mapping to one Open WebUI ID, or an Open WebUI ID already stored with another route) are skipped and reported.
- Evidence order per field:
  1. Explicit local restrictions/shape for the adapter and serving protocol (OpenRouter mandatory => no Off; DeepSeek Chat Completions only; OpenCode only `type: chat` and chat-completions protocol; Z.ai per-family rules).
  2. Serving provider payload fields from the refreshed live list (top-level first; nested `openai` fallback only when top-level field absent).
  3. models.dev entry `[<catalog>].models[<upstream_id>]` for still-unknown fields only (`limit.context/input/output`, `modalities`, `reasoning`, `reasoning_options`).
- Per-field status: `known`, `unsupported` (explicitly prohibited/absent by protocol semantics), `unknown` (provider answered with no data and catalog has no entry), `error` (transient failure). Only `known` values are written; `unsupported` never gets an option; `unknown`/`error` skip that field/control and are reported.
- Catalog usage: consult only when at least one required field is unknown or previously catalog-sourced; never override explicit prohibitions; never promote non-live models; skip the catalog entirely when provider data suffices (zero HTTP calls to models.dev in that case).
- Adapter field mapping:
  - **openrouter** (`catalog: openrouter`):
    - context: `context_length` (int > 0).
    - max output: `top_provider.max_completion_tokens` if present, else catalog `limit.output` if unknown.
    - modalities: `architecture.input_modalities`.
    - reasoning: absent `reasoning` -> unsupported (no control). If present: `mandatory` bool, `default_enabled` bool, `default_effort` string. `supported_efforts`:
      - array: options for each level in given order (descending), dropping `none` as a level; Off is allowed only when `mandatory` is not true (and `mandatory` is never true when `none` is listed — verified 0/495); Off params `{"reasoning":{"enabled":false}}`; level params `{"reasoning":{"effort":"<level>"}}`; no reasoning token budget combined with levels; record `default_effort` and `default_enabled` in observations and omit `default` from the control (Open WebUI's Default behavior stays in force).
      - `null`: gateway accepts all documented levels (`minimal`, `low`, `medium`, `high`, `xhigh`, `max`) minus any disallowed by `mandatory`; not observed live (0/495) but documented, so implement it.
      - omitted: no effort selector per OpenRouter docs; record `mandatory`; do not synthesize an On/Off control from the boolean alone.
  - **deepseek** (`catalog: deepseek`, Chat Completions protocol only):
    - context: `context_window`; max output: `max_output_tokens`; input modalities: `input_modalities`.
    - reasoning: `effort.supported_levels` and `effort.default_level`; if absent, use models.dev `reasoning_options` (effort values, toggle).
    - Off: `{"thinking":{"type":"disabled"}}`; level: `{"thinking":{"type":"enabled"},"reasoning_effort":"<level>"}`. Omit Off if the model is forced-thinking (provider/catalog says no toggle). Connections with `api_type: responses` are skipped as an unsupported protocol (the Responses API uses a different structure).
  - **opencode** (`catalog: opencode`):
    - Only `type == "chat"` entries. Protocol: require `api` object and `api["chat-completions"] != null`; if `api` is absent or lacks `chat-completions`, skip control generation and record unsupported protocol.
    - ID-only items (no `limit`/`capabilities`) mean a metadata outage: record unknown, keep prior verified data, mark stale.
    - context: `limit.context`; input: `limit.input`; max output: `limit.output`; modalities: `modalities.input` (image/*).
    - reasoning: `capabilities.reasoning`: `supported == false` -> unsupported; `effort` array -> levels; `toggle == true` -> Off allowed; `default` `{type:"effort", value}` -> record only. If neither effort levels nor toggle -> no control.
    - Wire mapping: level -> `{"reasoning_effort":"<level>"}`; Off (only when `toggle` is true) -> `{"reasoning_effort":"none"}`. Evidence: models.dev OpenCode model TOMLs reference `reasoning_effort = low|high|max` and `reasoning_effort = none` for turning reasoning off; for GLM-5.3-style forced models no toggle is reported so no Off is generated.
  - **zai** (`catalog: zai` or `zai-coding-plan`):
    - The provider list carries no verified metadata, so the matching catalog entry is the normal source; `zai-coding-plan` stays a separate provider key (all three of its models currently match `zai`).
    - context/output/modalities from `limit.*`/`modalities`.
    - `reasoning_options`: `effort` values -> levels with `{"reasoning_effort":"<level>"}`; `toggle` -> Off with `{"thinking":{"type":"disabled"}}`. Forced-thinking models (no `toggle`, e.g. GLM-5.3, GLM-5.3-Flash, GLM-5.4) get no Off and send no `thinking` key with a level (thinking is on by default per Z.ai docs). Family rules are therefore data-driven from the entry, with explicit tests for GLM-5.3/5.3-Flash/5.4 (no Off, low/high/max), GLM-5.2 (toggle + high/max), and GLM-4.7/4.5/5/5.1/5-turbo (toggle only).
- `Meta.capabilities.vision`: written only when `features.manage_vision: true` and image modality is known; otherwise left alone. `manage_compaction: true` computes `min(input_limit or context, context - reply_reserve - safety_margin)` capped by `compaction_global_cap` (default 80000, matching Open WebUI's default token threshold), skipping invalid/non-positive results, and writes `params.compact_token_threshold`; never writes `max_tokens`/`num_ctx`. `reply_reserve` defaults to 32768 and `safety_margin` to 8192, both configurable. Both flags default to false and are tested.
- Rationale: provider data is authoritative for the serving endpoint; the catalog fills only gaps. Route-specific mappings prevent applying one GLM/DeepSeek rule to another serving route (for example GLM-5.3 is 1,048,576 on OpenRouter and 1,000,000 on Z.ai).

### D4. Owned control schema and reconciliation
- Owned key: `params.model_controls.catalogThinking` (`label: "Thinking"`, `display: "menu"`). Option IDs: `off` (when allowed) followed by level IDs in descending provider order (`max`, `xhigh`, `high`, `medium`, `low`, `minimal`). Labels: `Off`, `Max`, `Extra high`, `High`, `Medium`, `Low`, `Minimal`. The `default` field is not emitted in release 1 so Open WebUI's Default behavior stays in force; provider defaults are stored in `observed_json`.
- Option ordering is significant in Open WebUI's UI (it iterates object entries). Go maps serialize alphabetically, so the worker serializes option keys in the desired order using an ordered JSON representation and compares semantically (decoded maps) for diffs.
- Reconcile decision table (per owned field):
  - no ownership + absent + known -> fill, verify, record `managed_json` with `original: {present:false}`, `last_applied`, `verified_at`.
  - no ownership + populated -> preserve, report skipped/conflict (never claim a pre-existing field).
  - owned + current equals `last_applied` + desired equal -> skip write; refresh provenance if source changed.
  - owned + current equals `last_applied` + desired different -> update only that path, verify, update `managed_json`.
  - owned + current differs from `last_applied` -> preserve, status `conflict`, no write.
  - owned + failure -> keep, flag `stale`.
  - owned + explicitly unsupported -> remove only the invalid owned option (or the entire owned control if unsupported), log affected models, never reinterpret an option ID as another effort.
- First-encounter protection: skip generation when a saved record already has a control at `catalogThinking`, a `custom_params`/control or model param that drives the same provider fields (`reasoning`, `reasoning_effort`, `thinking`), or when global `DEFAULT_MODEL_PARAMS` from `GET /api/v1/configs/models` contains conflicting nested reasoning parameters. If the global config request fails, log a warning and continue? Decision: treat a failed global-defaults lookup as unknown and continue with provider-only planning while logging a warning, because global defaults are typically empty; record the limitation in logs.
- Write cap and mass-change guard: at most `max_writes_per_run` (default 25) model writes per cycle; remaining models are reported skipped. Abort the affected writes and report if more than half of previously owned models (at least 5 models) would lose an option or a whole control in one pass.
- Pending-write protocol:
  1. Plan from snapshot; before each write re-read the record (`GET /api/v1/models/model?id=`); if it changed since planning, re-plan or skip.
  2. Compute the desired full record by modifying only owned paths.
  3. Commit `pending_json` in SQLite (`{op: "create"|"update", intended: {owned paths}, prior: {present, value per owned path}, observed_updated_at: ...}`).
  4. Issue the HTTP create/update. On 409 -> re-plan. On timeout -> leave pending and resolve by readback.
  5. Read back the saved record and compare owned paths to intended values. If equal -> transactionally write `managed_json`, clear `pending_json`, set status (`synced`, or `partial` when a required output such as the native meter is missing) and `last_verified_at`. If mismatch -> record error/partial; do not mark synced.
  6. Restart recovery: for every row with non-null `pending_json`, read the remote record: owned fields equal intended and Open WebUI model history shows a worker commit at/after `started_at` -> finalize; equal prior -> re-plan; equal intended without a worker commit (operator saved the same value) -> conflict and preserve; otherwise conflict. A permission rejection after an earlier ambiguous attempt (network/read error or retried 429/5xx) never clears `pending_json`.
- Dry run: computes and logs the plan, may update `observed_json`, but never writes `pending_json`/`managed_json`/status `synced` and never calls create/update.

### D5. models.dev catalog cache
- Files: `<state_dir>/catalog.json` and `<state_dir>/catalog.meta.json` (or one envelope file) storing `fetched_at` (UTC epoch), `etag`, `last_modified`, `stale` flag and the validated JSON. Replace atomically via temp file in the same directory, fsync, rename.
- TTL: `catalog_ttl` (default 24h). Fresh -> no network. Expired and needed -> one conditional GET (`If-None-Match`/`If-Modified-Since`); 304 -> refresh timestamp; 200 -> validate then replace; error -> keep old, set stale, log once per cycle, no per-model retries.
- Validation: top-level JSON object; each entry an object with a `models` object; non-empty provider map; the requested provider key must exist or the model is simply unknown. Reject empty/truncated responses.
- Only read `limit.context`, `limit.input`, `limit.output`, `modalities`, `reasoning`, `reasoning_options`. Treat catalog strings as data only; never follow catalog URLs (`provider.api`, `doc`) or copy arbitrary fields into outgoing params.

### D6. SQLite schema and storage
- Path: `<state_dir>/sync.sqlite3` (`/data/sync.sqlite3` in Compose). DSN: `file:<path>?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)`. Limit to one open connection in the single worker to serialize writes.
- Schema: exactly the plan's `model_state` table:
  ```sql
  CREATE TABLE IF NOT EXISTS model_state (
      instance          TEXT NOT NULL,
      connection_key    TEXT NOT NULL,
      upstream_id       TEXT NOT NULL,
      owui_id           TEXT NOT NULL,
      observed_json     TEXT NOT NULL DEFAULT '{}',
      managed_json      TEXT NOT NULL DEFAULT '{}',
      pending_json      TEXT,
      status             TEXT NOT NULL DEFAULT 'pending',
      last_seen_at      INTEGER NOT NULL,
      last_checked_at   INTEGER NOT NULL,
      last_verified_at  INTEGER,
      last_error        TEXT,
      PRIMARY KEY (instance, connection_key, upstream_id),
      UNIQUE (instance, owui_id)
  );
  ```
- Migrations: embedded SQL files under `migrations/` (for example `0001_init.sql`) tracked with SQLite `PRAGMA user_version`, applied inside a transaction at startup.
- JSON contents: `observed_json` per field `{status, value, source, observed_at}` for `context`, `input`, `output`, `modalities`, `reasoning`, `default_effort`, `default_enabled`, `native_context_length`, `catalog`. `managed_json` per owned path `{original: {present: bool, value: any}, last_applied: any, source: string, verified_at: int}`. `pending_json` only while a write is in flight: `{op, intended, prior, started_at}`. Never store keys, prompts, unrelated metadata or full records.
- Status values: `pending`, `synced`, `partial`, `skipped`, `conflict`, `stale`, `error`.
- Heartbeat: `<state_dir>/heartbeat.json` written by the scheduler at startup, after each cycle, and at least every 60 seconds while alive, with `updated_at` (UTC epoch), `poll_interval_seconds`, `last_run_started_at`, `last_run_finished_at`, `last_run_status`. The `health` command reads it and checks freshness with a fixed staleness window of 5 minutes (the scheduler writes every 60 seconds). Upstream failures remain visible in logs, the run report and `last_run_status`, but do not make a live scheduler unhealthy.

### D7. Scheduler and CLI
- `serve`: runs a loop that executes a cycle immediately, then uses `time.Ticker(poll_interval)` with a mutex/atomic guard to coalesce ticks while a cycle is running (a skipped tick logs `coalesced`). Inside a cycle, transient Open WebUI errors retry with exponential backoff (1s, 2s, 4s, 8s, capped, with jitter) and honor `Retry-After`. `SIGINT`/`SIGTERM` cancels the context; the loop stops, closes SQLite and returns exit code 0.
- `run`: executes one cycle and exits 0 if the cycle completed (including per-model conflicts/skips/partials), non-zero on config errors, missing secret, auth/permission failure, apply-mode fail-closed, or if the Open WebUI discovery/saved inventory request failed after retries. It is used for local testing and scripting.
- `health --state-dir <dir>`: reads `heartbeat.json`; exit 0 if present and fresh, non-zero otherwise. No network calls, no config needed.
- Default config path: `/etc/model-sync/config.yaml`; flags support `--config`, `--state-dir` (health).
- Logging: `log/slog` text handler to stdout with model IDs, statuses and counts; never log bodies, headers, keys or prompts. Full record bodies are never logged.
- Exit codes: 0 success; 1 runtime/upstream failure; 2 configuration/CLI usage error.

### D8. Context display
- Format: `Context 1,048,576 tokens` when only context is known; `Context 1,048,576 tokens · Max output 393,216 tokens` when both are known; grouping with commas.
- Empty description: if `features.context_description_if_empty` and saved `meta.description` is absent/null/whitespace -> write generated text. If existing description is non-empty -> preserve it and, if `features.context_help_on_managed_controls` and the worker manages/generates `catalogThinking`, write the capacity text into `catalogThinking.description`. If neither applies, keep the limit in SQLite and report that no display field is available.
- Ownership applies to generated description text and control description just like option params. If an operator edits them, preserve and report a conflict. If a later provider response supplies its own description, withdraw only an unchanged generated override after verifying fallback behavior.
- Native meter detection: report `native_meter: true` only when the live row has top-level `context_length` (or `openai.context_length`). Never write `meta.context_length`. With `features.require_native_context_display: true`, missing -> model status `partial`.
- Visibility note: these writes create/update a saved override; the model's visibility follows Open WebUI access control (private unless shared). `new_model_access_grants` can specify explicit grants for newly created overrides; existing grants are preserved on update.

### D9. CI, coverage checker and workflows
- Coverage checker (`cmd/covercheck`, `internal/covercheck`):
  - Input: `--profile .artifacts/coverage.out`, `--expected packages.txt` (generated with `go list -f '{{if or .GoFiles .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./...`), `--min 90`.
  - Implementation: `golang.org/x/tools/cover.ParseProfiles` (merges duplicate blocks per file and sums counts; verified). For each profile block: `total += b.NumStmt`; if `b.Count > 0` then `covered += b.NumStmt`. Require `total > 0` and `covered*100 >= min*total` (integer arithmetic). Print `covered=<n> total=<n> percent=<x.xx>%` and pass/fail.
  - Expected packages: derive packages from profile file names by matching each expected package import path as a prefix of a profile `FileName` (`<importpath>/...`); fail naming any expected package with zero blocks.
  - Tests with separate fixtures for 8,999/10,000 (fail at 89.99%), 9,000/10,000 (pass), 9,001/10,000 (pass), 0/0 (fail), duplicate ranges (merged once), unequal package sizes (aggregate vs average), missing expected package, malformed/empty/missing profile, and exactly-90 percentage with non-round totals.
- `make ci` target runs scripts in `scripts/ci/` with `set -eu`:
  - `check-mod.sh`: `go mod verify`; save checksums of `go.mod`/`go.sum`, run `go mod tidy -diff`, fail if exit non-zero, and fail if the checksum files changed. (Verified: `go mod tidy -diff` exits 0 clean and 1 dirty without writing.)
  - `check-fmt.sh`: run `gofmt -l .`; fail on tool error or any output; print offending files. `make fmt` runs `gofmt -w .` separately.
  - `lint.sh`: `go vet ./...`; `golangci-lint run ./...`; `go build ./...`.
  - `test-cover.sh`: exact command from the plan:
    ```bash
    set -eu
    mkdir -p .artifacts
    rm -f .artifacts/coverage.out
    go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...
    go tool cover -func=.artifacts/coverage.out
    go list -f '{{if or .GoFiles .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./... > .artifacts/packages.txt
    go run ./cmd/covercheck --profile .artifacts/coverage.out --expected .artifacts/packages.txt --min 90
    ```
  - `workflows.sh`: run `actionlint` on both workflow files; run Compose config validation with a dummy secret and local test tag.
  - `smoke.sh`: build the image locally (buildx), start a local fixture Open WebUI HTTP server, run the worker container in dry-run against it with a temp volume and secret, assert health passes, volume files exist, logs show a dry-run report and the fixture recorded zero create/update/sync POSTs; stop and remove containers/volumes.
- `.github/workflows/ci.yml`:
  - `on: [pull_request, workflow_call]`; top-level `permissions: {contents: read}`.
  - Job `checks` on `ubuntu-latest`: checkout pinned `actions/checkout@<sha> # v7.0.1`; `actions/setup-go@<sha> # v7.1.0` with `go-version-file: go.mod` and `cache: true`; install pinned `golangci-lint v2.16.0` (via `golangci/golangci-lint-action@<sha> # v10.0.0` with `install-only: true` + `version: v2.16.0`, or `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0`); install pinned actionlint (`go install github.com/rhysd/actionlint/cmd/actionlint@v1.7.12` or download release); run `make ci`; upload `.artifacts/coverage.out` as artifact with `actions/upload-artifact@<sha> # v7.0.2`.
  - No `push` trigger, no registry login, no publishing secrets.
- `.github/workflows/publish-ghcr.yml`:
  - `on: {push: {branches: [main]}}` (no path filter), top-level `permissions: {contents: read}`.
  - `checks`: `permissions: {contents: read}`; `uses: ./.github/workflows/ci.yml` (job-level reusable workflow call, no steps).
  - `publish`: `needs: checks`; `permissions: {contents: read, packages: write}`; checkout the triggering SHA (`actions/checkout` with `ref: ${{ github.sha }}`); login to `ghcr.io` with `docker/login-action` using `username: ${{ github.actor }}`, `password: ${{ secrets.GITHUB_TOKEN }}`; `docker/setup-buildx-action`; `docker/build-push-action` with `context: .`, `platforms: linux/amd64,linux/arm64`, `push: true`, `tags: ghcr.io/${{ lower repo }}:sha-${{ github.sha }}`, labels `org.opencontainers.image.source=https://github.com/${{ github.repository }}` and `org.opencontainers.image.revision=${{ github.sha }}`, `id: build`; `docker buildx imagetools inspect` the pushed tag and assert both `linux/amd64` and `linux/arm64` are present; export `digest: ${{ steps.build.outputs.digest }}` as job output. Lowercasing done in a step: `echo "IMAGE=ghcr.io/$(echo "${{ github.repository }}" | tr '[:upper:]' '[:lower:]')" >> "$GITHUB_ENV"`.
  - `promote`: `needs: publish`; `permissions: {contents: read, packages: write}`; `concurrency: {group: ghcr-promote, cancel-in-progress: false}`; login to `ghcr.io` again; resolve the current `main` tip from `https://api.github.com/repos/${{ github.repository }}/commits/main` with `Authorization: Bearer ${{ secrets.GITHUB_TOKEN }}`; inspect `${IMAGE}:sha-${tip}` with `docker buildx imagetools inspect --format '{{.Manifest.Digest}}'` (retrying briefly until the tip image exists), then `docker buildx imagetools create --tag ${IMAGE}:latest ${IMAGE}@${digest}` (no rebuild). After retagging, resolve the tip again and repeat if it moved, so a replaced pending promotion for the tip can never leave `latest` stale.
  - Do not use `always()` or `continue-on-error`. Use pinned SHAs with version comments.

### D10. Container deployment
- `Dockerfile`:
  - `# syntax=docker/dockerfile:1`
  - build stage `FROM golang:1.27.5-alpine AS build`; `WORKDIR /src`; `COPY go.mod go.sum ./`; `RUN go mod download`; `COPY . .`; `ARG TARGETOS TARGETARCH VERSION=dev`; `RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/model-sync ./cmd/model-sync`.
  - runtime `FROM alpine:3.25`; `RUN apk add --no-cache ca-certificates && addgroup -S -g 10001 app && adduser -S -D -H -u 10001 -G app app && mkdir -p /app /data && chown 10001:10001 /data`; `COPY --from=build /out/model-sync /app/model-sync`; `USER 10001:10001`; `WORKDIR /app`; `ENTRYPOINT ["/app/model-sync"]`.
  - The image prepares `/data` owned by 10001, so a fresh named volume mounted there is writable (verified with an Alpine test container as uid 10001 across container recreations). Bind-mount users must `chown 10001:10001`.
- `.dockerignore`: `.git`, `.github`, `.artifacts`, `secrets`, `data`, `.env*`, `*.sqlite3*`, `cover.out`, `openspec`, `open-webui-model-sync-plan.md`.
- `compose.yaml`: exactly the plan's service (image required from `MODEL_SYNC_IMAGE`, restart, init, read_only, tmpfs /tmp, cap_drop ALL, no-new-privileges, command, env `OWUI_URL`, `OWUI_KEY_FILE`, `SYNC_MODE`, secret `owui_key`, volumes `model-sync-data:/data` and `./config.yaml:/etc/model-sync/config.yaml:ro`, healthcheck `["CMD", "/app/model-sync", "health", "--state-dir", "/data"]`, `interval: 1m`, `timeout: 5s`, `retries: 3`, `start_period: 1m`; named volume and secret definitions).
- `compose.build.yaml`: sets `image: ${MODEL_SYNC_IMAGE:-model-sync:local}` and `build: {context: ., dockerfile: Dockerfile}` for local builds.
- `config.example.yaml`: the plan's sample configuration; `.gitignore` adds `config.yaml`, `secrets/`, `data/`, `.artifacts/`, `*.sqlite3*`. README explains `cp config.example.yaml config.yaml`.

### D11. Documentation
- README sections: Overview; Architecture/packages; Requirements (Open WebUI v0.14.3 reviewed, Go 1.27.5 for local build, Docker + Compose); Installation from GHCR (`docker pull ghcr.io/ardakilic/openproperties:sha-<full-sha>`, pulling by digest, private package `docker login ghcr.io`); Configuration reference for every YAML key (`instance`, `state_dir`, `poll_interval`, `catalog_ttl`, `max_writes_per_run`, `extra_list_connections`, `connections.<key>.{prefix,catalog,adapter}`, `apply_allowlist`, `apply_all_mapped_models`, `new_model_access_grants`, `features.*`) and environment variables (`OWUI_URL`, `OWUI_KEY`, `OWUI_KEY_FILE`, `SYNC_MODE`); Deployment (merging into existing Open WebUI Compose project or shared network, replacing `open-webui:8080`, volume/secret setup, `docker compose config --quiet`, `docker compose pull model-sync`, `SYNC_MODE=dry-run docker compose up -d model-sync`, logs); Rollout (dry-run -> pilot allowlist apply -> clear allowlist + `apply_all_mapped_models: true`); Behavior details (provider-first, catalog cache, owned key, conflicts, partial native meter, LLM access visibility warning, compaction/vision flags); Development (`make ci`, `make fmt`, `make test`); CI and GHCR publishing (workflow descriptions, acceptance checks); Troubleshooting (401/403 key permissions/endpoint restrictions, prefix/ID mapping, empty Model IDs setting, catalog stale, 409 conflicts, write cap, native meter partial, visibility); Rollback (set dry-run, restore previous digest with volume retained, restore owned fields from `managed_json`, Reset in admin UI for created overrides, backup `sync.sqlite3` and catalog files while stopped); Security notes.

## Risks / Trade-offs

- [Z.ai and DeepSeek live metadata unavailable without credentials] -> DeepSeek uses Open WebUI's refreshed provider list (which calls DeepSeek `/models`); Z.ai uses models.dev; unknown fields are never fabricated and are reported; sanitized fixtures and doc citations drive tests.
- [Open WebUI v0.14.2 removed the nested `openai` key] -> parser reads top-level first and falls back to `openai` only if top-level field is absent; fixtures cover both layouts.
- [Open WebUI public model list strips option params] -> verification uses the saved-record readback for params, and the public list only for label/option presence.
- [Native context meter unavailable for DeepSeek/OpenCode/Z.ai] -> report partial; default `require_native_context_display: false`; description/help text only; no response transformer in this change.
- [Model visibility when a private override is created] -> Open WebUI makes models private unless access is granted; default keeps private and warns; `new_model_access_grants` config allows explicit sharing; existing grants are untouched on update.
- [Race between re-read and write] -> HTTP 409 triggers re-plan; documentation asks to avoid concurrent bulk edits.
- [Disappearing options block users who selected them] -> max 25 writes per pass; mass-change guard aborts and reports; README tells users to pick Default or another option.
- [7.2 MB models.dev download] -> only when unknown fields need it, cached 24 h, conditional ETag, atomic replacement; skipped when provider data suffices.
- [Local tooling absent] -> CI installs Go, golangci-lint and actionlint; local `make ci` requires them installed (documented).

## Migration Plan

- No data migration (greenfield repository).
- Deploy:
  1. Push to `main` -> `publish-ghcr.yml` runs CI and publishes `ghcr.io/ardakilic/openproperties:sha-<full-sha>` (both platforms).
  2. Copy `config.example.yaml` to `config.yaml`, set real prefixes/allowlist; create `secrets/owui_key` with an admin Open WebUI API key (for example `install -m 600 /dev/null secrets/owui_key` then write the key), then make it readable by the runtime user: `sudo chown 10001:10001 secrets/owui_key` (Compose bind-mounts file-backed secrets with host ownership on native Linux; an unreadable secret exits 2 before any HTTP request); prepare the named volume (image owns `/data`).
  3. `docker compose config --quiet`; `SYNC_MODE=dry-run docker compose up -d model-sync`; review logs for planned changes, unresolved counts and meter notes.
  4. Back up Open WebUI's editable model records (admin UI export or DB backup) before first apply.
  5. `SYNC_MODE=apply` with `apply_allowlist` containing one model per route; verify a follow-up and a tool call if applicable; then clear the allowlist and set `apply_all_mapped_models: true`.
  6. Confirm the second unchanged cycle makes zero writes.
- Rollback:
  - Set `SYNC_MODE=dry-run` and recreate the service (stops scheduled writes).
  - To roll back the image, recreate with a previous image digest/tag and keep the named volume.
  - To restore owned fields: query `/data/sync.sqlite3` (`SELECT owui_id, managed_json FROM model_state`); for each owned path where the current Open WebUI value still equals `last_applied`, restore `original` (`present:false` -> remove the key; otherwise set the original value) via the admin UI or `POST /api/v1/models/model/update`. For overrides created by the worker, review the record before using Reset/Delete in the admin UI.
  - Backup/restore: stop the container, copy `sync.sqlite3`, `catalog.json` and `catalog.meta.json` from the volume; restore into a fresh volume to recover state. If state is lost, the worker falls back to first-run preservation rules and never claims existing fields.

## Open Questions

None that change the specs or task breakdown. Remaining verifications at apply time: live Open WebUI version/connection prefixes, live DeepSeek/Z.ai list payloads with real keys, and real browser display of model description and native meter on the deployed release.

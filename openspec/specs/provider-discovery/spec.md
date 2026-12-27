# provider-discovery Specification

## Purpose

Discovers the live models Open WebUI serves for configured OpenAI-compatible connections, resolves context, limit, modality and reasoning facts from provider data first, falls back to a shared cached models.dev catalog only for genuinely unknown fields, and compiles per-adapter native model controls without inventing unsupported choices.

## Requirements

### Requirement: Refresh Open WebUI discovery once per cycle
The worker SHALL call `GET /api/models?refresh=true` once per cycle on the original Open WebUI URL, use its server-managed rows as the availability boundary, and read `GET /api/v1/models/all` separately for saved records. It SHALL NOT call `GET /openai/config` for routine discovery.

#### Scenario: Live list and saved inventory are fetched separately
- **WHEN** a cycle starts with a configured Open WebUI URL and admin key
- **THEN** the worker sends one `GET /api/models?refresh=true` and one `GET /api/v1/models/all`, never `GET /openai/config`, and treats live rows as availability and saved rows as existing settings

#### Scenario: Open WebUI is temporarily unavailable at startup
- **WHEN** Open WebUI returns a connection error or HTTP 5xx at startup
- **THEN** the worker retries with backoff, honors `Retry-After` when present, and does not write any model

### Requirement: Match configured connections by prefix and exact upstream ID
The worker SHALL map each configured connection (such as `zen-prod` with `prefix: zen`, `catalog: opencode`, `adapter: opencode`) to live rows whose ID starts with `<prefix>.`, stripping only that prefix plus one dot. It SHALL preserve paths, dates, free-tier suffixes and decimal versions, skip IDs claimed by two connections, and report discovered prefixes with no configured mapping.

#### Scenario: Dotted and slashed IDs are preserved
- **WHEN** a live row has ID `or.z-ai/glm-5.3` and connection `or-prod` has prefix `or` and adapter `openrouter`
- **THEN** the join key is upstream ID `z-ai/glm-5.3` under connection `or-prod` and the Open WebUI ID is kept as `or.z-ai/glm-5.3`

#### Scenario: Two connections map to one Open WebUI ID
- **WHEN** two configured connections with different prefixes produce the same Open WebUI ID
- **THEN** the worker skips that ID, logs a collision report and writes nothing for it

#### Scenario: Unknown prefix appears in discovery
- **WHEN** a live row has prefix `xx` that is not bound to any configured connection
- **THEN** the worker reports the newly discovered connection in the run summary and skips the row

#### Scenario: Personal, pipe, router and preset entries are skipped
- **WHEN** a live row has an `owner_id` (personal Tether connection), a `pipe`, `owned_by: router`, or its saved record has a non-null `base_model_id`
- **THEN** the worker skips it without error or write

### Requirement: Resolve provider fields before any catalog
For every field (context, input limit, output limit, modalities, reasoning support, disable support, accepted efforts, default) the worker SHALL use the live provider row first. It SHALL read top-level provider fields on Open WebUI v0.14.2+ and fall back to a nested `openai` object only when top-level fields are absent (v0.14.0/v0.14.1). It SHALL keep `known`, `unsupported`, `unknown` and `error` distinct.

#### Scenario: Top-level provider row on Open WebUI v0.14.3
- **WHEN** `GET /api/models?refresh=true` returns `{"id":"or.z-ai/glm-5.3","context_length":1048576,"reasoning":{...}}` without an `openai` key
- **THEN** the OpenRouter adapter reads `context_length` and `reasoning` from the top-level row

#### Scenario: Nested openai row on Open WebUI v0.14.0/v0.14.1
- **WHEN** a live row has no top-level `context_length` but has `openai.context_length`
- **THEN** the adapter reads `context_length` from the nested `openai` object

#### Scenario: Provider answers but omits effort metadata
- **WHEN** OpenRouter returns a reasoning object without `supported_efforts`
- **THEN** effort metadata is recorded as unsupported/unknown (not "all levels") and no effort menu is generated from that omission

#### Scenario: Provider fails rather than omits
- **WHEN** the provider refresh returns an error, timeout or malformed response
- **THEN** the affected fields are recorded as transient errors, not as unsupported, and previously verified values are retained and flagged stale

### Requirement: Use the provider-specific field mappings per adapter
The worker SHALL map fields per adapter: OpenRouter reads `context_length` and `reasoning.*`; DeepSeek reads `context_window`, `max_output_tokens`, `effort.supported_levels` and `effort.default_level`; OpenCode reads `limit.*`, `modalities`, `capabilities.reasoning` and `api`; Z.ai uses an endpoint limit if present, else models.dev. Per-model provider requests SHALL be disabled in release 1.

#### Scenario: OpenRouter mandatory thinking model
- **WHEN** the OpenRouter row for `z-ai/glm-5.3` has `context_length: 1048576` and `reasoning: {"mandatory":true,"default_enabled":true,"supported_efforts":["max","high","low"],"default_effort":"max"}`
- **THEN** context is 1,048,576, options are max/high/low with no Off, and the recorded provider default effort is `max`

#### Scenario: OpenRouter allowed Off from explicit effort list
- **WHEN** an OpenRouter row has `mandatory: false` and `supported_efforts` containing `none`
- **THEN** the generated menu includes an `off` option whose params are `{"reasoning":{"enabled":false}}` and each level sends `{"reasoning":{"effort":"<level>"}}` without a reasoning token budget

#### Scenario: OpenRouter model omits effort list
- **WHEN** an OpenRouter row has `reasoning: {"mandatory":true}` with no `supported_efforts`
- **THEN** the worker records mandatory reasoning and generates no effort options

#### Scenario: OpenCode model uses a non-Chat-Completions protocol
- **WHEN** an OpenCode live row is not `type: "chat"` or its `api` object has no `chat-completions` entry
- **THEN** the worker skips native control generation for that model and records why

#### Scenario: OpenCode ID-only listing
- **WHEN** the OpenCode inference list returns items with only `id`/`object`/`owned_by`/`name` fields
- **THEN** the worker treats the metadata as temporarily missing (unknown), does not mark models as non-reasoning, and retains prior verified data

#### Scenario: Z.ai compulsory thinking vs toggle models
- **WHEN** the Z.ai catalog entry is `glm-5.3`, `glm-5.3-flash` or `glm-5.4`
- **THEN** the adapter offers low/high/max only with no Off; for a Z.ai model whose catalog entry has a `toggle`, it uses the switch through `thinking.type` instead of applying the GLM-5.3 rule to the whole family

#### Scenario: Same model name on two routes keeps separate context
- **WHEN** `zai.glm-5.3` is resolved through Z.ai (`1000000`) and `or.z-ai/glm-5.3` through OpenRouter (`1048576`)
- **THEN** the two Open WebUI IDs keep independent context values 1,000,000 and 1,048,576

#### Scenario: DeepSeek context normalization
- **WHEN** a DeepSeek row has `context_window: 1048576`, `max_output_tokens: 393216` and `effort.supported_levels: ["low","high","max"]`
- **THEN** context is 1,048,576, max output is 393,216, and the levels are low/high/max with `default_level` recorded separately

### Requirement: Use a shared 24-hour models.dev fallback only for unknown fields
When a required field is unknown or previously came from models.dev, the worker SHALL use a cached `https://models.dev/api.json` for 24 hours, downloading at most once per instance on expiry with a conditional request, validating before an atomic replacement, and skipping the catalog when provider data suffices. It SHALL match exact provider and model keys, never override explicit provider prohibitions, never promote non-live models, and keep the last good catalog as stale during outages.

#### Scenario: All fields present with empty cache
- **WHEN** provider rows supply every required field and the local models.dev cache is empty
- **THEN** the worker makes zero HTTP requests to models.dev

#### Scenario: Expired cache refreshes once
- **WHEN** multiple models have unknown fields and the cached `api.json` is older than 24 hours
- **THEN** the worker performs exactly one conditional `GET https://models.dev/api.json`, validates the JSON, atomically replaces the cache file and records the fetch timestamp

#### Scenario: Conditional request returns 304
- **WHEN** the cached catalog has an ETag and the server responds `304 Not Modified`
- **THEN** the cached JSON is retained and its timestamp refreshed without re-downloading the body

#### Scenario: Catalog download fails or returns invalid JSON
- **WHEN** models.dev times out, returns HTTP 5xx or returns malformed or empty JSON
- **THEN** the previous validated catalog is kept, data is flagged stale, no partial file is written and no per-model retry is attempted in that cycle

#### Scenario: Provider explicitly forbids an option
- **WHEN** a provider row marks reasoning mandatory while models.dev lists an additional level or toggle
- **THEN** the provider's prohibition wins and the models.dev value is not added

#### Scenario: Model only exists in models.dev
- **WHEN** a model is not in the live Open WebUI inventory
- **THEN** the worker does not create or promote it

#### Scenario: Catalog key differs per provider for the same model
- **WHEN** a Z.ai model is resolved with `catalog: zai-coding-plan` versus `catalog: zai`
- **THEN** the configured provider key selects only its own catalog entry and never falls back to another provider's record

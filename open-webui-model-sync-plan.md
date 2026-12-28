# Keeping Open WebUI model controls and context sizes current

Implementation plan · Updated 26 December 2026 · OpenSpec change `add-open-webui-model-sync`

## Delivery requirements

Build a standalone Go application in the target Git repository. Ship a multi-platform Docker image through GitHub Container Registry (GHCR) and provide a working Compose deployment. Automate release checks in two GitHub Actions workflows. Every push to `main` must run CI before it can publish an image. **Project-wide Go statement coverage must be at least 90% before rounding.** Sections 7–9 define the deliverables and tests.

Use the three blocks in `open-webui-model-sync-prompt.md` as consecutive chat commands. Keep the same change name and read this plan in full before starting.

| OpenSpec stage | Required outcome |
| --- | --- |
| `/opsx-explore` | Inspect existing repository instructions, active changes, OpenSpec schema, API compatibility and deployment risks. Resolve unknowns before editing. |
| `/opsx-propose add-open-webui-model-sync` | Write proposal, design, spec deltas, acceptance scenarios and implementation tasks. Include all deployment and CI gates. Validate with `openspec validate add-open-webui-model-sync --strict`. |
| `/opsx-apply add-open-webui-model-sync` | Read the artifacts, implement the full change, run verification, fix failures and check off verified tasks. Report anything still unverified. |

The syntax above targets hyphenated OpenSpec clients such as OpenCode. Honor the client's installed command or skill names. Use **Context7 MCP** to resolve and query current documentation in each stage. Verify OpenSpec, the deployed Open WebUI release, provider APIs, Go and SQLite compatibility, Go linting, GitHub Actions and Docker tooling. Use upstream source or official references for gaps. If Context7 is unavailable, disclose that limitation and identify any substitute sources. Never send private code, credentials or unsanitized configurations in research queries.

Create a single Go module at the repository root unless the existing project already defines a layout. Derive the module path and image owner from the actual repository. Keep the entry point thin. Separate provider parsing, the Open WebUI client, the catalog cache, reconciliation, storage and scheduling so the behavior can be tested without a live instance. Include `go.mod`, `go.sum` when dependencies require it, a README, a sample configuration, a Makefile, CI scripts, fixtures and the deployment files below.

## Decision

**Keep the five-step workflow. Start with one Dockerized Go worker, a local SQLite file and a daily catalog cache.** For a single Open WebUI instance, the extra provider calls, four-table audit schema, webhook receiver and reverse proxy in the earlier design would add more complexity than the first release needs.

This document specifies the application to build. It is based on Open WebUI's public documentation and current main branch, with the installed version still to be checked. Native controls arrived in v0.12.0. The chat context breakdown arrived in v0.14.0. If the deployment still uses v0.13.5, verify display features independently.

| Step | First release | Reason |
| --- | --- | --- |
| 1. Discover | Refresh Open WebUI's live list and read saved records in bulk. | The live list identifies available models. The editable records reveal existing settings. |
| 2. Use provider data | Reuse the upstream model fields Open WebUI already fetched. Query a connection separately only when it adds data. | Repeating the same list request has no extra value. |
| 3. Fill gaps | Consult a shared, locally cached models.dev catalog only for genuinely unknown fields. | An explicit prohibition must survive the merge. |
| 4. Write and verify | Fill absent settings and keep previously managed settings current. Use targeted API writes with readback. | Avoid duplicate presets, mass updates and damage to manual settings. |
| 5. Remember | Save one SQLite row per connection and model. Track previous values and the latest outcome. | A permanent synced flag misses changes under a stable model ID. |

**What works through the API.** Generate native Thinking menus and show a context number in an empty model description or in help text for a generated control. The numeric context meter reads the provider's discovery payload. A missing value there needs an additional integration if that meter is a requirement. See section 5.

**When to simplify further.** An add-only importer that never updates its own settings could run from a single script with only a disk cache. It would leave stale effort lists and context limits behind. Since the goal includes same-ID updates and preservation of manual edits, retaining the last verified values is worthwhile. SQLite requires no separate database container.

**When to expand.** Start with a dry run and count unresolved fields by provider. Enable additional provider requests only if a sampled response actually supplies a missing field. Add native display integration only if a selector description or plugin cannot meet the UI requirement. Keep the worker out of the chat path.

## What you can reuse

| Component | What it already does | Where it stops |
| --- | --- | --- |
| [Open WebUI Model Controls](https://docs.openwebui.com/features/models/) | Per-model menu or slider in the composer. The server applies each choice to outgoing requests. | You supply the allowed choices and their parameter values. Pipe and router models cannot save these controls. |
| [Token Usage Display](https://github.com/SmetDenis/openwebui-token-usage-display) | Shows context usage and cost under replies. Supports a manual context_size_map, an offline table and opt-in cached models.dev lookups. | Its numbers appear in the plugin's display. It does not configure native effort controls. |
| [OpenRouter Pipe](https://github.com/rbb-dev/Open-WebUI-OpenRouter-pipe) | Syncs OpenRouter capabilities, descriptions and icons, with its own reasoning settings. | Covers OpenRouter only. The current README requires Open WebUI 0.14.0+. Choose this if you prefer its own integration over native model controls. |

I found no maintained drop-in covering automatic native controls and context enrichment across these four connections. An inlet filter can change a request after selection. The composer needs the controls earlier, when it receives the model list.

## 1. Discover providers and models

Use the admin section of Settings → Connections. Keep a unique Prefix ID per connection where feasible. Enter the prefix without the dot. Preserve existing namespaced IDs. Adding a prefix to an established connection changes the IDs referenced by saved models, defaults and conversations. For an existing unprefixed setup, map unambiguous connections first and report collisions for a deliberate migration.

| Example prefix | models.dev provider key | Model ID as Open WebUI sees it |
| --- | --- | --- |
| or | openrouter | or.z-ai/glm-5.3 |
| zen | opencode | zen.glm-5.3 |
| ds | deepseek | ds.deepseek-flash |
| zai | zai | zai.glm-5.3 |

Map a separate Z.ai Coding Plan connection to its own catalog entry where applicable. Never discard a provider path, a date, a free tier suffix or a decimal version. Strip just the configured prefix plus one dot. Use the exact provider and upstream ID as the join key. If two entries map to one Open WebUI ID, skip the collision. Keep an explicit alias table for reviewed exceptions.

Leave Model IDs empty on auto-discovered connections. A populated list causes Open WebUI to build synthetic rows for the configured names, bypassing normal discovery. Keep intentional allowlists in place and report their limited coverage.

### Connection discovery

1. Fetch `GET /api/models?refresh=true` once per cycle. Use the server-managed provider rows as the availability boundary. Read `GET /api/v1/models/all` separately to identify saved settings, disabled models and presets. Skip personal connections, aliases backed by presets, pipes, routers and unsupported model types.
2. Use a configured connection key, such as `zen-prod`, and bind it to the prefix, adapter and catalog ID in the worker configuration. The worker discovers new models automatically. Report newly discovered connections without a known mapping. A generic OpenAI-compatible connection may not identify its vendor reliably. Never infer it solely from `owned_by`.
3. Use `urlIdx` from trusted discovery rows as a temporary locator. Resolve it anew every run because connection ordering can change. The worker should not fetch `/openai/config` for routine discovery. Its response can include upstream API keys. A connection with no live models cannot be reliably discovered from the list alone. Track previously configured connections with zero rows as unavailable and warn.
4. Use the original Open WebUI URL for these calls. Bypass any UI context enrichment so the worker never mistakes its own generated data for the provider's answer.

The following probe uses a shell with curl and jq. Set OWUI_URL to the instance root without a trailing slash. Supply OWUI_KEY privately through the environment. This probe refreshes discovery and prints selected fields. It makes no saved model edits and sends no completion.

```bash
curl --fail-with-body --silent --show-error \
  -H "Authorization: Bearer $OWUI_KEY" \
  "$OWUI_URL/api/models?refresh=true" |
jq '.data[] | . as $m | (.openai // .) as $p |
  select(($m.id | test("^(or|zen|ds|zai)\\."))) |
  {id: $m.id, urlIdx: $m.urlIdx, context_length: $p.context_length,
   context_window: $p.context_window, limit: $p.limit,
   effort: $p.effort, reasoning: $p.reasoning,
   capability_reasoning: $p.capabilities.reasoning,
   controls: $m.info.params.model_controls}'
```

Adjust the prefix filter for your connections. If credentials are scoped, confirm that the key can access the discovery and model-management paths. Use an admin-owned key for base model overrides, keep it in a secret mount and restrict the worker's network access. Open WebUI's API key endpoint restrictions can affect other keys too. The job normally needs no separate upstream provider keys.

## 2. Ask the provider first, then fill gaps from models.dev

### Resolve each field independently

- **Start with the returned provider row.** A forced discovery already queries the configured providers in the normal auto-discovery path. Keep an existing valid context size even if the effort list is missing. Distinguish provider facts from user-saved overrides under `info`.
- **Fetch extra provider data only where useful.** If discovery is synthetic or a comparison has shown that useful fields were stripped, the reviewed Open WebUI code offers admin-only `GET /openai/models/{url_idx}` for a specific OpenAI-compatible connection. It uses Open WebUI's existing provider credentials. Check this internal endpoint against the deployed release. Match the raw upstream ID, then intersect with the eligible Open WebUI inventory. Never import additional IDs from this response. Skip this call when it would simply repeat a complete provider list.
- **Defer per-model requests.** OpenRouter offers a single-model endpoint, but its existence does not establish that it adds effort metadata beyond the list. In the first release, disable per-model requests and use no direct provider credentials. If testing later identifies a provider with richer detail responses, add one explicit adapter with its own cache and request budget. Use only configured provider hosts and never forward Open WebUI credentials to them.

- **Consult cached models.dev last.** Match the exact provider and upstream ID. Read only unknown fields. Preserve explicit negative answers, documented omissions and provider restrictions. Distinguish missing data on a healthy response from a timeout, authentication failure or malformed response. During an outage retain verified settings, flag stale data and retry. Never promote a model from the fallback catalog alone.
- **Compile settings for the active protocol.** Track context capacity, input and output limits, modalities, thinking support, whether thinking can be disabled, accepted efforts and defaults separately. A valid input image modality may populate an unset `meta.capabilities.vision` if enabled by policy. Tool support alone does not grant tools or enable web search. Leave unrecognized parameters alone.

For example, if a provider supplies a context of 128,000 and a mandatory-thinking flag but lacks documented effort levels, retain both facts. Use matching catalog levels only if that protocol permits the selector. If the provider later supplies its own levels, those replace the fallback on the next healthy pass, provided no one edited the managed control.

### Provider-specific rules

Use the refreshed list for availability. For each field, apply explicit local restrictions, then the serving endpoint's documented capabilities, then a matching provider record from models.dev. Keep unsupported, unavailable and unknown distinct. If sources conflict on a control, prefer the serving API's restrictions and report the discrepancy. Never generate an Off option from a reasoning boolean alone.

| Route | Context | Thinking and effort |
| --- | --- | --- |
| OpenRouter | Read context_length. | Read reasoning.supported_efforts, mandatory, default_enabled and default_effort. A list contains valid choices in descending order. Null means the gateway accepts all its documented levels. An omitted member means no effort selector. Omit Off for mandatory reasoning. When allowed, Off sends reasoning.enabled false. For levels send reasoning.effort. Do not combine a level with a reasoning token budget. |
| DeepSeek Chat Completions | Normalize context_window. Keep max_output_tokens separately. | Read effort.supported_levels and default_level. For the current Flash and V4 Pro models, use thinking.type disabled for Off, or enabled plus reasoning_effort for Low, High and Max. The Responses API uses a different structure. |
| OpenCode Zen / OpenCode Models | Read limit.context, limit.input and limit.output. | The current inference list carries models.dev v2-style capabilities.reasoning and api fields. Check the actual configured endpoint, especially for legacy Zen connections. Match the protocol and use only verified request mappings. Skip non-chat entries and unsupported protocols. A temporary ID-only listing can indicate a metadata outage. |
| Z.ai direct Chat Completions | Use the endpoint's limit if given, otherwise the matching models.dev provider entry. | GLM-5.3, GLM-5.3-Flash and GLM-5.4 require thinking and accept low, high and max through reasoning_effort. For models supporting a switch, use thinking.type. Do not apply one GLM rule to the whole family. |

A concrete reason to match by route is that models.dev lists GLM-5.3 at 1,000,000 tokens on Z.ai and 1,048,576 on OpenRouter. Keep those two values independent. A request served through OpenRouter follows OpenRouter's wire format even if the model is a DeepSeek or GLM model.

Keep a small whitelist of outgoing parameter names, JSON shapes and values per adapter. Treat catalog data as data only. Never execute a template, follow a catalog-supplied URL with credentials or copy arbitrary fields into an outgoing request. A new model on a known protocol can be automatic. A genuinely new protocol requires an adapter.

**Reasoning replay is separate.** Select OpenRouter as the Provider on that connection. Open WebUI documents llama.cpp as the Chat Completions provider mode that replays reasoning_content for direct DeepSeek. Test a tool call and the next turn on your installed build. A collapsed Thought block, disabled reasoning display or a working first reply does not establish that replay is correct.

## 3. Schedule the work and bound the traffic

Run a single replica. Its internal timer calls `GET /api/models?refresh=true` at startup and once per hour thereafter. The worker triggers discovery even when nobody opens the UI. This is a suggested balance for a personal instance. Set the interval to 15 minutes if faster discovery is worth four times as many forced list refreshes. Coalesce overlapping runs, retry with backoff and honor Retry-After. The Go binary owns the timer. No host cron, event listener, Redis or externally exposed port is needed.

### Request budget

Estimates assume four enabled OpenAI-compatible connections with automatic model discovery, one bulk request per connection per forced refresh, and a steady day without restarts, retries, writes or unrelated traffic. Open WebUI's forced refresh clears shared provider caches, so it can also query other enabled connections. The two requests from the worker to Open WebUI are counted separately from upstream traffic.

| Poll interval | Runs per day | Worker inventory GETs per day | Upstream model-list GETs per day | Approximate discovery delay on healthy polls |
| --- | ---: | ---: | ---: | --- |
| 15 min | 96 | 192 | 384 | Up to 15 min |
| 1 hour | 24 | 48 | 96 | Up to 1 hour |
| 6 hours | 4 | 8 | 16 | Up to 6 hours |
| 24 hours | 1 | 2 | 4 | Up to 24 hours |

At hourly polling, repeating all four provider lists would raise the upstream estimate from 96 to 192 requests per day. A separate detail request for each of 400 models every hour would add 9,600 requests per day. That figure is an illustrative upper bound. The normal design makes zero individual provider requests and zero calls to models.dev from the chat path.

### Cache and freshness

1. Refresh discovery and compare the normalized values for all eligible IDs on every pass. Do not rely on model names, release dates or an unchanged ID list. Check the previous verified state and actual saved settings as well.
2. If some required fields are unknown or previously came from models.dev, reuse the local [api.json](https://models.dev/api.json) for 24 hours. On expiry, perform one shared download for the entire instance. Store the validated JSON and its fetch timestamp on the private volume. Use a conditional request if the response has validators. Replace atomically only after validation. Skip the catalog entirely when provider data suffices.
3. Use the provider data immediately for new models. A missing catalog entry remains unresolved until the next healthy refresh. A catalog-only update can take a day plus the next scheduled pass after publication. Keep previously verified data during outages and flag it as stale. No per-miss retries in the first release.
4. Read `limit.context`, `limit.input`, `limit.output`, `modalities`, `reasoning` and `reasoning_options` where present. Treat model support, effort selection and disable support as distinct facts. Never expose a control without a known protocol mapping.
5. For very large catalogs, the [experimental v2 manifest](https://models.dev/experimental/v2.0/index.json) offers provider hashes and conditional downloads. Defer that extra parser until catalog transfer is a measured issue.

If page loads are slow, enable Cache Base Model List. In the reviewed code `GET /api/models?refresh=true` explicitly clears the provider caches. The connection-level MODELS_CACHE_TTL alone does not guarantee refresh of the base list. Existing browser tabs may still need reloading.

## 4. Fill missing settings and verify API writes

| API operation | Use |
| --- | --- |
| GET /api/models?refresh=true | Refresh provider discovery once per scheduled cycle. Use the resulting list for routing and capabilities. |
| GET /api/v1/models/all | Admin inventory of saved records, including disabled and unavailable models. |
| GET /api/v1/models/model?id=... | Read the full editable record immediately before changing it. URL-encode the ID. Require write access and complete parameters. |
| POST /api/v1/models/create | For an unsaved live base model, create an override with the same ID and base_model_id set to null. Keep its name. Match the intended access policy. New overrides should stay private unless sharing is explicitly configured. |
| POST /api/v1/models/model/update | Follow the installed editor's payload. Current main posts id, base_model_id, name, meta, params, is_active and optionally commit_message. Keep access management separate. |
| GET /api/models | Only after a changed batch, check that public control labels and options appear. Re-read the saved record to verify actual parameter mappings. |

**Avoid POST /api/v1/models/sync.** It can delete saved models omitted from the request. Avoid writing discovery responses back as model records. Public listings strip control payloads and other private parameters.

On first sync, write absent fields only. On future runs, update fields the worker owns when the currently saved value still matches its last verified write. If an operator changes or removes an owned field, leave it alone and record a conflict. Suppress a redundant write when a field's source changes but its effective value stays the same. Skip creation entirely when there is no eligible native field to set.

For a first deployment, use a maximum of 25 model writes per pass. Abort and report unexpected mass changes, especially disappearing options. Preview the total first, then process a reviewed initial enrollment in batches. After rollout, permit new models automatically on the approved connections.

Start with one owned key, `params.model_controls.catalogThinking`. A single menu combines Off and effort levels, preventing contradictory choices. Omitting a default leaves existing defaults in force. This is the fragment for direct DeepSeek Chat Completions, to merge into the full editable record.

```json
{
  "params": {
    "model_controls": {
      "catalogThinking": {
        "label": "Thinking",
        "display": "menu",
        "options": {
          "off":  {"label": "Off",  "params": {"thinking": {"type": "disabled"}}},
          "low":  {"label": "Low",  "params": {"thinking": {"type": "enabled"}, "reasoning_effort": "low"}},
          "high": {"label": "High", "params": {"thinking": {"type": "enabled"}, "reasoning_effort": "high"}},
          "max":  {"label": "Max",  "params": {"thinking": {"type": "enabled"}, "reasoning_effort": "max"}}
        }
      }
    }
  }
}
```

Use stable option IDs. Open WebUI can block a send if a previously selected option disappears. When a provider drops a level, report affected models and tell users to select Default or another valid option. Never silently reinterpret a previous option as a higher effort.

### Update and failure rules

1. Ignore presets with a non-null base_model_id, pipes, routers, personal connections and unconfigured prefixes. Skip disabled entries by default. Report unresolved models without fabricating choices.
2. Store the last applied owned fields, source values, canonical fingerprints and original field values in local state. Keep backups private. Normalize menu order deliberately and ignore unrelated pricing or timestamps when computing a control diff.
3. Compare last applied, current saved and newly desired values. If the current value differs from the last applied value, preserve the human edit and report a conflict. On first encounter, skip any existing control or custom parameter driving the same provider setting. Check global defaults for conflicting nested reasoning parameters.
4. Preserve system prompts, knowledge bindings, tools, hidden state, access, tags, icons and all unrelated params and meta. Re-read before writing and skip if the record changed. On a conflict response, re-plan. A read followed by a write still has a race window, so avoid concurrent bulk edits.
5. Reject invalid, empty or unexpectedly truncated provider snapshots. Back off on errors, honor Retry-After and retain previous good data. Confirm a missing model on multiple healthy polls, then mark it stale locally. Never delete or disable saved records automatically.
6. Log counts for discovered, matched, changed, skipped, conflicted, stale, unresolved and failed entries. Redact prompts, credentials and full records. A second identical run must produce zero model writes.

## 5. What context synchronization can achieve

| Desired outcome | Implementation | First release |
| --- | --- | --- |
| See capacity when selecting a model | Fill an empty `meta.description` with the verified limit, e.g. “Context 1,048,576 tokens · Max output 393,216 tokens”. Keep existing descriptions intact. | Yes, for eligible models with a blank description. |
| Keep an existing description and show capacity in chat | Put the short limit text in the help text on the generated Thinking control when applicable. Otherwise retain the limit in SQLite and report that no display field is available. | Yes, when a managed control exists. |
| Show the correct numeric context meter | The reviewed chat code uses `(model.openai ?? model).context_length`. Keep provider-supplied values. Writing `meta.context_length` or a description does not populate that meter. | Automatic where already reported in the expected shape. Report remaining gaps. |
| See context utilization beneath replies | Evaluate [Token Usage Display](https://github.com/SmetDenis/openwebui-token-usage-display) with its offline table or generated context_size_map. Keep live lookups off if all external fetches must stay in the worker. | Optional. Test exact ID matching before adopting. |

The description is visible in the model selector and on the new-chat page. Only use this option when that visible change is wanted. If a description is already populated upstream or locally, preserve it. Write the context and output values independently and omit unknowns. Use the same ownership checks for generated text as for controls. If a later provider response supplies its own description, withdraw only an unchanged generated override after testing how the installed version falls back to provider text.

**If the native meter is essential**, first verify the real response in the browser on the installed release. Where the field is absent, a separate read-only response transformer can fill it in model-list GET responses from an atomic map keyed by exact Open WebUI ID. Transform only rows already returned to the authenticated user. Preserve filtering and headers, handle compression, avoid shared response caching, and fail open without modifying chat requests. Keep the SQLite volume private and share only a sanitized map. The worker must bypass this transformer during discovery. A UI response transformation has no effect on server-side limits. Until verified, mark this outcome as partial.

**Compaction policy.** Leave this opt-in. Open WebUI uses `params.compact_token_threshold` to trigger summarization. Its global Token Cap can clamp higher values and defaults to the global threshold. If you automate thresholds, budget for expected output, tool definitions and retrieval. A starting formula is the smaller of the input limit and the context window minus an explicit reply reserve, minus a safety margin, then capped by the configured global cap. Skip invalid or non-positive results. Never copy context size into max_tokens or num_ctx for these hosted APIs.

## 6. Keep a small SQLite record

Use `/data/sync.sqlite3` on the worker's local named volume. Open WebUI remains authoritative for the current settings. Do not mount its application database. One table is enough for a single worker. Store only owned fields and capability evidence in JSON. Never save API keys, full prompts, unrelated metadata or complete Open WebUI model records in the table.

```sql
CREATE TABLE IF NOT EXISTS model_state (
    instance         TEXT NOT NULL,
    connection_key   TEXT NOT NULL,
    upstream_id      TEXT NOT NULL,
    owui_id          TEXT NOT NULL,
    observed_json    TEXT NOT NULL DEFAULT '{}',
    managed_json     TEXT NOT NULL DEFAULT '{}',
    pending_json     TEXT,
    status           TEXT NOT NULL DEFAULT 'pending',
    last_seen_at     INTEGER NOT NULL,
    last_checked_at  INTEGER NOT NULL,
    last_verified_at INTEGER,
    last_error       TEXT,
    PRIMARY KEY (instance, connection_key, upstream_id),
    UNIQUE (instance, owui_id)
);
```

Use UTC epoch timestamps. If an Open WebUI ID is already associated with a different route, skip the write and flag the collision. Do not use a numeric connection index as a persistent key.

| Column | Purpose |
| --- | --- |
| observed_json | Per-field normalized values, sources and observation times. Keep unsupported, unknown and transient failures distinct. |
| managed_json | For each field the worker owns, store the original presence and value, last verified value and verification time. Distinguish absent from explicit null. |
| pending_json | Only for an in-flight write. Store the intended and prior values for the owned paths, plus whether this is a create or update. |
| status | Latest outcome such as synced, skipped, partial, conflict, stale or error. Re-evaluate every run. |

### Decision table

| Previous ownership | Current Open WebUI value | Desired value | Action |
| --- | --- | --- | --- |
| None | Absent | Known | Fill, verify and record ownership. |
| None | Already populated | Any | Preserve. Never claim a pre-existing field just because the value matches. |
| Worker | Same as last write | Same | Skip the write. Refresh provenance if the source changed. |
| Worker | Same as last write | Changed | Update only that path and verify. |
| Worker | Changed or removed by an operator | Any | Preserve and report a conflict. |
| Worker | Same as last write | Unknown due to a failure | Keep and flag stale. |
| Worker | Same as last write | Explicitly unsupported | Remove the invalid managed choice after checking provider evidence. If the whole control is unsupported, remove only that owned control. Flag affected models. |

Commit the pending entry before any HTTP write. Read back owned fields afterwards, then transactionally update managed values and clear pending state. A restart first checks any unfinished entry against the remote record. Finalize an already completed write, re-plan a still untouched record or surface a conflict. SQLite and HTTP cannot share a transaction. A timeout alone is never evidence that a create failed.

Count a model as synced only if all requested outputs are current and verified. If the native meter is required and missing, report partial even if the menu was saved successfully. Dry runs may cache observations. They must never create ownership, mark writes verified or modify Open WebUI. If SQLite is lost, fall back to first-run preservation rules and review existing generated fields before resuming management.

## 7. Docker deployment is required

Deliver a multi-stage `Dockerfile`, `.dockerignore`, `compose.yaml`, sample configuration, database migrations and container smoke tests with the application. Build Linux images for arm64 and amd64 so the same stack works on Apple Silicon and x86 hosts. Include trusted CA certificates, a non-root runtime user, a compatible SQLite driver and a writable data directory prepared in the image. Keep the secret and state directories out of the build context and Git.

The production Compose file should pull the published image. Set `MODEL_SYNC_IMAGE` in the deployment environment or `.env` to a full GHCR reference such as `ghcr.io/owner/repository:sha-<full-commit-sha>`, substituting the actual lowercase repository and published SHA. Document private-package login and digest pinning. Use `compose.build.yaml` as an optional local build override, or build and tag a local development image and point `MODEL_SYNC_IMAGE` at it. Merge this service into the Open WebUI Compose project or attach both services to a shared network. Replace `open-webui:8080` if the existing service uses a different DNS name or port. The worker publishes no ports and requires no Docker socket. The image's entrypoint is the worker binary.

```yaml
services:
  model-sync:
    image: "${MODEL_SYNC_IMAGE:?Set MODEL_SYNC_IMAGE to a GHCR image or local test tag}"
    restart: unless-stopped
    init: true
    read_only: true
    tmpfs:
      - /tmp
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    command: ["serve", "--config", "/etc/model-sync/config.yaml"]
    environment:
      OWUI_URL: http://open-webui:8080
      OWUI_KEY_FILE: /run/secrets/owui_key
      SYNC_MODE: ${SYNC_MODE:-dry-run}
    secrets:
      - owui_key
    volumes:
      - model-sync-data:/data
      - ./config.yaml:/etc/model-sync/config.yaml:ro
    healthcheck:
      test: ["CMD", "/app/model-sync", "health", "--state-dir", "/data"]
      interval: 1m
      timeout: 5s
      retries: 3
      start_period: 1m

volumes:
  model-sync-data: {}

secrets:
  owui_key:
    file: ./secrets/owui_key
```

Proposed root `config.yaml` for four example connections follows. Use the actual connection prefixes. In apply mode an empty `apply_allowlist` allows all mapped models on configured connections; a non-empty list restricts writes to the listed IDs.

```yaml
instance: home
state_dir: /data
poll_interval: 1h
catalog_ttl: 24h
max_writes_per_run: 25
extra_list_connections: []
connections:
  or-prod: {prefix: or, catalog: openrouter, adapter: openrouter}
  zen-prod: {prefix: zen, catalog: opencode, adapter: opencode}
  ds-prod: {prefix: ds, catalog: deepseek, adapter: deepseek}
  zai-prod: {prefix: zai, catalog: zai, adapter: zai}
apply_allowlist: ["ds.deepseek-flash"]
features:
  reasoning_controls: true
  context_description_if_empty: true
  context_help_on_managed_controls: true
  require_native_context_display: false
  manage_vision: false
  manage_compaction: false
```

The pilot allowlist limits writes only. After validating one model per route, clear the pilot list to enroll new models automatically on the four approved connections (an empty allowlist allows all mapped models, bounded by `max_writes_per_run` and the mass-change guard). `extra_list_connections` contains only connection keys that demonstrably benefit from a second bulk lookup.

Use a single worker and local persistent storage. Initialize the mounted volume for the non-root user and verify access to the mounted secret. Store the catalog and SQLite files only on this private volume. If using an external display transformer, publish only the sanitized JSON map to a second volume mounted read-only by the transformer. Never share the SQLite volume with the proxy. Keep health checks local and lightweight. The health command should examine a scheduler heartbeat, with upstream failures visible in the run report. Retry a temporarily unavailable Open WebUI at startup. Handle SIGTERM cleanly.

Once the application has been implemented, run the following from the Compose project directory. Set `SYNC_MODE=apply` only after reviewing the dry-run output and limiting the first writes to pilot IDs. Roll back scheduled writes by returning to dry-run and recreating the service. Preserve the named volume across upgrades.

```bash
docker compose config --quiet
docker compose pull model-sync
SYNC_MODE=dry-run docker compose up -d model-sync
docker compose logs --tail=100 model-sync
```

## 8. CI, coverage and GHCR publication

Deliver two actual workflow files in the repository. The workflow below is the acceptance contract. Choose current compatible action versions at implementation time. Pin external actions to reviewed full commit SHAs with version comments. Use the repository's Go version and a pinned compatible golangci-lint release. Keep real secrets and provider traffic out of tests.

| File | Trigger | Responsibilities |
| --- | --- | --- |
| `.github/workflows/ci.yml` | `pull_request` and `workflow_call` | Reusable read-only quality checks, tests, coverage gate and container smoke test. No registry writes. |
| `.github/workflows/publish-ghcr.yml` | `push` to `main`, without a path filter | Call the local reusable CI workflow for this commit. Publish only if the checks succeed. |

Do not add an independent main-push trigger to CI if the publishing workflow already calls it. This avoids running the full suite twice. A PR raised from a fork must be able to run checks with read-only repository permissions and no publishing secrets.

### 8.1. Quality checks

Provide one local entry point, `make ci`, backed by scripts with explicit nonzero exit codes. Use the same scripts from GitHub Actions. Publish a readable coverage summary in the job log and retain the coverage profile as a workflow artifact when available.

1. Verify module dependencies with `go mod verify` and check module tidiness without committing changes. Fail on a dirty module manifest or checksum file.
2. Check all first-party Go files, including tests and new files, with `gofmt -l`. Fail on **any output** or tool error. Listing files alone can return success despite formatting issues. Offer `make fmt` separately to fix formatting locally.
3. Run `go vet ./...`, `golangci-lint run ./...` and `go build ./...`. Version the linter configuration. Do not suppress entire packages for convenience.
4. From the module root on a race-enabled Linux runner, create the output directory, run the tests and display the summary.

```bash
set -eu
mkdir -p .artifacts
rm -f .artifacts/coverage.out
go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...
go tool cover -func=.artifacts/coverage.out
```

5. Enforce the exact threshold below. The human-readable `go tool cover` summary rounds percentages and cannot make the pass/fail decision.
6. Validate both workflow files with actionlint, validate Compose with a dummy secret file and local test tag, build the container and run a dry-run smoke test against a local fixture service. Confirm the non-root process can write to the state volume, read its secret and report health. Verify no remote writes. Validate the active OpenSpec change strictly before delivery. If automating OpenSpec validation in CI, avoid hardcoding a change name that will later be archived.

### 8.2. Exact coverage gate

Use a version-controlled coverage checker with its own tests. Define coverage as aggregate statement coverage across all first-party packages in the Go module for the CI build, including the CLI and packages without dedicated tests. Avoid package averages, rounded text comparisons and filters that remove low-coverage files. Validate that expected instrumentable packages appear in the report. Fail on a missing, malformed, empty or zero-statement profile.

Parse the Go profile with a compatible parser such as `golang.org/x/tools/cover.ParseProfiles`. Use the merged blocks, counting each source range once. Let `total` be the sum of each block's `NumStmt` and `covered` the sum of `NumStmt` for blocks whose execution count is positive. Compare using integer arithmetic. Pass only when `total > 0` and `100 × covered >= 90 × total`. Print both counts and the percentage. Test the checker with separate fixtures, including duplicate ranges and packages of unequal size.

| Covered | Total | Correct outcome |
| ---: | ---: | --- |
| 8,999 | 10,000 | Fail at 89.99%, even if a report displays 90.0% |
| 9,000 | 10,000 | Pass at exactly 90% |
| 9,001 | 10,000 | Pass above the floor |
| 0 | 0 | Fail because the profile proves nothing |

Use deterministic tests for the HTTP clients, per-provider parsing, retries, cache expiry, unknown vs forbidden fields, same-ID drift, manual changes, SQLite restart recovery, timer behavior, configuration and CLI exit codes. Use temporary files and a controllable clock. Fix gaps with meaningful tests. Never lower the gate, silently skip important failures or fabricate coverage data.

### 8.3. Publish to GHCR on every successful main push

Implement these job dependencies in `publish-ghcr.yml`. Keep the default token read-only and grant package write access only to jobs that publish or promote an image.

| Job | Dependency | Permissions and behavior |
| --- | --- | --- |
| `checks` | Every push to `main` | Use `uses: ./.github/workflows/ci.yml` at job level with `contents: read`. Do not inherit repository secrets. |
| `publish` | `needs: checks` | `contents: read`, `packages: write`. Check out the triggering SHA, log in, build and push the SHA tag, inspect both platforms and pass the digest to the next job. |
| `promote` | `needs: publish` | `contents: read`, `packages: write`. Serialize only promotion, authenticate again on this runner and tag the digest as latest if the triggering SHA is still the tip. |

- **Gate by commit.** The local reusable workflow runs against the same commit as the caller. Keep the normal success dependency. Use `on: [pull_request, workflow_call]` for `ci.yml` and `on: {push: {branches: [main]}}` for `publish-ghcr.yml`. Failed, cancelled or skipped quality checks must prevent login and publication. Do not use `always()` or `continue-on-error` to bypass this gate.
- **Authenticate.** Log in to `ghcr.io` using the GitHub actor and the workflow's `GITHUB_TOKEN`. Do not use a personal token for normal publishing. Ensure an existing package grants this repository Actions write access. Set the OCI source and revision labels to the repository URL and full commit SHA.
- **Build once for both platforms.** Use Docker Buildx with native builders, cross-compilation or QEMU as appropriate. Verify the SQLite driver works on both architectures. Publish one multi-platform image index with `linux/amd64` and `linux/arm64`. Inspect the pushed manifest and report the digest.
- **Tag predictably.** Lowercase the entire repository slug before constructing `ghcr.io/<owner>/<repository>`. Publish `sha-<full-github-sha>` for each passing main push. Promote that same digest to `latest` only while the commit is still the main branch tip. Serialize rolling-tag updates and recheck the tip inside that step so slow older builds cannot replace newer images. Do not cancel earlier SHA builds merely because another commit arrived.
- **Deploy deliberately.** Document pulling by digest or SHA tag, initial dry-run, opt-in apply and rollback to a prior digest with the volume retained. Publishing an image does not deploy it to a running instance. The implementation session should create and test the workflow files locally. Leave actual publication to an authorized push to main.

### 8.4. Release acceptance checks

| Event or fault | Expected result |
| --- | --- |
| PR, including a fork | Read-only CI. No registry login or push. |
| Push to main with formatting, lint, test or coverage failure | CI fails. No image published. |
| Passing main push, including a documentation-only change | One CI run through the reusable workflow, a commit-specific GHCR image and both Linux architectures. |
| Two main builds complete out of order | Each passing commit retains its own image. Only the current main tip promotes latest. |
| Recreate the service with the previous image | Prior image starts with the persistent state volume, or an explicit compatible restore procedure is documented and tested. |

## 9. Rollout and acceptance tests

1. Implement read-only discovery and a dry-run diff first. Save sanitized provider fixtures. Test both top-level and nested openai rows, IDs with dots and slashes, missing fields, mandatory thinking and unavailable providers.
2. Use a mock Chat Completions endpoint to inspect emitted payloads for Default, Off and every level. Verify OpenRouter null versus omitted supported_efforts and a Z.ai model with compulsory thinking. A public control's presence alone cannot verify the outgoing payload.
3. Back up the editable records. Apply to one allowlisted base model per connection, then verify a follow-up and tool call where applicable. For API tests, a choice goes under `params.model_controls[fullModelId].catalogThinking` with the option ID as the value.
4. Simulate a new model, a same-ID context change, a removed effort, an empty catalog, an operator edit and an unchanged second run. Check model permissions from a regular user account. Confirm no requests to models.dev originate from model selection.
5. Enable scheduled writes only for the verified adapters. Add the context display integration separately. Roll back by stopping the job and restoring only unchanged worker-owned fields using the original values recorded in managed_json. For newly created overrides, review the current record before using Reset in the admin UI.

### Required integration checks

| Scenario | Expected result |
| --- | --- |
| All provider fields available with an empty local cache | Zero calls to models.dev. |
| One field missing on many models | One shared fallback download when due and zero per-model provider calls. Only explicitly configured connections may make a second bulk request. |
| OpenRouter omits supported_efforts or enforces mandatory thinking | A fallback never enables an unsupported selector or Off option. |
| Provider starts reporting a field supplied by models.dev | Switch provenance and apply changed values only to worker-owned, unmodified fields. |
| Provider returns 429, times out or temporarily lists zero models | Keep the last verified values and report the failure without mass removal. |
| Connection index changes or two routes share a model name | Re-resolve the temporary index and keep distinct state per stable connection and upstream ID. |
| Crash after remote success and before SQLite commit | Recover by readback with zero duplicate creates. |
| Container removed and rebuilt with the same volume | Database, cache, ownership and pending state survive. A second unchanged run makes zero model writes. |
| Dry run on an empty volume | Produce a useful diff without changing Open WebUI or marking pending work synced. |
| Existing description or original setting modified manually | Preserve it. Show limits in managed help text when possible. |
| Native meter required but only a text description is available | Report partial completion until native enrichment is verified. |

## References

- [Open WebUI model management API](https://docs.openwebui.com/reference/api/models/) · [Completion controls](https://docs.openwebui.com/reference/api/completions/) · [API keys](https://docs.openwebui.com/features/authentication-access/api-keys/)
- [Connection configuration](https://docs.openwebui.com/getting-started/quick-start/connect-a-provider/) · [Model-list caching](https://docs.openwebui.com/getting-started/advanced-topics/performance-tuning/) · [Events](https://docs.openwebui.com/reference/plugins/functions/) · [Reasoning replay](https://docs.openwebui.com/features/models/reasoning-models/) · [Compaction limits](https://docs.openwebui.com/troubleshooting/slow-or-cut-off/)
- [Open WebUI releases](https://github.com/open-webui/open-webui/releases) · [Control schema](https://github.com/open-webui/open-webui/blob/main/backend/open_webui/models/models.py) · [Catalog merge and public fields](https://github.com/open-webui/open-webui/blob/main/backend/open_webui/utils/models.py) · [Discovery endpoint](https://github.com/open-webui/open-webui/blob/main/backend/open_webui/main.py) · [Editor API client](https://github.com/open-webui/open-webui/blob/main/src/lib/apis/models/index.ts) · [Chat context calculation](https://github.com/open-webui/open-webui/blob/main/src/lib/components/chat/Chat.svelte)
- [models.dev schema, v1 and experimental v2](https://github.com/anomalyco/models.dev) · [OpenRouter catalog](https://models.dev/providers/openrouter/) · [Z.ai catalog](https://models.dev/providers/zai/) · [OpenCode catalog](https://models.dev/providers/opencode/) · [DeepSeek catalog](https://models.dev/providers/deepseek/)
- [OpenRouter reasoning metadata](https://openrouter.ai/docs/guides/best-practices/reasoning-tokens) · [DeepSeek models](https://api-docs.deepseek.com/api/list-models/) · [DeepSeek thinking](https://api-docs.deepseek.com/guides/thinking_mode/) · [Z.ai request parameters](https://docs.z.ai/api-reference/llm/chat-completion) · [OpenCode model list](https://opencode.ai/docs/console/api/models)

- [Open WebUI provider discovery and connection-scoped requests](https://github.com/open-webui/open-webui/blob/main/backend/open_webui/routers/openai.py) · [OpenRouter catalog and model details](https://openrouter.ai/docs/api/api-reference/models/list-all-models-and-their-properties)
- [Docker multi-stage builds](https://docs.docker.com/build/building/multi-stage/) · [Compose secrets](https://docs.docker.com/compose/how-tos/use-secrets/) · [Docker volume persistence](https://docs.docker.com/engine/storage/volumes/) · [SQLite transactions](https://sqlite.org/transactional.html)
- [Open WebUI model descriptions and native controls](https://docs.openwebui.com/features/models/) · [Admin model visibility](https://docs.openwebui.com/features/models/model-settings/) · [SQLite for local application storage](https://www.sqlite.org/whentouse.html)
- [OpenSpec client syntax](https://github.com/Fission-AI/OpenSpec/blob/main/docs/supported-tools.md) · [OpenSpec commands](https://github.com/Fission-AI/OpenSpec/blob/main/docs/commands.md) · [OpenSpec CLI](https://github.com/Fission-AI/OpenSpec/blob/main/docs/cli.md)
- [GitHub reusable workflows](https://docs.github.com/en/actions/how-tos/reuse-automations/reuse-workflows) · [Docker image publishing](https://docs.github.com/en/actions/tutorials/publish-packages/publish-docker-images) · [GHCR access and linking](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry) · [Docker multi-platform CI](https://docs.docker.com/build/ci/github-actions/multi-platform/)
- [Go test and coverage options](https://pkg.go.dev/cmd/go) · [Coverage profile parser](https://pkg.go.dev/golang.org/x/tools/cover) · [golangci-lint CI](https://golangci-lint.run/docs/welcome/install/ci/)

# openproperties — Open WebUI model sync worker

A single-replica Go worker that keeps Open WebUI native **Thinking** model controls and
context/output capacity display current for OpenAI-compatible connections
(OpenRouter, OpenCode Zen/Models, DeepSeek, Z.ai). It discovers models from Open WebUI,
reads provider metadata from Open WebUI's refreshed live model list, falls back to a
cached [models.dev](https://models.dev/api.json) catalog only for unknown fields, and
writes only one owned control key (`params.model_controls.catalogThinking`) with
readback verification.

> **Dry-run is the default.** `SYNC_MODE` unset or `dry-run` never writes to Open WebUI.

## Overview

What it does each cycle:

1. `GET /api/models?refresh=true` — refresh provider discovery and use it as the
   availability boundary.
2. `GET /api/v1/models/all` — read all saved records (including disabled/presets).
3. Map live rows to configured connections by `<prefix>.` (exact strip of one prefix plus
   dot), preserving dots, slashes, dates, free-tier suffixes and decimal versions.
4. Resolve facts provider-first: OpenRouter `context_length` / `reasoning.*` /
   `top_provider.max_completion_tokens` / `architecture.input_modalities`; DeepSeek
   `context_window` / `max_output_tokens` / `effort.supported_levels`; OpenCode
   `limit.*` / `modalities` / `capabilities.reasoning` / `api`; Z.ai from the matching
   models.dev entry.
5. Only if a required field is still unknown, fetch `https://models.dev/api.json` once per
   instance (24 h cache, conditional GET, atomic replace, stale retention on failure).
6. Plan changes against saved records and SQLite state, then (in apply mode) re-read each
   record, commit `pending_json`, write via `POST /api/v1/models/create` or
   `POST /api/v1/models/model/update`, read back for verification, and finalize SQLite.

What it does **not** do: it never calls `GET /openai/config` (it returns keys in plaintext),
never calls `POST /api/v1/models/sync` (it deletes omitted models), never stores provider
credentials, never touches the chat path, and never deletes or disables saved records.

## Architecture / package layout

| Path | Purpose |
| --- | --- |
| `cmd/model-sync` | Thin entry point: `os.Exit(cli.Run(...))` |
| `internal/cli` | Commands `serve`, `run`, `health`, `version`; exit codes 0/1/2 |
| `internal/config` | YAML loading, env overrides, defaults, validation, secret resolution |
| `internal/owui` | Typed Open WebUI client: endpoints, retries, Retry-After, 409/401/403, redaction |
| `internal/providers` | `ModelFacts`, statuses, prefix mapping, per-adapter parsing and control compilation |
| `internal/catalog` | models.dev `api.json` cache (TTL, ETag/Last-Modified, atomic replace, stale retention) |
| `internal/reconcile` | Pure planner, description/help-text generation, sync engine, pending-write protocol |
| `internal/store` | SQLite (`modernc.org/sqlite`, pure Go) `model_state` table + embedded migrations |
| `internal/scheduler` | Timer loop, overlap coalescing, heartbeat file, graceful shutdown |
| `migrations/0001_init.sql` | Schema source (also embedded in `internal/store/migrations`) |
| `scripts/ci/` | CI scripts shared by `make ci` and GitHub Actions |
| `scripts/tests/` | Workflow, Compose and coverage-guard assertions (Go test) |
| `.testcoverage.yml` | go-test-coverage v2.23.1 configuration (`profile: .artifacts/coverage.out`, `threshold.total: 90`) |

## Requirements

- **Open WebUI**: v0.14.3 reviewed (provider fields top-level on live rows). Older
  v0.14.0/v0.14.1 nested rows (`openai: {...}`) are supported: top-level fields win and
  `openai.*` is read only when the top-level field is absent. Native model controls exist
  since v0.12.0 and the chat context breakdown since v0.14.0.
- **Go**: 1.27.5 for local builds and tests (`go.mod` declares `go 1.27.5`).
- **Docker** with Buildx and **Docker Compose** for container deployment and smoke tests.
- **actionlint** and **golangci-lint** v2.16.0 for the full `make ci` locally (CI installs
  pinned versions).

## Installing the image from GHCR

Images are published by `.github/workflows/publish-ghcr.yml` for every push to `main`
after CI succeeds:

```
ghcr.io/ardakilic/openproperties:sha-<full-40-char-commit-sha>
ghcr.io/ardakilic/openproperties:latest   # only when the commit is still the main tip
```

The image is multi-platform: `linux/amd64` and `linux/arm64`.

Pull by tag:

```bash
docker pull ghcr.io/ardakilic/openproperties:sha-<full-sha>
```

Or pin by digest (recommended for reproducible deployments — copy the digest reported by
the publish workflow):

```bash
docker pull ghcr.io/ardakilic/openproperties@sha256:<digest>
```

If the GHCR package is private, log in with a token that has `read:packages`:

```bash
echo "$GHCR_TOKEN" | docker login ghcr.io -u <github-username> --password-stdin
```

Set `MODEL_SYNC_IMAGE` to the full reference (tag or digest) in your Compose `.env`:

```
MODEL_SYNC_IMAGE=ghcr.io/ardakilic/openproperties:sha-<full-sha>
```

## Configuration reference

Configuration is YAML at `/etc/model-sync/config.yaml` (override with `--config`). Copy the
sample and edit it:

```bash
cp config.example.yaml config.yaml
```

Sample `config.example.yaml` (matches the plan):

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
new_model_access_grants: []
features:
  reasoning_controls: true
  context_description_if_empty: true
  context_help_on_managed_controls: true
  require_native_context_display: false
  manage_vision: false
  manage_compaction: false
```

### YAML keys

| Key | Default | Description |
| --- | --- | --- |
| `instance` | `default` | Instance name used as part of the SQLite primary key. |
| `state_dir` | `/data` | Directory for `sync.sqlite3`, `catalog.json`, `catalog.meta.json`, `heartbeat.json`. |
| `poll_interval` | `1h` | Time after each cycle completion before the next cycle starts. `15m` is allowed for faster refresh. |
| `catalog_ttl` | `24h` | models.dev cache lifetime. |
| `max_writes_per_run` | `25` | Maximum model create/update writes per cycle; the rest are reported skipped. |
| `extra_list_connections` | `[]` | Connection keys that get a secondary `GET /openai/models/{urlIdx}` bulk lookup when the live row lacks provider fields. `urlIdx` is resolved fresh each run. |
| `connections.<key>` | — | Map of connection key → `{prefix, catalog, adapter}`. `prefix` is the Open WebUI connection Prefix ID without the dot (must be unique, no dot). `catalog` is one of `openrouter`, `opencode`, `deepseek`, `zai`, `zai-coding-plan`. `adapter` is one of `openrouter`, `opencode`, `deepseek`, `zai`. Optional `api_type` (default `chat-completions`); DeepSeek with `responses` is rejected as an unsupported protocol. |
| `apply_allowlist` | `[]` | Open WebUI model IDs (`prefix.upstream-id`) that may be written in apply mode. An empty list allows all mapped models on configured connections; a non-empty list restricts writes to the listed IDs. |
| `new_model_access_grants` | `[]` | Optional access grants included in created overrides (`POST /api/v1/models/create`). Empty keeps new overrides private. Existing grants are never changed on update. |
| `features.reasoning_controls` | `false` | Manage `params.model_controls.catalogThinking`. |
| `features.context_description_if_empty` | `false` | Fill an absent/blank `meta.description` with capacity text. |
| `features.context_help_on_managed_controls` | `false` | Put capacity text in the managed control's `description` when the model description is populated or description writes are disabled. |
| `features.require_native_context_display` | `false` | Report a model `partial` when the live row lacks top-level `context_length` (or `openai.context_length`). |
| `features.manage_vision` | `false` | Write `meta.capabilities.vision` when image modality is known and the field is absent/unowned. |
| `features.manage_compaction` | `false` | Write `params.compact_token_threshold` computed as `min(input_limit or context, context - reply_reserve - safety_margin)`, capped by `compaction_global_cap`. Never writes `max_tokens`/`num_ctx`. |
| `reply_reserve` | `32768` | Token reserve for replies used by compaction calculation. |
| `safety_margin` | `8192` | Safety margin used by compaction calculation. |
| `compaction_global_cap` | `80000` | Cap for the computed compaction threshold (matches Open WebUI's default token threshold). |

> **Migration note:** `apply_all_mapped_models` was removed. Unknown YAML keys are ignored,
> so remove it from old configs. An old config with `apply_allowlist: []` and
> `apply_all_mapped_models: false` previously exited 2 in apply mode; it now applies to all
> mapped models on configured connections. Keep a non-empty `apply_allowlist` for a
> controlled pilot; `SYNC_MODE` still defaults to `dry-run`, and `max_writes_per_run` and the
> mass-change guard remain in force.

### Populated example (dummy values)

Open WebUI connections (Admin → Settings → Connections) use these prefix IDs; the worker
`connections` map must use the same prefixes. Provider API keys are stored only in Open
WebUI and are placeholders here:

| Open WebUI connection / prefix | Base URL | API key (dummy) |
| --- | --- | --- |
| `or` (OpenRouter) | `https://openrouter.ai/api/v1` | `sk-or-v1-REPLACE_ME` |
| `zen` (OpenCode Zen/Models) | `https://opencode.ai/inference/openai/v1` | `oc_sk_REPLACE_ME` |
| `ds` (DeepSeek) | `https://api.deepseek.com` | `sk-deepseek-REPLACE_ME` |
| `zai` (Z.ai) | `https://api.z.ai/api/paas/v4` | `zai-REPLACE_ME` |

Matching `config.yaml` (dummy values; `api_type` defaults to `chat-completions`):

```yaml
instance: home
state_dir: /data
poll_interval: 1h
catalog_ttl: 24h
max_writes_per_run: 25
extra_list_connections: []
connections:
  or-prod: {prefix: or, catalog: openrouter, adapter: openrouter, api_type: chat-completions}
  zen-prod: {prefix: zen, catalog: opencode, adapter: opencode}
  ds-prod: {prefix: ds, catalog: deepseek, adapter: deepseek}
  zai-prod: {prefix: zai, catalog: zai, adapter: zai}
apply_allowlist: ["ds.deepseek-flash", "or.z-ai/glm-5.3"]
new_model_access_grants:
  - {principal_type: user, principal_id: u1, permission: read}
features:
  reasoning_controls: true
  context_description_if_empty: true
  context_help_on_managed_controls: true
  require_native_context_display: false
  manage_vision: true
  manage_compaction: false
```

The worker's `connections` section has no `api_key` field because Open WebUI holds the
provider credentials; they never appear in `config.yaml`.

### Minimal "import everything missing" config

To enroll every mapped model from one connection (for example DeepSeek), dry-run first and
then apply with an empty allowlist:

```yaml
instance: home
state_dir: /data
connections:
  ds-prod: {prefix: ds, catalog: deepseek, adapter: deepseek}
apply_allowlist: []
features:
  reasoning_controls: true
  context_description_if_empty: true
```

```bash
SYNC_MODE=dry-run docker compose up -d model-sync
docker compose logs --tail=100 model-sync
SYNC_MODE=apply docker compose up -d model-sync
```

An empty `apply_allowlist` in apply mode allows all mapped models on configured connections
(bounded by `max_writes_per_run` and the mass-change guard); a non-empty list restricts
writes to the listed Open WebUI IDs. Add `new_model_access_grants` if created overrides
should be visible to regular users.

### Environment variables

| Variable | Default | Description |
| --- | --- | --- |
| `OWUI_URL` | — (required) | Open WebUI base URL, e.g. `http://open-webui:8080`. |
| `OWUI_KEY` | — | Open WebUI API key. Takes precedence over `OWUI_KEY_FILE`. Never logged. |
| `OWUI_KEY_FILE` | — | Path to a file containing the Open WebUI API key (trimmed). In Compose: `/run/secrets/owui_key`. |
| `SYNC_MODE` | `dry-run` | `dry-run` (default, never writes) or `apply`. |
| `LOG_LEVEL` | `info` | Log level: `debug`, `info`, `warn` or `error` (case-insensitive). Logs are structured `log/slog` records on stdout. Invalid values exit 2 at startup. |
| `LOG_FORMAT` | `text` | Log format: `text` (default `time=... level=INFO msg=...`) or `json` (one JSON object per line on stdout). Invalid values exit 2 at startup. |

`OWUI_KEY` takes precedence over `OWUI_KEY_FILE` when both are set
(`internal/config/config.go:181-190`). The Compose deployment uses
`OWUI_KEY_FILE=/run/secrets/owui_key` from the `owui_key` secret (`./secrets/owui_key`) because
environment values are exposed in `docker inspect`, `docker compose config` and
`/proc/<pid>/environ`, while Compose `file:` secrets are read-only bind mounts and Docker's
recommended practice (Compose also rejects `environment:`-sourced secrets on `read_only: true`
services). Use `OWUI_KEY` for local/CI runs. The key is read once at startup, so after rotating
`secrets/owui_key` restart the container (`docker compose restart model-sync`).

## Deployment

### Merging into an existing Open WebUI Compose project

`compose.yaml` defines a single hardened `model-sync` service:

- `image: ${MODEL_SYNC_IMAGE:?Set MODEL_SYNC_IMAGE ...}` (required)
- `restart: unless-stopped`, `init: true`, `read_only: true`, `tmpfs: [/tmp]`
- `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`
- `command: ["serve", "--config", "/etc/model-sync/config.yaml"]`
- environment `OWUI_URL` (default `http://open-webui:8080`), `OWUI_KEY_FILE=/run/secrets/owui_key`,
  `SYNC_MODE` (default `dry-run`), `LOG_LEVEL` (default `info`), `LOG_FORMAT` (default `text`)
- secret `owui_key` from `./secrets/owui_key`
- volumes `model-sync-data:/data` and `./config.yaml:/etc/model-sync/config.yaml:ro`
- healthcheck `["CMD", "/app/model-sync", "health", "--state-dir", "/data"]` every 1m,
  timeout 5s, 3 retries, 1m start period
- no published ports and no Docker socket.

If your Open WebUI service has a different DNS name or port, replace `open-webui:8080` in
`OWUI_URL`. Either merge this `model-sync` service (and the `model-sync-data` volume and
`owui_key` secret definitions) into the Open WebUI Compose file, or attach both services
to a shared network.

Prepare the secret and config:

```bash
mkdir -p secrets
install -m 600 /dev/null secrets/owui_key
# write an admin-owned Open WebUI API key into secrets/owui_key
sudo chown 10001:10001 secrets/owui_key
cp config.example.yaml config.yaml
# edit config.yaml (prefixes, allowlist)
```

The worker runs as UID/GID 10001. On native Linux (rootful Docker without user-namespace
remapping), Compose implements file-backed secrets as bind mounts and preserves the host
file's ownership and mode, so `secrets/owui_key` must be owned by `10001:10001` (keep mode
600) or the worker cannot read it and exits with status 2 before making any HTTP request.
Docker Desktop may map ownership differently; if the file is already readable by the
container user, the `chown` is a harmless no-op.

The image creates `/data` owned by UID/GID 10001, so a fresh named volume is writable by
the non-root runtime user. If you bind-mount a host directory instead, `chown 10001:10001`
it first.

Validate and start in dry-run:

```bash
docker compose config --quiet
docker compose pull model-sync
SYNC_MODE=dry-run docker compose up -d model-sync
docker compose logs --tail=100 model-sync
```

Optional local build override:

```bash
MODEL_SYNC_IMAGE=model-sync:local docker compose -f compose.yaml -f compose.build.yaml build
```

### Health check

`model-sync health --state-dir /data` reads only `/data/heartbeat.json` and makes no
network calls. It exits 0 when the heartbeat is younger than 5 minutes and non-zero when
missing or stale. The scheduler writes the heartbeat at startup, every 60 seconds while
alive and after each cycle. An upstream Open WebUI outage does not make the container
unhealthy: the failure appears in logs, the run summary and `last_run_status`.

## Rollout: dry-run first

1. Copy `config.example.yaml` to `config.yaml` and set your real prefixes and models.
2. Run dry-run and review the plan log lines (`dry-run plan model=... action=... reasons=...`)
   and the summary counts (`discovered`, `matched`, `changed`, `skipped`, `conflicted`,
   `stale`, `unresolved`, `failed`, `partial`, `writes`, `dry_run`). No POST is made and no
   ownership is recorded.
3. Back up Open WebUI's editable model records before the first apply.
4. Apply to one model per route with `apply_allowlist`:

   ```bash
   SYNC_MODE=apply docker compose up -d model-sync
   ```

   with `apply_allowlist: ["ds.deepseek-flash", "or.z-ai/glm-5.3", ...]`.
5. Verify the generated control and capacity text in the Open WebUI admin UI and from a
   regular user account (a newly created override is private unless `new_model_access_grants`
   is set).
6. Clear `apply_allowlist` to enroll new models automatically on the configured connections
   (an empty list allows all mapped models in apply mode). **Restart the existing container after
   editing `config.yaml`** (`SYNC_MODE=apply docker compose up -d --force-recreate model-sync` or
   `docker compose restart model-sync`): `config.yaml` is loaded once at `serve` startup
   and copied into the engine, so running cycles do not pick up configuration changes.
7. Confirm the next unchanged cycle makes zero writes (`writes=0`).

## Behavior notes

- **Provider-first resolution.** Each field is resolved independently: adapter/protocol
  restrictions, then the refreshed live provider row (top-level first, nested `openai`
  fallback), then models.dev for still-unknown fields only. Statuses: `known`,
  `unsupported` (explicitly prohibited/absent by protocol), `unknown` (provider answered
  with no data), `error` (transient failure). Only `known` values are written.
- **Catalog cache.** `https://models.dev/api.json` is fetched at most once per cycle and
  instance, cached in `<state_dir>/catalog.json` + `catalog.meta.json` for 24 hours,
  conditional GET (`If-None-Match`/`If-Modified-Since`), validated before atomic replacement
  (temp file + fsync + rename). On failure the previous catalog is kept, flagged stale, and
  no per-model retry is attempted. It is skipped entirely when provider data suffices.
  Catalog URLs are never followed and catalog data is treated as data only.
- **Owned key.** Only `params.model_controls.catalogThinking` (a `Thinking` menu with option
  IDs `off`, `max`, `xhigh`, `high`, `medium`, `low`, `minimal` in provider order) is
  managed, plus optionally `meta.description`, the control `description` help text,
  `meta.capabilities.vision` (`manage_vision`) and `params.compact_token_threshold`
  (`manage_compaction`). The `default` field is never emitted so Open WebUI's Default
  behavior stays in force.
- **Decision table.**
  - Not owned + absent + known → fill, verify, record `managed_json` with
    `original: {present: false}`.
  - Not owned + already populated → preserve; never claim a pre-existing field.
  - Owned + saved equals `last_applied` + desired equal → no write; refresh provenance if the
    source changed (for example catalog → provider).
  - Owned + saved equals `last_applied` + desired different → update only that path, verify.
  - Owned + saved differs from `last_applied` (operator edit or removal) → preserve, status
    `conflict`, no write.
  - Owned + provider metadata unknown/failed → keep the last verified value, status `stale`.
  - Owned + provider explicitly says unsupported → remove the owned control.
- **Description and help text.** `meta.description` is filled only when absent/blank and
  `context_description_if_empty` is on. Text is `Context 1,048,576 tokens` or
  `Context 1,048,576 tokens · Max output 393,216 tokens` (only known parts). When a
  non-empty description already exists (or description writes are off) and
  `context_help_on_managed_controls` is on, the text goes in the managed control's
  `description` help text instead. A description that the worker generated and still owns
  counts as the capacity display, so it does not also trigger help text. If neither field
  is available the limit is kept in SQLite and reported.
- **Provider reasoning details.** DeepSeek Chat Completions always offers `off`
  (`thinking.type=disabled`) unless the provider row sets `effort.toggle: false`, because
  DeepSeek never lists `none` in `supported_levels`. OpenRouter's `reasoning` object is
  explicit when absent or null (no reasoning); a malformed value (for example `"unavailable"`)
  is recorded as a transient error so an owned control is retained as `stale` rather than
  removed. models.dev fills reasoning support, effort levels and Off availability
  independently, only for fields the provider did not supply; explicit prohibitions and
  provider errors are never overridden.
- **Native context meter is separate.** The numeric context meter in the chat UI reads
  `(model.openai ?? model).context_length` from the live provider row. The worker never
  writes `meta.context_length`, and a description does **not** populate that meter. With
  `require_native_context_display: true`, models whose live row lacks top-level
  `context_length` (e.g. DeepSeek `context_window`, OpenCode `limit.context`, Z.ai) are
  reported `partial` even when the menu or description saved successfully.
- **Private override visibility.** Creating an override without access grants makes it
  private to the worker's Open WebUI user. Use `new_model_access_grants` to share it
  explicitly. Existing access grants are preserved on update because `access_grants` is
  omitted from update payloads.
- **Rootless/hardened runtime.** The process runs as UID/GID 10001 with a read-only root
  filesystem; only `/tmp` (tmpfs) and `/data` (named volume) are writable.
- **SQLite state.** `/data/sync.sqlite3` holds one row per `(instance, connection_key,
  upstream_id)` with `observed_json`, `managed_json`, `pending_json`, `status`, UTC epoch
  timestamps and a unique `(instance, owui_id)`. It never stores API keys, prompts, full
  records or unrelated metadata. A numeric connection index (`urlIdx`) is never a persistent
  key.
- **Pending-write protocol.** `pending_json` is committed before any HTTP write. After
  readback verification, `managed_json` is updated and `pending_json` cleared in a
  transaction. On startup, every pending row is resolved against the remote record:
  remote equals intended **and** Open WebUI's model history shows a worker commit at or
  after the pending write started → finalize; remote equals prior (or absent for a create)
  → clear pending and re-plan; remote equals intended but no worker commit exists (for
  example an operator saved the same value) → conflict, preserving the remote value;
  anything else → mark conflict and preserve the remote value. A timeout alone never
  proves a create failed. A permission rejection is treated as a definitive no-write only
  when it is the first attempt; if an earlier attempt of the same request was ambiguous
  (network or read error), `pending_json` is kept for recovery.
- **Write cap and mass-change guard.** At most `max_writes_per_run` writes per cycle. If
  more than half of previously owned models (with at least 5 owned) would lose an option or
  a control in one pass, those writes are aborted and reported.
- **Request and error hygiene.** Client errors never include request headers or the API key,
  are truncated, and all logs contain only counts and model IDs.

## Development

```bash
make fmt        # gofmt -w .
make mod-check # go mod verify + go mod tidy -diff (no file changes)
make fmt-check  # fail if gofmt -l prints anything
make lint       # go vet + golangci-lint run ./... + go build ./...
make test       # go test -count=1 -race ./...
make cover      # race + coverage + 90% gate via go-test-coverage
make workflows  # actionlint + Compose validation + workflow assertion tests
make smoke      # multi-platform build + dry-run container smoke test
make build      # local binaries in bin/
make docker-build
make ci         # all of the above checks (same scripts as .github/workflows/ci.yml)
```

The coverage gate command used by `make cover`:

```bash
scripts/ci/test-cover.sh && \
  go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml
```

`scripts/ci/test-cover.sh` runs
`go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...`,
prints `go tool cover -func=.artifacts/coverage.out`, and runs
`scripts/ci/coverage-guard.sh .artifacts/coverage.out`. The guard fails on missing, empty,
mode-only or zero-statement profiles, which `go-test-coverage` would otherwise treat as
passing.

`vladopajic/go-test-coverage` v2.23.1 parses the profile with
`golang.org/x/tools/cover.ParseProfiles` (which merges duplicate ranges), aggregates
covered and total statements across packages, and enforces `threshold.total: 90` from
`.testcoverage.yml`. It rounds the total to one decimal place, so 89.95% is shown as
`90.0%` and passes, while 89.94% is `89.9%` and fails. CI runs the same gate via the pinned
action `vladopajic/go-test-coverage@ea9375dbb658d88563d407afcf2a02463c81edea` (v2.23.1).

Note: `make ci` includes `make smoke` which builds and runs Docker images, so it
requires a working Docker daemon.

### Container smoke test (and SQLite on both architectures)

`scripts/ci/smoke.sh`:

1. Builds one multi-platform OCI index with
   `docker buildx build --platform linux/amd64,linux/arm64 --output type=oci,...`.
2. Validates `docker compose -f compose.yaml config --quiet` and
   `docker compose -f compose.yaml -f compose.build.yaml config --quiet` with a dummy secret
   and `MODEL_SYNC_IMAGE=local/model-sync:test`.
3. Starts a local fixture Open WebUI HTTP server and runs the container in dry-run with a
   named state volume and read-only config/secret mounts; asserts:
   - the process runs as UID 10001;
   - `/data/sync.sqlite3` and `/data/heartbeat.json` are created and owned by 10001:10001;
   - `/app/model-sync health --state-dir /data` passes inside the container;
   - logs contain a dry-run report and no secret;
   - the fixture recorded zero `POST /api/v1/models/create`, `/api/v1/models/model/update`
     or `/api/v1/models/sync` requests;
   - `docker stop` (SIGTERM) exits with code 0.
4. Builds `--platform linux/amd64` and `--platform linux/arm64` images and runs a real
   SQLite-backed dry-run cycle in each architecture (under emulation on Apple Silicon / cross
   arch hosts), verifying the pure-Go `modernc.org/sqlite` driver opens and writes the
   database on both.

SQLite verification commands and results (local run on macOS arm64 with Docker 29.10.2 /
OrbStack, Buildx v0.39.1):

```
docker buildx build --platform linux/amd64 --load -t model-sync:smoke-linux-amd64 .
docker run --rm --platform linux/amd64 --entrypoint /app/model-sync model-sync:smoke-linux-amd64 version
# -> model-sync dev
docker run --rm --platform linux/amd64 ... model-sync:smoke-linux-amd64 run --config /etc/model-sync/config.yaml
# -> exit 0, SQLite DB written to /data
docker buildx build --platform linux/arm64 --load -t model-sync:smoke-linux-arm64 .
docker run --rm --platform linux/arm64 --entrypoint /app/model-sync model-sync:smoke-linux-arm64 version
# -> model-sync dev
docker run --rm --platform linux/arm64 ... model-sync:smoke-linux-arm64 run --config /etc/model-sync/config.yaml
# -> exit 0, SQLite DB written to /data
```

Result: `scripts/ci/smoke.sh` exited 0; `linux/amd64 SQLite self-test OK`,
`linux/arm64 SQLite self-test OK`.

### Local verification commands and results

Recorded from the implementation session (macOS arm64, Docker 29.10.2 / OrbStack,
Compose v5.8.1, Buildx v0.39.1, Go 1.27.5, golangci-lint v2.16.0, actionlint v1.7.12):

```
make ci                # exit 0: module, format, lint (0 issues), race tests + coverage gate, workflows, smoke
make fmt              # gofmt -w .
make test             # go test -count=1 -race ./... : all packages ok
make cover            # scripts/ci/test-cover.sh + go-test-coverage: PASS, 91.3% (2827/3098)
make workflows        # actionlint both workflows, compose config (both files), workflow assertions, strict OpenSpec
make smoke            # multi-platform build, dry-run container + compose up, health, zero POSTs, SIGTERM exit 0, both arch SQLite
make build            # bin/model-sync
make docker-build    # local model-sync:local image
bash scripts/ci/check-fmt.sh  # with a deliberately unformatted file: prints it and exits 1
go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml
                        # Total test coverage: 91.3% (2827/3098), PASS exit 0
openspec validate coverage-readme-agents --strict  # Change 'coverage-readme-agents' is valid, exit 0
```

Behavior scenarios verified through the test suite (`go test -race ./...`):

- rollback: restoring worker-owned fields from `managed_json` (store round-trip, finalize,
  operator-edit conflict preservation, dry-run after apply keeping ownership/status);
- restart recovery: pending with remote already applied and confirmed by Open WebUI model
  history → finalize with zero duplicate creates; value match
  without a worker history entry → conflict, operator value preserved; pending untouched →
  re-plan and write once; pending uncertain → conflict preserving the remote value;
  ambiguous write failure → pending left for recovery; ambiguous attempt followed by a
  permission rejection → pending retained;
- same-ID drift: provider effort list change updates only the owned control; a removed
  level is removed; a source change with the same effective value makes zero writes and
  refreshes provenance;
- no-op second run: zero `create`/`update` requests and `writes=0` (planner and engine
  tests, including the container smoke test's single dry-run cycle).

## CI and GHCR publishing

### `.github/workflows/ci.yml`

- Triggers: `pull_request` and `workflow_call` only. Top-level `permissions: contents: read`.
  No registry login, no push trigger, no secrets — safe for fork pull requests.
- Job `checks` on `ubuntu-latest`:
  - `actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1`
  - `actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0`
    (`go-version-file: go.mod`, `cache: true`)
  - `golangci/golangci-lint-action@7ea8a6a1a5d2fe712d3dd4b2c555144a110eb5b6 # v10.0.0`
    with `version: v2.16.0`, `install-only: true`
  - `go install github.com/rhysd/actionlint/cmd/actionlint@v1.7.12`
  - `docker/setup-qemu-action@99012661954931238ded8c8b007157a8430204e1 # v4.4.0`
    before the multi-platform smoke test (GitHub's amd64 runners emulate linux/arm64)
  - runs the same scripts as `make ci`: `scripts/ci/check-mod.sh`, `check-fmt.sh`,
    `lint.sh`, `test-cover.sh`, `workflows.sh`, `smoke.sh`
  - `Check 90% coverage gate` runs
    `vladopajic/go-test-coverage@ea9375dbb658d88563d407afcf2a02463c81edea # v2.23.1`
    with `config: ./.testcoverage.yml`
  - uploads `.artifacts/coverage.out` with
    `actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2`

### `.github/workflows/publish-ghcr.yml`

- Triggers: `push` to `main` only, **no path filter** (documentation-only pushes still run
  CI and publish). Top-level `permissions: contents: read`.
- Job `checks`: `permissions: contents: read`; `uses: ./.github/workflows/ci.yml`
  (no steps, no inherited secrets).
- Job `publish` (`needs: checks`): `contents: read`, `packages: write`;
  - checks out `github.sha`;
  - computes `IMAGE=ghcr.io/<lowercased repository>`;
  - `docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069 # v4.4.1`;
  - `docker/login-action@8aa5831fb8d48d8f76594c7ddde61ae58019f550 # v4.8.0` with
    `registry: ghcr.io`, `username: ${{ github.actor }}`, `password: ${{ secrets.GITHUB_TOKEN }}`;
  - `docker/build-push-action@c3c9e263c25d99ce0380d002d59b67737d91b0dc # v7.4.0` with
    `platforms: linux/amd64,linux/arm64`, `push: true`,
    `tags: <IMAGE>:sha-<github.sha>`, OCI labels
    `org.opencontainers.image.source=https://github.com/<repo>` and
    `org.opencontainers.image.revision=<github.sha>`;
  - `docker buildx imagetools inspect` asserts both `linux/amd64` and `linux/arm64` are
    present; exports the digest as job output.
- Job `promote` (`needs: publish`): `contents: read`, `packages: write`;
  `concurrency: {group: ghcr-promote, cancel-in-progress: false}`;
  re-authenticates to `ghcr.io`, resolves the current `main` tip from
  `https://api.github.com/repos/<repo>/commits/main`, inspects that tip's
  `<IMAGE>:sha-<tip>` image to get its digest, and runs
  `docker buildx imagetools create --tag <IMAGE>:latest <IMAGE>@<digest>` (no rebuild).
  Because GitHub keeps only one pending job per concurrency group, an older build's
  promotion does not skip when a newer tip exists: it promotes whichever commit is the
  current tip at that moment, then rechecks the tip and repeats if `main` moved during
  promotion. `latest` therefore always ends up pointing at the current tip's image.
- No `always()` or `continue-on-error` is used anywhere, so a failed `checks` job prevents
  login and publication.

### Release acceptance checks

| Event or fault | Expected result |
| --- | --- |
| PR, including a fork | Read-only CI; no registry login or push. |
| Push to main with formatting, lint, test or coverage failure | `checks` fails; no image published. |
| Passing main push, including docs-only | One CI run through reusable workflow; `sha-<full-sha>` image for `linux/amd64` and `linux/arm64`. |
| Two main builds finish out of order | Each retains its `sha-<sha>` image; the serialized promotion resolves the current main tip and promotes that tip's digest to `latest`. |
| Recreate the service with a previous image | Previous image starts with the persistent state volume; rollback procedure below restores unchanged owned fields. |

These workflow behaviors (triggers, pinned SHAs, permissions, job dependencies, tag
format, lowercase namespace, OCI labels, absence of `always()`/`continue-on-error`, Compose
definitions) are asserted by `scripts/tests/workflows_test.go` and `actionlint`.

## Troubleshooting

| Symptom | Cause in this design | Next step |
| --- | --- | --- |
| Startup exits with status 2 and a secret file error | `OWUI_KEY_FILE` is missing, empty or not readable by UID 10001 | Make the secret file readable by the container user (for native Linux: `sudo chown 10001:10001 secrets/owui_key`, mode 600). This happens before any HTTP request and is distinct from an HTTP 401/403 response below. |
| HTTP 401/403 on `/api/models` or `/api/v1/models/all` | Missing/invalid `OWUI_KEY`/`OWUI_KEY_FILE`, non-admin key, or Open WebUI API key endpoint restrictions | Use an admin-owned key, check the secret file content; `/api/v1/models/all` is admin-only. The worker stops writing and exits 1. |
| HTTP 401/403 on `/api/v1/models/model` | The admin user has `BYPASS_ADMIN_ACCESS_CONTROL=false`, or the record is not writable | Enable bypass or grant write access; the model is skipped with an error. |
| A model is discovered but never changed | Prefix mismatch, model not in a non-empty `apply_allowlist`, or `SYNC_MODE=dry-run` | Check `dry-run plan` log reasons and `unresolved` count; verify `connections.<key>.prefix` matches the Open WebUI Prefix ID exactly (no dot). |
| "model has no saved record" / create is skipped | Model is a preset (`base_model_id` set), disabled, or lacked native fields | Check the reasons; only unsaved base models with an eligible owned field are created |
| "pre-existing control preserved" / "existing description preserved" | A saved control at `catalogThinking`, reasoning-driving params (`reasoning`, `reasoning_effort`, `thinking`) or a description already existed before the worker managed it | On first encounter the worker never claims existing fields. Edit or remove the pre-existing value in Open WebUI admin if you want the worker to manage it. |
| `conflicted` models | An operator changed or removed a value the worker owned since its last verified write | The worker preserves the operator value and reports `conflict`. To let the worker take over again, revert the value to the worker's last applied value (shown in `managed_json.last_applied`). Note that removing the ownership entry from `sync.sqlite3` alone does not resume management of a populated control/description: with no ownership the worker treats the existing value as pre-existing and preserves it. To adopt a different value, edit the field in the Open WebUI admin UI first. |
| `stale` models | Provider metadata missing/failed or a previously managed model disappeared from the live list | Provider outage: last verified value is retained; missing models are marked stale only after repeated healthy polls (default 3). Check logs for the provider. |
| Catalog errors / stale catalog | models.dev timeout, 5xx or malformed JSON | Previous validated catalog is kept and flagged stale; no per-model retries. The next cycle after TTL succeeds automatically. |
| Native context meter missing / `partial` | DeepSeek/OpenCode/Z.ai expose context under other field names, not top-level `context_length` | Set `require_native_context_display: false` (default) if description/help text is enough; otherwise a separate read-only response transformer is required (out of scope). |
| "max_writes_per_run reached" | More planned writes than `max_writes_per_run` (default 25) | Raise the cap or approve models in batches via `apply_allowlist`. |
| "mass change guard" | More than half of ≥5 owned models would lose options/controls in one pass | Review provider responses; this aborts those writes to prevent mass removal. |
| 409 `version_conflict` | Record changed between re-read and write | The worker re-reads and re-plans once; avoid concurrent bulk edits in the admin UI. |
| New override not visible to regular users | New overrides are private unless access grants are set | For an override that already exists, share it in the Open WebUI admin UI (or update its access grants). `new_model_access_grants` only applies to overrides created in the future, not to existing ones. |
| Health check fails | `/data/heartbeat.json` missing or older than 5 minutes | Check container logs; make sure `/data` is writable by UID 10001. |

## Rollback

1. **Stop scheduled writes:** set `SYNC_MODE=dry-run` and recreate the service
   (`SYNC_MODE=dry-run docker compose up -d model-sync`).
2. **Roll back the image:** set `MODEL_SYNC_IMAGE` to a previous digest or `sha-<sha>` and
   recreate the service, keeping the `model-sync-data` volume so SQLite and the catalog
   cache remain.
3. **Restore only unchanged worker-owned fields:** while the container is stopped, copy the
   database out of the volume:

   ```bash
   VOLUME="$(docker volume ls -q | grep '^<project>_model-sync-data$')"
   docker run --rm -v "$VOLUME":/data:ro -v "$PWD":/out alpine:3.25 \
     cp /data/sync.sqlite3 /out/sync.sqlite3.backup
   ```

   Then inspect it with any SQLite client:

   ```sql
   SELECT owui_id, managed_json FROM model_state;
   ```

   Each managed path (`params.model_controls.catalogThinking`, `meta.description`, etc.)
   has `{original: {present, value}, last_applied, source, verified_at}`. For each path
   where the current Open WebUI value still equals `last_applied`, restore `original` in the
   admin UI (or via `POST /api/v1/models/model/update`): if `present` is false, remove the
   key; otherwise set the original value. Never overwrite an operator-edited value.

   **Pending writes are not in `managed_json`.** If `serve` was interrupted after Open
   WebUI accepted a write but before SQLite finalized ownership, the local evidence is in
   `pending_json` instead:

   ```sql
   SELECT owui_id, pending_json FROM model_state WHERE pending_json IS NOT NULL;
   ```

   Each pending entry is `{op, intended, prior, observed_updated_at, started_at}` where
   `intended` maps owned paths to the intended value and `prior` maps each path to
   `{present, value}` from before the write. Because the container is now in dry-run,
   startup pending recovery does not run, so the worker will not touch these rows. For each
   pending path, compare the current Open WebUI value with `intended` and `prior`:

   - current equals `intended` and Open WebUI's model history (`GET /api/v1/models/model/history?id=<id>`)
     shows a `model-sync: reconcile owned fields` commit: the worker's write landed.
     For an update, restore `prior` (if `present` is false, remove the key; otherwise set
     the original value). For `op: "create"`, the override was created by the worker: use
     **Reset** or delete in the admin UI, or remove the owned fields as described above.
   - current equals `prior` (or is absent when `present` is false): the write never landed;
     nothing to restore.
   - current matches neither: an operator edited the field after the interruption; preserve
     the operator value and do not overwrite it.

   Do not restart apply-mode scheduled writes just to clear pending entries. If you want the
   worker to resolve them, do so only after deciding whether the remote value should be
   kept, then run apply mode with the same volume and a plan you have reviewed.
4. **Created overrides:** do not try to identify worker-created records from
   `managed_json` alone. `original.present: false` also appears for fields that were absent
   on records the worker only updated, and absent managed fields say nothing about the
   record. Use your pre-apply inventory or backup (or a saved record's creation dates) to
   identify records the worker created, then review the record and use **Reset** or delete
   in the Open WebUI admin UI if you want to remove the override. For all other records,
   restore only the owned fields as described in Step 3.
5. **Backup/restore state:** stop the container, copy `sync.sqlite3`, `catalog.json` and
   `catalog.meta.json` out of the volume, and restore them into a fresh volume. If state is
   lost, the worker falls back to first-run preservation rules and never claims existing
   fields.

## Security notes

- Never commit `secrets/`, `data/`, `config.yaml` or `.sqlite3` files; they are in
  `.gitignore` and `.dockerignore`.
- Use an admin-owned Open WebUI API key, keep it in a secret mount (`/run/secrets/owui_key`,
  mode 600), and never paste it into logs or config files. On native Linux the host file
  must be owned by the worker's runtime UID/GID (`sudo chown 10001:10001 secrets/owui_key`)
  because Compose bind-mounts file-backed secrets.
- The container drops all capabilities, sets `no-new-privileges`, runs as UID/GID 10001
  with a read-only root filesystem, publishes no ports and does not mount the Docker socket.
- The worker never logs the API key, request headers, prompts or full model records, and
  never stores them in SQLite.
- It never sends catalog URLs with credentials and never copies arbitrary catalog fields
  into outgoing requests; outgoing parameter names/shapes are whitelisted per adapter.
- The worker has no access to provider credentials and makes no calls to upstream provider
  APIs (per-model requests are disabled in release 1).
- Keep the state volume private; if an external display transformer is used later, publish
  only a sanitized JSON map to a separate read-only volume, never the SQLite volume.

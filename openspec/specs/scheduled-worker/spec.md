# scheduled-worker Specification

## Purpose

Runs one replica of the sync worker with a Go-owned timer that triggers discovery at startup and on a configurable interval, coalesces overlapping runs, retries transient failures with backoff, honors Retry-After, exposes a local health check, handles SIGTERM cleanly and enforces configuration and CLI exit codes.

## Requirements

### Requirement: Run a single-replica scheduler with startup and periodic polls
The worker SHALL run as a single replica with an internal Go timer that executes one sync cycle at startup and then once per `poll_interval` (default `1h`, 15 minutes allowed). It SHALL coalesce overlapping runs so a slow cycle never runs concurrently with another, SHALL retry transient failures with exponential backoff, SHALL honor an upstream `Retry-After` header, and SHALL expose no port and need no host cron, Redis, webhook receiver or Docker socket.

#### Scenario: Startup run and hourly cadence
- **WHEN** `serve` starts with `poll_interval: 1h`
- **THEN** one cycle runs immediately and the next cycle starts one hour after the previous cycle completes, with no overlapping run

#### Scenario: Slow cycle coalesces
- **WHEN** the timer fires while a previous cycle is still running
- **THEN** no second concurrent cycle starts and no additional Open WebUI refresh request is sent

#### Scenario: Retry-After is honored
- **WHEN** Open WebUI returns HTTP 429 with `Retry-After: 120`
- **THEN** the worker waits at least 120 seconds before retrying and logs the retry delay without logging credentials

#### Scenario: No exposed network listener
- **WHEN** the container runs `serve`
- **THEN** the process binds no listening port and does not mount the Docker socket

### Requirement: Clean shutdown and health heartbeat
The worker SHALL handle SIGTERM/SIGINT by stopping the timer, finishing or aborting the current cycle at a safe boundary, closing SQLite cleanly and exiting 0. It SHALL maintain a scheduler heartbeat on the state volume. `health --state-dir <dir>` SHALL be lightweight and local, SHALL examine the heartbeat only, exit 0 when fresh and non-zero when missing or stale, and SHALL make no network calls to upstreams or Open WebUI.

#### Scenario: SIGTERM during idle wait
- **WHEN** the process receives SIGTERM between cycles
- **THEN** it stops the timer, closes SQLite and exits 0 promptly

#### Scenario: Health with fresh heartbeat
- **WHEN** `model-sync health --state-dir /data` runs after the scheduler updated the heartbeat within the staleness window
- **THEN** it prints a status line and exits 0 without contacting Open WebUI or models.dev

#### Scenario: Health with no heartbeat
- **WHEN** `health` runs on an empty directory
- **THEN** it exits non-zero with a message that no heartbeat exists

#### Scenario: Health with stale heartbeat
- **WHEN** the heartbeat is older than the configured staleness window
- **THEN** it exits non-zero and reports the age of the heartbeat

#### Scenario: Upstream failure does not break health
- **WHEN** the last cycle failed because Open WebUI was unreachable
- **THEN** the scheduler heartbeat remains fresh (scheduler alive) and the upstream error is reported in the run report/logs, not by the health command

### Requirement: Configuration, environment and CLI contract
The worker SHALL load YAML configuration from `--config` (default `/etc/model-sync/config.yaml`) with environment overrides `OWUI_URL`, `OWUI_KEY` or `OWUI_KEY_FILE` and `SYNC_MODE` (`dry-run` default, `apply`). It SHALL validate configuration up front and fail with a non-zero exit and a clear error on invalid values or secrets. The CLI SHALL provide `serve --config ...`, `run --config ...` (one cycle) and `health --state-dir ...`.

#### Sample configuration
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
apply_all_mapped_models: false
features:
  reasoning_controls: true
  context_description_if_empty: true
  context_help_on_managed_controls: true
  require_native_context_display: false
  manage_vision: false
  manage_compaction: false
```

#### Scenario: Secret is read from file
- **WHEN** `OWUI_KEY_FILE=/run/secrets/owui_key` points to a readable file and `OWUI_KEY` is unset
- **THEN** the worker authenticates with the trimmed file content and never logs it

#### Scenario: Invalid config exits non-zero
- **WHEN** the config uses an unknown adapter name, a duplicate prefix, an invalid duration or an empty connection map
- **THEN** the command prints a clear validation error and exits non-zero before making any HTTP call

#### Scenario: Apply mode fails closed
- **WHEN** `SYNC_MODE=apply`, `apply_allowlist` is empty and `apply_all_mapped_models` is false
- **THEN** `serve` and `run` exit non-zero without writing any model

#### Scenario: Dry-run is the default
- **WHEN** `SYNC_MODE` is unset
- **THEN** the worker runs in dry-run mode and issues no create or update requests

#### Scenario: Missing secret file
- **WHEN** `OWUI_KEY_FILE` points to a missing file and `OWUI_KEY` is unset
- **THEN** the command exits non-zero with a clear error mentioning the path and no secret content

### Requirement: Bootstrap retry against a temporarily unavailable Open WebUI
When Open WebUI is temporarily unavailable at startup, the worker SHALL retry with backoff instead of exiting, and SHALL report the failure without writes while retries are pending. Missing models in a temporarily empty or failed provider list SHALL be confirmed on multiple healthy polls before local stale marking.

#### Scenario: Open WebUI down then up
- **WHEN** the first 3 requests to Open WebUI fail with connection refused and the 4th succeeds
- **THEN** the worker keeps retrying, completes the cycle on success, and does not exit during the startup outage

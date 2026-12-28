# Spec Delta

## MODIFIED Requirements

### Requirement: Configuration, environment and CLI contract
The worker SHALL load YAML configuration from `--config` (default `/etc/model-sync/config.yaml`) with environment overrides `OWUI_URL`, `OWUI_KEY`/`OWUI_KEY_FILE`, `SYNC_MODE` (`dry-run` default, `apply`), `LOG_LEVEL` and `LOG_FORMAT`, validate up front and fail with a non-zero exit and clear error on invalid values or secrets, and provide `serve`, `run` and `health` CLI commands. Logs SHALL be structured `log/slog` output to stdout honoring `LOG_LEVEL` and `LOG_FORMAT`.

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
- **WHEN** `SYNC_MODE=apply` and `apply_allowlist` is empty
- **THEN** the worker starts and all mapped models on configured connections are eligible for writes, bounded by `max_writes_per_run` and the mass-change guard; no fail-closed configuration error is raised

#### Scenario: Non-empty allowlist restricts writes
- **WHEN** `SYNC_MODE=apply` and `apply_allowlist` lists `ds.deepseek-flash`
- **THEN** only listed Open WebUI model IDs are eligible for writes and other mapped models are reported skipped with a reason

#### Scenario: Dry-run is the default
- **WHEN** `SYNC_MODE` is unset
- **THEN** the worker runs in dry-run mode and issues no create or update requests

#### Scenario: Missing secret file
- **WHEN** `OWUI_KEY_FILE` points to a missing file and `OWUI_KEY` is unset
- **THEN** the command exits non-zero with a clear error mentioning the path and no secret content

#### Scenario: Default logging is info text
- **WHEN** neither `LOG_LEVEL` nor `LOG_FORMAT` is set
- **THEN** logs use `slog.NewTextHandler` at `slog.LevelInfo` on stdout, matching the existing `time=... level=INFO msg=...` format

#### Scenario: Logging level and format from environment
- **WHEN** `LOG_LEVEL=debug` and `LOG_FORMAT=json` are set
- **THEN** every log record (CLI startup, scheduler and engine) is emitted as a JSON object on stdout at `DEBUG` and above, including the previously suppressed `unresolved reasoning metadata` debug record

#### Scenario: Invalid LOG_LEVEL or LOG_FORMAT exits non-zero
- **WHEN** `LOG_LEVEL=verbose` or `LOG_FORMAT=xml` is set
- **THEN** the command prints a clear validation error naming the variable and exits with code 2 before making any HTTP call

# Spec Delta

## ADDED Requirements

### Requirement: Populated configuration examples and log level documentation
The README SHALL include populated example configurations with dummy values: Open WebUI connection settings (prefix, base URL, dummy API key) paired with a matching worker config, and a minimal "import everything missing" config snippet. The README environment table SHALL document `LOG_LEVEL` and `LOG_FORMAT`.

#### Scenario: Populated example maps prefixes to adapters
- **WHEN** an operator reads the README configuration section
- **THEN** it shows dummy Open WebUI connections for OpenRouter, OpenCode, DeepSeek and Z.ai with their prefix IDs, base URLs and placeholder API keys, and a matching worker `connections:` map using the same prefixes

#### Scenario: Minimal import-everything snippet is documented
- **WHEN** an operator wants to import every missing model from a source into Open WebUI
- **THEN** the README shows a minimal config with one connection, enabled features, an empty `apply_allowlist`, and the dry-run-then-`SYNC_MODE=apply` commands

#### Scenario: Log environment variables documented
- **WHEN** an operator reads the README environment variables table
- **THEN** `LOG_LEVEL` (default `info`, values `debug`/`info`/`warn`/`error`) and `LOG_FORMAT` (default `text`, values `text`/`json`) are documented with their effects

## MODIFIED Requirements

### Requirement: Compose deployment with hardened runtime
The repository SHALL provide `compose.yaml` pulling `MODEL_SYNC_IMAGE` (required) and running the worker hardened: read-only root filesystem, no capabilities, `no-new-privileges`, read-only config mount, secret mount, `/data` volume, healthcheck, no published ports and no Docker socket. Compose SHALL pass through `LOG_LEVEL` (default `info`) and `LOG_FORMAT` (default `text`). It SHALL also provide `compose.build.yaml` and a sample configuration.

#### Scenario: Hardened Compose service definition
- **WHEN** `compose.yaml` is inspected
- **THEN** the `model-sync` service has `restart: unless-stopped`, `init: true`, `read_only: true`, `tmpfs: [/tmp]`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, command `["serve", "--config", "/etc/model-sync/config.yaml"]`, environment `OWUI_URL`, `OWUI_KEY_FILE`, `SYNC_MODE` (default `dry-run`), `LOG_LEVEL` (default `info`) and `LOG_FORMAT` (default `text`), secret `owui_key` from `./secrets/owui_key`, volumes `model-sync-data:/data` and `./config.yaml:/etc/model-sync/config.yaml:ro`, and healthcheck `["CMD", "/app/model-sync", "health", "--state-dir", "/data"]`

#### Scenario: Compose config validates with dummy secret and local tag
- **WHEN** `secrets/owui_key` contains a dummy value and `MODEL_SYNC_IMAGE=local/model-sync:test`
- **THEN** `docker compose -f compose.yaml config --quiet` succeeds and `docker compose -f compose.yaml -f compose.build.yaml config --quiet` succeeds

#### Scenario: Compose up in dry-run against fixture
- **WHEN** `SYNC_MODE=dry-run docker compose up -d model-sync` runs against a local fixture Open WebUI service
- **THEN** the container stays running, logs a dry-run report, makes no remote writes, passes its healthcheck and stops cleanly on SIGTERM

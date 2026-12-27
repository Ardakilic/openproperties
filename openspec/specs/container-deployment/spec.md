# container-deployment Specification

## Purpose

Builds and runs the worker as a hardened multi-platform Docker image and Compose deployment, with a non-root read-only runtime, mounted secret, persistent state volume, healthcheck, and documented installation, configuration, troubleshooting and rollback.

## Requirements

### Requirement: Multi-stage multi-platform Docker image
The repository SHALL provide a `Dockerfile` and `.dockerignore` that build one multi-platform image for `linux/amd64` and `linux/arm64` with a non-root runtime user, trusted CA certificates, a compatible SQLite driver, a writable `/data` directory owned by that user, and `/app/model-sync` as the entrypoint. The build context SHALL exclude secrets and state directories.

#### Scenario: Image starts as non-root and writes state volume
- **WHEN** the built image runs with a named volume mounted at `/data` and `command: ["serve", "--config", "/etc/model-sync/config.yaml"]`
- **THEN** the process runs as the non-root user, can create `/data/sync.sqlite3` and the catalog cache file, and can read the mounted secret file

#### Scenario: Secrets and state excluded from build context
- **WHEN** `secrets/owui_key` or `data/sync.sqlite3` exists locally
- **THEN** `.dockerignore` excludes them so they never enter image layers

#### Scenario: Both platforms are built
- **WHEN** the Docker image is built with `platforms: linux/amd64,linux/arm64`
- **THEN** one multi-platform image index is produced containing both manifests, and the SQLite driver opens a database on both architectures

### Requirement: Compose deployment with hardened runtime
The repository SHALL provide `compose.yaml` pulling `MODEL_SYNC_IMAGE` (required) and running the worker hardened: read-only root filesystem, no capabilities, `no-new-privileges`, read-only config mount, secret mount, `/data` volume, healthcheck, no published ports and no Docker socket. It SHALL also provide `compose.build.yaml` and a sample configuration.

#### Scenario: Hardened Compose service definition
- **WHEN** `compose.yaml` is inspected
- **THEN** the `model-sync` service has `restart: unless-stopped`, `init: true`, `read_only: true`, `tmpfs: [/tmp]`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, command `["serve", "--config", "/etc/model-sync/config.yaml"]`, environment `OWUI_URL`, `OWUI_KEY_FILE` and `SYNC_MODE` (default `dry-run`), secret `owui_key` from `./secrets/owui_key`, volumes `model-sync-data:/data` and `./config.yaml:/etc/model-sync/config.yaml:ro`, and healthcheck `["CMD", "/app/model-sync", "health", "--state-dir", "/data"]`

#### Scenario: Compose config validates with dummy secret and local tag
- **WHEN** `secrets/owui_key` contains a dummy value and `MODEL_SYNC_IMAGE=local/model-sync:test`
- **THEN** `docker compose -f compose.yaml config --quiet` succeeds and `docker compose -f compose.yaml -f compose.build.yaml config --quiet` succeeds

#### Scenario: Compose up in dry-run against fixture
- **WHEN** `SYNC_MODE=dry-run docker compose up -d model-sync` runs against a local fixture Open WebUI service
- **THEN** the container stays running, logs a dry-run report, makes no remote writes, passes its healthcheck and stops cleanly on SIGTERM

### Requirement: Documented installation, configuration, troubleshooting and rollback
The README SHALL document installation from GHCR (SHAs and digests, private-package login), configuration and deployment into an existing Open WebUI Compose project or shared network, dry-run-first rollout, healthchecks, troubleshooting, and rollback with the state volume retained.

#### Scenario: Rollback to a previous image digest keeps state
- **WHEN** an operator recreates the service with an earlier image digest and the same named volume
- **THEN** the prior image starts, reads the existing SQLite and catalog cache, and the documented procedure restores only unchanged worker-owned fields

#### Scenario: Private GHCR package login documented
- **WHEN** an operator deploys from a private GHCR package
- **THEN** the README documents `docker login ghcr.io` with a token that has `read:packages` and pulling by digest

#### Scenario: Troubleshooting covers common failures
- **WHEN** an operator hits HTTP 401/403, missing models, a stale catalog, a manual-edit conflict, or a missing native meter
- **THEN** the README names the symptom, the cause in this design and the concrete next step

#### Scenario: Configuration and rollout documented
- **WHEN** an operator reads the README before deploying
- **THEN** every YAML key and feature flag, the environment variables, secret preparation, volume preparation, merging into an existing Open WebUI Compose project or shared network (with `open-webui:8080` replacement), the dry-run-then-allowlisted-apply rollout and healthcheck behavior are documented with runnable commands

### Requirement: Container smoke tests are part of CI
CI SHALL build the container, validate Compose with a dummy secret and local tag, and run a dry-run smoke test against a local fixture service, confirming the non-root process writes the state volume, reads the secret, reports healthy and makes no remote writes.

#### Scenario: Smoke test detects writes in dry-run
- **WHEN** the CI fixture service records all HTTP requests during the dry-run smoke test
- **THEN** the test asserts there are zero `POST` requests to `/api/v1/models/create`, `/api/v1/models/model/update` or `/api/v1/models/sync`

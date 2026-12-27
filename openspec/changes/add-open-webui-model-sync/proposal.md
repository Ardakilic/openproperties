# Proposal

## Why

Open WebUI shows native Thinking controls and a context meter only from metadata it discovers at runtime. The four OpenAI-compatible connections (OpenRouter, OpenCode, DeepSeek, Z.ai) report that metadata in different shapes, and Open WebUI does not translate it into saved `model_controls` or context descriptions. Without a worker, every new or changed model needs manual configuration, effort lists go stale under stable model IDs, and context sizes disappear when a provider renames a field. This repository is currently an empty OpenSpec scaffold, so the standalone Go worker, its SQLite state, Docker/Compose deployment and CI/GHCR publication are all greenfield.

## What Changes

- Add a standalone Go module at the repository root (`github.com/Ardakilic/openproperties`) with a thin CLI entry point and separated packages for Open WebUI client, provider adapters, models.dev catalog cache, reconciliation, SQLite storage and scheduling.
- Add a `serve` command that polls Open WebUI (`GET /api/models?refresh=true`) at startup and on an interval (default 1 hour), reads saved records (`GET /api/v1/models/all`, `GET /api/v1/models/model?id=...`), resolves fields provider-first with a shared 24-hour models.dev `api.json` fallback, and performs targeted read-modify-write updates with readback verification. `SYNC_MODE=dry-run` is the default and never writes.
- Manage one owned key, `params.model_controls.catalogThinking`, per eligible base model, preserving manual edits and unrelated params/meta, refusing collisions and mass changes, capping writes per run, and persisting ownership, provenance and pending writes in SQLite (`/data/sync.sqlite3`) so restarts recover without duplicate creates.
- Add optional context display through an empty `meta.description` and managed-control help text, distinguishing that from the native numeric context meter (which reads `context_length` from the live Open WebUI model list and is therefore partial unless natively reported).
- Add a `health` command for container health checks based on the scheduler heartbeat.
- Add multi-stage `Dockerfile` (linux/amd64 and linux/arm64), `.dockerignore`, `compose.yaml`, optional `compose.build.yaml`, sample configuration (`config.example.yaml`), Makefile, CI scripts, fixtures and tests.
- Add `.github/workflows/ci.yml` (on `pull_request` and `workflow_call`, read-only) and `.github/workflows/publish-ghcr.yml` (on push to `main`, calls CI for the commit, then publishes `ghcr.io/ardakilic/openproperties:sha-<full-sha>` for linux/amd64 and linux/arm64 and promotes `latest` only if the commit is still the main tip).
- Enforce an exact unrounded aggregate Go statement coverage gate of 90% via a version-controlled checker with tests (8,999/10,000 fails, 9,000/10,000 passes, 9,001/10,000 passes, 0/0 fails).

## Capabilities

### New Capabilities
- `provider-discovery`: discovering live Open WebUI models, mapping prefixes to configured connections, resolving provider fields first, using a shared cached models.dev fallback, and compiling per-adapter native control and context facts without false positives.
- `model-controls-sync`: reconciling desired settings against saved Open WebUI records with a single owned control key, preserving manual edits, writing and verifying targeted changes, tracking state in SQLite, and surfacing conflicts, staleness and partial outcomes.
- `context-display`: surfacing context and output limits in an empty model description or managed control help text while preserving existing text and reporting native meter gaps as partial.
- `scheduled-worker`: running a single-replica scheduler with startup and periodic polls, retry/backoff, graceful shutdown, config loading, CLI commands and exit codes.
- `container-deployment`: building and running a multi-platform Docker image and Compose deployment with non-root runtime, read-only root filesystem, secrets and persistent state.
- `ci-and-publishing`: reusable pull-request CI with formatting, vet, lint, race tests and exact coverage gate, plus commit-gated multi-platform GHCR publication and latest promotion.

### Modified Capabilities

## Impact

- New files only: `go.mod`, `go.sum`, Go packages under the module root (entry point plus internal packages), `Dockerfile`, `.dockerignore`, `compose.yaml`, `compose.build.yaml`, `config.example.yaml` (copied to git-ignored `config.yaml`), `Makefile`, scripts, fixtures, `.github/workflows/ci.yml`, `.github/workflows/publish-ghcr.yml`, `.golangci.yml`, `migrations/`, README and tests.
- External systems: an existing Open WebUI instance (v0.14.3 reviewed) and read access to `https://models.dev/api.json`; no upstream provider credentials are used in the default design.
- No chat-path changes and no modification to Open WebUI's database.

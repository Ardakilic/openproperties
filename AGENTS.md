# AGENTS.md

Single-replica Go worker (`github.com/Ardakilic/openproperties`) that keeps Open WebUI
native **Thinking** model controls and context/output capacity display current for
OpenRouter, OpenCode, DeepSeek and Z.ai connections.

## Commands

Run from the repository root (see `Makefile`):

- `make fmt` — `gofmt -w .`
- `make mod-check` — `go mod verify` + `go mod tidy -diff`
- `make fmt-check` — fail if `gofmt -l .` prints anything
- `make lint` — `go vet ./...`, `golangci-lint run ./...`, `go build ./...`
- `make test` — `go test -count=1 -race ./...`
- `make cover` — `scripts/ci/test-cover.sh` then `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml`
- `make workflows` — actionlint, Compose config validation, workflow tests, strict OpenSpec validation
- `make openspec` — `openspec validate <active-change> --strict`
- `make smoke` — multi-platform build and dry-run container smoke test (Docker required)
- `make build` — build `bin/model-sync`
- `make docker-build` — build local `model-sync:local` image
- `make ci` — all CI checks (`scripts/ci/*.sh` used by `.github/workflows/ci.yml`; requires Docker)

If Go is absent locally, run Go checks in `golang:1.27.5` (`golang:1.27.5-alpine` for
non-race checks; `-race` needs cgo).

## Tooling pins

- Go 1.27.5 (`go.mod`)
- golangci-lint v2.16.0
- actionlint v1.7.12
- OpenSpec CLI 2.4.2 (`@fission-ai/openspec`)
- go-test-coverage v2.23.1 (CI action pinned to full commit SHA
  `ea9375dbb658d88563d407afcf2a02463c81edea`)
- Docker Buildx and Docker Compose

## Layout

- `cmd/model-sync/` — thin entry point (`os.Exit(cli.Run(...))`)
- `internal/cli/` — `serve`, `run`, `health`, `version`
- `internal/config/` — YAML loading, env overrides, validation, secret resolution
- `internal/owui/` — Open WebUI HTTP client
- `internal/providers/` — provider metadata adapters and control compilation
- `internal/catalog/` — models.dev `api.json` cache
- `internal/reconcile/` — planner, sync engine, pending-write protocol
- `internal/store/` — SQLite state and embedded migrations
- `internal/scheduler/` — timer loop, heartbeat, graceful shutdown
- `migrations/` — schema source, mirrored in `internal/store/migrations/`
- `scripts/ci/` — CI scripts shared by `make ci` and GitHub Actions
- `scripts/tests/` — workflow, Compose and coverage-guard tests
- `.testcoverage.yml` — coverage configuration (`profile: .artifacts/coverage.out`, `threshold.total: 90`)

See `README.md` for behavior, deployment and troubleshooting; `open-webui-model-sync-plan.md`
for the full design plan.

## Runtime invariants

- Dry-run is the default (`SYNC_MODE` unset or `dry-run` never writes). In apply mode an
  empty `apply_allowlist` allows all mapped models on configured connections; a non-empty
  list restricts writes to the listed Open WebUI IDs. `apply_all_mapped_models` is removed.
- Logs are structured `log/slog` output to stdout; `LOG_LEVEL` (`debug`/`info`/`warn`/`error`,
  default `info`) and `LOG_FORMAT` (`text`/`json`, default `text`) are validated at startup
  and invalid values exit 2.
- Never log or store the Open WebUI API key. It is read once at startup from `OWUI_KEY` or
  `OWUI_KEY_FILE` (`/run/secrets/owui_key` in Compose); restart after rotating it.
- Never call `GET /openai/config` (returns plaintext keys) or `POST /api/v1/models/sync`
  (deletes omitted models).
- Never write `meta.context_length`.
- Write only owned paths: `params.model_controls.catalogThinking`, `meta.description`, the
  managed control help text, `meta.capabilities.vision` and
  `params.compact_token_threshold`.
- Config `/etc/model-sync/config.yaml` is loaded once at startup; restart after edits.
- State `/data/sync.sqlite3`, heartbeat `/data/heartbeat.json`; `health` is local-only with
  a 5-minute staleness window.
- Container runs as UID/GID 10001 with a read-only root filesystem; only `/tmp` and `/data`
  are writable.
- Exit codes: `0` success, `1` runtime/upstream error, `2` usage/config/validation error.

## Change and testing rules

- Before handoff run `make fmt-check mod-check lint cover workflows` (or the equivalent
  Go 1.27.5 container commands).
- Coverage gate: go-test-coverage v2.23.1 reads `.testcoverage.yml`
  (`threshold.total: 90`, rounded to one decimal so 89.95% passes).
  `scripts/ci/coverage-guard.sh` fails on missing, empty, mode-only or zero-statement
  profiles before the threshold gate runs.
- Update `scripts/tests/workflows_test.go` when changing workflows, Compose files, the
  Dockerfile or the example config, and `scripts/tests/coverage_guard_test.go` when changing
  the guard.
- OpenSpec uses the `spec-driven` workflow; validate changes with
  `openspec validate <change> --strict` and `make openspec`.
- Never commit `secrets/`, `data/`, `config.yaml`, `.artifacts/`, `bin/` or `*.sqlite3*`.

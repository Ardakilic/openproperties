# Proposal

## Why

Operators cannot see from the README how a real config maps to Open WebUI connections, the apply policy needs a second boolean (`apply_all_mapped_models`) to mean "everything", and the worker's `log/slog` logging is hardcoded to `INFO` + text output with no way to enable debug logging (the only `Debug` message is unreachable). Dependencies and docs also need an explicit validation pass.

## What Changes

- Add `LOG_LEVEL` (env, default `info`; accepts `debug`, `info`, `warn`, `error`, case-insensitive) and `LOG_FORMAT` (env, default `text`; accepts `text`, `json`) read in `internal/config` and wired into `internal/cli/serve.go`'s `newLogger`, which selects `slog.NewTextHandler` or `slog.NewJSONHandler` with the parsed `slog.Level`. Invalid values fail config validation (exit 2). Logging stays on stdout; existing structured messages/attrs in engine, scheduler and CLI stay unchanged.
- **BREAKING**: Remove `apply_all_mapped_models` (config field, engine option, planner policy, example config, tests, docs, specs). In apply mode an empty `apply_allowlist` now allows all mapped models on configured connections, and a non-empty `apply_allowlist` restricts writes to the listed Open WebUI IDs. Apply mode no longer exits 2 on an empty allowlist. Dry-run default, `max_writes_per_run` and the mass-change guard stay in force.
- Expand `README.md` configuration docs with populated examples using dummy values: Open WebUI connection settings (prefix, base URL, dummy API key) paired with a populated worker config, plus a minimal "import everything missing" config snippet, the `LOG_LEVEL`/`LOG_FORMAT` env rows, and updated rollout/troubleshooting text. Update `config.example.yaml`, `compose.yaml`, `AGENTS.md`, `scripts/ci/smoke.sh` and `scripts/tests/workflows_test.go` to match.
- Validate `go.mod`: `log/slog` is standard library; `gopkg.in/yaml.v3` and `modernc.org/sqlite` are already direct requires (`go mod tidy -diff` empty, `go mod verify` passes). No new dependencies.

## Capabilities

### New Capabilities

### Modified Capabilities
- `scheduled-worker`: environment/CLI contract adds `LOG_LEVEL` and `LOG_FORMAT`; sample config drops `apply_all_mapped_models`; the "Apply mode fails closed" scenario now specifies that an empty allowlist allows all mapped models instead of exiting 2.
- `model-controls-sync`: "Bound write volume and fail closed" changes to allowlist semantics where empty `apply_allowlist` permits all mapped models and `apply_all_mapped_models` is removed.
- `container-deployment`: Compose environment and README configuration/rollout documentation requirements reflect the new env vars and populated examples.

## Impact

- `internal/config/config.go`, `internal/config/config_test.go`
- `internal/cli/serve.go`, `internal/cli/serve_internal_test.go`, `internal/cli/cli_test.go`
- `internal/reconcile/types.go`, `internal/reconcile/planner.go`, `internal/reconcile/engine.go`, `internal/reconcile/reconcile_test.go`, `internal/reconcile/engine_test.go`, `internal/reconcile/engine_more_test.go`
- `config.example.yaml`, `compose.yaml`, `README.md`, `AGENTS.md`, `scripts/ci/smoke.sh`, `scripts/tests/workflows_test.go`
- `openspec/specs/{scheduled-worker,model-controls-sync,container-deployment}/spec.md`
- No `go.mod`/`go.sum` change expected; no new Go dependencies.

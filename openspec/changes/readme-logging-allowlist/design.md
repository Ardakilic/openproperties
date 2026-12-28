# Design

## Context

Current state (verified in the repo at commit `baf5783`):

- Logging is already `log/slog`:
  - `internal/cli/serve.go:20-22` `newLogger(w io.Writer)` returns `slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo}))` — `TextHandler` to stdout, level hardcoded `Info`.
  - `internal/cli/serve.go:78` (`runOnceImplementation`) and `:102` (`serveLoopImpl`) call `newLogger(stdout)` and pass the logger to `reconcile.EngineOptions.Logger` and `scheduler.Options.Logger`.
  - `internal/scheduler/scheduler.go:40,73-75` and `internal/reconcile/engine.go:52,94-99` accept `*slog.Logger` with `slog.New(slog.DiscardHandler)` fallback.
  - All ~61 log calls use static message strings plus key/value attrs; no message interpolation. The only `Debug` call is `engine.go:218` (`unresolved reasoning metadata`), currently unreachable.
  - No `LOG_LEVEL` or `LOG_FORMAT` exists anywhere.
  - `internal/owui`, `internal/catalog`, `internal/providers`, `internal/store` have no logger.
  - Non-log CLI output uses `fmt.Fprintln/Fprintf`: `internal/cli/cli.go` (version, usage, unknown command, `error:`, `unexpected arguments`), `internal/cli/serve.go` (`error:` lines), `internal/cli/health.go` (`healthy:`/`unhealthy:` lines).
- Allowlist policy:
  - `internal/config/config.go:90-91` `ApplyAllowlist []string`, `ApplyAllMappedModels bool`.
  - `internal/config/config.go:261-263` apply mode fail-closed check.
  - `internal/reconcile/types.go:54-55` `Policy.ApplyAllowlist map[string]bool`, `Policy.ApplyAllMapped bool`.
  - `internal/reconcile/planner.go:294` `allowed := in.Policy.ApplyAllMapped || in.Policy.ApplyAllowlist[in.OWUIID]` and `:1079-1087` `Policy.IsAllowed`.
  - `internal/reconcile/engine.go:46-47` `EngineOptions.ApplyAllowlist`, `ApplyAllMappedModels`; `:225-231` and `:842-849` policy construction.
  - `internal/cli/serve.go:55-56` wires config into engine options.
- Example config/docs: `config.example.yaml:12-13`, `README.md:114-136,147-170,248-272,547`, `AGENTS.md:57-59`, `scripts/tests/workflows_test.go:433-442`, `scripts/ci/smoke.sh:178-186`.
- Open WebUI connection endpoints verified from provider docs: OpenRouter `https://openrouter.ai/api/v1`, DeepSeek `https://api.deepseek.com`, Z.ai `https://api.z.ai/api/paas/v4`, OpenCode Console `https://opencode.ai/inference/openai/v1` (or Go `https://opencode.ai/inference/go/openai/v1`). Open WebUI's API key field holds the provider key; the worker's `connections` section has no `api_key` field because credentials live in Open WebUI.
- Dependencies verified in `golang:1.27.5`: `go mod tidy -diff` empty (exit 0), `go mod verify` passes, imports across non-test and test files only use stdlib + `gopkg.in/yaml.v3` + `modernc.org/sqlite` (both direct requires). `log/slog` is stdlib.
- Go is not installed on the host; Go commands run in Docker `golang:1.27.5`/`golang:1.27.5-alpine` per `AGENTS.md`.
- Tests/scripts that depend on existing log text: `internal/cli/cli_test.go:359` (`dry_run=true`), `:407` (`discovery failed` in stderr), `:680,683` (`discovery failed`), `:431` (`HTTP 401` stderr); `scripts/ci/smoke.sh:233,238,294,299` (`dry_run=true`); health tests at `internal/cli/cli_test.go:265-306` (`no heartbeat`, `healthy`, `stale`, `malformed`).

## Goals / Non-Goals

**Goals:**
- Make log level and format configurable via `LOG_LEVEL` and `LOG_FORMAT` env vars using stdlib `log/slog`, with validation errors failing closed (exit 2) and defaults preserving current output (`info`, `text`).
- Remove `apply_all_mapped_models`; empty `apply_allowlist` in apply mode means all mapped models, non-empty means only listed IDs.
- README gets populated dummy examples (Open WebUI connection + worker config) and a minimal import-everything snippet.
- Confirm `go.mod` has all direct dependencies declared and no new dependency is needed for logging.

**Non-Goals:**
- Adding logging inside `owui`, `catalog`, `providers`, or `store` (retry/backoff/Retry-After logs) — not requested in this pass; chosen scope was "LOG_LEVEL + LOG_FORMAT" only.
- Converting CLI usage/version/health/error output to slog or JSON.
- Changing the SQLite schema, Open WebUI write behavior, owned paths, pending-write protocol, or scheduler cadence.
- Adding YAML keys for log level/format (env-only; simpler and matches `OWUI_URL`/`SYNC_MODE`/`OWUI_KEY`).
- Backwards-compat shim for old `apply_all_mapped_models` configs (plain `yaml.Unmarshal` silently ignores the unknown key).

## Decisions

### D1. `LOG_LEVEL` and `LOG_FORMAT` are environment-only overrides parsed in `internal/config`
- Add constants in `internal/config/config.go`, e.g. `DefaultLogLevel = "info"`, `DefaultLogFormat = "text"`; fields `LogLevel string \`yaml:"-"\`` and `LogFormat string \`yaml:"-"\`` on `Config`, defaulted in `Default()`.
- In `Load`, read `env("LOG_LEVEL")` / `env("LOG_FORMAT")`, trim/lowercase, default when unset/blank.
- Validate in `Validate()`: level must be one of `debug`, `info`, `warn`, `error`; format must be `text` or `json`. Error message names the variable and value, e.g. `unsupported LOG_LEVEL "verbose" (expected debug, info, warn or error)`. Invalid => `Load` returns error => CLI prints `error: invalid configuration: ...` to stderr and exits `ExitUsage` (2) before any HTTP call.
- Alternatives: parse with `slog.Level.UnmarshalText` — it also accepts numeric offsets like `INFO+2` and `Error-8`; restricting to the four documented names is clearer and maps to a testable error. `strings.EqualFold`/lowercasing gives case-insensitivity.

### D2. `newLogger` takes level and format, choosing slog handlers
- Change signature to `newLogger(w io.Writer, level slog.Level, format string) *slog.Logger` (or take `*config.Config`).
- `format == "json"` -> `slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})`, otherwise `slog.NewTextHandler(w, &slog.HandlerOptions{Level: level})`.
- Add `parseLogLevel(cfg.LogLevel) slog.Level` helper (or switch over validated constants).
- `runOnceImplementation` and `serveLoopImpl` pass the level/format from `cfg`.
- Default output remains `time=... level=INFO msg=...` on stdout; JSON output uses standard slog keys (`time`, `level`, `msg`, plus attrs).
- Tests that call `newLogger(&bytes.Buffer{})` in `internal/cli/serve_internal_test.go:31,42,46,153` must be updated to pass level and format.
- Existing `dry_run=true` and `"discovery failed"` assertions still pass in both formats since attrs keep values; JSON emits `"summary":"... dry_run=true"` and `"msg":"discovery failed"`.

### D3. Keep logging output on stdout; keep CLI errors/health plain text
- `newLogger(stdout)` is unchanged; existing tests read logs from stdout and errors from stderr.
- `LOG_LEVEL`/`LOG_FORMAT` only affect the slog logger used by CLI runtime events, engine and scheduler. Usage/version/health text stays as-is.
- `compose.yaml` adds `LOG_LEVEL: ${LOG_LEVEL:-info}` and `LOG_FORMAT: ${LOG_FORMAT:-text}` to `environment`, so Compose passthrough matches config defaults.

### D4. Remove `apply_all_mapped_models`; empty allowlist means all mapped models
- `internal/config/config.go`: remove `ApplyAllMappedModels` field and the validation block at lines 261-263.
- `internal/reconcile/types.go`: remove `Policy.ApplyAllMapped`; keep `ApplyAllowlist map[string]bool`.
- `internal/reconcile/planner.go:294`: `allowed := len(in.Policy.ApplyAllowlist) == 0 || in.Policy.ApplyAllowlist[in.OWUIID]`.
- `internal/reconcile/planner.go:1079-1087` `IsAllowed`: after `if !p.Apply { return false }`, `if len(p.ApplyAllowlist) == 0 { return true }`, then map lookup.
- `internal/reconcile/engine.go`: remove `EngineOptions.ApplyAllMappedModels` and its assignment in `Run` (`:226`) and `replanWith` (`:844`); keep allowlist map construction.
- `internal/cli/serve.go`: remove `ApplyAllMappedModels: cfg.ApplyAllMappedModels`.
- `config.example.yaml`: remove line 13; keep pilot `apply_allowlist: ["ds.deepseek-flash"]` in the main example or set `[]` with a comment? Decision: keep the main example allowlist non-empty for an explicit pilot, and show an empty allowlist in the minimal import-everything snippet + document semantics. (Tests assert `config.example.yaml` contains the key `apply_allowlist`, not its contents.)
- E2E test updates: `internal/config/config_test.go` remove `apply_all_mapped_models` from `sampleYAML:31`, remove `"apply empty allowlist"` validation case (`:227-231`), replace `TestApplyModeWithAllowlistOrAllMapped` (`:273-290`) with `TestApplyModeWithAllowlistOrEmpty` (empty allowlist valid; non-empty still valid). `internal/cli/cli_test.go` remove `apply_all_mapped_models` from `testConfig:75` and remove `"apply fails closed"` case (`:225-226`), add a test that apply with empty allowlist runs. `internal/reconcile/reconcile_test.go` `TestAllowlistVsAllMapped` (`:446-475`): empty allowlist now `ActionUpdate` + `WriteAllowed=true`; keep explicit allowlist skip case and remove `ApplyAllMapped` usage; `TestSummarizeAndSummaryString` `:1168-1171` uses `Policy{Apply: true}` for `IsAllowed("anything")`. `internal/reconcile/engine_test.go` harness `engine(mode, allow)` drops `allMapped` param; update ~80 call sites (`h.engine("apply", nil)` means allow all). Tests currently asserting fail-closed that must be flipped/removed: `config_test.go:227-231`, `config_test.go:281-289`, `cli_test.go:225-226`, `reconcile_test.go:469-474`.
- Docs/specs: `AGENTS.md:58-59`, `README.md:126-127,149-150,256-271,547`, `scripts/ci/smoke.sh:184-185`, `scripts/tests/workflows_test.go:438` (remove `"apply_all_mapped_models"` from expected list), `openspec/specs/scheduled-worker/spec.md:67-68,86-88`, `openspec/specs/model-controls-sync/spec.md:74-87`, `open-webui-model-sync-plan.md:303,317-318,328`.
- Risk: removing the flag means old configs with `apply_allowlist: []` and `apply_all_mapped_models: false` previously exited 2; after the change they apply to all mapped models. Mitigations: README migration note, `SYNC_MODE` default remains `dry-run`, `max_writes_per_run` (25) and mass-change guard remain.

### D5. README populated examples and minimal snippet
- Add a "Populated example (dummy values)" subsection near Configuration reference:
  - Open WebUI connections table: connection/prefix IDs `or`, `zen`, `ds`, `zai`; OpenAI-compatible Chat Completions URLs `https://openrouter.ai/api/v1`, `https://opencode.ai/inference/openai/v1`, `https://api.deepseek.com`, `https://api.z.ai/api/paas/v4`; dummy API keys like `sk-or-v1-REPLACE_ME`, `oc_sk_REPLACE_ME`, `sk-deepseek-REPLACE_ME`, `zai-REPLACE_ME`; note that keys live in Open WebUI, not in worker config.
  - Matching worker config YAML with dummy values exercising `connections` (including an `api_type: chat-completions` note), features all true, `new_model_access_grants` example (e.g. `[{"principal_type": "user", "principal_id": "admin", "permission": "read"}]` — verify actual Open WebUI grant shape? Tests use `{"principal_type": "user", "principal_id": "u1", "permission": "read"}` at engine_test.go:1364, so use that shape with dummy IDs), `apply_allowlist` populated for pilot.
  - Minimal import-everything config snippet: one connection (DeepSeek), `features.reasoning_controls: true`, `context_description_if_empty: true`, `apply_allowlist: []` (all mapped models), run with `SYNC_MODE=apply` after dry-run; note `new_model_access_grants` for visibility.
- Update environment variables table with `LOG_LEVEL` and `LOG_FORMAT` rows and Compose env bullet.

### D6. Dependency validation
- Run `go mod tidy -diff` and `go mod verify` in `golang:1.27.5` as part of verification; no go.mod change expected. `log/slog` is stdlib.

## Risks / Trade-offs

- [Old configs relying on fail-closed with `apply_allowlist: []` + `apply_all_mapped_models: false` silently widen to all mapped models] -> Document migration in README; dry-run remains default; `max_writes_per_run` and mass-change guard still bound writes.
- [Changing `newLogger` signature breaks internal tests] -> Update the 4 calls in `serve_internal_test.go`.
- [JSON format changes log text for operators/tests expecting `dry_run=true` in text] -> Default stays text; JSON is opt-in; verify smoke and tests with both formats in unit tests.
- [Docs examples with real-looking provider URLs/keys could be mistaken for real credentials] -> Use clearly dummy keys (`...REPLACE_ME`) and label as dummy.

## Migration Plan

1. Deploy new binary with existing config: if it contained `apply_all_mapped_models`, remove it; if `apply_allowlist: []`, either keep empty (apply to all mapped models) or list pilot IDs.
2. Optionally set `LOG_LEVEL=debug` / `LOG_FORMAT=json` in Compose env; restart.
3. Roll back by recreating with previous image digest and prior config; state volume unchanged.

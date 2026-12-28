# Tasks

## 1. Config: LOG_LEVEL / LOG_FORMAT

- [x] 1.1 Add `LogLevel`/`LogFormat` fields, defaults (`info`/`text`) and `LOG_LEVEL`/`LOG_FORMAT` env parsing + validation in `internal/config/config.go`; verify `go test ./internal/config/...` passes with new tests (`TestLogLevelAndFormat` including case-insensitivity, defaults, invalid value errors naming the variable).
- [x] 1.2 Add tests to `internal/config/config_test.go` covering defaults, env override, invalid `LOG_LEVEL`, invalid `LOG_FORMAT`, and existing sample config; verify `go test ./internal/config/...`.

## 2. slog logger wiring and LOG_LEVEL behavior

- [x] 2.1 Change `internal/cli/serve.go` `newLogger` to accept `slog.Level` and format string, selecting `slog.NewTextHandler` (default) or `slog.NewJSONHandler`; pass from `cfg.LogLevel`/`cfg.LogFormat` in `runOnceImplementation` and `serveLoopImpl`; update `serve_internal_test.go` calls.
- [x] 2.2 Add tests in `internal/cli` proving default text/info, `LOG_LEVEL=debug` emits the `unresolved reasoning metadata` debug record, `LOG_FORMAT=json` emits valid JSON lines with `level`/`msg`/attrs, and invalid `LOG_LEVEL`/`LOG_FORMAT` exits 2 before HTTP.
- [x] 2.3 Verify CLI error and secret-redaction tests still pass (`TestRunDryRunExitZeroNoPosts`, `TestRunUpstreamFailureExitOne`, `TestRunAndServeConfigErrors`, `TestServeSIGTERM`, `TestHealthMissingStaleFresh`); run `go test -count=1 -race ./internal/cli/...`.

## 3. Remove apply_all_mapped_models; empty allowlist = all mapped

- [x] 3.1 Remove `ApplyAllMappedModels` from `internal/config/config.go` (field + Validate block), `Policy.ApplyAllMapped` from `internal/reconcile/types.go`, `EngineOptions.ApplyAllMappedModels` and its uses in `internal/reconcile/engine.go`, and wiring in `internal/cli/serve.go`.
- [x] 3.2 Change `internal/reconcile/planner.go` (`:294` and `Policy.IsAllowed` `:1079-1087`) so empty `ApplyAllowlist` allows all, non-empty restricts; update skip reason if needed.
- [x] 3.3 Update tests: `internal/config/config_test.go` (remove fail-closed case, rewrite `TestApplyModeWithAllowlistOrAllMapped` → empty allowlist allowed), `internal/cli/cli_test.go` (remove `apply_all_mapped_models` line and fail-closed case; add apply-with-empty-allowlist success test), `internal/reconcile/reconcile_test.go` (`TestAllowlistVsAllMapped`, `TestSummarizeAndSummaryString`), `internal/reconcile/engine_test.go` harness and ~80 call sites; verify `go test -count=1 -race ./...` passes.
- [x] 3.4 Update `config.example.yaml` (remove `apply_all_mapped_models`), `scripts/ci/smoke.sh` config heredoc, and `scripts/tests/workflows_test.go` expected keys list; verify `go test ./scripts/tests/...` passes.

## 4. README, AGENTS.md and docs

- [x] 4.1 Update `README.md`: environment table (`LOG_LEVEL`, `LOG_FORMAT`), Compose env list, populated Open WebUI connection + matching worker config examples with dummy API keys, minimal "import everything missing" config snippet, remove `apply_all_mapped_models` from key table/sample/rollout/troubleshooting and document empty-allowlist semantics + migration note.
- [x] 4.2 Update `AGENTS.md` runtime invariant (no fail-closed empty allowlist; `LOG_LEVEL`/`LOG_FORMAT` docs) and `compose.yaml` environment passthrough (`LOG_LEVEL`, `LOG_FORMAT`).
- [x] 4.3 Verify README examples parse: add/update config example test if a snippet is mirrored in `config.example.yaml`; run `go test ./internal/config/...`.

## 5. OpenSpec and full verification

- [ ] 5.1 Apply spec deltas to `openspec/specs/{scheduled-worker,model-controls-sync,container-deployment}/spec.md` (via archive after implementation) and verify `openspec validate readme-logging-allowlist --strict` and `make openspec`.
- [x] 5.2 Run `make fmt-check mod-check lint cover workflows` (in `golang:1.27.5`/Docker as needed) and record results; run `scripts/ci/smoke.sh` if Docker is available to confirm dry-run logs still contain `dry_run=true`.

## Workflow follow-up

- Archive the change after review so main specs reflect the new behavior.

# Proposal

## Why

The custom Go coverage checker (`cmd/covercheck`, `internal/covercheck`) lives in the application module, adds a direct `golang.org/x/tools` dependency, and duplicates a maintained tool: `vladopajic/go-test-coverage` enforces the same 90% aggregate statement floor from `.artifacts/coverage.out` and ships a pinned GitHub Action. In parallel, the repository has no root `AGENTS.md` for coding agents, and the README does not explain why Compose injects the Open WebUI API key as `OWUI_KEY_FILE` (`/run/secrets/owui_key`) instead of a plain environment value.

## What Changes

- Remove `cmd/covercheck` and `internal/covercheck` (and their tests). Replace the coverage gate with `vladopajic/go-test-coverage` v2.23.1 configured by a root `.testcoverage.yml` (`threshold.total: 90`), invoked as a pinned GitHub Action in `.github/workflows/ci.yml` and via `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml` locally from `make cover`.
- Keep the exact `go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...` run in `scripts/ci/test-cover.sh`, add a shell guard that fails on empty/mode-only/zero-statement profiles (go-test-coverage treats a zero-statement profile as passing), and drop the `go list` expected-packages file.
- Accept go-test-coverage's one-decimal rounding of the total percentage (effective floor 89.95%, displayed as `90.0%`).
- Drop `bin/covercheck` from `make build`; `go mod tidy` moves `golang.org/x/tools` from a direct to an indirect requirement.
- Add a root `AGENTS.md` describing the project, exact commands, tooling pins, package layout, runtime invariants, and change/testing rules.
- Clarify in `README.md` that `OWUI_KEY` is an opt-in alternative, why the Compose deployment defaults to `OWUI_KEY_FILE` (the `owui_key` secret file), and that the secret is read once at startup so rotation requires a restart. Update README for the removed `covercheck` packages and the go-test-coverage gate.
- Update `scripts/tests/workflows_test.go` assertions and add a shell-level test of the profile guard.

## Capabilities

### New Capabilities

### Modified Capabilities
- `ci-and-publishing`: the exact unrounded integer-arithmetic checker is replaced by the `vladopajic/go-test-coverage` v2.23.1 threshold gate, and the expected-package check is removed.

## Impact

- Deleted: `cmd/covercheck/main.go`, `cmd/covercheck/main_test.go`, `internal/covercheck/covercheck.go`, `internal/covercheck/covercheck_test.go`.
- Added: `.testcoverage.yml`, `AGENTS.md`, `scripts/tests/profile_guard_test.go` (or equivalent shell-level guard test).
- Modified: `scripts/ci/test-cover.sh`, `Makefile`, `.github/workflows/ci.yml`, `scripts/tests/workflows_test.go`, `go.mod` (via `go mod tidy`; `go.sum` unchanged), `README.md`.
- Runtime worker code under `cmd/model-sync` and `internal/{cli,config,owui,providers,catalog,reconcile,store,scheduler}` is unchanged; the production image is unaffected.
- New CI-only external tool/action: `vladopajic/go-test-coverage` v2.23.1 (GPL-3.0, CI only, not linked into the shipped binary).

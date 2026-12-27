# Design

## Context

See `proposal.md` — Why. Current state and verified constraints:

- `cmd/covercheck/main.go` (21 lines), `internal/covercheck/covercheck.go` (274 lines) and their tests (341 + 50 lines) implement an exact integer gate (`100*covered >= min*total`), duplicate-range merging via `golang.org/x/tools/cover.ParseProfiles`, malformed/empty/zero-statement validation, and expected-package checks from `go list`.
- `scripts/ci/test-cover.sh` runs `go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...`, then `go tool cover -func=.artifacts/coverage.out`, then writes `.artifacts/packages.txt` from `go list`, then `go run ./cmd/covercheck --profile .artifacts/coverage.out --expected .artifacts/packages.txt --min 90`.
- `Makefile` builds `bin/model-sync` and `bin/covercheck` in `build`; the `cover` target calls `scripts/ci/test-cover.sh`.
- `.github/workflows/ci.yml` calls `scripts/ci/test-cover.sh` as the "Tests and coverage gate" step and uploads `.artifacts/coverage.out`.
- `compose.yaml:14-19,33-35` sets `OWUI_KEY_FILE: /run/secrets/owui_key` and `secrets: owui_key: {file: ./secrets/owui_key}`; `internal/config/config.go:181-190` already prefers `OWUI_KEY` when non-empty, else reads `OWUI_KEY_FILE`; `internal/config/config_test.go` `TestSecretPrecedence` and `TestSecretFileErrors` cover this.
- No root `AGENTS.md`, `CLAUDE.md`, `.cursorrules`, `.opencode/`, or `.github/copilot-instructions.md` exists.
- Verified with Go 1.27.5 (`golang:1.27.5-alpine`): `go help testflag` lists only `-cover`, `-covermode`, `-coverpkg`, `-coverprofile` — there is no threshold flag; `go tool cover` has only `-html`, `-func`, `-mode`, etc.; `go tool cover -func` on a real profile with 8,999/10,000 prints `total: (statements) 90.0%` and exits 0. Go built-ins cannot enforce the gate.
- Verified with `ghcr.io/vladopajic/go-test-coverage:v2.23.1` (tag `v2.23.1` = commit `ea9375dbb658d88563d407afcf2a02463c81edea`): real repo profile 2987/3252 → `PASS`, `91.9%`, exit 0; 8,994/10,000 → `FAIL`, `89.9%`, exit 1; 8,995/10,000, 8,999/10,000, 9,000/10,000 and 9,001/10,000 → `PASS`, `90.0%`, exit 0; 260/300 → `FAIL`, `86.7%`, exit 1; duplicate range → `PASS`, `100% (5/5)`; missing profile or malformed block → error, exit 1; **empty file, `mode: atomic` only, and zero-statement profile → `PASS`, `0.0% (0/0)`, exit 0**.
- Verified `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml` in `golang:1.27.5-alpine` on a repo copy: `PASS`, `91.9% (2987/3252)`, exit 0, `go.mod`/`go.sum` unchanged.
- Verified removing `cmd/covercheck` + `internal/covercheck` then `go mod tidy` in `golang:1.27.5-alpine`: `go.mod` drops the direct `golang.org/x/tools v0.54.0` and adds it as `// indirect` (via `modernc.org/sqlite` → `modernc.org/libc.test` → `golang.org/x/tools/go/packages`); `go.sum` unchanged; `go build ./...` exits 0.
- `openspec archive add-open-webui-model-sync` was run in this session, creating the six main specs under `openspec/specs/` and archiving the change as `2026-12-28-add-open-webui-model-sync`.

## Goals / Non-Goals

**Goals:**
- Replace the custom coverage checker with `vladopajic/go-test-coverage` v2.23.1 while keeping the 90% aggregate statement floor, the exact `go test` coverage command, and non-zero failure for missing/malformed/empty/zero-statement profiles.
- Use the pinned GitHub Action in CI and the same pinned module version locally through `make cover`, with no added dependency to the application's shipped binary.
- Add a concise, accurate root `AGENTS.md`.
- Make the README explicit about `OWUI_KEY` vs `OWUI_KEY_FILE` and update it for the removed packages.

**Non-Goals:**
- Changing any runtime worker behavior, configuration schema, Compose service, Dockerfile, or database schema.
- Per-file or per-package coverage thresholds, PR coverage comments, badges, or coverage-diff tracking (`threshold.file`/`threshold.package` stay unset; `comment-report`, badge and diff options stay off).
- Re-enabling exact unrounded comparison (0.05 percentage-point tolerance from rounding is accepted).
- Modifying the archived `add-open-webui-model-sync` change or its specs beyond the `ci-and-publishing` delta.

## Decisions

### D1. Coverage gate: `vladopajic/go-test-coverage` v2.23.1, 90% total threshold
- `.testcoverage.yml` at repository root:
  ```yaml
  # go-test-coverage configuration used by scripts/ci/test-cover.sh, make cover and CI.
  profile: .artifacts/coverage.out
  threshold:
    total: 90
  ```
- `go-test-coverage` parses the Go profile with `golang.org/x/tools/cover.ParseProfiles` (merging duplicate ranges, same parser as `covercheck`), aggregates `Total`/`Covered` statement counts, and compares `CoveredPercentage()` against `threshold.total`. Its `CoveredPercentage()` returns `int(coveredPercentageF(total, covered, true))` where `coveredPercentageF` is `math.Min(math.Round(p*10)/10, 99.9)` — one-decimal rounding, capped at 99.9%.
- Consequence: threshold comparison is on the rounded one-decimal value. A profile of 89.95% rounds to 90.0% and passes; 89.94% rounds to 89.9% and fails. The user accepted this rounding.
- Alternatives considered:
  - Keep `cmd/covercheck`: rejected by user (coverage logic should not live in the app codebase).
  - Shell/awk/Python parser in `scripts/ci/`: rejected by user; third-party maintained tool preferred.
  - `go test -cover` / `go tool cover` / `go tool covdata`: cannot enforce a threshold and print rounded text only (verified above).
  - `vladopajic/go-test-coverage/action/source@<sha>` (source-based/experimental action): not chosen; the default Docker-based action is the documented, recommended one. The module version is pinned to v2.23.1 either way.

### D2. Empty/zero-statement profile guard stays in `scripts/ci/test-cover.sh`
- go-test-coverage returns `PASS` for an empty file, a `mode:`-only file, and a zero-statement profile (its `MeetsTotalCoverage` is `r.TotalStats.Total == 0 || ...`, verified). The old spec required failure for these, and a broken coverage run should never pass.
- `scripts/ci/test-cover.sh` keeps the `set -eu` exact test command and `go tool cover -func` display, then runs:
  ```bash
  # go-test-coverage treats empty or zero-statement profiles as passing.
  if ! awk '!/^mode:/ && NF == 3 && $2 > 0 { found = 1 } END { exit(found ? 0 : 1) }' .artifacts/coverage.out; then
    echo "error: coverage profile .artifacts/coverage.out has no covered statements" >&2
    exit 1
  fi
  ```
- Verified: this awk guard exits 1 for an empty file, `mode: atomic` only, and `example.com/mod/a/a.go:3.22,3.32 0 1`; exits 0 for the real `.artifacts/coverage.out` and a profile with at least one non-zero statement count.

### D3. CI: pinned Docker-based GitHub Action; local: pinned `go run`
- `.github/workflows/ci.yml` adds, after the "Tests and coverage gate" (`scripts/ci/test-cover.sh`) step:
  ```yaml
  - name: Check 90% coverage gate
    uses: vladopajic/go-test-coverage@ea9375dbb658d88563d407afcf2a02463c81edea # v2.23.1
    with:
      config: ./.testcoverage.yml
  ```
  The action at tag `v2.23.1` declares `using: docker`, `image: docker://ghcr.io/vladopajic/go-test-coverage:v2.23.1`, and `entrypoint: /docker-entrypoint.sh`; GitHub mounts the workspace at `/github/workspace` and runs the action's container there, so `./.testcoverage.yml` and the relative `profile: .artifacts/coverage.out` resolve inside the workspace. The workflow remains read-only (`contents: read`), with no secrets, no PR comment (no `pull-requests: write`), no badge upload and no git token.
  - Simulated locally by running the `v2.23.1` image with `-w /github/workspace` and the action's `INPUT_*` environment plus `GITHUB_OUTPUT`: PASS exit 0 and outputs `total-coverage`, `badge-color`, `badge-text`, `report`; at `threshold.total: 95` it printed `FAIL`, `::error title=Total test coverage below threshold::...`, exit 1.
- `make cover` runs `scripts/ci/test-cover.sh` then `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml`. Running the module via `go run` keeps exactly the local version pinned without installing a binary.
- `scripts/ci/test-cover.sh` no longer writes `.artifacts/packages.txt` and no longer calls `go run ./cmd/covercheck`.
- `Makefile` `build` target drops `go build -o bin/covercheck ./cmd/covercheck`.

### D4. Remove `cmd/covercheck` and `internal/covercheck`
- Delete `cmd/covercheck/main.go`, `cmd/covercheck/main_test.go`, `internal/covercheck/covercheck.go`, `internal/covercheck/covercheck_test.go`.
- Run `go mod tidy` (in `golang:1.27.5` if host has no Go): `golang.org/x/tools v0.54.0` moves to the indirect require block; `go.sum` is unchanged.
- `scripts/tests/workflows_test.go`:
  - `TestCoverageFailureBlocksPublish` currently asserts `scripts/ci/test-cover.sh` contains `--min 90`; change it to assert `set -eu`, the exact `go test` command, the awk zero-statement guard, and absence of `covercheck`.
  - `TestCoverageGateCheckerIsTested` currently reads `internal/covercheck/covercheck_test.go`; replace it with assertions that `.testcoverage.yml` has `profile: .artifacts/coverage.out` and `threshold.total: 90`, and that `ci.yml` pins `vladopajic/go-test-coverage@ea9375dbb658d88563d407afcf2a02463c81edea` with `config: ./.testcoverage.yml` (and no `comment-report`).
- Add a shell-level test for the guard (e.g. `scripts/tests/profile_guard_test.go` invoking `awk`/the guard expression, or invoking a small `scripts/ci/coverage-guard.sh` — see D4a) covering: empty file, mode-only file, zero-statement profile, real-style profile with covered statements, duplicate ranges.

### D4a. Guard placement
Two options:
1. Inline awk snippet in `scripts/ci/test-cover.sh`, duplicated in the test string assertions.
2. Small `scripts/ci/coverage-guard.sh <profile>` script (`awk '...'` + error message, non-zero exit), called by `test-cover.sh`, and directly tested by `scripts/tests/` with real fixture files.

Prefer option 2: one implementation, testable as a CLI, and the workflow test can assert `test-cover.sh` calls `scripts/ci/coverage-guard.sh .artifacts/coverage.out`.

### D5. Keep `OWUI_KEY_FILE` as the Compose default; document it in README
- No changes to `compose.yaml`, `internal/config`, or `internal/cli`.
- README "Environment variables" section (lines ~163-170): keep both table rows, and add a paragraph explaining:
  - `OWUI_KEY` takes precedence over `OWUI_KEY_FILE` when both are set (verified by `TestSecretPrecedence`).
  - The Compose deployment uses `OWUI_KEY_FILE=/run/secrets/owui_key` from the `owui_key` secret (`./secrets/owui_key`) because environment values are visible in `docker inspect`, `docker compose config` and `/proc/<pid>/environ`, whereas Compose `file:` secrets are read-only bind mounts and Docker's documented recommendation. Also note Compose rejects `environment:`-sourced secrets in `read_only: true` services.
  - `OWUI_KEY` is for local runs/CI.
  - The worker reads the key once at startup: after rotating `secrets/owui_key`, restart (`docker compose restart model-sync`).
- README sections to update for the coverage change:
  - Architecture table: remove the `cmd/covercheck` and `internal/covercheck` rows; add a `.testcoverage.yml` row.
  - Development: `make cover` line; replace the exact gate command block with `scripts/ci/test-cover.sh` + `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml`; replace the `cmd/covercheck` explanation with the go-test-coverage one (including one-decimal rounding and the guard).
  - Recorded verification commands: update `make build` output (`bin/model-sync`), remove `go run ./cmd/covercheck ...` lines, add the go-test-coverage command/result.
  - CI section: add the `Check 90% coverage gate` step.

### D6. Root `AGENTS.md`
- Plain Markdown, ~70–90 lines, following the sibling repos' style. Sections:
  1. Title + one-line purpose (single-replica Go worker, `github.com/Ardakilic/openproperties`, Go 1.27.5, Open WebUI Thinking controls + context/output display for OpenRouter/OpenCode/DeepSeek/Z.ai).
  2. Commands: `make fmt`, `make mod-check`, `make fmt-check`, `make lint`, `make test`, `make cover`, `make workflows`, `make openspec`, `make smoke`, `make build`, `make docker-build`, `make ci`; note `make cover` = `scripts/ci/test-cover.sh` + `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml`, `make ci` needs Docker, Go may be absent locally (use `golang:1.27.5`).
  3. Tooling pins: Go 1.27.5 (`go.mod`), golangci-lint v2.16.0, actionlint v1.7.12, OpenSpec CLI 2.4.2, go-test-coverage v2.23.1, Docker Buildx/Compose.
  4. Layout: `cmd/model-sync`, `internal/{cli,config,owui,providers,catalog,reconcile,store,scheduler}`, `migrations/` (mirrored in `internal/store/migrations/`), `scripts/ci/`, `scripts/tests/`, `.testcoverage.yml`; pointers to `README.md` and `open-webui-model-sync-plan.md`.
  5. Runtime invariants: dry-run default; apply fails closed; never log/store API key; never call `/openai/config` or `/api/v1/models/sync`; never write `meta.context_length`; owned paths only (`params.model_controls.catalogThinking`, `meta.description`, managed control help text, `meta.capabilities.vision`, `params.compact_token_threshold`); config `/etc/model-sync/config.yaml` loaded once at startup; state `/data/sync.sqlite3`, heartbeat `/data/heartbeat.json`, `health` local-only 5-minute window; container UID 10001, read-only rootfs; exit codes 0/1/2.
  6. Change/testing rules: run `make fmt-check mod-check lint cover workflows`; the coverage gate is go-test-coverage v2.23.1 with `.testcoverage.yml` (`threshold.total: 90`, rounded to 0.1% so 89.95% passes) plus the zero-statement guard; update `scripts/tests/workflows_test.go` when changing workflows/Compose/Dockerfile/config example; OpenSpec `spec-driven` workflow (`make openspec`, `openspec validate <change> --strict`); never commit `secrets/`, `data/`, `config.yaml`, `.artifacts/`, `bin/`, `*.sqlite3*`.

## Risks / Trade-offs

- [0.1-point rounding makes 89.95% pass] → Accepted by the user; documented in README and AGENTS.md. 8,994/10,000 (89.94%) still fails.
- [go-test-coverage passes empty/zero-statement profiles] → Shell guard (`scripts/ci/coverage-guard.sh`) fails on empty, mode-only and zero-statement profiles before go-test-coverage runs.
- [Docker-based action runs a prebuilt image from a mutable tag internally] → Action itself is pinned by full commit SHA `ea9375dbb658d88563d407afcf2a02463c81edea` (`v2.23.1`); local runs pin the module version with `@v2.23.1`. Not linked into the shipped binary.
- [GPL-3.0 dependency] → CI-only tool, not distributed in the image or binary.
- [`make cover` requires network on first run of `go run ...@v2.23.1`] → Same as `go install` in README; module cache makes later runs offline.
- [Removing expected-package check weakens coverage validation] → Accepted; a package with no executed statements contributes nothing, and the guard plus threshold still catches empty/zero profiles.
- [Host lacks Go in this session] → Run Go-dependent verification inside `golang:1.27.5` (or `golang:1.27.5-alpine` for non-race checks; `-race` needs cgo, so use `golang:1.27.5`).

## Migration Plan

1. Delete the four covercheck Go files and run `go mod tidy` (in `golang:1.27.5` if needed).
2. Add `.testcoverage.yml`, `scripts/ci/coverage-guard.sh`, `AGENTS.md`; update `scripts/ci/test-cover.sh`, `Makefile`, `.github/workflows/ci.yml`, `scripts/tests/workflows_test.go`, and `README.md`.
3. Verify: run `scripts/ci/test-cover.sh` + `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml` (expect PASS ~91.5% after removing covercheck), test the guard with empty/mode-only/zero-statement/real fixtures, run `go test -race ./...` in `golang:1.27.5`, and `openspec validate coverage-readme-agents --strict`.
4. Rollback: revert this change's commit; the archived `add-open-webui-model-sync` spec change is independent.

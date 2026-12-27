# Tasks

## 1. Replace the coverage gate with go-test-coverage

- [x] 1.1 Add root `.testcoverage.yml` with `profile: .artifacts/coverage.out` and `threshold.total: 90`; verify `docker run --rm --entrypoint /go-test-coverage -w /src -v "$PWD:/src:ro" ghcr.io/vladopajic/go-test-coverage:v2.23.1 --config .testcoverage.yml` prints `PASS` and `Total test coverage: 91.9% (2987/3252)` (exit 0).
- [x] 1.2 Add `scripts/ci/coverage-guard.sh` (`set -eu`, awk check `!/^mode:/ && NF == 3 && $2 > 0` requiring at least one positive-statement block; prints an error naming the profile and exits non-zero otherwise); verify exit 1 on empty, `mode: atomic`-only and `0 1` zero-statement profiles, exit 0 on the real `.artifacts/coverage.out`, and exit 1 on a missing file.
- [x] 1.3 Update `scripts/ci/test-cover.sh`: keep `set -eu`, the exact `go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...` and `go tool cover -func=.artifacts/coverage.out`; remove `go list ... > .artifacts/packages.txt` and `go run ./cmd/covercheck ...`; invoke `scripts/ci/coverage-guard.sh .artifacts/coverage.out`; verify `bash -n scripts/ci/test-cover.sh` and run the script in `golang:1.27.5` Docker (expect exit 0, 91.x%).
- [x] 1.4 Delete `cmd/covercheck/main.go`, `cmd/covercheck/main_test.go`, `internal/covercheck/covercheck.go`, `internal/covercheck/covercheck_test.go`; run `go mod tidy` in `golang:1.27.5` so `golang.org/x/tools v0.54.0` becomes `// indirect`; verify `go build ./...` exits 0 and `go.sum` is unchanged (`git diff --exit-code go.sum`).
- [x] 1.5 Update `Makefile`: `cover` runs `scripts/ci/test-cover.sh` then `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml`; remove `go build -o bin/covercheck ./cmd/covercheck` from `build` and update the help text; verify `make -n cover build` shows the expected commands and no `covercheck`.
- [x] 1.6 Update `.github/workflows/ci.yml`: after the `scripts/ci/test-cover.sh` step add a step `Check 90% coverage gate` using `vladopajic/go-test-coverage@ea9375dbb658d88563d407afcf2a02463c81edea # v2.23.1` with `config: ./.testcoverage.yml` (no `comment-report`, no extra permissions); verify the file parses with `docker compose`-independent YAML check or `python3 -c 'import yaml'` if available and `openspec validate` still passes.

## 2. Update tests and the 90% gate records

- [x] 2.1 Update `scripts/tests/workflows_test.go`: change `TestCoverageFailureBlocksPublish` to assert `set -eu`, the exact `go test` command, `coverage-guard.sh`, the absence of `covercheck` in `scripts/ci/test-cover.sh`; replace `TestCoverageGateCheckerIsTested` with assertions that `.testcoverage.yml` contains `profile: .artifacts/coverage.out` and `total: 90`, and that `ci.yml` pins `vladopajic/go-test-coverage@ea9375dbb658d88563d407afcf2a02463c81edea` with `config: ./.testcoverage.yml`.
- [x] 2.2 Add `scripts/tests/coverage_guard_test.go` that executes `scripts/ci/coverage-guard.sh` against temp fixture profiles: empty (fail), mode-only (fail), zero-statement (fail), missing (fail), duplicate ranges (pass), and real-style 90%/89.9% profiles (pass); verify with `go test -race ./scripts/tests/...` in `golang:1.27.5`.
- [x] 2.3 Update `README.md`: remove the `cmd/covercheck` and `internal/covercheck` architecture rows and commands, add `.testcoverage.yml` row, document `make cover` = `test-cover.sh` + `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml`, explain one-decimal rounding (89.95% passes) and the zero-statement guard, and update the recorded verification commands; verify every command shown runs as written in a Go 1.27.5 container or on the host.

## 3. Document secret handling in README

- [x] 3.1 Update the README "Environment variables" section to state: `OWUI_KEY` takes precedence over `OWUI_KEY_FILE` (`internal/config/config.go:181-190`); the Compose deployment uses `OWUI_KEY_FILE=/run/secrets/owui_key` from the `owui_key` secret (`./secrets/owui_key`) because environment values are exposed in `docker inspect`, `docker compose config` and `/proc/<pid>/environ`, while Compose `file:` secrets are read-only bind mounts and Docker's recommended practice (and Compose rejects `environment:`-sourced secrets on `read_only: true` services); `OWUI_KEY` is for local/CI runs; the key is read once at startup, so restart after rotating `secrets/owui_key`; verify the text matches `compose.yaml`, `internal/config/config.go` and `internal/config/config_test.go` (`TestSecretPrecedence`, `TestSecretFileErrors`).
- [x] 3.2 Verify `docker compose -f compose.yaml config --quiet` still succeeds with a dummy secret and `MODEL_SYNC_IMAGE=local/model-sync:test` (no Compose changes expected) and that `compose.yaml` is unchanged (`git diff --exit-code compose.yaml`).

## 4. Add AGENTS.md

- [x] 4.1 Create root `AGENTS.md` with: purpose, exact `make`/CI commands and tooling pins (Go 1.27.5, golangci-lint v2.16.0, actionlint v1.7.12, OpenSpec 2.4.2, go-test-coverage v2.23.1), package layout, runtime invariants (dry-run default, fail-closed apply, never log key, never call `/openai/config` or `/api/v1/models/sync`, never write `meta.context_length`, owned paths, config/state/heartbeat paths, UID 10001 read-only rootfs, exit codes), and change/testing rules (coverage gate, workflow tests, OpenSpec workflow). Verify every command and path mentioned exists in the repo and matches `Makefile`/`.github/workflows/ci.yml`.

## 5. End-to-end verification

- [x] 5.1 Run the full Go checks in `golang:1.27.5` Docker: `go vet ./...`, `gofmt -l .` empty, `golangci-lint run ./...` (if available in container) or at minimum `go vet`, `go test -count=1 -race ./...`, `bash scripts/ci/test-cover.sh`, `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml`; record exact output and exit codes.
- [x] 5.2 Verify `openspec validate coverage-readme-agents --strict` exits 0 and `make openspec` passes; verify `git status --short` shows only the intended files and no secrets/artifacts are tracked.

## Workflow follow-up

- Archive `coverage-readme-agents` with `openspec archive coverage-readme-agents` after review and verification.

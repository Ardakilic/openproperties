# ci-and-publishing Specification

## Purpose

Provides reusable read-only quality checks on pull requests, an aggregate Go statement coverage gate using go-test-coverage that accepts 8,995 of 10,000 covered statements after one-decimal rounding, and commit-gated multi-platform GHCR publication that promotes `latest` only for the current main tip.

## Requirements

### Requirement: Reusable read-only CI workflow
The repository SHALL provide `.github/workflows/ci.yml` triggered by `pull_request` and `workflow_call` with `permissions: contents: read`, performing no registry login or push, and runnable by fork pull requests. It SHALL use the same scripts as the local `make ci` entry point, backed by scripts with explicit non-zero exit codes.

#### Scenario: Pull request from a fork
- **WHEN** a fork opens a pull request
- **THEN** CI runs with read-only repository permissions and no publishing secrets, and never logs in or pushes to GHCR

#### Scenario: Local and CI share one entry point
- **WHEN** `make ci` runs locally
- **THEN** it invokes the same scripts used by `ci.yml`

### Requirement: Formatting, module, vet, lint and build checks
`make ci` SHALL verify dependencies with `go mod verify` and a tidiness check that changes no files, SHALL fail on any output or error from `gofmt -l` across all first-party Go files including tests (with separate `make fmt`), and SHALL run `go vet ./...`, `golangci-lint run ./...` with a versioned `.golangci.yml` (`version: "2"`) and `go build ./...`. It SHALL NOT suppress entire packages or exclude files from coverage.

#### Scenario: Unformatted file fails
- **WHEN** one first-party Go file (including a test file) is not gofmt-formatted
- **THEN** `make ci` prints the file and exits non-zero

#### Scenario: Dirty go.mod
- **WHEN** `go.mod` or `go.sum` is not tidy
- **THEN** `make ci` exits non-zero without modifying files

#### Scenario: Lint failure fails CI
- **WHEN** `golangci-lint run ./...` reports an issue
- **THEN** `make ci` exits non-zero and the workflow fails

### Requirement: Race tests and exact unrounded aggregate coverage gate
CI SHALL run from the module root `go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...`, show `go tool cover -func=.artifacts/coverage.out`, and enforce a 90% aggregate statement floor with a version-controlled, tested checker. The checker SHALL use integer arithmetic and SHALL NOT rely on rounded text output.

#### Scenario: 8,999 of 10,000 fails
- **WHEN** the checker evaluates a profile with covered statements 8,999 and total 10,000 (displayed as 90.0% by `go tool cover`)
- **THEN** the checker exits non-zero and reports the exact counts and percentage

#### Scenario: Aggregate sums across packages with unequal sizes
- **WHEN** the profile has package A with 100 statements and 100 covered and package B with 200 statements and 160 covered
- **THEN** the checker reports 260 covered of 300 total (86.66%, not the 90% average of the two package percentages) and exits non-zero

#### Scenario: Malformed or empty profile fails
- **WHEN** the profile file is missing, has no `mode:` line, has a malformed block, or contains no blocks
- **THEN** the checker exits non-zero with an explicit error

#### Scenario: 9,000 of 10,000 passes
- **WHEN** covered is 9,000 and total is 10,000
- **THEN** the checker exits 0

#### Scenario: 9,001 of 10,000 passes
- **WHEN** covered is 9,001 and total is 10,000
- **THEN** the checker exits 0

#### Scenario: Zero-statement profile fails
- **WHEN** the profile has total 0
- **THEN** the checker exits non-zero

#### Scenario: Duplicate ranges are merged once
- **WHEN** a profile lists the same source range twice (for example 5 statements, count 1 and count 0)
- **THEN** the checker counts the range once (5 total, 5 covered)

#### Scenario: Expected package missing from profile
- **WHEN** an expected first-party package from the module is absent from the profile
- **THEN** the checker exits non-zero and names the missing package

#### Scenario: Coverage failure blocks publishing
- **WHEN** a push to `main` produces coverage below 90%
- **THEN** the `checks` job fails, and `publish` and `promote` jobs do not run, so no image is published

### Requirement: Publish to GHCR on every successful main push
The repository SHALL provide `.github/workflows/publish-ghcr.yml` triggered by `push` to `main` with no path filter, with jobs `checks` (calling the local reusable CI workflow), `publish` (needs `checks`) and `promote` (needs `publish`). It SHALL publish only after `checks` succeeds and SHALL promote `latest` only for the current `main` tip.

#### Scenario: Job definitions and permissions
- **WHEN** the workflow file is inspected
- **THEN** `checks` uses `./.github/workflows/ci.yml` with `contents: read` and no inherited secrets; `publish` has `contents: read` and `packages: write`, checks out the triggering SHA, logs in to `ghcr.io` with `github.actor` and `secrets.GITHUB_TOKEN`, pushes one `linux/amd64,linux/arm64` index tagged `sha-<full-sha>`, inspects both platforms and passes the digest; `promote` has `contents: read` and `packages: write`, is serialized, re-authenticates, resolves the current `main` tip, verifies and inspects that tip's `sha-<tip>` image, retags that digest as `latest`, and rechecks the tip after retagging so the latest tip image is always the one promoted

#### Scenario: Main push with CI failure
- **WHEN** any check (format, module, vet, lint, test, race, coverage, container smoke) fails on a push to `main`
- **THEN** the `checks` job fails and neither `publish` nor `promote` logs in or pushes any image

#### Scenario: Passing main push publishes both platforms
- **WHEN** `checks` succeeds for commit `abc123...` on `main`
- **THEN** the publish job pushes `ghcr.io/ardakilic/openproperties:sha-abc123...` with manifests for `linux/amd64` and `linux/arm64`, and the inspect step reports both platforms and the digest

#### Scenario: Documentation-only main push still publishes
- **WHEN** the push to `main` changes only a Markdown file
- **THEN** the workflow still runs CI and publishes a commit-specific image because there is no path filter

#### Scenario: Out-of-order builds only promote the tip
- **WHEN** older commit A finishes after newer commit B and B is the current `main` tip
- **THEN** A retains its own `sha-A` image, and its promotion resolves the current tip B, verifies `sha-B` exists, and sets `latest` to B's digest (never to A)

#### Scenario: Promote job reconciles the tip inside serialization
- **WHEN** a newer commit reaches `main` between the build and the promote step, or an older pending promotion replaces the tip's pending promotion
- **THEN** the promote step resolves `main`'s current head, verifies that tip's `sha-<tip>` image exists, retags that image's digest as `latest`, and rechecks the tip afterwards, repeating if `main` moved during promotion

#### Scenario: GHCR namespace is lowercase
- **WHEN** the repository slug is `Ardakilic/openproperties`
- **THEN** the image reference is `ghcr.io/ardakilic/openproperties`

#### Scenario: OCI labels set
- **WHEN** the publish job builds the image
- **THEN** the image carries `org.opencontainers.image.source=https://github.com/Ardakilic/openproperties` and `org.opencontainers.image.revision` set to the full triggering SHA

#### Scenario: Failed checks cannot be bypassed
- **WHEN** the workflow files are inspected
- **THEN** they contain no `always()` or `continue-on-error` on the checks dependency, and no personal access token used for normal publishing

### Requirement: Workflows and Compose are linted and validated in CI
CI SHALL validate both workflow files with `actionlint` and validate Compose with a dummy secret file and local test tag. The implementation SHALL also pass `openspec validate add-open-webui-model-sync --strict`, and any automated OpenSpec validation in CI SHALL avoid hardcoding a change name that will later be archived.

#### Scenario: actionlint failure fails CI
- **WHEN** a workflow file contains an invalid expression or syntax
- **THEN** `actionlint` exits non-zero and CI fails

#### Scenario: Strict OpenSpec validation
- **WHEN** `openspec validate add-open-webui-model-sync --strict` runs
- **THEN** it exits 0 with no errors or warnings

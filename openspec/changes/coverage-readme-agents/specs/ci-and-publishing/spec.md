# Spec Delta

## REMOVED Requirements

### Requirement: Race tests and exact unrounded aggregate coverage gate
**Reason**: Replaced by the `vladopajic/go-test-coverage` v2.23.1 threshold gate configured by `.testcoverage.yml`; the custom `cmd/covercheck` / `internal/covercheck` packages and the expected-packages check are removed from the application module.
**Migration**: Use `.testcoverage.yml` (`profile: .artifacts/coverage.out`, `threshold.total: 90`) with `vladopajic/go-test-coverage` v2.23.1 — as the pinned GitHub Action in `.github/workflows/ci.yml` and via `go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml` from `make cover`.

## ADDED Requirements

### Requirement: Race tests and aggregate coverage gate via go-test-coverage
CI SHALL run from the module root `go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...`, show `go tool cover -func=.artifacts/coverage.out`, and enforce a 90% aggregate statement floor using `vladopajic/go-test-coverage` v2.23.1 configured by `.testcoverage.yml` (`threshold.total: 90`). The gate SHALL exit non-zero when the profile is missing, malformed, empty, or has zero statements.

#### Scenario: Below threshold fails
- **WHEN** the gate evaluates a profile with 8,994 covered statements of 10,000 (89.94%, displayed as 89.9%)
- **THEN** go-test-coverage reports `Total coverage threshold (90%) satisfied: FAIL` and exits non-zero

#### Scenario: Rounded 90.0% passes
- **WHEN** the gate evaluates a profile with 8,995 covered statements of 10,000 (89.95%)
- **THEN** go-test-coverage rounds the total to one decimal (`Total test coverage: 90.0% (8995/10000)`), reports PASS and exits 0

#### Scenario: Exactly 90% passes
- **WHEN** covered is 9,000 and total is 10,000
- **THEN** go-test-coverage reports `Total test coverage: 90.0% (9000/10000)`, reports PASS and exits 0

#### Scenario: Aggregate sums across packages with unequal sizes
- **WHEN** the profile has package A with 100 statements and 100 covered and package B with 200 statements and 160 covered
- **THEN** go-test-coverage reports `Total test coverage: 86.7% (260/300)` (not the 90% average of the two package percentages) and exits non-zero

#### Scenario: Duplicate ranges are counted once
- **WHEN** a profile lists the same source range twice (5 statements, count 1 and count 0)
- **THEN** go-test-coverage reports `Total test coverage: 100% (5/5)` and exits 0

#### Scenario: Missing or malformed profile fails
- **WHEN** the profile file is missing, has no `mode:` line, or contains a malformed block
- **THEN** go-test-coverage prints an explicit error and exits non-zero

#### Scenario: Empty, mode-only or zero-statement profile fails
- **WHEN** `.artifacts/coverage.out` is empty, contains only `mode: atomic`, or contains only blocks whose statement count is zero
- **THEN** `scripts/ci/test-cover.sh` fails its zero-statement guard with a non-zero exit before go-test-coverage runs

#### Scenario: Gate command is pinned and spec-local checker removed
- **WHEN** the repository is inspected
- **THEN** `.testcoverage.yml` sets `profile: .artifacts/coverage.out` and `threshold.total: 90`, `.github/workflows/ci.yml` runs `vladopajic/go-test-coverage` pinned to the full commit SHA of v2.23.1 with `config: ./.testcoverage.yml`, `scripts/ci/test-cover.sh` no longer references `cmd/covercheck`, and `cmd/covercheck` and `internal/covercheck` do not exist

#### Scenario: Coverage failure blocks publishing
- **WHEN** a push to `main` produces coverage below the threshold
- **THEN** the `checks` job fails, and `publish` and `promote` jobs do not run, so no image is published

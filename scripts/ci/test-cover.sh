#!/usr/bin/env bash
# Run race tests with aggregate coverage and guard against empty/zero-statement profiles.
set -eu

cd "$(dirname "$0")/../.."

mkdir -p .artifacts
rm -f .artifacts/coverage.out

echo "==> go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./..."
go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...

echo "==> go tool cover -func=.artifacts/coverage.out"
go tool cover -func=.artifacts/coverage.out

echo "==> coverage-guard.sh .artifacts/coverage.out"
scripts/ci/coverage-guard.sh .artifacts/coverage.out

#!/usr/bin/env bash
# Run race tests with aggregate coverage and enforce the exact 90% floor.
set -eu

cd "$(dirname "$0")/../.."

mkdir -p .artifacts
rm -f .artifacts/coverage.out

echo "==> go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./..."
go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...

echo "==> go tool cover -func=.artifacts/coverage.out"
go tool cover -func=.artifacts/coverage.out

go list -f '{{if or .GoFiles .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./... > .artifacts/packages.txt

echo "==> covercheck --min 90"
go run ./cmd/covercheck --profile .artifacts/coverage.out --expected .artifacts/packages.txt --min 90

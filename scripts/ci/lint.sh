#!/usr/bin/env bash
# Run go vet, golangci-lint and go build.
set -eu

cd "$(dirname "$0")/../.."

echo "==> go vet ./..."
go vet ./...

if ! command -v golangci-lint >/dev/null 2>&1; then
  echo "error: golangci-lint not found in PATH" >&2
  exit 1
fi

echo "==> golangci-lint run ./..."
golangci-lint run ./...

echo "==> go build ./..."
go build ./...

echo "lint check OK"

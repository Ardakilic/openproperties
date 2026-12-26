#!/usr/bin/env bash
# Verify Go module dependencies and tidiness without modifying files.
set -eu

cd "$(dirname "$0")/../.."

echo "==> go mod verify"
go mod verify

before_mod="$(shasum -a 256 go.mod 2>/dev/null || sha256sum go.mod)"
before_sum="$(shasum -a 256 go.sum 2>/dev/null || sha256sum go.sum)"

echo "==> go mod tidy -diff"
if ! go mod tidy -diff; then
  echo "error: go.mod/go.sum are not tidy; run 'go mod tidy' locally" >&2
  exit 1
fi

after_mod="$(shasum -a 256 go.mod 2>/dev/null || sha256sum go.mod)"
after_sum="$(shasum -a 256 go.sum 2>/dev/null || sha256sum go.sum)"
if [ "$before_mod" != "$after_mod" ] || [ "$before_sum" != "$after_sum" ]; then
  echo "error: go.mod/go.sum changed during tidiness check" >&2
  exit 1
fi

echo "module check OK"

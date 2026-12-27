#!/usr/bin/env bash
# Fail on any output from gofmt -l across all first-party Go files.
set -eu

cd "$(dirname "$0")/../.."

if ! command -v gofmt >/dev/null 2>&1; then
  echo "error: gofmt not found in PATH" >&2
  exit 1
fi

files="$(gofmt -l . 2>&1)" || {
  echo "error: gofmt failed" >&2
  printf '%s\n' "$files" >&2
  exit 1
}

if [ -n "$files" ]; then
  echo "error: the following files are not gofmt-formatted:" >&2
  printf '%s\n' "$files" >&2
  echo "run 'make fmt' locally to fix" >&2
  exit 1
fi

echo "format check OK"

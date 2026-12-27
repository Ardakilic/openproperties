#!/usr/bin/env bash
# Fail if a coverage profile has no covered statements.
# go-test-coverage treats empty or zero-statement profiles as passing.
set -eu

profile="${1:?usage: coverage-guard.sh <profile>}"

if ! awk '!/^mode:/ && NF == 3 && $2 > 0 { found = 1 } END { exit(found ? 0 : 1) }' "$profile"; then
  echo "error: coverage profile $profile has no covered statements" >&2
  exit 1
fi

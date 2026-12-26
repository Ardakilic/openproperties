#!/usr/bin/env bash
# Assertions over the workflow files and Compose files, implemented in Go so
# YAML parsing is real instead of grep-based.
set -eu
cd "$(dirname "$0")/../.."
exec go test -count=1 ./scripts/tests/...

#!/usr/bin/env bash
# Validate GitHub Actions workflows with actionlint, validate Compose files
# with a dummy secret and local test tag, and run the workflow assertion tests.
set -eu

cd "$(dirname "$0")/../.."

if ! command -v actionlint >/dev/null 2>&1; then
  echo "error: actionlint not found in PATH" >&2
  exit 1
fi

echo "==> actionlint .github/workflows/ci.yml"
actionlint .github/workflows/ci.yml

echo "==> actionlint .github/workflows/publish-ghcr.yml"
actionlint .github/workflows/publish-ghcr.yml

echo "==> compose config validation"
tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT
mkdir -p "$tmpdir/secrets"
printf 'dummy-secret\n' > "$tmpdir/secrets/owui_key"
cp compose.yaml compose.build.yaml "$tmpdir/"
printf 'instance: home\n' > "$tmpdir/config.yaml"
if ! (cd "$tmpdir" && MODEL_SYNC_IMAGE=local/model-sync:test OWUI_URL=http://127.0.0.1:8080 docker compose -f compose.yaml config --quiet); then
  echo "error: docker compose -f compose.yaml config --quiet failed" >&2
  exit 1
fi
if ! (cd "$tmpdir" && MODEL_SYNC_IMAGE=local/model-sync:test OWUI_URL=http://127.0.0.1:8080 docker compose -f compose.yaml -f compose.build.yaml config --quiet); then
  echo "error: docker compose -f compose.yaml -f compose.build.yaml config --quiet failed" >&2
  exit 1
fi

echo "==> workflow assertion tests"
if [ -x scripts/tests/workflows_test.sh ]; then
  scripts/tests/workflows_test.sh
else
  echo "error: scripts/tests/workflows_test.sh missing" >&2
  exit 1
fi

echo "==> strict OpenSpec validation"
if command -v openspec >/dev/null 2>&1; then
  scripts/ci/openspec.sh
else
  echo "warning: openspec CLI not installed; skipping strict OpenSpec validation" >&2
fi

echo "workflow check OK"

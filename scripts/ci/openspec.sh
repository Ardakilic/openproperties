#!/usr/bin/env bash
# Validate every active OpenSpec change strictly. No change name is hardcoded so
# archived changes never break CI.
set -eu

cd "$(dirname "$0")/../.."

if ! command -v openspec >/dev/null 2>&1; then
  echo "error: openspec CLI not found in PATH" >&2
  exit 1
fi

names="$(openspec list --json | python3 -c 'import json,sys; d=json.load(sys.stdin); print("\n".join(c["name"] for c in d.get("changes", [])))')"
if [ -z "$names" ]; then
  echo "no active OpenSpec changes to validate"
  exit 0
fi

failed=0
while IFS= read -r name; do
  [ -z "$name" ] && continue
  echo "==> openspec validate $name --strict"
  if ! openspec validate "$name" --strict; then
    failed=1
  fi
done <<EOF
$names
EOF

if [ "$failed" != "0" ]; then
  echo "error: OpenSpec strict validation failed" >&2
  exit 1
fi
echo "openspec validation OK"

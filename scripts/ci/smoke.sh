#!/usr/bin/env bash
# Container smoke test: builds the multi-platform image, validates Compose,
# runs the worker container in dry-run against a local fixture Open WebUI
# server, checks health/state/secret/logs and asserts zero writes.
set -eu

cd "$(dirname "$0")/../.."
ROOT="$(pwd)"

IMAGE="${SMOKE_IMAGE:-model-sync:smoke}"
WORKDIR="$(mktemp -d)"
STATE_VOLUME="model-sync-smoke-data-$$"
CONTAINER_NAME="model-sync-smoke-$$"
FIXTURE_CONTAINER="model-sync-fixture-$$"
COMPOSE_DIR="$WORKDIR/compose-run"
COMPOSE_PROJECT="model-sync-smoke-$$"
FIXTURE_PORT=18089
fixture_pid=""
compose_started=0
cleanup() {
  set +e
  if [ -n "$fixture_pid" ]; then
    kill "$fixture_pid" 2>/dev/null || true
    wait "$fixture_pid" 2>/dev/null || true
  fi
  # Tear down the Compose project (containers, network and named volumes) before
  # the temporary Compose files are removed.
  if [ "$compose_started" = "1" ] && [ -f "$COMPOSE_DIR/compose.yaml" ]; then
    (
      cd "$COMPOSE_DIR" || exit 0
      MODEL_SYNC_IMAGE="$IMAGE" OWUI_URL="http://host.docker.internal:${FIXTURE_PORT}" \
        SYNC_MODE=dry-run COMPOSE_PROJECT_NAME="$COMPOSE_PROJECT" \
        docker compose -f compose.yaml -f compose.smoke.yaml down --volumes --remove-orphans
    ) >/dev/null 2>&1 || true
  fi
  docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
  docker rm -f "$FIXTURE_CONTAINER" >/dev/null 2>&1 || true
  docker volume rm "$STATE_VOLUME" >/dev/null 2>&1 || true
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

echo "==> Build multi-platform image (${IMAGE}) with buildx"
docker buildx build \
  --platform linux/amd64,linux/arm64 \
  -t "${IMAGE}" \
  --load=false \
  --output type=oci,dest="$WORKDIR/image.tar" \
  . >/dev/null
if [ ! -s "$WORKDIR/image.tar" ]; then
  echo "error: multi-platform build produced no OCI archive" >&2
  exit 1
fi
echo "multi-platform OCI index written ($(wc -c < "$WORKDIR/image.tar") bytes)"

echo "==> Build local image for the container run"
docker build -t "${IMAGE}" . >/dev/null

echo "==> Fixture Open WebUI server"
# Write a small Go fixture server source and run it locally.
mkdir -p "$WORKDIR/fixture"
cat > "$WORKDIR/fixture/main.go" <<'EOF'
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
)

func main() {
	addr := os.Getenv("FIXTURE_ADDR")
	if addr == "" {
		addr = "0.0.0.0:18089"
	}
	logPath := os.Getenv("FIXTURE_LOG")
	logFile, err := os.Create(logPath)
	if err != nil {
		log.Fatal(err)
	}
	defer logFile.Close()
	var mu sync.Mutex
	record := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(logFile, "%s %s\n", r.Method, r.URL.Path)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/models", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
			"id": "ds.deepseek-flash", "name": "ds.deepseek-flash", "object": "model", "created": 1,
			"owned_by": "openai", "connection_type": "external", "provider": "", "urlIdx": 2,
			"context_window": 1048576, "max_output_tokens": 393216,
			"input_modalities": []any{"text"},
			"effort": map[string]any{"supported_levels": []any{"low", "high", "max"}, "default_level": "high"},
		}}})
	})
	mux.HandleFunc("/api/v1/models/all", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		json.NewEncoder(w).Encode([]any{map[string]any{
			"id": "ds.deepseek-flash", "base_model_id": nil, "name": "ds.deepseek-flash",
			"user_id": "admin", "params": map[string]any{"temperature": 0.5},
			"meta": map[string]any{"description": ""}, "is_active": true,
			"updated_at": 1, "created_at": 1,
		}})
	})
	mux.HandleFunc("/api/v1/models/model", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		json.NewEncoder(w).Encode(map[string]any{
			"id": "ds.deepseek-flash", "base_model_id": nil, "name": "ds.deepseek-flash",
			"user_id": "admin", "params": map[string]any{"temperature": 0.5},
			"meta": map[string]any{"description": ""}, "is_active": true,
			"updated_at": 1, "created_at": 1, "write_access": true,
		})
	})
	mux.HandleFunc("/api/v1/configs/models", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		json.NewEncoder(w).Encode(map[string]any{"DEFAULT_MODEL_PARAMS": nil})
	})
	mux.HandleFunc("/api/v1/models/create", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		http.Error(w, "unexpected write", 500)
	})
	mux.HandleFunc("/api/v1/models/model/update", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		http.Error(w, "unexpected write", 500)
	})
	mux.HandleFunc("/api/v1/models/sync", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		http.Error(w, "unexpected write", 500)
	})
	mux.HandleFunc("/openai/config", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		http.Error(w, "forbidden", 500)
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("listening", ln.Addr().String())
	log.Fatal(http.Serve(ln, mux))
}

var _ = strings.TrimSpace
EOF
printf 'module example.com/fixture\n\ngo 1.27\n' > "$WORKDIR/fixture/go.mod"
(cd "$WORKDIR/fixture" && go build -o fixture-server .)
# Bind on all interfaces so containers reach the fixture through the
# host-gateway address (host.docker.internal:host-gateway) on Linux runners too.
FIXTURE_ADDR="0.0.0.0:${FIXTURE_PORT}" FIXTURE_LOG="$WORKDIR/fixture.log" "$WORKDIR/fixture/fixture-server" >"$WORKDIR/fixture.out" 2>&1 &
fixture_pid=$!
for i in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${FIXTURE_PORT}/api/v1/configs/models" >/dev/null 2>&1; then break; fi
  sleep 0.1
done
# Truncate the startup probe from the request log.
: > "$WORKDIR/fixture.log"

echo "==> Compose config validation with dummy secret and local tag"
mkdir -p "$WORKDIR/compose/secrets"
printf 'dummy-owui-key\n' > "$WORKDIR/compose/secrets/owui_key"
cp compose.yaml compose.build.yaml "$WORKDIR/compose/"
cp config.example.yaml "$WORKDIR/compose/config.yaml"
(cd "$WORKDIR/compose" && MODEL_SYNC_IMAGE=local/model-sync:test OWUI_URL=http://127.0.0.1:${FIXTURE_PORT} docker compose -f compose.yaml config --quiet)
(cd "$WORKDIR/compose" && MODEL_SYNC_IMAGE=local/model-sync:test OWUI_URL=http://127.0.0.1:${FIXTURE_PORT} docker compose -f compose.yaml -f compose.build.yaml config --quiet)
echo "compose config OK"

echo "==> Run container in dry-run against fixture"
docker volume create "$STATE_VOLUME" >/dev/null
cat > "$WORKDIR/config.yaml" <<'EOF'
instance: smoke
state_dir: /data
poll_interval: 1h
catalog_ttl: 24h
max_writes_per_run: 25
connections:
  ds-prod: {prefix: ds, catalog: deepseek, adapter: deepseek}
apply_allowlist: ["ds.deepseek-flash"]
apply_all_mapped_models: false
features:
  reasoning_controls: true
  context_description_if_empty: true
  context_help_on_managed_controls: true
  require_native_context_display: false
  manage_vision: false
  manage_compaction: false
EOF
printf 'dummy-owui-key\n' > "$WORKDIR/owui_key"
docker run -d --name "$CONTAINER_NAME" \
  --add-host host.docker.internal:host-gateway \
  --read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges:true \
  -v "${STATE_VOLUME}:/data" \
  -v "$WORKDIR/config.yaml:/etc/model-sync/config.yaml:ro" \
  -v "$WORKDIR/owui_key:/run/secrets/owui_key:ro" \
  -e OWUI_URL="http://host.docker.internal:${FIXTURE_PORT}" \
  -e OWUI_KEY_FILE=/run/secrets/owui_key \
  -e SYNC_MODE=dry-run \
  "${IMAGE}" serve --config /etc/model-sync/config.yaml >/dev/null

echo "==> Wait for health command to pass inside the container"
health_ok=0
for i in $(seq 1 60); do
  if docker exec "$CONTAINER_NAME" /app/model-sync health --state-dir /data >/dev/null 2>&1; then
    health_ok=1
    break
  fi
  sleep 0.5
done
if [ "$health_ok" != "1" ]; then
  echo "error: health command did not pass inside the container" >&2
  docker logs "$CONTAINER_NAME" >&2 || true
  exit 1
fi
echo "health command OK"

echo "==> Verify state volume files and non-root ownership"
docker exec "$CONTAINER_NAME" sh -lc 'test -f /data/heartbeat.json && test -f /data/sync.sqlite3'
docker exec "$CONTAINER_NAME" sh -lc 'stat -c "%u:%g %n" /data /data/sync.sqlite3 /data/heartbeat.json' || true
uid="$(docker exec "$CONTAINER_NAME" id -u)"
if [ "$uid" != "10001" ]; then
  echo "error: container is not running as uid 10001 (got $uid)" >&2
  exit 1
fi

echo "==> Verify logs show a dry-run report and no secret"
for i in $(seq 1 40); do
  if docker logs "$CONTAINER_NAME" 2>&1 | grep -q 'dry_run=true'; then break; fi
  sleep 0.5
done
logs="$(docker logs "$CONTAINER_NAME" 2>&1)"
printf '%s\n' "$logs"
printf '%s' "$logs" | grep -q 'dry_run=true'
if printf '%s' "$logs" | grep -q 'dummy-owui-key'; then
  echo "error: secret leaked into container logs" >&2
  exit 1
fi

echo "==> Verify zero POST writes on the fixture"
if grep -qE '^POST /api/v1/models/(create|model/update|sync)$' "$WORKDIR/fixture.log"; then
  echo "error: dry-run made write requests:" >&2
  cat "$WORKDIR/fixture.log" >&2
  exit 1
fi
echo "fixture requests:"
cat "$WORKDIR/fixture.log"

echo "==> Stop cleanly with SIGTERM"
docker stop --time 10 "$CONTAINER_NAME" >/dev/null
status="$(docker inspect -f '{{.State.ExitCode}}' "$CONTAINER_NAME")"
if [ "$status" != "0" ]; then
  echo "error: container exit code after SIGTERM was $status, want 0" >&2
  exit 1
fi
echo "SIGTERM clean exit OK"

echo "==> Real docker compose up -d dry-run flow against fixture"
mkdir -p "$COMPOSE_DIR/secrets"
cp compose.yaml "$COMPOSE_DIR/"
cp config.example.yaml "$COMPOSE_DIR/config.yaml"
printf 'dummy-owui-key\n' > "$COMPOSE_DIR/secrets/owui_key"
cat > "$COMPOSE_DIR/compose.smoke.yaml" <<EOF
services:
  model-sync:
    extra_hosts:
      - "host.docker.internal:host-gateway"
EOF
: > "$WORKDIR/fixture.log"
compose_started=1
(
  cd "$COMPOSE_DIR"
  export MODEL_SYNC_IMAGE="$IMAGE"
  export OWUI_URL="http://host.docker.internal:${FIXTURE_PORT}"
  export SYNC_MODE=dry-run
  export COMPOSE_PROJECT_NAME="$COMPOSE_PROJECT"
  docker compose -f compose.yaml -f compose.smoke.yaml up -d model-sync >/dev/null
  cid="$(docker compose -f compose.yaml -f compose.smoke.yaml ps -q model-sync)"
  if [ -z "$cid" ]; then
    echo "error: compose did not create the model-sync container" >&2
    exit 1
  fi
  echo "compose container: $cid"
  for i in $(seq 1 120); do
    if docker exec "$cid" /app/model-sync health --state-dir /data >/dev/null 2>&1; then break; fi
    sleep 0.5
  done
  docker exec "$cid" /app/model-sync health --state-dir /data
  for i in $(seq 1 40); do
    if docker logs "$cid" 2>&1 | grep -q 'dry_run=true'; then break; fi
    sleep 0.5
  done
  logs="$(docker logs "$cid" 2>&1)"
  printf '%s\n' "$logs"
  printf '%s' "$logs" | grep -q 'dry_run=true'
  if printf '%s' "$logs" | grep -q 'dummy-owui-key'; then
    echo "error: secret leaked into compose container logs" >&2
    exit 1
  fi
  if grep -qE '^POST /api/v1/models/(create|model/update|sync)$' "$WORKDIR/fixture.log"; then
    echo "error: compose dry-run made write requests:" >&2
    cat "$WORKDIR/fixture.log" >&2
    exit 1
  fi
  # Wait for the Compose healthcheck status to become healthy.
  healthy=0
  for i in $(seq 1 180); do
    status="$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$cid")"
    if [ "$status" = "healthy" ]; then healthy=1; break; fi
    sleep 1
  done
  if [ "$healthy" != "1" ]; then
    echo "error: compose container healthcheck did not become healthy (status=$status)" >&2
    docker inspect -f '{{json .State.Health}}' "$cid" >&2 || true
    exit 1
  fi
  echo "compose healthcheck status: healthy"
  docker compose -f compose.yaml -f compose.smoke.yaml stop -t 10 model-sync >/dev/null
  exitcode="$(docker inspect -f '{{.State.ExitCode}}' "$cid")"
  if [ "$exitcode" != "0" ]; then
    echo "error: compose container exit code after SIGTERM was $exitcode, want 0" >&2
    exit 1
  fi
  echo "compose SIGTERM clean exit OK"
  docker compose -f compose.yaml -f compose.smoke.yaml down --volumes --remove-orphans >/dev/null
)
compose_started=0
echo "compose dry-run flow OK"

echo "==> Verify SQLite works under both architectures in containers"
for platform in linux/amd64 linux/arm64; do
  echo "--- $platform"
  platform_tag="${IMAGE}-$(echo "$platform" | tr '/' '-')"
  docker buildx build --platform "$platform" --load -t "$platform_tag" . >/dev/null
  docker run --rm --platform "$platform" --entrypoint /app/model-sync "$platform_tag" version
  docker run --rm --platform "$platform" --entrypoint /bin/sh "$platform_tag" -c \
    'ls -la /data && id'
  # Run a real SQLite-backed dry-run cycle against the fixture, writing to /data
  # on an ephemeral volume, and check exit code 0.
  docker run --rm --platform "$platform" \
    --add-host host.docker.internal:host-gateway \
    -v "$WORKDIR/config.yaml:/etc/model-sync/config.yaml:ro" \
    -v "$WORKDIR/owui_key:/run/secrets/owui_key:ro" \
    -e OWUI_URL="http://host.docker.internal:${FIXTURE_PORT}" \
    -e OWUI_KEY_FILE=/run/secrets/owui_key \
    -e SYNC_MODE=dry-run \
    "$platform_tag" run --config /etc/model-sync/config.yaml >/dev/null
  docker rmi "$platform_tag" >/dev/null 2>&1 || true
  echo "$platform SQLite self-test OK"
done

echo "container smoke test OK"

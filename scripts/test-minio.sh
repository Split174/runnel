#!/usr/bin/env bash
# Run the MinIO conformance test against locally installed pinned tools.
set -euo pipefail
if ! command -v minio >/dev/null || ! command -v aws >/dev/null; then
  echo 'Install MinIO and AWS CLI v2 for this integration test.' >&2
  exit 3
fi
scratch=$(mktemp -d)
port=${RUNNEL_MINIO_PORT:-19190}
address="127.0.0.1:$port"
export MINIO_ROOT_USER=runneltest
export MINIO_ROOT_PASSWORD=runnel-test-fixture-password
export MINIO_BROWSER=off
minio server --address "$address" "$scratch/data" >"$scratch/minio.log" 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; rm -rf "$scratch"' EXIT
for ((i=0; i<60; i++)); do
  if ! kill -0 "$pid" 2>/dev/null; then break; fi
  if curl -fsS "http://$address/minio/health/live" >/dev/null 2>&1; then
    RUNNEL_INTEGRATION=minio RUNNEL_TEST_MINIO_ENDPOINT="http://$address" go test -run '^TestIntegrationMinIO$' -v .
    exit
  fi
  sleep .25
done
printf 'MinIO test server failed to start. Port %s must be unused.\n' "$port" >&2
exit 1

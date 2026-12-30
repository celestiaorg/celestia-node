#!/usr/bin/env bash
set -euo pipefail
dir=$(dirname "$(realpath "$0")")
project=celestia-devnet-bridge-test-$$
log_dir=${DEVNET_LOG_DIR:-/tmp/$project}
mkdir -p "$log_dir"
dc() { docker compose -p "$project" -f "$dir/compose.smoke.yaml" "$@"; }
cleanup() {
  dc logs --no-color >"$log_dir/final.log" 2>&1
  dc down -v --remove-orphans
}
trap cleanup EXIT
trap 'echo "Smoke test failed at line $LINENO; logs: $log_dir" >&2' ERR
cli() { dc exec -T bridge celestia "$@" --url http://127.0.0.1:26658 --token skip-auth; }
ns=0x42690c204d39600fddd3
dc up -d --wait --wait-timeout 300
submitted=$(cli blob submit "$ns" devnet-smoke)
height=$(jq -er .result.height <<<"$submitted")
commitment=$(jq -er '.result.commitments[0]' <<<"$submitted")
cli blob get "$height" "$ns" "$commitment" | jq -e '.result.data == "devnet-smoke"' >/dev/null
dc stop bridge
dc up -d --wait --wait-timeout 180 bridge
cli blob get "$height" "$ns" "$commitment" | jq -e '.result.data == "devnet-smoke"' >/dev/null
# health.sh reads the local store, so it passes even when gossip validation rejects every header.
if dc logs --no-color bridge | grep -E 'invalid header|validation failed'; then
  echo 'Bridge rejected validator headers.' >&2
  exit 1
fi
echo "Bridge smoke tests passed. Logs: $log_dir"

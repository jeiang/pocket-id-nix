#!/usr/bin/env bash
# Runs the `server`-tagged Go tests against a throwaway Pocket ID server (the
# flake's pocket-id package at the pinned version) on 127.0.0.1.
set -euo pipefail

server_bin="${POCKET_ID_BIN:-$(nix build --no-link --print-out-paths .#pocket-id)/bin/pocket-id}"
port="${PID_TEST_PORT:-18411}"
work="$(mktemp -d "${TMPDIR:-/tmp}/pocket-id-nix-server.XXXXXX")"
pid=""
cleanup() {
  if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
  rm -rf "$work"
}
trap cleanup EXIT

base="http://localhost:$port"
api_key="pocket-id-nix-test-static-api-key"
(
  cd "$work"
  APP_URL="$base" HOST=127.0.0.1 PORT="$port" \
    ENCRYPTION_KEY="pocket-id-nix-test-encryption-key" STATIC_API_KEY="$api_key" \
    ANALYTICS_DISABLED=true VERSION_CHECK_DISABLED=true DISABLE_RATE_LIMITING=true \
    exec "$server_bin"
) >"$work/server.log" 2>&1 &
pid=$!

for _ in $(seq 1 120); do
  if curl -fsS "$base/healthz" >/dev/null 2>&1; then break; fi
  if ! kill -0 "$pid" 2>/dev/null; then cat "$work/server.log" >&2; exit 1; fi
  sleep 0.5
done

PID_TEST_URL="$base" PID_TEST_API_KEY="$api_key" \
  go test -tags server -count=1 "$@" ./internal/servertest/ || {
  status=$?
  echo "--- server log (tail) ---" >&2
  tail -n 50 "$work/server.log" >&2
  exit "$status"
}

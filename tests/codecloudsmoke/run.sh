#!/usr/bin/env bash
# Start a fresh Astonish daemon from this checkout and run the Code Cloud smoke
# harness against it. Never touches a daemon the user already runs.
#
# Usage: bash tests/codecloudsmoke/run.sh <stages|all>
#   ASTONISH_CC_PORT  port for the throwaway daemon (default 9494)
set -euo pipefail

STAGES="${1:-all}"
PORT="${ASTONISH_CC_PORT:-9494}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
BIN="${TMPDIR:-/tmp}/astonish-codecloud"
LOG="${TMPDIR:-/tmp}/astonish-codecloud.log"
cd "$ROOT"

if curl -s -m 2 -o /dev/null "http://localhost:${PORT}/api/sandbox/status"; then
  echo "port ${PORT} in use — stop the daemon there or set ASTONISH_CC_PORT" >&2
  exit 2
fi

# Rebuild the embedded UI when it is missing or older than any web source.
if [ ! -f web/dist/index.html ] || [ -n "$(find web/src web/index.html -newer web/dist/index.html -print -quit 2>/dev/null)" ]; then
  make build-ui >/dev/null
fi
go build -o "$BIN" .

"$BIN" daemon run --port "$PORT" >"$LOG" 2>&1 &
DAEMON_PID=$!
cleanup() {
  status=$?
  kill "$DAEMON_PID" 2>/dev/null || true
  wait "$DAEMON_PID" 2>/dev/null || true
  if [ "$status" -ne 0 ]; then
    echo "--- daemon log (tail) ---" >&2
    tail -n 60 "$LOG" >&2 || true
  fi
  exit "$status"
}
trap cleanup EXIT

for _ in $(seq 1 90); do
  if [ "$(curl -s -m 2 -o /dev/null -w '%{http_code}' "http://localhost:${PORT}/api/sandbox/status")" = "200" ]; then
    break
  fi
  if ! kill -0 "$DAEMON_PID" 2>/dev/null; then
    echo "daemon exited during startup" >&2
    exit 1
  fi
  sleep 1
done

go run ./tests/codecloudsmoke -base "http://localhost:${PORT}" -stages "$STAGES"

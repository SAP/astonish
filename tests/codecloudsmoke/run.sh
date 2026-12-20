#!/usr/bin/env bash
# Start a fresh Astonish daemon from this checkout and run the Code Cloud smoke
# harness against it. Never touches a daemon the user already runs.
#
# Usage: bash tests/codecloudsmoke/run.sh <stages|all>
#   ASTONISH_CC_PORT  port for the throwaway daemon (default 9494)
set -euo pipefail

STAGES="${1:-all}"
# "docker" runs both nested-Docker stages.
STAGES="$(printf '%s' "$STAGES" | sed -E 's/(^|,)docker(,|$)/\1docker-session,docker-env\2/')"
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

# Stages that run new node tools inside sessions need the sandbox image's
# astonish binary to match this checkout.
case ",${STAGES}," in
  *,all,*|*,procs,*|*,services,*|*,resources,*|*,checklist,*|*,secrets,*)
    if [ "${ASTONISH_CC_SKIP_IMAGE:-}" != "1" ]; then
      echo "rebuilding sandbox image (make docker-sandbox-base)..."
      if ! make docker-sandbox-base >/tmp/astonish-cc-sbx.log 2>&1; then
        echo "sandbox image build failed" >&2
        tail -n 40 /tmp/astonish-cc-sbx.log >&2
        exit 1
      fi
    fi
    ;;
esac

# Test-only daemon routes (/_tool, /_checklist) for the smoke stages.
export ASTONISH_CODE_TEST_ROUTES=1

# Fake GitHub (device flow + REST + file:// bare remotes) for the github and
# publish stages. The daemon and harness both inherit the exported endpoints.
FAKEGH_PID=""
case ",${STAGES}," in
  *,all,*|*,github,*|*,publish,*|*,import,*|*,startup,*|*,ui-startup,*|*,makefile,*|*,ui-makefile,*|*,ghe,*|*,setup,*|*,refresh,*|*,docker-session,*|*,docker-env,*|*,procs,*|*,services,*|*,resources,*|*,checklist,*|*,secrets,*)
    command -v git >/dev/null || { echo "git is required on the host for the fake GitHub" >&2; exit 2; }
    FAKEGH_BIN="${TMPDIR:-/tmp}/astonish-cc-fakegithub"
    FAKEGH_REPOS="/tmp/astonish-cc-fakegh"
    FAKEGH_ADDR_FILE="${TMPDIR:-/tmp}/astonish-cc-fakegh.addr"
    FAKEGH_LOG="${TMPDIR:-/tmp}/astonish-cc-fakegh.log"
    go build -o "$FAKEGH_BIN" ./tests/codecloudsmoke/fakegithub
    rm -rf "$FAKEGH_REPOS" "$FAKEGH_ADDR_FILE"
    "$FAKEGH_BIN" -repos "$FAKEGH_REPOS" -addr-file "$FAKEGH_ADDR_FILE" >"$FAKEGH_LOG" 2>&1 &
    FAKEGH_PID=$!
    for _ in $(seq 1 50); do
      [ -s "$FAKEGH_ADDR_FILE" ] && break
      sleep 0.2
    done
    if [ ! -s "$FAKEGH_ADDR_FILE" ]; then
      echo "fake GitHub did not start" >&2
      cat "$FAKEGH_LOG" >&2 || true
      kill "$FAKEGH_PID" 2>/dev/null || true
      exit 1
    fi
    FAKEGH_ADDR="$(cat "$FAKEGH_ADDR_FILE")"
    export ASTONISH_GITHUB_URL="http://${FAKEGH_ADDR}"
    export ASTONISH_GITHUB_API_URL="http://${FAKEGH_ADDR}"
    export ASTONISH_GITHUB_CLIENT_ID="fake-client"
    export ASTONISH_CC_FAKE_GITHUB="http://${FAKEGH_ADDR}"
    # A second fake GitHub serving its REST API under /api/v3, used as a
    # GitHub Enterprise server connected with a personal access token.
    FAKEGHE_REPOS="${TMPDIR:-/tmp}/astonish-cc-fakeghe"
    FAKEGHE_ADDR_FILE="${TMPDIR:-/tmp}/astonish-cc-fakeghe.addr"
    FAKEGHE_LOG="${TMPDIR:-/tmp}/astonish-cc-fakeghe.log"
    rm -rf "$FAKEGHE_REPOS" "$FAKEGHE_ADDR_FILE"
    "$FAKEGH_BIN" -repos "$FAKEGHE_REPOS" -addr-file "$FAKEGHE_ADDR_FILE" -api-prefix /api/v3 >"$FAKEGHE_LOG" 2>&1 &
    FAKEGHE_PID=$!
    for _ in $(seq 1 50); do
      [ -s "$FAKEGHE_ADDR_FILE" ] && break
      sleep 0.2
    done
    if [ ! -s "$FAKEGHE_ADDR_FILE" ]; then
      echo "fake GitHub Enterprise did not start" >&2
      cat "$FAKEGHE_LOG" >&2 || true
      exit 1
    fi
    export ASTONISH_CC_FAKE_GHE="http://$(cat "$FAKEGHE_ADDR_FILE")"
    ;;
esac

# Short Code Cloud refresh interval so the refresh stage sees upstream
# commits within seconds.
export ASTONISH_CODE_REFRESH_INTERVAL="${ASTONISH_CODE_REFRESH_INTERVAL:-5s}"

"$BIN" daemon run --port "$PORT" >"$LOG" 2>&1 &
DAEMON_PID=$!
cleanup() {
  status=$?
  kill "$DAEMON_PID" 2>/dev/null || true
  wait "$DAEMON_PID" 2>/dev/null || true
  if [ -n "$FAKEGH_PID" ]; then
    kill "$FAKEGH_PID" 2>/dev/null || true
    wait "$FAKEGH_PID" 2>/dev/null || true
  fi
  if [ -n "${FAKEGHE_PID:-}" ]; then
    kill "$FAKEGHE_PID" 2>/dev/null || true
    wait "$FAKEGHE_PID" 2>/dev/null || true
  fi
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

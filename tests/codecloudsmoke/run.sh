#!/usr/bin/env bash
# Start a fresh Astonish daemon from this checkout and run the Code Cloud smoke
# harness against it. Never touches a daemon the user already runs, nor its
# data: the throwaway daemon gets its own config and data directories (its
# own database, sessions and credential store), so test sign-ins never
# replace the user's GitHub connection.
#
# Usage: bash tests/codecloudsmoke/run.sh <stages|all>
#   ASTONISH_CC_PORT  port for the throwaway daemon (default 9494)
#   ASTONISH_CC_KEEP  1 keeps the throwaway config/data directory
#   ASTONISH_SMOKE_HARNESS  harness package to run (default ./tests/codecloudsmoke)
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
  *,all,*|*,procs,*|*,services,*|*,resources,*|*,checklist,*|*,secrets,*|*,studio,*|*,ui-studio,*)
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

# Code Cloud is behind the code_cloud feature flag (off by default).
export ASTONISH_CODE_CLOUD="${ASTONISH_CODE_CLOUD:-1}"
# Test-only: the fake GitHub runs on plain http and serves file:// remotes.
# Production daemons accept only https GitHub hosts and https git remotes.
export ASTONISH_CODE_GITHUB_ALLOW_HTTP=1
export ASTONISH_CODE_GIT_ALLOW_FILE=1

# Test-only daemon routes (/_tool, /_checklist) for the smoke stages.
export ASTONISH_CODE_TEST_ROUTES=1

# Test-only: process runs started from the UI use scripted stage turns (no
# model). Honoured only together with ASTONISH_CODE_TEST_ROUTES=1.
case ",${STAGES}," in
  *,all,*|*,ui-process,*|*,ui-dossier,*)
    export ASTONISH_CODE_PROCESS_SCRIPTED=1
    # Scripted role turns stream through a runner (UI live-attach check).
    export ASTONISH_CODE_PROCESS_SCRIPTED_STREAM=1
    ;;
esac

# Test-only: extra process packs (the two-role pack proves nothing about
# the team is built in). Honoured only together with test routes.
export ASTONISH_CODE_PROCESS_EXTRA_PACKS="$ROOT/pkg/process/testdata"

# Fake GitHub (device flow + REST + file:// bare remotes) for the github and
# publish stages. The daemon and harness both inherit the exported endpoints.
FAKEGH_PID=""
case ",${STAGES}," in
  *,all,*|*,github,*|*,publish,*|*,import,*|*,pr,*|*,process,*|*,code-bridge,*|*,ui-process,*|*,ui-pr,*|*,idle,*|*,startup,*|*,ui-startup,*|*,makefile,*|*,ui-makefile,*|*,ghe,*|*,setup,*|*,refresh,*|*,docker-session,*|*,session-data,*|*,docker-env,*|*,procs,*|*,services,*|*,resources,*|*,checklist,*|*,secrets,*|*,studio,*|*,ui-studio,*)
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

# Short idle pause only for the idle stage (ASTONISH_CC_IDLE_PAUSE=30s);
# other runs keep the default limit so no session is paused mid-stage.
if [ -n "${ASTONISH_CC_IDLE_PAUSE:-}" ]; then
  export ASTONISH_CODE_IDLE_PAUSE="${ASTONISH_CC_IDLE_PAUSE}"
fi

# Fresh sandbox layers/uppers for the throwaway daemon (base-image stage):
# @base is then seeded from the sandbox image instead of reusing the
# user's layers.
if [ -n "${ASTONISH_CC_SANDBOX_DIR:-}" ]; then
  export ASTONISH_SANDBOX_DIR="${ASTONISH_CC_SANDBOX_DIR}"
fi

# Isolated state for the throwaway daemon. The config is the user's
# config.yaml (providers, sandbox and file-service settings) without the
# single-user identity, which only exists in the user's own database. Sandbox
# layers and the Docker file service stay shared (read-mostly, reused).
STATE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/astonish-cc-state.XXXXXX")"
USER_CONFIG_DIR="${ASTONISH_CC_USER_CONFIG_DIR:-}"
if [ -z "$USER_CONFIG_DIR" ]; then
  if [ "$(uname)" = "Darwin" ]; then
    USER_CONFIG_DIR="$HOME/Library/Application Support/astonish"
  else
    USER_CONFIG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/astonish"
  fi
fi
mkdir -p "$STATE_DIR/config/astonish" "$STATE_DIR/data"
if [ -f "$USER_CONFIG_DIR/config.yaml" ]; then
  grep -v -E '^[[:space:]]*single_user_email:' "$USER_CONFIG_DIR/config.yaml" >"$STATE_DIR/config/astonish/config.yaml"
fi
# Reuse the downloaded embedding model instead of fetching it every run.
if [ -d "$USER_CONFIG_DIR/models" ]; then
  ln -s "$USER_CONFIG_DIR/models" "$STATE_DIR/config/astonish/models"
fi
LOG="$STATE_DIR/config/astonish/logs/daemon.log"

# Test-only process-run recovery timing for the restart checks (restart and
# ui-process stages): short leases and sweeps. The lease is renewed every
# third of its TTL, so a driver loses it only after a stall of ~10 s on the
# single smoke daemon (which then takes the run back itself).
case ",${STAGES}," in
  *,all,*|*,restart,*|*,ui-process,*)
    export ASTONISH_CODE_PROCESS_LEASE_TTL="${ASTONISH_CODE_PROCESS_LEASE_TTL:-10s}"
    export ASTONISH_CODE_PROCESS_RECOVER_INTERVAL="${ASTONISH_CODE_PROCESS_RECOVER_INTERVAL:-2s}"
    ;;
esac

PID_FILE="$STATE_DIR/daemon.pid"
# start_daemon [VAR=value ...] starts the throwaway daemon (in the
# background) with extra environment and records its PID.
start_daemon() {
  env XDG_CONFIG_HOME="$STATE_DIR/config" ASTONISH_DATA_DIR="$STATE_DIR/data" "$@" \
    "$BIN" daemon run --port "$PORT" >>"${TMPDIR:-/tmp}/astonish-codecloud.out" 2>&1 &
  echo $! >"$PID_FILE"
}
daemon_pid() { cat "$PID_FILE" 2>/dev/null || true; }
wait_daemon_up() {
  for _ in $(seq 1 90); do
    if [ "$(curl -s -m 2 -o /dev/null -w '%{http_code}' "http://localhost:${PORT}/api/sandbox/status")" = "200" ]; then
      return 0
    fi
    sleep 1
  done
  return 1
}

: >"${TMPDIR:-/tmp}/astonish-codecloud.out"
start_daemon
DAEMON_PID="$(daemon_pid)"

# Restart watcher (restart stage): the harness writes a mode to
# $ASTONISH_CC_RESTART_DIR/restart.req; the watcher kills the daemon with
# kill -9, restarts it and writes restart.done ("ok" or "failed: ...").
#   kill9               restart as before (the recovery sweep continues runs)
#   kill9-nosweep       restart with the recovery sweep disabled
#   kill9-crash:<role>  restart so the process exits right after <role>'s
#                       next report is saved, then restart again normally
RESTART_DIR="$STATE_DIR/restart"
mkdir -p "$RESTART_DIR"
export ASTONISH_CC_RESTART_DIR="$RESTART_DIR"
restart_watcher() {
  while :; do
    if [ -f "$RESTART_DIR/restart.req" ]; then
      mode="$(cat "$RESTART_DIR/restart.req")"
      rm -f "$RESTART_DIR/restart.req" "$RESTART_DIR/restart.done"
      pid="$(daemon_pid)"
      kill -9 "$pid" 2>/dev/null || true
      # Wait until the port is free (the killed process may stay a zombie
      # of another shell for a moment).
      for _ in $(seq 1 100); do
        curl -s -m 1 -o /dev/null "http://localhost:${PORT}/api/sandbox/status" || break
        sleep 0.1
      done
      result="ok"
      case "$mode" in
        kill9) start_daemon ;;
        kill9-nosweep) start_daemon ASTONISH_CODE_PROCESS_RECOVER_INTERVAL=0 ;;
        kill9-crash:*)
          start_daemon ASTONISH_CODE_PROCESS_TEST_CRASH_AFTER_REPORT="${mode#kill9-crash:}"
          if wait_daemon_up; then
            echo "crash-armed" >"$RESTART_DIR/restart.armed"
            cpid="$(daemon_pid)"
            # The armed daemon exits (code 3) once the report is saved.
            code=0
            wait "$cpid" || code=$?
            echo "$code" >"$RESTART_DIR/restart.exit"
            if [ "$code" != "3" ]; then
              result="failed: the armed daemon exited with $code"
            fi
            start_daemon
          else
            result="failed: the armed daemon did not start"
          fi
          ;;
        *) result="failed: unknown mode $mode"; start_daemon ;;
      esac
      if ! wait_daemon_up; then
        result="failed: the daemon did not come back"
      fi
      echo "$result" >"$RESTART_DIR/restart.done"
    fi
    sleep 0.2
  done
}
restart_watcher &
WATCHER_PID=$!

cleanup() {
  status=$?
  kill "$WATCHER_PID" 2>/dev/null || true
  DAEMON_PID="$(daemon_pid)"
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
  if [ "${ASTONISH_CC_KEEP:-}" = "1" ]; then
    echo "kept throwaway state in $STATE_DIR" >&2
  else
    rm -rf "$STATE_DIR"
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

# Sessions boot from the base sandbox the user configured (git, toolchains):
# copy its @base top layer record (the layer files stay shared) into the
# throwaway database. Without one, sessions use the plain @base image.
USER_DATA_DIR="${ASTONISH_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/astonish}"
if [ -z "${ASTONISH_CC_SANDBOX_DIR:-}" ] && command -v sqlite3 >/dev/null 2>&1 && [ -f "$USER_DATA_DIR/platform.db" ]; then
  sqlite3 "$STATE_DIR/data/platform.db" "
    ATTACH '$USER_DATA_DIR/platform.db' AS u;
    INSERT OR IGNORE INTO sandbox_layers SELECT * FROM u.sandbox_layers
      WHERE layer_id = (SELECT top_layer_id FROM u.sandbox_templates WHERE slug='base' AND scope='global');
    UPDATE sandbox_templates SET top_layer_id = (SELECT top_layer_id FROM u.sandbox_templates WHERE slug='base' AND scope='global')
      WHERE slug='base' AND scope='global'
        AND EXISTS (SELECT 1 FROM sandbox_layers WHERE layer_id = (SELECT top_layer_id FROM u.sandbox_templates WHERE slug='base' AND scope='global'));
  " || echo "warning: could not copy the configured base sandbox; sessions use plain @base" >&2
fi

# ASTONISH_SMOKE_HARNESS runs another harness (tests/botteamsmoke) against
# the same throwaway daemon.
go run "${ASTONISH_SMOKE_HARNESS:-./tests/codecloudsmoke}" -base "http://localhost:${PORT}" -stages "$STAGES"

#!/usr/bin/env bash
# Live smoke test for the Astonish desktop app (macOS, Phase 0).
# Launches the app bundle (APP_PATH, default: the debug bundle) with an
# isolated config dir, checks that exactly
# one bundled `astonish desktop-engine` child starts, then quits the app and
# checks that no engine process is left behind.
set -euo pipefail

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "skipped (macOS only)"
  exit 0
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
APP="${APP_PATH:-$ROOT/desktop/src-tauri/target/debug/bundle/macos/Astonish.app}"
# Resolve symlinks in the bundle path (see dmg.sh).
[[ -d "$APP" ]] && APP="$(cd "$APP" && pwd -P)"
BIN="$APP/Contents/MacOS/astonish-desktop"
[[ -x "$BIN" ]] || BIN="$APP/Contents/MacOS/Astonish"
[[ -x "$BIN" ]] || { echo "FAIL: $APP not found; run make desktop-build-debug"; exit 1; }

TMP="$(mktemp -d)"
APP_PID=""
engine_pids() { pgrep -f "Astonish.app/Contents/MacOS/astonish desktop-engine" || true; }

cleanup() {
  if [[ -n "$APP_PID" ]] && kill -0 "$APP_PID" 2>/dev/null; then kill -9 "$APP_PID" 2>/dev/null || true; fi
  for pid in $(engine_pids); do kill -9 "$pid" 2>/dev/null || true; done
  rm -rf "$TMP"
}
trap cleanup EXIT
fail() { echo "FAIL: $*"; [[ -f "$TMP/astonish/logs/desktop-engine.log" ]] && tail -20 "$TMP/astonish/logs/desktop-engine.log"; exit 1; }
pass() { echo "ok   $*"; }

[[ -z "$(engine_pids)" ]] || fail "an Astonish desktop engine is already running; quit the app first"

XDG_CONFIG_HOME="$TMP" "$BIN" >"$TMP/app.log" 2>&1 &
APP_PID=$!
pass "launched app (pid $APP_PID)"

ENGINE=""
for _ in $(seq 1 200); do
  kill -0 "$APP_PID" 2>/dev/null || fail "app exited early: $(tail -20 "$TMP/app.log")"
  pids="$(engine_pids)"
  if [[ -n "$pids" ]]; then ENGINE="$pids"; break; fi
  sleep 0.1
done
[[ -n "$ENGINE" ]] || fail "no desktop-engine process within 20s"
[[ "$(wc -w <<<"$ENGINE" | tr -d ' ')" == 1 ]] || fail "expected one engine, got: $ENGINE"
PARENT="$(ps -o ppid= -p "$ENGINE" | tr -d ' ')"
[[ "$PARENT" == "$APP_PID" ]] || fail "engine parent is $PARENT, expected app $APP_PID"
pass "exactly one engine child (pid $ENGINE) of the app"

for _ in $(seq 1 100); do
  grep -q "listening on 127.0.0.1" "$TMP/astonish/logs/desktop-engine.log" 2>/dev/null && break
  sleep 0.1
done
grep -q "listening on 127.0.0.1" "$TMP/astonish/logs/desktop-engine.log" 2>/dev/null || fail "engine never reported listening"
pass "engine listening on loopback (log in isolated config dir)"

kill -TERM "$APP_PID"
for _ in $(seq 1 50); do
  if ! kill -0 "$APP_PID" 2>/dev/null && [[ -z "$(engine_pids)" ]]; then break; fi
  sleep 0.1
done
kill -0 "$APP_PID" 2>/dev/null && fail "app still running 5s after SIGTERM"
[[ -z "$(engine_pids)" ]] || fail "engine left running after the app quit: $(engine_pids)"
APP_PID=""
pass "app quit and no engine process is left"
echo "PASS: desktop app smoke"

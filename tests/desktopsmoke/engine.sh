#!/usr/bin/env bash
# Live smoke test for `astonish desktop-engine` (Astonish Desktop Phase 0).
# Builds the real binary, runs the engine against a throwaway config base and
# checks the local/v1 protocol end to end. Never touches the user's config.
set -euo pipefail

for cmd in go jq curl git; do
  command -v "$cmd" >/dev/null || { echo "FAIL: $cmd is required"; exit 1; }
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP="$(mktemp -d)"
ENGINE_PID=""
FIFO="$TMP/stdin.fifo"

cleanup() {
  exec 9>&- 2>/dev/null || true
  if [[ -n "$ENGINE_PID" ]] && kill -0 "$ENGINE_PID" 2>/dev/null; then kill "$ENGINE_PID" 2>/dev/null || true; fi
  rm -rf "$TMP"
}
trap cleanup EXIT

fail() { echo "FAIL: $*"; [[ -f "$TMP/cfg/astonish/logs/desktop-engine.log" ]] && tail -20 "$TMP/cfg/astonish/logs/desktop-engine.log"; exit 1; }
pass() { echo "ok   $*"; }

echo "==> building astonish"
(cd "$ROOT" && go build -o "$TMP/astonish" .)
BIN="$TMP/astonish"

REPO="$TMP/sample-repo"
mkdir -p "$REPO"
git -C "$REPO" init -q -b main
git -C "$REPO" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init

# CLI install goes to a temp dir with a prompt-free elevator; never /usr/local/bin.
export ASTONISH_DESKTOP_CLI_DIR="$TMP/bin"
export ASTONISH_DESKTOP_FAKE_ELEVATOR=1
# The smoke binary lives in a temp dir, which the transient-bundle guard refuses.
export ASTONISH_DESKTOP_ALLOW_TRANSIENT_BUNDLE=1

TOKEN="$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | xxd -p -c 64)"
BASE=""

start_engine() {
  rm -f "$FIFO" "$TMP/ready.out"
  mkfifo "$FIFO"
  "$BIN" desktop-engine --config-base "$TMP/cfg" <"$FIFO" >"$TMP/ready.out" 2>"$TMP/engine.err" &
  ENGINE_PID=$!
  exec 9>"$FIFO"
  printf '%s\n' "$TOKEN" >&9
  for _ in $(seq 1 100); do
    [[ -s "$TMP/ready.out" ]] && break
    kill -0 "$ENGINE_PID" 2>/dev/null || fail "engine exited: $(cat "$TMP/engine.err")"
    sleep 0.1
  done
  local line port
  line="$(head -n1 "$TMP/ready.out")"
  [[ "$(jq -r .event <<<"$line")" == "ready" ]] || fail "bad ready line: $line"
  [[ "$(jq -r .api <<<"$line")" == "local/v1" ]] || fail "bad api in ready line: $line"
  port="$(jq -r .port <<<"$line")"
  BASE="http://127.0.0.1:$port/local/v1"
  pass "engine ready on port $port"
}

stop_engine_via_stdin() {
  exec 9>&-
  for _ in $(seq 1 50); do
    kill -0 "$ENGINE_PID" 2>/dev/null || { ENGINE_PID=""; return 0; }
    sleep 0.1
  done
  fail "engine still running 5s after stdin closed"
}

status() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
AUTH=(-H "Authorization: Bearer $TOKEN")

start_engine

[[ "$(status "${AUTH[@]}" "$BASE/health")" == 200 ]] || fail "health with token"
pass "health 200 with token"
[[ "$(status "$BASE/health")" == 401 ]] || fail "health without token"
pass "health 401 without token"
[[ "$(status "${AUTH[@]}" -H 'Origin: https://evil.example' "$BASE/health")" == 403 ]] || fail "foreign origin"
pass "foreign Origin 403"
[[ "$(status "${AUTH[@]}" -H 'Origin: tauri://localhost' "$BASE/health")" == 200 ]] || fail "tauri origin"
pass "tauri Origin 200"

code="$(status "${AUTH[@]}" -H 'Content-Type: application/json' -d "{\"path\":\"$REPO\"}" "$BASE/repositories")"
[[ "$code" == 201 ]] || fail "add repository returned $code"
pass "add repository 201"
code="$(status "${AUTH[@]}" -H 'Content-Type: application/json' -d "{\"path\":\"$REPO\"}" "$BASE/repositories")"
[[ "$code" == 409 ]] || fail "duplicate returned $code"
pass "duplicate repository 409"

LIST="$(curl -s "${AUTH[@]}" "$BASE/repositories")"
[[ "$(jq '.repositories | length' <<<"$LIST")" == 1 ]] || fail "list: $LIST"
[[ "$(jq -r '.repositories[0].branch' <<<"$LIST")" == "main" ]] || fail "branch: $LIST"
[[ "$(jq -r '.repositories[0].name' <<<"$LIST")" == "sample-repo" ]] || fail "name: $LIST"
pass "list shows sample-repo on main"
[[ -f "$TMP/cfg/astonish/desktop/repositories.json" ]] || fail "repositories.json not written"
pass "persisted to <configDir>/desktop/repositories.json"

TICKS="$(curl -s -N --max-time 10 "${AUTH[@]}" "$BASE/spike/sse?count=3" | grep -c '^event: tick' || true)"
[[ "$TICKS" == 3 ]] || fail "sse ticks = $TICKS"
pass "SSE spike streamed 3 ticks"

stop_engine_via_stdin
pass "engine exited after stdin closed"

start_engine
LIST="$(curl -s "${AUTH[@]}" "$BASE/repositories")"
[[ "$(jq '.repositories | length' <<<"$LIST")" == 1 ]] || fail "after restart: $LIST"
pass "repository still listed after restart"

ID="$(jq -r '.repositories[0].id' <<<"$LIST")"
[[ "$(status "${AUTH[@]}" -X DELETE "$BASE/repositories/$ID")" == 204 ]] || fail "delete"
[[ -d "$REPO" ]] || fail "folder deleted from disk"
[[ "$(curl -s "${AUTH[@]}" "$BASE/repositories" | jq '.repositories | length')" == 0 ]] || fail "not removed"
pass "remove 204, folder untouched"

if [[ "$(uname -s)" != "Darwin" ]]; then
  CODE="$(status "${AUTH[@]}" -X POST "$BASE/cli/install")"
  [[ "$CODE" == 501 ]] || fail "cli install on $(uname -s) returned $CODE, want 501"
  pass "cli install reports unsupported_os outside macOS (501)"
else
CLI_STATUS="$(curl -s "${AUTH[@]}" "$BASE/cli/status")"
[[ "$(jq -r .targetExists <<<"$CLI_STATUS")" == "false" ]] || fail "cli status before install: $CLI_STATUS"
[[ "$(jq -r .targetPath <<<"$CLI_STATUS")" == "$TMP/bin/astonish" ]] || fail "cli target: $CLI_STATUS"
pass "cli/status: target $TMP/bin/astonish not installed"

code="$(curl -s -o "$TMP/install.json" -w '%{http_code}' "${AUTH[@]}" -X POST "$BASE/cli/install")"
[[ "$code" == 200 ]] || fail "cli install returned $code: $(cat "$TMP/install.json")"
[[ -L "$TMP/bin/astonish" ]] || fail "cli install did not create a symlink"
BUNDLED="$(jq -r .bundledBinary "$TMP/install.json")"
[[ "$(readlink "$TMP/bin/astonish")" == "$BUNDLED" ]] || fail "link points to $(readlink "$TMP/bin/astonish"), want $BUNDLED"
[[ "$(jq -r .isBundledLink "$TMP/install.json")" == "true" ]] || fail "isBundledLink false after install"
"$TMP/bin/astonish" --version >"$TMP/version.out" 2>&1 || fail "astonish --version through the link failed"
grep -q "Version" "$TMP/version.out" || fail "unexpected --version output: $(cat "$TMP/version.out")"
pass "cli install 200: link to the engine binary; astonish --version works through it"

rm "$TMP/bin/astonish"
printf '#!/bin/sh\necho foreign\n' >"$TMP/bin/astonish"
chmod +x "$TMP/bin/astonish"
code="$(status "${AUTH[@]}" -X POST "$BASE/cli/install")"
[[ "$code" == 409 ]] || fail "install over a regular file returned $code"
[[ ! -L "$TMP/bin/astonish" ]] || fail "regular file replaced without confirmation"
pass "regular file at target: 409, file untouched"
code="$(status "${AUTH[@]}" -H 'Content-Type: application/json' -d '{"replace":true}' "$BASE/cli/install")"
[[ "$code" == 200 && -L "$TMP/bin/astonish" ]] || fail "replace install returned $code"
pass "replace:true installs the link"
fi

stop_engine_via_stdin
echo "PASS: desktop engine smoke"

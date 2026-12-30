#!/usr/bin/env bash
# Live smoke test of the desktop engine's platform sign-in (Astonish Desktop
# P4a): browser sign-in against a local fake Astonish platform, persistence
# across an engine restart, refusal of a server without /api/studio/whoami,
# and sign-out; and the engine gateway to the platform's Studio API (P4b):
# forwarding with the platform bearer only, SSE streamed chunk by chunk,
# path refusal and the switch to expired after a server-side revoke. Builds the real binary and runs the engine against a
# throwaway config base, so the secrets go to an encrypted file there and
# never to the user's Keychain.
#
#   bash tests/desktopsmoke/connect.sh [connect|persist|gateway|refuse|disconnect|all]
set -euo pipefail

IMPLEMENTED=(connect persist gateway refuse disconnect)

MODE="${1:-all}"
case "$MODE" in
  connect|persist|gateway|refuse|disconnect|all) ;;
  *) echo "usage: $0 [connect|persist|gateway|refuse|disconnect|all]"; exit 2 ;;
esac

for cmd in go jq curl python3; do
  command -v "$cmd" >/dev/null || { echo "FAIL: $cmd is required"; exit 1; }
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP="$(mktemp -d)"
ENGINE_PID=""
PLATFORM_PID=""
OLD_PID=""
FIFO="$TMP/stdin.fifo"

cleanup() {
  exec 9>&- 2>/dev/null || true
  for pid in "$ENGINE_PID" "$PLATFORM_PID" "$OLD_PID"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then kill "$pid" 2>/dev/null || true; fi
  done
  sleep 0.3
  rm -rf "$TMP"
}
trap cleanup EXIT

LOG() { echo "$TMP/cfg/astonish/logs/desktop-engine.log"; }
fail() { echo "FAIL: $*"; [[ -f "$(LOG)" ]] && tail -30 "$(LOG)"; exit 1; }
pass() { echo "ok   $*"; }

echo "==> building astonish and the fake platform"
(cd "$ROOT" && go build -o "$TMP/astonish" . && go build -o "$TMP/fakeplatform" ./tests/desktopsmoke/fakeplatform)
BIN="$TMP/astonish"
TOKEN="$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | xxd -p -c 64)"
AUTH=(-H "Authorization: Bearer $TOKEN")
BASE=""
CFG="$TMP/cfg/astonish"
META="$CFG/desktop/platform.json"
SECRETS="$CFG/desktop/platform-secrets.enc"
PLATFORM_URL=""
OLD_URL=""

# start_fake NAME [FLAGS...] -> prints the URL; sets LAST_PID
start_fake() {
  local name="$1"; shift
  "$TMP/fakeplatform" "$@" >"$TMP/$name.out" 2>"$TMP/$name.err" &
  LAST_PID=$!
  for _ in $(seq 1 100); do
    [[ -s "$TMP/$name.out" ]] && break
    sleep 0.05
  done
  [[ -s "$TMP/$name.out" ]] || fail "fake platform $name did not start: $(cat "$TMP/$name.err")"
}

start_platform() {
  start_fake platform -email dev@astonish.local
  PLATFORM_PID=$LAST_PID
  PLATFORM_URL="http://127.0.0.1:$(jq -r .port "$TMP/platform.out")"
  pass "fake platform on $PLATFORM_URL"
}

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
  BASE="http://127.0.0.1:$(head -n1 "$TMP/ready.out" | jq -r .port)/local/v1"
  pass "engine ready"
}

stop_engine() {
  exec 9>&- 2>/dev/null || true
  for _ in $(seq 1 50); do
    kill -0 "$ENGINE_PID" 2>/dev/null || break
    sleep 0.1
  done
  if kill -0 "$ENGINE_PID" 2>/dev/null; then kill "$ENGINE_PID" 2>/dev/null || true; fi
  ENGINE_PID=""
}

# api METHOD PATH [JSON] -> body on stdout, status in $TMP/status
api() {
  local method="$1" path="$2" data="${3:-}"
  local args=(-s --max-time 60 -X "$method" -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}")
  [[ -n "$data" ]] && args+=(-H 'Content-Type: application/json' -d "$data")
  curl "${args[@]}" "$BASE$path" >"$TMP/status" || echo 000 >"$TMP/status"
  cat "$TMP/body"
}
code() { cat "$TMP/status"; }
expect_code() { [[ "$(code)" == "$1" ]] || fail "$2: got $(code), want $1: $(cat "$TMP/body")"; }
no_token() {
  ! grep -qiE 'token|fake-access|fake-refresh' "$1" || fail "$2 contains a token: $(cat "$1")"
}
file_mode() {
  if [[ "$(uname)" == Darwin ]]; then stat -f %Lp "$1"; else stat -c %a "$1"; fi
}

# sign_in URL -> the final flow status JSON in $TMP/flow
sign_in() {
  local url="$1" out flow auth_url
  out="$(api POST /platform/connect "$(jq -cn --arg u "$url" '{url:$u, open:false}')")"
  expect_code 201 "connect $url"
  no_token "$TMP/body" "connect response"
  flow="$(jq -r .flowId <<<"$out")"
  auth_url="$(jq -r .authorizeUrl <<<"$out")"
  [[ "$auth_url" == "$url/oauth/authorize?"* ]] || fail "authorizeUrl: $out"
  [[ "$(jq -r .opened <<<"$out")" == "false" ]] || fail "opened a browser with open:false: $out"
  # Play the browser: the fake authorize redirects to the engine's loopback.
  curl -s -L --max-time 30 -o /dev/null "$auth_url" || true
  for _ in $(seq 1 100); do
    out="$(api GET "/platform/connect/$flow")"; expect_code 200 "poll"
    [[ "$(jq -r .status <<<"$out")" != pending ]] && break
    sleep 0.1
  done
  cp "$TMP/body" "$TMP/flow"
  no_token "$TMP/flow" "flow status"
}

ensure_connected() {
  local out
  out="$(api GET /platform)"; expect_code 200 "platform"
  [[ "$(jq -r .state <<<"$out")" == connected ]] && return 0
  sign_in "$PLATFORM_URL"
  [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "sign-in: $(cat "$TMP/flow")"
}

mode_connect() {
  echo "==> connect"
  local out
  out="$(api GET /platform)"; expect_code 200 "platform"
  [[ "$(jq -r .state <<<"$out")" == disconnected ]] || fail "fresh state: $out"
  pass "fresh engine is disconnected"

  api POST /platform/connect '{"url":"http://example.com","open":false}' >/dev/null; expect_code 400 "http non-loopback"
  [[ "$(jq -r .code "$TMP/body")" == invalid_url ]] || fail "invalid_url: $(cat "$TMP/body")"
  pass "http:// to a non-loopback host refused (invalid_url)"

  # "Open again" route exists (unknown flow -> 404; a pending flow would
  # launch the real browser, so it is not exercised here).
  api POST /platform/connect/no-such-flow/open >/dev/null; expect_code 404 "reopen unknown flow"
  pass "reopen of an unknown sign-in answers 404"

  sign_in "$PLATFORM_URL"
  [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "flow: $(cat "$TMP/flow")"
  [[ "$(jq -r .platform.email "$TMP/flow")" == dev@astonish.local ]] || fail "flow platform: $(cat "$TMP/flow")"
  pass "browser sign-in completed (flow done)"

  out="$(api GET /platform)"; expect_code 200 "platform"
  no_token "$TMP/body" "GET /platform"
  [[ "$(jq -r .state <<<"$out")" == connected && "$(jq -r .email <<<"$out")" == dev@astonish.local &&
     "$(jq -r .org <<<"$out")" == acme && "$(jq -r .team <<<"$out")" == core &&
     "$(jq -r .url <<<"$out")" == "$PLATFORM_URL" && "$(jq -r .serverVersion <<<"$out")" == fake-1.0 ]] || fail "platform: $out"
  pass "GET /platform: connected as dev@astonish.local (acme/core), no token fields"

  [[ -f "$META" ]] || fail "platform.json not written"
  [[ "$(file_mode "$META")" == 600 ]] || fail "platform.json mode $(file_mode "$META"), want 600"
  no_token "$META" "platform.json"
  pass "platform.json is 600 and holds no tokens"
  [[ -f "$SECRETS" ]] || fail "secret store not written"
  [[ "$(file_mode "$SECRETS")" == 600 ]] || fail "secret store mode $(file_mode "$SECRETS")"
  ! grep -q 'fake-' "$SECRETS" || fail "secret store is not encrypted"
  pass "tokens kept in the encrypted secret store (600)"
  ! grep -q 'fake-access\|fake-refresh' "$(LOG)" || fail "engine log contains a token"
  pass "engine log holds no tokens"
}

mode_persist() {
  echo "==> persist"
  ensure_connected
  stop_engine
  start_engine
  local out
  out="$(api GET /platform)"; expect_code 200 "platform after restart"
  [[ "$(jq -r .state <<<"$out")" == connected && "$(jq -r .email <<<"$out")" == dev@astonish.local ]] || fail "after restart: $out"
  no_token "$TMP/body" "GET /platform after restart"
  pass "still connected after an engine restart"
}

mode_gateway() {
  echo "==> gateway"
  ensure_connected
  local out last before n first lastt

  # A list through the engine, with headers the platform must never see.
  out="$(curl -s --max-time 30 -o "$TMP/body" -w '%{http_code}' -D "$TMP/hdrs" "${AUTH[@]}" \
    -H 'Cookie: c=1' -H 'X-Astonish-Team: evil' -H 'Origin: tauri://localhost' -H 'Referer: tauri://localhost/x' \
    "$BASE/remote/sessions?app=x")"
  [[ "$out" == 200 ]] || fail "GET /remote/sessions: $out $(cat "$TMP/body")"
  [[ "$(jq -c '[.[].id]' "$TMP/body")" == '["s1","s2"]' ]] || fail "sessions: $(cat "$TMP/body")"
  pass "GET /remote/sessions returns the platform's sessions"

  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == /api/studio/sessions && "$(jq -r .last.query <<<"$last")" == app=x ]] || fail "upstream request: $last"
  jq -e '.last.headers.Authorization[0] | startswith("Bearer fake-access-")' <<<"$last" >/dev/null || fail "upstream bearer: $last"
  jq -e '.last.headers | has("Cookie") or has("X-Astonish-Team") or has("Origin") or has("Referer") | not' <<<"$last" >/dev/null || fail "forwarded a webview header: $last"
  ! grep -q "$TOKEN" <<<"$last" || fail "the engine token reached the platform"
  pass "the platform got /api/studio/sessions?app=x with the platform bearer and no engine token, cookie, origin or team"
  ! grep -qi '^set-cookie\|^x-secret\|^www-authenticate' "$TMP/hdrs" || fail "relayed a platform header: $(cat "$TMP/hdrs")"
  pass "Set-Cookie and X-Secret are not passed back"

  # Streaming: each frame arrives on its own (the fake sends one per 300 ms).
  curl -sN --max-time 30 -D "$TMP/shdrs" "${AUTH[@]}" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/remote/chat" |
    while IFS= read -r line; do
      case "$line" in data:*) echo "$(python3 -c 'import time; print(time.time())') $line" ;; esac
    done >"$TMP/frames"
  n="$(wc -l <"$TMP/frames" | tr -d ' ')"
  [[ "$n" == 3 ]] || fail "stream frames: $(cat "$TMP/frames")"
  grep -q '^HTTP/1.1 200' "$TMP/shdrs" && grep -qi '^content-type: text/event-stream' "$TMP/shdrs" || fail "stream headers: $(cat "$TMP/shdrs")"
  ! grep -qi '^set-cookie\|^x-secret' "$TMP/shdrs" || fail "stream relayed a platform header: $(cat "$TMP/shdrs")"
  first="$(head -n1 "$TMP/frames" | cut -d' ' -f1)"; lastt="$(tail -n1 "$TMP/frames" | cut -d' ' -f1)"
  python3 -c "import sys; sys.exit(0 if $lastt - $first >= 0.4 else 1)" || fail "frames arrived together (buffered): $(cat "$TMP/frames")"
  pass "POST /remote/chat streamed 3 SSE frames one by one ($(python3 -c "print(round($lastt - $first, 2))") s apart first to last)"

  # Paths that would leave /api/studio are refused before the platform.
  before="$(curl -s "$PLATFORM_URL/debug/last-request")"
  for p in '../platform' '%2e%2e/oauth/token' 'sessions/%2E%2E/x' 'a%2fb' 'a//b'; do
    out="$(curl -s --path-as-is --max-time 10 -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" "$BASE/remote/$p")"
    [[ "$out" == 400 && "$(jq -r .code "$TMP/body")" == bad_path ]] || fail "path $p: $out $(cat "$TMP/body")"
  done
  [[ "$(curl -s "$PLATFORM_URL/debug/last-request")" == "$before" ]] || fail "a refused path reached the platform"
  pass "traversal and encoded paths refused (bad_path) without reaching the platform"

  # A server-side revoke: the next call answers platform_expired.
  curl -s -X POST "$PLATFORM_URL/debug/revoke-all" >/dev/null
  api GET /remote/sessions >/dev/null; expect_code 401 "after revoke"
  [[ "$(jq -r .code "$TMP/body")" == platform_expired ]] || fail "after revoke: $(cat "$TMP/body")"
  no_token "$TMP/body" "expired answer"
  out="$(api GET /platform)"
  [[ "$(jq -r .state <<<"$out")" == expired ]] || fail "state after revoke: $out"
  pass "after a server-side revoke: 401 platform_expired, and GET /platform shows expired"
  ensure_connected
  api GET /remote/sessions >/dev/null; expect_code 200 "after signing in again"
  pass "signing in again restores the gateway"

  ! grep -q 'fake-access\|fake-refresh' "$(LOG)" || fail "engine log contains a token"
  grep -q 'remote GET /api/studio/sessions -> 200' "$(LOG)" || fail "gateway calls not logged"
  pass "engine log records gateway calls without tokens"
}

mode_refuse() {
  echo "==> refuse"
  ensure_connected
  local before after revoked
  before="$(api GET /platform)"
  start_fake old -no-whoami
  OLD_PID=$LAST_PID
  OLD_URL="http://127.0.0.1:$(jq -r .port "$TMP/old.out")"
  pass "older fake platform (no whoami) on $OLD_URL"
  sign_in "$OLD_URL"
  [[ "$(jq -r .status "$TMP/flow")" == failed && "$(jq -r .code "$TMP/flow")" == too_old ]] || fail "refuse: $(cat "$TMP/flow")"
  pass "older server refused with code too_old"
  revoked="$(curl -s "$OLD_URL/debug/revoked")"
  [[ "$(jq '.revoked | length' <<<"$revoked")" -ge 1 ]] || fail "refused sign-in not revoked: $revoked"
  pass "the refused sign-in's tokens were revoked"
  after="$(api GET /platform)"
  [[ "$before" == "$after" ]] || fail "first connection changed: $before -> $after"
  [[ "$(jq -r .url "$META")" == "$PLATFORM_URL" ]] || fail "platform.json changed: $(cat "$META")"
  pass "the first connection is unchanged; nothing stored for the old server"
}

mode_disconnect() {
  echo "==> disconnect"
  ensure_connected
  local out revoked
  out="$(api POST /platform/disconnect)"; expect_code 200 "disconnect"
  [[ "$(jq -r .state <<<"$out")" == disconnected ]] || fail "disconnect: $out"
  pass "disconnect answers disconnected"
  revoked="$(curl -s "$PLATFORM_URL/debug/revoked")"
  jq -e '.revoked | map(select(startswith("fake-refresh-"))) | length >= 1' <<<"$revoked" >/dev/null || fail "refresh token not revoked: $revoked"
  pass "the refresh token was revoked"
  [[ ! -e "$META" ]] || fail "platform.json still exists"
  [[ ! -e "$SECRETS" ]] || fail "secret store still exists"
  pass "platform.json and the secret entry are gone"
  out="$(api GET /platform)"
  [[ "$(jq -r .state <<<"$out")" == disconnected ]] || fail "state after disconnect: $out"
  api POST /platform/disconnect >/dev/null; expect_code 200 "second disconnect"
  pass "disconnect is idempotent"
}

run_mode() {
  case "$1" in
    connect) mode_connect ;;
    persist) mode_persist ;;
    gateway) mode_gateway ;;
    refuse) mode_refuse ;;
    disconnect) mode_disconnect ;;
    *) echo "skip $1: not implemented yet" ;;
  esac
}

start_platform
start_engine
if [[ "$MODE" == all ]]; then
  for m in "${IMPLEMENTED[@]}"; do run_mode "$m"; done
  echo "PASS: desktop connect smoke"
else
  run_mode "$MODE"
  echo "PASS: desktop connect smoke ($MODE)"
fi

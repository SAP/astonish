#!/usr/bin/env bash
# Live smoke test of the desktop engine's platform sign-in (Astonish Desktop
# P4a): browser sign-in against a local fake Astonish platform, persistence
# across an engine restart, refusal of a server without /api/studio/whoami,
# and sign-out; and the engine gateway to the platform's Studio API (P4b):
# forwarding with the platform bearer only, SSE streamed chunk by chunk,
# path refusal and the switch to expired after a server-side revoke; the
# Studio chat routes the app uses (P4c, P5b: reports and files, saves into
# the downloads folder); the Apps gateway (P5c: /local/v1/remote-apps to
# /api/apps with the apps scope); and the Bots gateway and Computer view
# (P5d: /local/v1/remote-bots to /api/studio/bots with the bots scope, and a
# ticketed /local/v1/vnc/<ticket>/ to /api/browser/vnc/<session>/); and the
# Code Cloud gateway (P6a: /local/v1/remote-code to /api/code with the code
# scope), and the Code Cloud terminal and computer (P6b: a ticketed
# /local/v1/code-terminal/<ticket> to /api/code/sessions/<id>/terminal, a
# code-scoped VNC ticket, /local/v1/code-previews serving a session's app
# at the root of a loopback listener, and /local/v1/open-url refusing
# foreign hosts). Builds the real binary and runs the engine against a
# throwaway config base, so the secrets go to an encrypted file there and
# never to the user's Keychain.
#
#   bash tests/desktopsmoke/connect.sh [connect|persist|gateway|chat-open|chat-manage|chat-expiry|chat-reports|chat-models|chat-teams|apps|bots|code|chat|chat-extras|refuse|disconnect|all]
set -euo pipefail

IMPLEMENTED=(connect persist gateway chat-open chat-manage chat-expiry chat-reports chat-models chat-teams apps bots code refuse disconnect)

MODE="${1:-all}"
case "$MODE" in
  connect|persist|gateway|chat-open|chat-manage|chat-expiry|chat-reports|chat-models|chat-teams|apps|bots|code|chat|chat-extras|refuse|disconnect|all) ;;
  *) echo "usage: $0 [connect|persist|gateway|chat-open|chat-manage|chat-expiry|chat-reports|chat-models|chat-teams|apps|bots|code|chat|chat-extras|refuse|disconnect|all]"; exit 2 ;;
esac

for cmd in go jq curl python3; do
  command -v "$cmd" >/dev/null || { echo "FAIL: $cmd is required"; exit 1; }
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP="$(mktemp -d)"
ENGINE_PID=""
PLATFORM_PID=""
OLD_PID=""
NOAPPS_PID=""
NOBOTS_PID=""
NOCODE_PID=""
FIFO="$TMP/stdin.fifo"

cleanup() {
  exec 9>&- 2>/dev/null || true
  for pid in "$ENGINE_PID" "$PLATFORM_PID" "$OLD_PID" "$NOAPPS_PID" "$NOBOTS_PID" "$NOCODE_PID"; do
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
(cd "$ROOT" && go build -o "$TMP/astonish" . && go build -o "$TMP/fakeplatform" ./tests/desktopsmoke/fakeplatform && go build -o "$TMP/wsprobe" ./tests/desktopsmoke/wsprobe)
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
  ASTONISH_DESKTOP_DOWNLOADS_DIR="$TMP/downloads" "$BIN" desktop-engine --config-base "$TMP/cfg" <"$FIFO" >"$TMP/ready.out" 2>"$TMP/engine.err" &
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
    -H 'Cookie: c=1' -H 'Origin: tauri://localhost' -H 'Referer: tauri://localhost/x' \
    "$BASE/remote/sessions?app=x")"
  [[ "$out" == 200 ]] || fail "GET /remote/sessions: $out $(cat "$TMP/body")"
  [[ "$(jq -c '[.[].id]' "$TMP/body")" == '["s1","s2"]' ]] || fail "sessions: $(cat "$TMP/body")"
  pass "GET /remote/sessions returns the platform's sessions"

  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == /api/studio/sessions && "$(jq -r .last.query <<<"$last")" == app=x ]] || fail "upstream request: $last"
  jq -e '.last.headers.Authorization[0] | startswith("Bearer fake-access-")' <<<"$last" >/dev/null || fail "upstream bearer: $last"
  jq -e '.last.headers | has("Cookie") or has("Origin") or has("Referer") | not' <<<"$last" >/dev/null || fail "forwarded a webview header: $last"
  ! grep -q "$TOKEN" <<<"$last" || fail "the engine token reached the platform"
  pass "the platform got /api/studio/sessions?app=x with the platform bearer and no engine token, cookie or origin"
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

# sse_texts FILE -> the concatenated "text" of the data lines of text events
sse_texts() {
  python3 - "$1" <<'PY'
import json, sys
ev, out = None, []
for line in open(sys.argv[1], encoding="utf-8"):
    line = line.rstrip("\r\n")
    if line.startswith("event:"):
        ev = line[6:].strip()
    elif line.startswith("data:") and ev == "text":
        out.append(json.loads(line[5:].strip()).get("text", ""))
    elif line == "":
        ev = None
print("".join(out), end="")
PY
}
# sse_events FILE -> the event names in order, space separated
sse_events() { grep '^event:' "$1" | sed 's/^event: *//' | tr '\n' ' ' | sed 's/ $//'; }

# chat_post JSON OUT [MAXTIME] -> POST /remote/chat streamed into OUT
chat_post() {
  curl -sN --max-time "${3:-30}" "${AUTH[@]}" -X POST -H 'Content-Type: application/json' -d "$1" "$BASE/remote/chat" >"$2" || true
}

# wait_for FILE TEXT -> until FILE contains TEXT (10 s)
wait_for() {
  for _ in $(seq 1 100); do
    grep -q "$2" "$1" 2>/dev/null && return 0
    sleep 0.1
  done
  fail "timed out waiting for '$2' in $1: $(cat "$1" 2>/dev/null)"
}

mode_chat_open() {
  echo "==> chat-open"
  ensure_connected
  local out ids bg
  out="$(api GET /remote/sessions)"; expect_code 200 "list chats"
  ids="$(jq -c '[.[].id][0:2]' <<<"$out")"
  [[ "$ids" == '["s1","s2"]' ]] || fail "chat list: $out"
  jq -e 'all(.[]; has("title") and has("updatedAt") and has("messageCount"))' <<<"$out" >/dev/null || fail "chat fields: $out"
  pass "GET /remote/sessions lists the platform's chats (s1, s2) with titles and times"

  out="$(api GET '/remote/sessions/s1?app=astonish')"; expect_code 200 "history s1"
  [[ "$(jq -c '[.messages[].content]' <<<"$out")" == '["hello","hi there"]' ]] || fail "history s1: $out"
  pass "a chat's history loads through the gateway"

  out="$(api GET /remote/sessions/s1/status)"; expect_code 200 "status s1"
  [[ "$(jq -r .running <<<"$out")" == false ]] || fail "status s1: $out"

  chat_post '{"sessionId":"s1","message":"again","appName":"astonish"}' "$TMP/chat1"
  [[ "$(sse_events "$TMP/chat1")" == "session text text done" ]] || fail "turn events: $(cat "$TMP/chat1")"
  grep -q '"sessionId":"s1"' "$TMP/chat1" || fail "session event: $(cat "$TMP/chat1")"
  [[ "$(sse_texts "$TMP/chat1")" == "pong: again" ]] || fail "turn text: $(sse_texts "$TMP/chat1")"
  out="$(api GET '/remote/sessions/s1?app=astonish')"
  [[ "$(jq -c '[.messages[-2:][].content]' <<<"$out")" == '["again","pong: again"]' ]] || fail "history after turn: $out"
  pass "continuing a chat streams session → text → done and the reply lands in its history"

  # Tools: the sign-in holds chat:tools (not tool:execute, which would also
  # open MCP), so the agent's tool call runs.
  out="$(api GET /platform)"
  jq -e '(.scopes | index("chat") and index("chat:tools")) and ((.scopes | index("tool:execute")) | not)' <<<"$out" >/dev/null || fail "granted scopes: $out"
  chat_post '{"sessionId":"s1","message":"tool","appName":"astonish"}' "$TMP/chat-tool"
  grep -q '^event: tool_result' "$TMP/chat-tool" || fail "no tool_result: $(cat "$TMP/chat-tool")"
  grep '"status":"ok"' "$TMP/chat-tool" >/dev/null || fail "tool refused: $(cat "$TMP/chat-tool")"
  ! grep -q 'authorization_denied' "$TMP/chat-tool" || fail "tool refused: $(cat "$TMP/chat-tool")"
  pass "the sign-in reports chat and chat:tools (no tool:execute), and a tool call in a chat turn runs"

  # A turn keeps running when its viewer goes away; /stream re-attaches.
  curl -sN --max-time 30 "${AUTH[@]}" -X POST -H 'Content-Type: application/json' \
    -d '{"sessionId":"s2","message":"wait","appName":"astonish"}' "$BASE/remote/chat" >"$TMP/chat2" &
  bg=$!
  wait_for "$TMP/chat2" waiting
  kill "$bg" 2>/dev/null || true; wait "$bg" 2>/dev/null || true
  out="$(api GET /remote/sessions/s2/status)"
  [[ "$(jq -r .running <<<"$out")" == true ]] || fail "status after the viewer left: $out"
  curl -sN --max-time 3 "${AUTH[@]}" "$BASE/remote/sessions/s2/stream" >"$TMP/chat3" || true
  grep -q '"text":"waiting"' "$TMP/chat3" && [[ "$(sse_events "$TMP/chat3" | cut -d' ' -f1)" == session ]] || fail "re-attach replay: $(cat "$TMP/chat3")"
  pass "a running turn survives its viewer leaving, and /stream replays it from the start"

  ! grep -q 'fake-access\|fake-refresh' "$(LOG)" || fail "engine log contains a token"
  pass "engine log holds no tokens"
}

mode_chat_manage() {
  echo "==> chat-manage"
  ensure_connected
  local out cid bg first
  chat_post '{"sessionId":"","message":"hi","appName":"astonish"}' "$TMP/new1"
  [[ "$(sse_events "$TMP/new1" | cut -d' ' -f1)" == session ]] || fail "new chat first event: $(cat "$TMP/new1")"
  first="$(grep -m1 '^data:' "$TMP/new1" | sed 's/^data: *//')"
  cid="$(jq -r .sessionId <<<"$first")"
  [[ -n "$cid" && "$cid" != null && "$cid" != s1 && "$cid" != s2 ]] || fail "new chat id: $(cat "$TMP/new1")"
  jq -e '.isNew == true' <<<"$first" >/dev/null || fail "isNew: $first"
  [[ "$(sse_texts "$TMP/new1")" == "pong: hi" ]] || fail "new chat text: $(sse_texts "$TMP/new1")"
  [[ "$(sse_events "$TMP/new1" | awk '{print $NF}')" == done ]] || fail "new chat end: $(cat "$TMP/new1")"
  pass "a new chat's id ($cid) arrives in the first session event, then the reply streams to done"
  out="$(api GET /remote/sessions)"; expect_code 200 "list after new chat"
  [[ "$(jq -r --arg id "$cid" '.[] | select(.id == $id) | .title' <<<"$out")" == hi ]] || fail "new chat not listed: $out"
  out="$(api GET "/remote/sessions/$cid?app=astonish")"; expect_code 200 "new chat history"
  [[ "$(jq -c '[.messages[].content]' <<<"$out")" == '["hi","pong: hi"]' ]] || fail "new chat history: $out"
  pass "the new chat is listed with its title and its history holds the turn"

  curl -sN --max-time 30 "${AUTH[@]}" -X POST -H 'Content-Type: application/json' \
    -d '{"sessionId":"'"$cid"'","message":"wait","appName":"astonish"}' "$BASE/remote/chat" >"$TMP/stop1" &
  bg=$!
  wait_for "$TMP/stop1" waiting
  api POST "/remote/sessions/$cid/stop" >/dev/null; expect_code 200 "stop"
  wait "$bg" 2>/dev/null || true
  grep -q '\[stopped\]' "$TMP/stop1" || fail "stopped stream: $(cat "$TMP/stop1")"
  [[ "$(sse_events "$TMP/stop1" | awk '{print $NF}')" == done ]] || fail "stopped stream end: $(cat "$TMP/stop1")"
  out="$(api GET "/remote/sessions/$cid/status")"
  [[ "$(jq -r .running <<<"$out")" == false ]] || fail "status after stop: $out"
  pass "stop ends a running turn: its stream closes with done and the chat is idle"

  api DELETE "/remote/sessions/$cid" >/dev/null; expect_code 200 "delete"
  out="$(api GET /remote/sessions)"
  jq -e --arg id "$cid" 'all(.[]; .id != $id)' <<<"$out" >/dev/null || fail "deleted chat still listed: $out"
  api GET "/remote/sessions/$cid?app=astonish" >/dev/null; expect_code 404 "deleted chat history"
  pass "delete removes the chat from the list and its history answers 404"

  api DELETE /remote/sessions/nope >/dev/null; expect_code 404 "delete unknown"
  out="$(api GET /platform)"
  [[ "$(jq -r .state <<<"$out")" == connected ]] || fail "state after a 404: $out"
  pass "deleting an unknown chat answers 404 and the sign-in stays connected"
}

mode_chat_expiry() {
  echo "==> chat-expiry"
  ensure_connected
  local out
  curl -s -o /dev/null -X POST "$PLATFORM_URL/debug/revoke-all" || fail "revoke-all"
  out="$(api GET /remote/sessions)"; expect_code 401 "list after a server-side revoke"
  [[ "$(jq -r .code <<<"$out")" == platform_expired ]] || fail "list after revoke: $out"
  out="$(api POST /remote/chat '{"sessionId":"s1","message":"x","appName":"astonish"}')"; expect_code 401 "chat after a server-side revoke"
  [[ "$(jq -r .code <<<"$out")" == platform_expired ]] || fail "chat after revoke: $out"
  out="$(api GET /platform)"
  [[ "$(jq -r .state <<<"$out")" == expired ]] || fail "state after revoke: $out"
  pass "after a server-side revoke, chat calls answer platform_expired and the sign-in is expired"
  ensure_connected
  out="$(api GET /remote/sessions)"; expect_code 200 "list after signing in again"
  jq -e 'any(.[]; .id == "s1")' <<<"$out" >/dev/null || fail "list after sign-in: $out"
  pass "signing in again makes the chats reachable again"
}

mode_chat_reports() {
  echo "==> chat-reports"
  ensure_connected
  local out cid first q
  chat_post '{"sessionId":"","message":"report","appName":"astonish"}' "$TMP/report1"
  [[ "$(sse_events "$TMP/report1")" == "session tool_call tool_result artifact report_marker text done" ]] || fail "report turn events: $(cat "$TMP/report1")"
  grep -q '"path":"/tmp/report.md"' "$TMP/report1" || fail "artifact path: $(cat "$TMP/report1")"
  first="$(grep -m1 '^data:' "$TMP/report1" | sed 's/^data: *//')"
  cid="$(jq -r .sessionId <<<"$first")"
  pass "a report turn streams artifact and report_marker for /tmp/report.md, then done ($cid)"

  out="$(api GET "/remote/sessions/$cid?app=astonish")"; expect_code 200 "report chat detail"
  jq -e '.artifacts[0] | .path == "/tmp/report.md" and .isReport == true and .fileType == "Markdown"' <<<"$out" >/dev/null || fail "detail artifacts: $out"
  pass "the session detail lists the report with isReport (what the report panel opens after a reload)"
  q="path=%2Ftmp%2Freport.md&session=$cid"
  out="$(api GET "/remote/artifacts/content?$q")"; expect_code 200 "artifact content"
  grep -q '# Smoke report' <<<"$out" || fail "artifact content: $out"
  api GET "/remote/artifacts?$q" >/dev/null; expect_code 200 "artifact download"
  out="$(api GET "/remote/artifacts/pdf?$q")"; expect_code 200 "artifact pdf"
  [[ "$out" == %PDF* ]] || fail "artifact pdf: $out"
  api GET "/remote/artifacts/content?path=%2Ftmp%2Fnope.md&session=$cid" >/dev/null; expect_code 404 "unknown artifact"
  pass "the report's content, download and PDF export read through the gateway"

  # Saving a download: a new file each time, never outside the folder.
  out="$(printf '%%PDF-1.4 smoke' | curl -s --max-time 30 -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -X POST --data-binary @- "$BASE/downloads?name=report.pdf")"
  [[ "$out" == 200 ]] || fail "save 1: $out $(cat "$TMP/body")"
  [[ "$(jq -r .name "$TMP/body")" == report.pdf ]] || fail "save 1: $(cat "$TMP/body")"
  out="$(printf 'second' | curl -s --max-time 30 -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -X POST --data-binary @- "$BASE/downloads?name=report.pdf")"
  [[ "$out" == 200 && "$(jq -r .name "$TMP/body")" == "report (1).pdf" ]] || fail "save 2: $out $(cat "$TMP/body")"
  [[ "$(cat "$TMP/downloads/report.pdf")" == "%PDF-1.4 smoke" && "$(cat "$TMP/downloads/report (1).pdf")" == second ]] || fail "saved files: $(ls -la "$TMP/downloads")"
  out="$(curl -s --max-time 30 -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -X POST --data-binary x "$BASE/downloads?name=..%2Fx")"
  [[ "$out" == 400 ]] || fail "save with a path: $out"
  [[ ! -e "$TMP/x" ]] || fail "a file was written outside the downloads folder"
  out="$(curl -s --max-time 30 -o /dev/null -w '%{http_code}' -X POST --data-binary x "$BASE/downloads?name=t.txt")"
  [[ "$out" == 401 ]] || fail "save without the engine token: $out"
  pass "saving a download writes report.pdf then report (1).pdf; path names and calls without the token are refused"

  api DELETE "/remote/sessions/$cid" >/dev/null; expect_code 200 "delete report chat"
  ! grep -q 'fake-access\|fake-refresh' "$(LOG)" || fail "engine log contains a token"
  pass "engine log holds no tokens"
}

mode_chat_models() {
  echo "==> chat-models"
  ensure_connected
  local out cid first
  out="$(api GET /remote/providers/effective)"; expect_code 200 "providers"
  jq -e '.providers.fake.type == "openai"' <<<"$out" >/dev/null || fail "providers: $out"
  out="$(api GET /remote/providers/fake/models-metadata)"; expect_code 200 "models"
  jq -e 'any(.models[]; .id == "fake-2")' <<<"$out" >/dev/null || fail "models: $out"
  api GET /remote/providers/nope/models-metadata >/dev/null; expect_code 404 "unknown provider"
  pass "the model picker's provider and model lists read through the gateway"

  chat_post '{"sessionId":"","message":"hi","appName":"astonish"}' "$TMP/models1"
  first="$(grep -m1 '^data:' "$TMP/models1" | sed 's/^data: *//')"
  cid="$(jq -r .sessionId <<<"$first")"
  [[ -n "$cid" && "$cid" != null ]] || fail "model chat: $(cat "$TMP/models1")"
  out="$(api PATCH "/remote/sessions/$cid/model" '{"provider":"fake","model":"fake-2"}')"; expect_code 200 "pin model"
  out="$(api GET "/remote/sessions/$cid/model-status")"; expect_code 200 "model status"
  jq -e '.pinnedProvider == "fake" and .pinnedModel == "fake-2" and .effectiveModel == "fake-2"' <<<"$out" >/dev/null || fail "model status: $out"
  pass "picking a model pins it on the chat (PATCH, then model-status)"

  chat_post '{"sessionId":"'"$cid"'","message":"net","appName":"astonish"}' "$TMP/net1"
  grep -q '^event: network_denial_hint' "$TMP/net1" && grep -q '"chunk_id":"ch1"' "$TMP/net1" || fail "denial event: $(cat "$TMP/net1")"
  out="$(api GET "/remote/sessions/$cid/network-denials")"; expect_code 200 "denials"
  jq -e 'any(.denials[]; .chunk_id == "ch1") and .sandbox_name == "sb1"' <<<"$out" >/dev/null || fail "denials: $out"
  api POST "/remote/sessions/$cid/network-grants/approve" '{"chunk_id":"ch1","sandbox_name":"sb1"}' >/dev/null; expect_code 200 "approve"
  chat_post '{"sessionId":"'"$cid"'","message":"net","appName":"astonish"}' "$TMP/net2"
  api POST "/remote/sessions/$cid/network-grants/approve-broader" '{"host":"*.example.com","port":443,"sandbox_name":"sb1"}' >/dev/null; expect_code 200 "approve broader"
  api POST "/remote/sessions/$cid/network-grants/deny" '{"chunk_id":"ch1","sandbox_name":"sb1","reason":""}' >/dev/null; expect_code 200 "deny"
  out="$(curl -s "$PLATFORM_URL/debug/grants")"
  jq -e 'index("approve:ch1") != null and index("broader:*.example.com:443") != null and index("deny:ch1") != null' <<<"$out" >/dev/null || fail "grants: $out"
  pass "a blocked host streams network_denial_hint; approve, approve broader and deny reach the platform"

  api DELETE "/remote/sessions/$cid" >/dev/null; expect_code 200 "delete model chat"
  ! grep -q 'fake-access\|fake-refresh' "$(LOG)" || fail "engine log contains a token"
  pass "engine log holds no tokens"
}

# tapi TEAM METHOD PATH -> like api, with X-Astonish-Team: TEAM
tapi() {
  local team="$1" method="$2" path="$3"
  curl -s --max-time 60 -X "$method" -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -H "X-Astonish-Team: $team" "$BASE$path" >"$TMP/status" || echo 000 >"$TMP/status"
  cat "$TMP/body"
}

mode_chat_teams() {
  echo "==> chat-teams"
  ensure_connected
  local out last
  out="$(api GET /remote/teams)"; expect_code 200 "teams"
  jq -e '(.teams | map(.slug) | index("research")) != null and .current == "default"' <<<"$out" >/dev/null || fail "teams: $out"
  pass "GET /remote/teams lists the user's teams (default, research) and the current one"

  out="$(tapi research GET /remote/sessions)"; expect_code 200 "research chats"
  jq -e 'any(.[]; .id == "t1") and all(.[]; .id != "s1")' <<<"$out" >/dev/null || fail "research chats: $out"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.team <<<"$last")" == research ]] || fail "upstream team: $last"
  out="$(tapi research GET /remote/teams)"
  [[ "$(jq -r .current <<<"$out")" == research ]] || fail "current with the header: $out"
  pass "with X-Astonish-Team: research the gateway lists that team's chats (t1), and the platform saw the header"

  out="$(api GET /remote/sessions)"; expect_code 200 "default chats"
  jq -e 'any(.[]; .id == "s1") and all(.[]; .id != "t1")' <<<"$out" >/dev/null || fail "default chats: $out"
  pass "without the header the token's team applies (s1, not t1)"

  out="$(tapi nope GET /remote/sessions)"; expect_code 403 "non-member team"
  grep -q 'not a member of this team' <<<"$out" || fail "non-member answer: $out"
  out="$(api GET /platform)"
  [[ "$(jq -r .state <<<"$out")" == connected ]] || fail "state after a 403: $out"
  pass "a team the user is not in answers 403 'not a member of this team'; the sign-in stays connected"

  ! grep -q 'fake-access\|fake-refresh' "$(LOG)" || fail "engine log contains a token"
  pass "engine log holds no tokens"
}

mode_apps() {
  echo "==> apps"
  ensure_connected
  local out last before noapps_url
  out="$(api GET /platform)"; expect_code 200 "platform"
  jq -e '(.scopes | index("apps")) != null and (.offeredScopes | index("apps")) != null' <<<"$out" >/dev/null ||
    { sign_in "$PLATFORM_URL"; [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "sign-in: $(cat "$TMP/flow")"; out="$(api GET /platform)"; }
  jq -e '(.scopes | index("chat") and index("chat:tools") and index("apps")) and (.offeredScopes == ["chat","chat:tools","apps","bots","code"])' <<<"$out" >/dev/null || fail "apps scopes: $out"
  no_token "$TMP/body" "GET /platform"
  pass "the sign-in holds chat, chat:tools and apps, and offeredScopes lists apps"

  api PUT /remote-apps/demo '{"description":"Demo","code":"export default function App(){return null}","version":1}' >/dev/null; expect_code 200 "save app"
  out="$(api GET /remote-apps/)"; expect_code 200 "list apps"
  jq -e 'any(.apps[]; .slug == "demo" and .scope == "personal")' <<<"$out" >/dev/null || fail "app list: $out"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == /api/apps ]] || fail "upstream list path: $last"
  jq -e '.last.headers.Authorization[0] | startswith("Bearer fake-access-")' <<<"$last" >/dev/null || fail "upstream bearer: $last"
  out="$(api GET /remote-apps/demo)"; expect_code 200 "get app"
  [[ "$(jq -r .app.code <<<"$out")" == "export default function App(){return null}" ]] || fail "app code: $out"
  pass "an app is saved, listed (personal) and read back through /remote-apps (the list is /api/apps)"

  out="$(api POST /remote-apps/data '{"sourceId":"static:x","args":{"a":1},"appName":"demo","requestId":"r1"}')"; expect_code 200 "app data"
  jq -e '.data.sourceId == "static:x" and .data.echo.a == 1' <<<"$out" >/dev/null || fail "app data: $out"
  api POST /remote-apps/state/exec '{"appName":"demo","sql":"INSERT INTO kv VALUES (?,?)","params":["best","42"],"requestId":"r2"}' >/dev/null; expect_code 200 "state exec"
  out="$(api POST /remote-apps/state/query '{"appName":"demo","sql":"SELECT k, v FROM kv","params":[],"requestId":"r3"}')"; expect_code 200 "state query"
  jq -e '.data == [{"k":"best","v":"42"}]' <<<"$out" >/dev/null || fail "state query: $out"
  pass "data, state exec and state query work through the gateway"

  out="$(api PATCH /remote-apps/demo/model '{"provider":"fake","model":"fake-2"}')"; expect_code 200 "pin app model"
  [[ "$(jq -r .pinnedModel <<<"$out")" == fake-2 ]] || fail "pin: $out"
  out="$(api GET /remote-apps/demo)"
  [[ "$(jq -r .pinnedModel <<<"$out")" == fake-2 ]] || fail "pin after reload: $out"
  pass "the app's model pin is saved (fake-2)"

  api POST /remote-apps/publish '{"slug":"demo"}' >/dev/null; expect_code 200 "publish"
  out="$(api GET /remote-apps/)"
  jq -e 'any(.apps[]; .slug == "demo" and .scope == "team")' <<<"$out" >/dev/null || fail "list after publish: $out"
  api DELETE '/remote-apps/demo?scope=personal' >/dev/null; expect_code 200 "delete personal copy"
  api POST /remote-apps/fork '{"slug":"demo","source":"team"}' >/dev/null; expect_code 200 "fork"
  out="$(api GET /remote-apps/)"
  jq -e 'any(.apps[]; .slug == "demo" and .scope == "personal") and any(.apps[]; .slug == "demo" and .scope == "team")' <<<"$out" >/dev/null || fail "list after fork: $out"
  pass "publish copies the app to the team; fork copies it back to personal"

  before="$(curl -s "$PLATFORM_URL/debug/last-request")"
  api GET /remote-apps/org >/dev/null; expect_code 400 "org list"
  [[ "$(jq -r .code "$TMP/body")" == bad_path ]] || fail "org: $(cat "$TMP/body")"
  api GET /remote-apps/org/demo >/dev/null; expect_code 400 "org app"
  api POST /remote-apps/promote '{"slug":"demo"}' >/dev/null; expect_code 400 "promote"
  [[ "$(jq -r .code "$TMP/body")" == bad_path ]] || fail "promote: $(cat "$TMP/body")"
  [[ "$(curl -s "$PLATFORM_URL/debug/last-request")" == "$before" ]] || fail "an org route reached the platform"
  pass "org and promote are refused locally (bad_path) without reaching the platform"

  api DELETE /remote-apps/demo >/dev/null; expect_code 200 "delete app"
  api DELETE '/remote-apps/demo?scope=team' >/dev/null; expect_code 200 "delete team app"
  out="$(api GET /remote-apps/)"
  jq -e 'all(.apps[]; .slug != "demo")' <<<"$out" >/dev/null || fail "list after delete: $out"
  pass "delete removes the app"
  grep -q 'remote GET /api/apps -> 200' "$(LOG)" || fail "apps gateway calls not logged"
  ! grep -q 'fake-access\|fake-refresh' "$(LOG)" || fail "engine log contains a token"
  pass "engine log records apps calls without tokens"

  # A platform that does not offer apps to the desktop client.
  export FAKE_PLATFORM_NO_APPS=1
  start_fake noapps -email dev@astonish.local
  unset FAKE_PLATFORM_NO_APPS
  NOAPPS_PID=$LAST_PID
  noapps_url="http://127.0.0.1:$(jq -r .port "$TMP/noapps.out")"
  pass "fake platform without apps on $noapps_url"
  sign_in "$noapps_url"
  [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "no-apps sign-in: $(cat "$TMP/flow")"
  out="$(api GET /platform)"; expect_code 200 "platform (no apps)"
  [[ "$(jq -r .url <<<"$out")" == "$noapps_url" ]] || fail "connected to: $out"
  jq -e '((.scopes | index("chat")) != null) and ((.scopes | index("apps")) == null) and ((.offeredScopes | index("apps")) == null) and ((.offeredScopes | index("chat")) != null)' <<<"$out" >/dev/null || fail "no-apps scopes: $out"
  pass "the sign-in to it lacks apps, and offeredScopes lack apps"
  out="$(api GET /remote-apps/)"; expect_code 403 "apps without the scope"
  [[ "$(jq -r .code <<<"$out")" == missing_scope && "$(jq -r .scope <<<"$out")" == apps ]] || fail "missing scope: $out"
  api POST /remote-apps/data '{"sourceId":"static:x","appName":"demo"}' >/dev/null; expect_code 403 "data without the scope"
  last="$(curl -s "$noapps_url/debug/last-request")"
  ! jq -e '.last.path // "" | startswith("/api/apps")' <<<"$last" >/dev/null || fail "an apps call reached the platform: $last"
  api GET /remote/sessions >/dev/null; expect_code 200 "chat on the no-apps platform"
  out="$(api GET /platform)"
  [[ "$(jq -r .state <<<"$out")" == connected ]] || fail "state after missing_scope: $out"
  pass "the gateway answers 403 missing_scope locally (no /api/apps request); chat still works"

  # Back to the main platform for the other modes.
  sign_in "$PLATFORM_URL"
  [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "sign-in back: $(cat "$TMP/flow")"
  kill "$NOAPPS_PID" 2>/dev/null || true; wait "$NOAPPS_PID" 2>/dev/null || true; NOAPPS_PID=""
  out="$(api GET /remote-apps/)"; expect_code 200 "apps after signing in back"
  pass "signing in to the main platform again restores Apps"
}

mode_bots() {
  echo "==> bots"
  ensure_connected
  local out last before bid sid vpath status nobots_url engine_origin hdrs zeros
  out="$(api GET /platform)"; expect_code 200 "platform"
  jq -e '(.scopes | index("bots")) != null and (.offeredScopes | index("bots")) != null' <<<"$out" >/dev/null ||
    { sign_in "$PLATFORM_URL"; [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "sign-in: $(cat "$TMP/flow")"; out="$(api GET /platform)"; }
  jq -e '(.scopes | index("chat") and index("bots")) and (.offeredScopes | index("bots")) != null' <<<"$out" >/dev/null || fail "bots scopes: $out"
  no_token "$TMP/body" "GET /platform"
  pass "the sign-in holds bots, and offeredScopes lists bots"

  out="$(api POST /remote-bots/ '{"name":"smoke-bot","message":"watch the news"}')"; expect_code 201 "create bot"
  bid="$(jq -r .bot.id <<<"$out")"; sid="$(jq -r .session <<<"$out")"
  [[ -n "$bid" && "$bid" != null && -n "$sid" && "$sid" != null ]] || fail "create answer: $out"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == /api/studio/bots && "$(jq -r .last.method <<<"$last")" == POST ]] || fail "upstream create: $last"
  jq -e '.last.headers.Authorization[0] | startswith("Bearer fake-access-")' <<<"$last" >/dev/null || fail "upstream bearer: $last"
  out="$(api GET /remote-bots/)"; expect_code 200 "list bots"
  jq -e --arg id "$bid" 'any(.[]; .id == $id and .name == "smoke-bot")' <<<"$out" >/dev/null || fail "bot list: $out"
  out="$(api GET "/remote-bots/$bid")"; expect_code 200 "get bot"
  [[ "$(jq -r .sessionId <<<"$out")" == "$sid" ]] || fail "get bot: $out"
  out="$(api POST "/remote-bots/$bid/pause")"; expect_code 200 "pause"
  [[ "$(jq -r .status <<<"$out")" == paused ]] || fail "pause: $out"
  out="$(api POST "/remote-bots/$bid/resume")"; expect_code 200 "resume"
  [[ "$(jq -r .status <<<"$out")" == active ]] || fail "resume: $out"
  pass "a Bot is created, listed, read, paused and resumed through /remote-bots (the list is /api/studio/bots)"

  curl -s --max-time 30 -X POST -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -H 'Content-Type: text/plain' --data-binary 'hello bot' "$BASE/remote-bots/$bid/files/upload?name=a.txt" >"$TMP/status" || echo 000 >"$TMP/status"
  expect_code 200 "upload"
  [[ "$(jq -r .relPath "$TMP/body")" == uploads/a.txt ]] || fail "upload: $(cat "$TMP/body")"
  out="$(api GET "/remote-bots/$bid/files?path=uploads")"; expect_code 200 "files"
  jq -e '.path == "uploads" and any(.entries[]; .name == "a.txt" and .path == "uploads/a.txt" and .dir == false and .size == 9)' <<<"$out" >/dev/null || fail "files: $out"
  out="$(api GET "/remote-bots/$bid/files/content?path=uploads%2Fa.txt")"; expect_code 200 "file content"
  [[ "$out" == "hello bot" ]] || fail "file content: $out"
  pass "a file is uploaded, listed and read back"

  out="$(api GET "/remote-bots/$bid/routines")"; expect_code 200 "routines"
  [[ "$(jq -c . <<<"$out")" == "[]" ]] || fail "routines: $out"
  api DELETE "/remote-bots/$bid/routines/r1" >/dev/null; expect_code 200 "delete routine"
  out="$(api GET "/remote-bots/$bid/team")"; expect_code 200 "team"
  jq -e '.run == null and .proposals == []' <<<"$out" >/dev/null || fail "team: $out"
  pass "routines are listed and deleted; the team view loads"

  out="$(api GET "/remote-bots/$bid/browser")"; expect_code 200 "browser"
  [[ "$(jq -r .proxy_url <<<"$out")" == "/api/browser/vnc/$sid/" ]] || fail "browser: $out"
  pass "the Bot's browser status gives its proxy_url"

  out="$(api POST /vnc-tickets "$(jq -cn --arg s "$sid" '{sessionId:$s}')")"; expect_code 200 "vnc ticket"
  vpath="$(jq -r .path <<<"$out")"
  [[ "$vpath" =~ ^/local/v1/vnc/[0-9a-f]{64}/$ ]] || fail "ticket path: $out"
  engine_origin="${BASE%/local/v1}"
  hdrs="$TMP/vnc.headers"
  status="$(curl -s --max-time 30 -D "$hdrs" -o "$TMP/body" -w '%{http_code}' -H 'Cookie: c=1' "$engine_origin$vpath" || echo 000)"
  [[ "$status" == 200 ]] || fail "vnc page without the engine token: $status $(cat "$TMP/body")"
  grep -q 'fake vnc' "$TMP/body" || fail "vnc page body: $(cat "$TMP/body")"
  ! grep -qi '^x-frame-options:' "$hdrs" || fail "X-Frame-Options relayed: $(cat "$hdrs")"
  ! grep -qi '^set-cookie:' "$hdrs" || fail "Set-Cookie relayed: $(cat "$hdrs")"
  grep -qi '^content-security-policy: frame-ancestors .*tauri://localhost' "$hdrs" || fail "engine frame-ancestors missing: $(cat "$hdrs")"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == "/api/browser/vnc/$sid/" ]] || fail "upstream vnc path: $last"
  jq -e '(.last.headers.Authorization[0] | startswith("Bearer fake-access-")) and (.last.headers.Cookie == null)' <<<"$last" >/dev/null || fail "upstream vnc headers: $last"
  pass "a VNC ticket loads the Bot's viewer page without the engine token (no X-Frame-Options or Set-Cookie; the engine's frame-ancestors)"

  "$TMP/wsprobe" -url "ws://${engine_origin#http://}${vpath}websockify" -origin "$engine_origin" -send 'ping-bot' -expect 'ping-bot' -timeout 10s >"$TMP/ws.out" 2>&1 || fail "websocket echo through the ticket: $(cat "$TMP/ws.out")"
  pass "a WebSocket echo works through the ticket (Origin = the engine's own origin)"
  zeros="$(printf '%064d' 0)"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "$engine_origin/local/v1/vnc/$zeros/" || echo 000)"
  [[ "$status" == 404 ]] || fail "unknown ticket: $status"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' -H 'Origin: https://evil.example' "$engine_origin$vpath" || echo 000)"
  [[ "$status" == 403 ]] || fail "foreign origin on the ticket: $status"
  pass "an unknown ticket answers 404; a foreign Origin 403"

  before="$(curl -s "$PLATFORM_URL/debug/last-request")"
  api GET /remote/bots >/dev/null; expect_code 400 "studio bots"
  [[ "$(jq -r .code "$TMP/body")" == bad_path ]] || fail "/remote/bots: $(cat "$TMP/body")"
  api GET "/remote/bots/$bid" >/dev/null; expect_code 400 "studio bot"
  [[ "$(curl -s "$PLATFORM_URL/debug/last-request")" == "$before" ]] || fail "a /remote/bots call reached the platform"
  pass "/remote/bots is refused locally (bad_path): Bot calls go through /remote-bots only"

  api DELETE "/remote-bots/$bid" >/dev/null; expect_code 200 "delete bot"
  out="$(api GET /remote-bots/)"
  jq -e --arg id "$bid" 'all(.[]; .id != $id)' <<<"$out" >/dev/null || fail "list after delete: $out"
  pass "delete removes the Bot"
  grep -q 'remote GET /api/studio/bots -> 200' "$(LOG)" || fail "bots gateway calls not logged"
  ! grep -q 'fake-access\|fake-refresh' "$(LOG)" || fail "engine log contains a token"
  ! grep -q "${vpath#/local/v1/vnc/}" "$(LOG)" || fail "engine log contains a full VNC ticket"
  ! grep -q '__astonish_preview?t=\|astonish_preview=' "$(LOG)" || fail "engine log contains a preview token or cookie"
  pass "engine log records bots calls without tokens or full tickets"

  # A platform that does not offer bots to the desktop client.
  export FAKE_PLATFORM_NO_BOTS=1
  start_fake nobots -email dev@astonish.local
  unset FAKE_PLATFORM_NO_BOTS
  NOBOTS_PID=$LAST_PID
  nobots_url="http://127.0.0.1:$(jq -r .port "$TMP/nobots.out")"
  pass "fake platform without bots on $nobots_url"
  sign_in "$nobots_url"
  [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "no-bots sign-in: $(cat "$TMP/flow")"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "$engine_origin$vpath" || echo 000)"
  [[ "$status" == 404 ]] || fail "ticket after a new sign-in: $status"
  pass "the new sign-in dropped the previous VNC ticket"
  out="$(api GET /platform)"; expect_code 200 "platform (no bots)"
  [[ "$(jq -r .url <<<"$out")" == "$nobots_url" ]] || fail "connected to: $out"
  jq -e '((.scopes | index("chat")) != null) and ((.scopes | index("bots")) == null) and ((.offeredScopes | index("bots")) == null)' <<<"$out" >/dev/null || fail "no-bots scopes: $out"
  pass "the sign-in to it lacks bots, and offeredScopes lack bots"
  out="$(api GET /remote-bots/)"; expect_code 403 "bots without the scope"
  [[ "$(jq -r .code <<<"$out")" == missing_scope && "$(jq -r .scope <<<"$out")" == bots ]] || fail "missing scope: $out"
  api POST /vnc-tickets '{"sessionId":"s1"}' >/dev/null; expect_code 403 "vnc ticket without the scope"
  [[ "$(jq -r .code "$TMP/body")" == missing_scope ]] || fail "vnc ticket refusal: $(cat "$TMP/body")"
  last="$(curl -s "$nobots_url/debug/last-request")"
  ! jq -e '.last.path // "" | (startswith("/api/studio/bots") or startswith("/api/browser/vnc"))' <<<"$last" >/dev/null || fail "a bots call reached the platform: $last"
  api GET /remote/sessions >/dev/null; expect_code 200 "chat on the no-bots platform"
  pass "the gateway answers 403 missing_scope locally (no /api/studio/bots request) and refuses a ticket; chat still works"

  # Back to the main platform for the other modes.
  sign_in "$PLATFORM_URL"
  [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "sign-in back: $(cat "$TMP/flow")"
  kill "$NOBOTS_PID" 2>/dev/null || true; wait "$NOBOTS_PID" 2>/dev/null || true; NOBOTS_PID=""
  api GET /remote-bots/ >/dev/null; expect_code 200 "bots after signing in back"
  pass "signing in to the main platform again restores Bots"
}

mode_code() {
  echo "==> code"
  ensure_connected
  local out last before sid psid hdrs status nocode_url tpath vpath engine_origin purl pport pentry porigin pkey SO fs
  out="$(api GET /platform)"; expect_code 200 "platform"
  jq -e '(.scopes | index("code")) != null and (.offeredScopes | index("code")) != null' <<<"$out" >/dev/null ||
    { sign_in "$PLATFORM_URL"; [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "sign-in: $(cat "$TMP/flow")"; out="$(api GET /platform)"; }
  jq -e '(.scopes | index("chat") and index("code")) and (.offeredScopes | index("code")) != null' <<<"$out" >/dev/null || fail "code scopes: $out"
  no_token "$TMP/body" "GET /platform"
  pass "the sign-in holds code, and offeredScopes lists code"

  out="$(api GET /remote-code/sessions)"; expect_code 200 "list code sessions"
  jq -e 'type == "array"' <<<"$out" >/dev/null || fail "session list: $out"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == /api/code/sessions && "$(jq -r .last.method <<<"$last")" == GET ]] || fail "upstream list: $last"
  jq -e '(.last.headers.Authorization[0] | startswith("Bearer fake-access-")) and (.last.headers.Cookie == null)' <<<"$last" >/dev/null || fail "upstream headers: $last"
  out="$(api GET /remote-code/projects)"; expect_code 200 "list projects"
  jq -e 'any(.[]; .id == "p1" and .name == "astonish" and .status == "ready" and .currentEnv == 1 and (.cloneUrl | type) == "string")' <<<"$out" >/dev/null || fail "projects: $out"
  out="$(api POST /remote-code/sessions '{"title":"smoke-code"}')"; expect_code 201 "create code session"
  sid="$(jq -r .id <<<"$out")"
  [[ -n "$sid" && "$sid" != null && "$(jq -r .status <<<"$out")" == running ]] || fail "create answer: $out"
  out="$(api GET "/remote-code/sessions/$sid")"; expect_code 200 "get code session"
  [[ "$(jq -r .title <<<"$out")" == smoke-code ]] || fail "get session: $out"
  out="$(api POST /remote-code/projects/p1/sessions '{}')"; expect_code 201 "create project session"
  psid="$(jq -r .id <<<"$out")"
  [[ "$(jq -r .projectId <<<"$out")" == p1 ]] || fail "project session: $out"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == /api/code/projects/p1/sessions ]] || fail "upstream project session: $last"
  out="$(api GET /remote-code/sessions)"; expect_code 200 "list after create"
  jq -e --arg a "$sid" --arg b "$psid" 'any(.[]; .id == $a) and any(.[]; .id == $b and .projectId == "p1")' <<<"$out" >/dev/null || fail "list after create: $out"
  pass "Code Cloud sessions and projects are listed, created and read through /remote-code (to /api/code)"

  # P6c: a project session on an existing branch; an unknown branch is refused.
  out="$(api POST /remote-code/projects/p1/sessions '{"title":"p6c","branch":"feature/x"}')"; expect_code 201 "create branch session"
  bsid="$(jq -r .id <<<"$out")"
  [[ "$(jq -r .projectId <<<"$out")" == p1 ]] || fail "branch session: $out"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == /api/code/projects/p1/sessions ]] || fail "upstream branch session: $last"
  out="$(api GET "/remote-code/sessions/$bsid/git")"; expect_code 200 "branch session git status"
  jq -e '.linked == true and .branch == "feature/x"' <<<"$out" >/dev/null || fail "branch session git status: $out"
  api POST /remote-code/projects/p1/sessions '{"branch":"nope"}' >/dev/null; expect_code 404 "unknown branch"
  grep -q 'Branch not found on GitHub' "$TMP/body" || fail "unknown branch body: $(cat "$TMP/body")"
  api DELETE "/remote-code/sessions/$bsid" >/dev/null; expect_code 204 "delete branch session"
  pass "a project session starts on an existing branch (git status reads it); an unknown branch answers 404"

  # P6c: Continue in Cloud's engine push: the session folder's uncommitted
  # work is committed and HEAD lands on astonish/<name> at origin (here a
  # local bare repository), with the user's own git.
  local hrepo="$TMP/handoff-repo" hbare="$TMP/handoff-origin.git" hbranch="astonish/smoke-$RANDOM$RANDOM"
  git init -q --bare "$hbare"
  git init -q -b main "$hrepo"
  git -C "$hrepo" config user.name smoke
  git -C "$hrepo" config user.email smoke@astonish.local
  echo one >"$hrepo/README.md"
  git -C "$hrepo" add README.md
  git -C "$hrepo" commit -q -m init
  git -C "$hrepo" remote add origin "$hbare"
  echo dirty >>"$hrepo/README.md"
  hrepo="$(cd "$hrepo" && pwd -P)"
  out="$(api POST /repositories "$(jq -cn --arg p "$hrepo" '{path:$p}')")"; expect_code 201 "add handoff repository"
  local hrid; hrid="$(jq -r .id <<<"$out")"
  out="$(api POST "/repositories/$hrid/sessions")"; expect_code 201 "create handoff session"
  local hsid; hsid="$(jq -r .session.id <<<"$out")"
  out="$(api POST "/repositories/$hrid/sessions/$hsid/handoff/push" "$(jq -cn --arg b "$hbranch" '{branch:$b}')")"; expect_code 200 "handoff push"
  jq -e --arg b "$hbranch" '.branch == $b and .committed == true and (.head | length) >= 7' <<<"$out" >/dev/null || fail "handoff push answer: $out"
  local rhead; rhead="$(git --git-dir="$hbare" rev-parse "refs/heads/$hbranch")" || fail "bare remote lacks $hbranch"
  [[ "$rhead" == "$(git -C "$hrepo" rev-parse HEAD)" ]] || fail "pushed head $rhead != local HEAD"
  [[ -z "$(git -C "$hrepo" status --porcelain)" ]] || fail "handoff left uncommitted changes"
  [[ "$(git -C "$hrepo" rev-parse --abbrev-ref HEAD)" == main ]] || fail "handoff changed the local branch"
  api POST "/repositories/$hrid/sessions/$hsid/handoff/push" '{"branch":"main"}' >/dev/null; expect_code 400 "handoff invalid branch"
  api POST "/repositories/$hrid/sessions/$hsid/handoff/push" '{"branch":"astonish/../x"}' >/dev/null; expect_code 400 "handoff dotted branch"
  api DELETE "/repositories/$hrid/sessions/$hsid" >/dev/null
  api DELETE "/repositories/$hrid" >/dev/null
  rm -rf "$hrepo" "$hbare"
  pass "handoff push commits the dirty folder and pushes HEAD to $hbranch on origin (local bare remote; local branch unchanged); an invalid branch answers 400"

  out="$(api GET "/remote-code/sessions/$sid/files?path=")"; expect_code 200 "files"
  jq -e '.path == "" and any(.entries[]; .name == "README.md" and .path == "README.md" and .dir == false)' <<<"$out" >/dev/null || fail "files: $out"
  out="$(api GET "/remote-code/sessions/$sid/files/content?path=README.md")"; expect_code 200 "file content"
  [[ "$out" == hello ]] || fail "file content: $out"
  out="$(api GET "/remote-code/sessions/$sid/git")"; expect_code 200 "git status"
  jq -e '.linked == false and (.message | type) == "string"' <<<"$out" >/dev/null || fail "git status: $out"
  out="$(api GET "/remote-code/sessions/$sid/git/changes")"; expect_code 200 "git changes"
  jq -e '.changes == []' <<<"$out" >/dev/null || fail "git changes: $out"
  pass "files are listed and read; git status and changes load"

  # P6b: the terminal through a ticketed engine tunnel.
  engine_origin="${BASE%/local/v1}"
  out="$(api POST /code-terminal-tickets "$(jq -cn --arg s "$sid" '{sessionId:$s}')")"; expect_code 200 "terminal ticket"
  tpath="$(jq -r .path <<<"$out")"
  [[ "$tpath" =~ ^/local/v1/code-terminal/[0-9a-f]{64}$ ]] || fail "terminal ticket path: $out"
  "$TMP/wsprobe" -url "ws://${engine_origin#http://}${tpath}" -origin tauri://localhost -send 'echo code-term' -expect 'echo code-term' -timeout 10s >"$TMP/ws.out" 2>&1 || fail "terminal echo through the ticket: $(cat "$TMP/ws.out")"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == "/api/code/sessions/$sid/terminal" ]] || fail "upstream terminal path: $last"
  jq -e '(.last.headers.Authorization[0] | startswith("Bearer fake-access-")) and (.last.headers.Origin == null) and (.last.headers.Cookie == null)' <<<"$last" >/dev/null || fail "upstream terminal headers: $last"
  pass "a Code Cloud terminal echoes through a ticketed engine tunnel (app Origin in, no Origin or Cookie upstream, the bearer added)"
  # Terminal tickets are single-use: the used one answers 404; the refusal
  # checks below use fresh tickets.
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "$engine_origin$tpath" || echo 000)"
  [[ "$status" == 404 ]] || fail "used terminal ticket: $status"
  out="$(api POST /code-terminal-tickets "$(jq -cn --arg s "$sid" '{sessionId:$s}')")"; expect_code 200 "second terminal ticket"
  tpath="$(jq -r .path <<<"$out")"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "$engine_origin$tpath" || echo 000)"
  [[ "$status" == 405 ]] || fail "terminal without an upgrade: $status"
  "$TMP/wsprobe" -url "ws://${engine_origin#http://}${tpath}" -origin https://evil.example -send x -expect x -timeout 5s >"$TMP/ws.out" 2>&1 && fail "terminal accepted a foreign Origin"
  grep -q 'status 403' "$TMP/ws.out" || fail "terminal foreign Origin: $(cat "$TMP/ws.out")"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "$engine_origin/local/v1/code-terminal/$(printf '%064d' 0)" || echo 000)"
  [[ "$status" == 404 ]] || fail "unknown terminal ticket: $status"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"sessionId":"x"}' "$BASE/code-terminal-tickets" || echo 000)"
  [[ "$status" == 401 ]] || fail "terminal ticket without the engine token: $status"
  pass "the terminal tunnel refuses a used ticket (404), a plain request (405), a foreign Origin (403) and an unknown ticket (404); tickets need the engine token"

  # P6b: the session's computer through a code-scoped VNC ticket.
  out="$(api GET "/remote-code/sessions/$sid/browser")"; expect_code 200 "code browser status"
  [[ "$(jq -r .proxy_url <<<"$out")" == "/api/browser/vnc/$sid/" ]] || fail "code browser: $out"
  api POST /vnc-tickets "$(jq -cn --arg s "$sid" '{sessionId:$s, scope:"bogus"}')" >/dev/null; expect_code 400 "vnc ticket with a bad scope"
  out="$(api POST /vnc-tickets "$(jq -cn --arg s "$sid" '{sessionId:$s, scope:"code"}')")"; expect_code 200 "code vnc ticket"
  vpath="$(jq -r .path <<<"$out")"
  [[ "$vpath" =~ ^/local/v1/vnc/[0-9a-f]{64}/$ ]] || fail "code vnc ticket path: $out"
  status="$(curl -s --max-time 30 -o "$TMP/body" -w '%{http_code}' "$engine_origin$vpath" || echo 000)"
  [[ "$status" == 200 ]] && grep -q 'fake vnc' "$TMP/body" || fail "code vnc page: $status $(cat "$TMP/body")"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == "/api/browser/vnc/$sid/" ]] || fail "upstream code vnc path: $last"
  pass "a code-scoped VNC ticket loads the Code Cloud session's viewer page (an invalid scope answers 400)"

  # P6b: the session's app port served at the root of a loopback preview
  # listener (the engine reads the ports, exchanges the token and keeps the
  # preview cookie). The answer's url is the engine-answered entry route;
  # afterwards only same-origin (or user-initiated) requests pass the gate.
  out="$(api POST /code-previews "$(jq -cn --arg s "$sid" '{sessionId:$s, port:5173}')")"; expect_code 200 "open preview"
  pentry="$(jq -r .url <<<"$out")"; porigin="$(jq -r .origin <<<"$out")"; pport="$(jq -r .port <<<"$out")"
  [[ "$porigin" == "http://127.0.0.1:$pport" && "$pentry" =~ ^http://127\.0\.0\.1:[0-9]+/__astonish/enter\?k=[0-9a-f]{64}$ && "$pentry" == "$porigin/"* ]] || fail "preview answer: $out"
  pkey="${pentry##*k=}"
  purl="$porigin/"
  SO=(-H 'Sec-Fetch-Site: same-origin')
  hdrs="$TMP/preview.headers"
  status="$(curl -s --max-time 30 -D "$hdrs" -o "$TMP/body" -w '%{http_code}' -H 'Sec-Fetch-Site: cross-site' "$pentry" || echo 000)"
  [[ "$status" == 200 ]] && grep -q "location.replace('/')" "$TMP/body" || fail "preview entry: $status $(cat "$TMP/body")"
  ! grep -q "$pkey" "$TMP/body" || fail "preview entry echoes its key"
  grep -qi '^cache-control: *no-store' "$hdrs" && grep -qi '^referrer-policy: *no-referrer' "$hdrs" || fail "preview entry headers: $(cat "$hdrs")"
  grep -i '^content-security-policy:' "$hdrs" | grep -q "default-src 'none'; script-src 'sha256-.*'; frame-ancestors tauri://localhost" || fail "preview entry CSP: $(cat "$hdrs")"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "$porigin/__astonish/enter?k=$(printf '0%.0s' {1..64})" || echo 000)"
  [[ "$status" == 403 ]] || fail "preview entry with a wrong key: $status"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' -X POST "$pentry" || echo 000)"
  [[ "$status" == 405 ]] || fail "preview entry POST: $status"
  pass "the preview entry $porigin/__astonish/enter?k=<64 hex> is answered by the engine (no-store page navigating to /, hash-pinned script, only the app may frame it; a wrong key 403, POST 405)"
  status="$(curl -s --max-time 30 -D "$hdrs" -o "$TMP/body" -w '%{http_code}' "${SO[@]}" "$purl" || echo 000)"
  [[ "$status" == 200 ]] && grep -q '<h1>fake preview</h1>' "$TMP/body" || fail "preview page: $status $(cat "$TMP/body")"
  ! grep -qi '^x-frame-options:' "$hdrs" || fail "X-Frame-Options relayed: $(cat "$hdrs")"
  ! grep -qi '^set-cookie: *astonish_preview' "$hdrs" || fail "preview Set-Cookie relayed: $(cat "$hdrs")"
  grep -qi '^set-cookie: *app_session=1' "$hdrs" || fail "app cookie not relayed: $(cat "$hdrs")"
  ! grep -i '^set-cookie: *app_session' "$hdrs" | grep -qi 'domain=' || fail "app cookie Domain kept: $(cat "$hdrs")"
  grep -i '^content-security-policy:' "$hdrs" | grep -q 'frame-ancestors tauri://localhost' || fail "preview frame-ancestors: $(cat "$hdrs")"
  status="$(curl -s --max-time 30 -D "$hdrs" -o "$TMP/body" -w '%{http_code}' "${SO[@]}" "${purl}asset.js" || echo 000)"
  [[ "$status" == 200 ]] && grep -q 'fake preview asset' "$TMP/body" || fail "preview asset: $status $(cat "$TMP/body")"
  ! grep -qi '^content-security-policy:' "$hdrs" || fail "engine CSP on a non-HTML asset: $(cat "$hdrs")"
  status="$(curl -s --max-time 30 -o "$TMP/body" -w '%{http_code}' -H 'Sec-Fetch-Site: none' "$purl" || echo 000)"
  [[ "$status" == 200 ]] || fail "preview user navigation (Sec-Fetch-Site: none): $status"
  pass "a Code Cloud preview is served at the root of $purl (page and absolute asset; no preview cookie or X-Frame-Options reaches the client; only the app may frame the page, no CSP on the asset)"
  status="$(curl -s --max-time 10 -o "$TMP/body" -w '%{http_code}' "${SO[@]}" "${purl}whoami" || echo 000)"
  [[ "$status" == 200 && "$(cat "$TMP/body")" == app_session=1 ]] || fail "preview cookie jar replay: $status $(cat "$TMP/body")"
  pass "the listener's cookie jar replays the app's cookie upstream when the client sends none"
  for fs in cross-site same-site; do
    status="$(curl -s --max-time 10 -o "$TMP/body" -w '%{http_code}' -H "Sec-Fetch-Site: $fs" "$purl" || echo 000)"
    [[ "$status" == 403 ]] && grep -q 'Open this preview from Astonish' "$TMP/body" || fail "preview $fs request: $status $(cat "$TMP/body")"
  done
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' -X POST -H 'Sec-Fetch-Site: cross-site' -H 'Origin: https://evil.example' "${purl}api" || echo 000)"
  [[ "$status" == 403 ]] || fail "preview cross-site POST: $status"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "$purl" || echo 000)"
  [[ "$status" == 403 ]] || fail "preview request without Sec-Fetch-Site: $status"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "${SO[@]}" -H 'Origin: https://evil.example' "$purl" || echo 000)"
  [[ "$status" == 403 ]] || fail "preview same-origin request with a foreign Origin: $status"
  pass "the preview refuses cross-site and same-site requests, a cross-site POST, a request without Sec-Fetch-Site and a foreign Origin (403)"
  "$TMP/wsprobe" -url "ws://127.0.0.1:$pport/hmr" -origin "$porigin" -send 'hmr-ping' -expect 'hmr-ping' -timeout 10s >"$TMP/ws.out" 2>&1 || fail "preview WebSocket: $(cat "$TMP/ws.out")"
  "$TMP/wsprobe" -url "ws://127.0.0.1:$pport/hmr" -origin https://evil.example -send x -expect x -timeout 5s >"$TMP/ws.out" 2>&1 && fail "preview WebSocket accepted a foreign Origin"
  grep -q 'status 403' "$TMP/ws.out" || fail "preview WebSocket with a foreign Origin: $(cat "$TMP/ws.out")"
  "$TMP/wsprobe" -url "ws://127.0.0.1:$pport/hmr" -origin '' -send x -expect x -timeout 5s >"$TMP/ws.out" 2>&1 && fail "preview WebSocket accepted a missing Origin"
  grep -q 'status 403' "$TMP/ws.out" || fail "preview WebSocket without an Origin: $(cat "$TMP/ws.out")"
  pass "the preview's WebSocket (/hmr) echoes through the listener with its own Origin (rewritten to the preview host); a foreign or missing Origin is refused (403)"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "${SO[@]}" -H 'Host: evil.example' "$purl" || echo 000)"
  [[ "$status" == 403 ]] || fail "preview foreign Host: $status"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d "{\"sessionId\":\"$sid\",\"port\":5173}" "$BASE/code-previews" || echo 000)"
  [[ "$status" == 401 ]] || fail "preview without the engine token: $status"
  api POST /code-previews "$(jq -cn --arg s "$sid" '{sessionId:$s, port:3000}')" >/dev/null; expect_code 404 "preview of a port that is not running"
  out="$(api POST /code-previews "$(jq -cn --arg s "$sid" '{sessionId:$s, port:5173}')")"; expect_code 200 "reuse preview"
  [[ "$(jq -r .url <<<"$out")" == "$pentry" ]] || fail "preview not reused: $out"
  ! grep -q "$pkey" "$(LOG)" || fail "engine log contains the preview entry key"
  pass "the preview refuses a foreign Host (403), needs the engine token, answers 404 for a port that is not running and reuses its listener (same entry key, never logged)"

  # P6b: open-url opens only the signed-in platform or loopback URLs. The
  # accepting case would start a real browser, so only refusals run here
  # (acceptance is covered by openurl_test.go with a fake opener).
  for u in https://evil.example/ "javascript:alert(1)" file:///etc/passwd "http://user@127.0.0.1/"; do
    api POST /open-url "$(jq -cn --arg u "$u" '{url:$u}')" >/dev/null; expect_code 400 "open-url $u"
    [[ "$(jq -r .error "$TMP/body")" == "only the signed-in platform or loopback URLs can be opened" ]] || fail "open-url $u: $(cat "$TMP/body")"
  done
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"url":"http://127.0.0.1/"}' "$BASE/open-url" || echo 000)"
  [[ "$status" == 401 ]] || fail "open-url without the engine token: $status"
  pass "open-url refuses foreign hosts, javascript:, file: and user info (400), and needs the engine token"

  hdrs="$TMP/code.headers"
  status="$(curl -s --max-time 30 -X POST -D "$hdrs" -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -H 'Content-Type: application/json' -d '{}' "$BASE/remote-code/github/oauth/start" || echo 000)"
  [[ "$status" == 403 ]] || fail "oauth start: $status $(cat "$TMP/body")"
  [[ "$(jq -r .error "$TMP/body")" == "this route needs a Studio session" && "$(jq -r '.code // ""' "$TMP/body")" != missing_scope ]] || fail "oauth start body: $(cat "$TMP/body")"
  ! grep -qi '^set-cookie:' "$hdrs" || fail "Set-Cookie relayed: $(cat "$hdrs")"
  ! grep -qi '^www-authenticate:' "$hdrs" || fail "WWW-Authenticate relayed: $(cat "$hdrs")"
  api PUT /remote-code/projects/p1/secrets/X/value '{"value":"s3cret"}' >/dev/null; expect_code 403 "secret value write"
  [[ "$(jq -r .error "$TMP/body")" == "this route needs a Studio session" ]] || fail "secret value body: $(cat "$TMP/body")"
  api PUT /remote-code/projects/p1/secrets '{"requirements":[{"name":"X","type":"api_key","required":true}]}' >/dev/null; expect_code 403 "secret declarations"
  [[ "$(jq -r .error "$TMP/body")" == "this route needs a Studio session" && "$(jq -r '.code // ""' "$TMP/body")" != missing_scope ]] || fail "secret declarations body: $(cat "$TMP/body")"
  last="$(curl -s "$PLATFORM_URL/debug/last-request")"
  [[ "$(jq -r .last.path <<<"$last")" == /api/code/projects/p1/secrets ]] || fail "upstream secret declarations: $last"
  out="$(api GET /platform)"
  [[ "$(jq -r .state <<<"$out")" == connected ]] || fail "platform after credential refusal: $out"
  pass "credential routes (GitHub sign-in, secret values, secret declarations) are refused by the platform and relayed unchanged (403, no Set-Cookie or WWW-Authenticate; still connected)"

  before="$(curl -s "$PLATFORM_URL/debug/last-request")"
  api GET /remote-code/ >/dev/null; expect_code 400 "bare remote-code"
  [[ "$(jq -r .code "$TMP/body")" == bad_path ]] || fail "/remote-code/: $(cat "$TMP/body")"
  api GET "/remote-code/sessions%2F$sid" >/dev/null; expect_code 400 "encoded separator"
  [[ "$(curl -s "$PLATFORM_URL/debug/last-request")" == "$before" ]] || fail "a refused /remote-code call reached the platform"
  pass "the bare /remote-code/ prefix and encoded separators are refused locally (bad_path)"

  # A disconnect closes the preview listener.
  out="$(api POST /code-previews "$(jq -cn --arg s "$sid" '{sessionId:$s, port:5173}')")"; expect_code 200 "preview before disconnect"
  purl="$(jq -r .origin <<<"$out")/"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' -H 'Sec-Fetch-Site: same-origin' "$purl" || echo 000)"
  [[ "$status" == 200 ]] || fail "preview before disconnect: $status"
  api POST /platform/disconnect >/dev/null; expect_code 200 "disconnect"
  status="$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' "$purl" || true)"
  [[ "$status" == 000 ]] || fail "preview listener after disconnect: $status"
  api POST /code-previews "$(jq -cn --arg s "$sid" '{sessionId:$s, port:5173}')" >/dev/null; expect_code 409 "preview while disconnected"
  pass "a disconnect closes the preview listener (the local URL stops answering); previews answer 409 while disconnected"
  sign_in "$PLATFORM_URL"
  [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "sign-in after disconnect: $(cat "$TMP/flow")"
  out="$(api POST /code-previews "$(jq -cn --arg s "$sid" '{sessionId:$s, port:5173}')")"; expect_code 200 "preview after signing in again"
  purl="$(jq -r .origin <<<"$out")/"

  api DELETE "/remote-code/sessions/$sid" >/dev/null; expect_code 204 "delete code session"
  api DELETE "/remote-code/sessions/$psid" >/dev/null; expect_code 204 "delete project session"
  out="$(api GET /remote-code/sessions)"
  jq -e --arg a "$sid" 'all(.[]; .id != $a)' <<<"$out" >/dev/null || fail "list after delete: $out"
  pass "delete answers 204 and removes the session"
  grep -q 'remote GET /api/code/sessions -> 200' "$(LOG)" || fail "code gateway calls not logged"
  ! grep -q 'fake-access\|fake-refresh' "$(LOG)" || fail "engine log contains a token"
  ! grep -q "${tpath#/local/v1/code-terminal/}" "$(LOG)" || fail "engine log contains a full terminal ticket"
  ! grep -q "${vpath#/local/v1/vnc/}" "$(LOG)" || fail "engine log contains a full VNC ticket"
  pass "engine log records code calls without tokens or full tickets"

  # A platform that does not offer code to the desktop client.
  export FAKE_PLATFORM_NO_CODE=1
  start_fake nocode -email dev@astonish.local
  unset FAKE_PLATFORM_NO_CODE
  NOCODE_PID=$LAST_PID
  nocode_url="http://127.0.0.1:$(jq -r .port "$TMP/nocode.out")"
  pass "fake platform without code on $nocode_url"
  sign_in "$nocode_url"
  [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "no-code sign-in: $(cat "$TMP/flow")"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "$engine_origin$tpath" || echo 000)"
  [[ "$status" == 404 ]] || fail "terminal ticket after a new sign-in: $status"
  status="$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' "$engine_origin$vpath" || echo 000)"
  [[ "$status" == 404 ]] || fail "code vnc ticket after a new sign-in: $status"
  status="$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' "$purl" || true)"
  [[ "$status" == 000 ]] || fail "preview listener after a new sign-in: $status"
  pass "the new sign-in dropped the terminal and code VNC tickets and closed the preview listener"
  out="$(api GET /platform)"; expect_code 200 "platform (no code)"
  [[ "$(jq -r .url <<<"$out")" == "$nocode_url" ]] || fail "connected to: $out"
  jq -e '((.scopes | index("chat")) != null) and ((.scopes | index("code")) == null) and ((.offeredScopes | index("code")) == null)' <<<"$out" >/dev/null || fail "no-code scopes: $out"
  pass "the sign-in to it lacks code, and offeredScopes lack code"
  out="$(api GET /remote-code/sessions)"; expect_code 403 "code without the scope"
  [[ "$(jq -r .code <<<"$out")" == missing_scope && "$(jq -r .scope <<<"$out")" == code ]] || fail "missing scope: $out"
  api GET /remote-code/projects >/dev/null; expect_code 403 "projects without the scope"
  out="$(api POST /code-terminal-tickets '{"sessionId":"s1"}')"; expect_code 403 "terminal ticket without the scope"
  [[ "$(jq -r .code <<<"$out")" == missing_scope && "$(jq -r .scope <<<"$out")" == code ]] || fail "terminal ticket refusal: $out"
  out="$(api POST /vnc-tickets '{"sessionId":"s1","scope":"code"}')"; expect_code 403 "code vnc ticket without the scope"
  [[ "$(jq -r .code <<<"$out")" == missing_scope && "$(jq -r .scope <<<"$out")" == code ]] || fail "code vnc ticket refusal: $out"
  last="$(curl -s "$nocode_url/debug/last-request")"
  ! jq -e '.last.path // "" | startswith("/api/code")' <<<"$last" >/dev/null || fail "a code call reached the platform: $last"
  api GET /remote/sessions >/dev/null; expect_code 200 "chat on the no-code platform"
  pass "the gateway, the terminal ticket and the code VNC ticket answer 403 missing_scope locally (no /api/code request); chat still works"

  # Back to the main platform for the other modes.
  sign_in "$PLATFORM_URL"
  [[ "$(jq -r .status "$TMP/flow")" == done ]] || fail "sign-in back: $(cat "$TMP/flow")"
  kill "$NOCODE_PID" 2>/dev/null || true; wait "$NOCODE_PID" 2>/dev/null || true; NOCODE_PID=""
  api GET /remote-code/sessions >/dev/null; expect_code 200 "code after signing in back"
  pass "signing in to the main platform again restores Code Cloud"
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
    chat-open) mode_chat_open ;;
    chat-manage) mode_chat_manage ;;
    chat-expiry) mode_chat_expiry ;;
    chat-reports) mode_chat_reports ;;
    chat-models) mode_chat_models ;;
    chat-teams) mode_chat_teams ;;
    apps) mode_apps ;;
    bots) mode_bots ;;
    code) mode_code ;;
    chat) mode_chat_open; mode_chat_manage; mode_chat_expiry ;;
    chat-extras) mode_chat_reports; mode_chat_models; mode_chat_teams; mode_apps ;;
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

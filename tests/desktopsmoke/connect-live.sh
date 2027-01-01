#!/usr/bin/env bash
# Live smoke test of the desktop engine against a real Astonish platform: the
# k8s-local stack (make k8s-local-up, http://localhost:9494). It runs the real
# OAuth sign-in without a browser (the authorize step is followed with curl
# carrying the dev user's platform session cookie), then calls the platform's
# Studio API through the engine gateway (P4b) and compares the result with
# what the platform itself answers: chats and tool turns (P4c), a report turn
# with its content and PDF, the provider and team aliases and the team header
# (P5b); Apps through /local/v1/remote-apps (P5c); a real Bot created,
# started, listed, its files read, its browser started and its VNC page
# loaded through an engine ticket, then deleted (P5d); a real Code Cloud
# session through /local/v1/remote-code created, started, its files and git
# read, one chat turn answered, GitHub sign-in refused (P6a), a command run
# in its terminal through an engine terminal ticket, a server started in it
# loaded through an engine preview listener, its browser started and its VNC
# page loaded through a code-scoped ticket (P6b), then deleted; a project
# session of a GitHub-backed Code Cloud project pushes a throwaway branch
# from its terminal, a second project session starts on that branch with
# upstream tracking and a missing branch is refused with 404 (P6c; needs such
# a project on the platform), then the branch and both sessions are deleted;
# then disconnects.
#
# The engine runs against a throwaway config base, so the secrets go to an
# encrypted file there and never to the user's Keychain. No token is printed.
#
#   bash tests/desktopsmoke/connect-live.sh
#
# Inputs (read from .k8s-local/credentials.env when present):
#   ASTONISH_K8S_URL (default http://localhost:9494), ASTONISH_K8S_EMAIL
#   (default dev@astonish.local), ASTONISH_K8S_PASSWORD (required)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
if [[ -f "$ROOT/.k8s-local/credentials.env" ]]; then
  # shellcheck disable=SC1091
  set -a; . "$ROOT/.k8s-local/credentials.env"; set +a
fi
URL="${ASTONISH_K8S_URL:-http://localhost:9494}"
URL="${URL%/}"
EMAIL="${ASTONISH_K8S_EMAIL:-dev@astonish.local}"
# No default password, so the script cannot sign in to a platform other
# than a dev stack with a well-known password by accident.
PASSWORD="${ASTONISH_K8S_PASSWORD:-}"

if [[ -z "$PASSWORD" ]]; then
  echo "FAIL: set ASTONISH_K8S_PASSWORD (make k8s-local-seed writes it to .k8s-local/credentials.env)"
  exit 1
fi

for cmd in go jq curl; do
  command -v "$cmd" >/dev/null || { echo "FAIL: $cmd is required"; exit 1; }
done

if ! curl -sf --max-time 5 -o /dev/null "$URL/api/readyz"; then
  echo "FAIL: k8s-local stack not reachable at $URL (make k8s-local-up / k8s-local-expose)"
  exit 1
fi

TMP="$(mktemp -d)"
ENGINE_PID=""
FIFO="$TMP/stdin.fifo"
CONNECTED=0

cleanup() {
  if [[ "$CONNECTED" == 1 && -n "$ENGINE_PID" ]]; then
    curl -s --max-time 10 -X POST "${AUTH[@]}" "$BASE/platform/disconnect" >/dev/null 2>&1 || true
  fi
  exec 9>&- 2>/dev/null || true
  if [[ -n "$ENGINE_PID" ]] && kill -0 "$ENGINE_PID" 2>/dev/null; then kill "$ENGINE_PID" 2>/dev/null || true; fi
  sleep 0.3
  rm -rf "$TMP"
}
trap cleanup EXIT

LOG() { echo "$TMP/cfg/astonish/logs/desktop-engine.log"; }
fail() { echo "FAIL: $*"; [[ -f "$(LOG)" ]] && tail -30 "$(LOG)"; exit 1; }
pass() { echo "ok   $*"; }

echo "==> building astonish"
(cd "$ROOT" && go build -o "$TMP/astonish" . && go build -o "$TMP/wsprobe" ./tests/desktopsmoke/wsprobe)
BIN="$TMP/astonish"
TOKEN="$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | xxd -p -c 64)"
AUTH=(-H "Authorization: Bearer $TOKEN")
BASE=""

# api METHOD PATH [JSON] -> body on stdout, status in $TMP/status
api() {
  local method="$1" path="$2" data="${3:-}"
  local args=(-s --max-time 60 -X "$method" -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}")
  [[ -n "$data" ]] && args+=(-H 'Content-Type: application/json' -d "$data")
  curl "${args[@]}" "$BASE$path" >"$TMP/status" || echo 000 >"$TMP/status"
  cat "$TMP/body"
}
code() { cat "$TMP/status"; }
expect_code() { [[ "$(code)" == "$1" ]] || fail "$2: got $(code), want $1: $(head -c 500 "$TMP/body")"; }
no_token() {
  ! grep -qiE '"[a-z_]*token[a-z_]*"|eyJ' "$1" || fail "$2 contains a token"
}

# 1. The dev user's platform session (what a browser holds after login).
echo "==> signing in to $URL as $EMAIL (platform session)"
login="$(curl -s --max-time 30 -X POST -H 'Content-Type: application/json' \
  -d "$(jq -cn --arg e "$EMAIL" --arg p "$PASSWORD" '{email:$e, password:$p, client_type:"cli"}')" \
  "$URL/api/auth/login")"
JWT="$(jq -r '.access_token // empty' <<<"$login")"
[[ -n "$JWT" ]] || fail "platform login failed: $(jq -c 'del(.access_token, .refresh_token)' <<<"$login" 2>/dev/null || echo "$login" | head -c 200)"
pass "platform session for $EMAIL"
# The platform must accept that session itself, or OAuth cannot work.
st="$(curl -s --max-time 30 -o "$TMP/body" -w '%{http_code}' --cookie "astonish_access=$JWT" "$URL/api/studio/sessions")"
[[ "$st" == 200 ]] || fail "the platform rejects its own session on /api/studio/sessions ($st: $(head -c 200 "$TMP/body")); the k8s-local deployment is unhealthy (check its tenant databases / instance suffix), not the app"

# 2. The engine.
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
out="$(api GET /platform)"; expect_code 200 "platform"
[[ "$(jq -r .state <<<"$out")" == disconnected ]] || fail "fresh state: $out"
pass "fresh engine is disconnected"

# 3-5. Real OAuth: authorize with the session cookie, no browser.
out="$(api POST /platform/connect "$(jq -cn --arg u "$URL" '{url:$u, open:false}')")"
expect_code 201 "connect"
no_token "$TMP/body" "connect response"
flow="$(jq -r .flowId <<<"$out")"
auth_url="$(jq -r .authorizeUrl <<<"$out")"
[[ "$auth_url" == "$URL/oauth/authorize?"* ]] || fail "authorizeUrl: $out"
hop="$(curl -s --max-time 30 --cookie "astonish_access=$JWT" -o /dev/null -w '%{redirect_url}' "$auth_url" || true)"
[[ "$hop" == http://127.0.0.1:*"/oauth/callback?"* ]] || fail "authorize did not redirect to the engine's loopback (got ${hop%%\?*}); the platform did not accept the session for OAuth"
curl -s --max-time 30 -o /dev/null "$hop" || true
status=pending
for _ in $(seq 1 150); do
  out="$(api GET "/platform/connect/$flow")"; expect_code 200 "poll"
  status="$(jq -r .status <<<"$out")"
  [[ "$status" != pending ]] && break
  sleep 0.1
done
no_token "$TMP/body" "flow status"
[[ "$status" == done ]] || fail "OAuth sign-in: $out"
CONNECTED=1
pass "real OAuth sign-in completed (authorize -> loopback -> token -> whoami)"

out="$(api GET /platform)"; expect_code 200 "platform"
no_token "$TMP/body" "GET /platform"
[[ "$(jq -r .state <<<"$out")" == connected && "$(jq -r .email <<<"$out")" == "$EMAIL" &&
   -n "$(jq -r '.serverVersion // empty' <<<"$out")" ]] || fail "platform: $out"
pass "GET /platform: connected as $EMAIL to $(jq -r .url <<<"$out") (server $(jq -r .serverVersion <<<"$out")), no token fields"

# 6. The gateway lists the same sessions as the platform.
api GET /remote/sessions >/dev/null; expect_code 200 "GET /remote/sessions"
via="$(jq -c '[.[].id] | sort' "$TMP/body")"
direct="$(curl -s --max-time 30 --cookie "astonish_access=$JWT" "$URL/api/studio/sessions" | jq -c '[.[].id] | sort')"
[[ "$via" == "$direct" ]] || fail "sessions differ: engine $via, platform $direct"
pass "GET /remote/sessions returns the platform's $(jq length <<<"$via") session(s), same ids"

# 7. whoami through the gateway.
out="$(api GET /remote/whoami)"; expect_code 200 "GET /remote/whoami"
[[ "$(jq -r .server.desktopApi <<<"$out")" -ge 1 && "$(jq -r .user.email <<<"$out")" == "$EMAIL" ]] || fail "whoami: $out"
pass "GET /remote/whoami: $EMAIL, desktopApi $(jq -r .server.desktopApi <<<"$out")"

# 8. A session's messages.
first="$(jq -r '.[0] // empty' <<<"$via")"
if [[ -n "$first" ]]; then
  api GET "/remote/sessions/$first" >/dev/null; expect_code 200 "GET /remote/sessions/<id>"
  jq -e 'has("messages")' "$TMP/body" >/dev/null || fail "session $first has no messages key"
  pass "GET /remote/sessions/<id> returns the session with its messages"
else
  pass "no sessions on the platform; skipped the per-session check"
fi

# 9. A real chat turn through the gateway (P4c): a new chat, its reply
# streamed as session -> text -> done, its history, then delete it.
curl -sN --max-time 240 "${AUTH[@]}" -X POST -H 'Content-Type: application/json' \
  -d '{"sessionId":"","message":"Reply with just the word pong.","appName":"astonish"}' \
  "$BASE/remote/chat" >"$TMP/live-chat" || true
read -r LID NTEXT LAST ERRMSG REPLY < <(python3 - "$TMP/live-chat" <<'PY'
import json, sys
ev, sid, ntext, last, err, reply = None, "", 0, "", "", []
for line in open(sys.argv[1], encoding="utf-8", errors="replace"):
    line = line.rstrip("\r\n")
    if line.startswith("event:"):
        ev = line[6:].strip()
        # session_title can arrive just after done; done is what ends the turn.
        if ev != "session_title" or last != "done":
            last = ev
    elif line.startswith("data:"):
        try:
            d = json.loads(line[5:].strip())
        except Exception:
            d = {}
        if not isinstance(d, dict):
            d = {}
        if ev == "session" and not sid:
            sid = str(d.get("sessionId") or "")
        elif ev == "text":
            ntext += 1; reply.append(str(d.get("text") or ""))
        elif ev == "error" and not err:
            err = str(d.get("error") or d.get("message") or d)
    elif line == "":
        ev = None
r = " ".join("".join(reply).split())[:80] or "-"
print(sid or "-", ntext, last or "-", (err or "-").replace(" ", "_"), r)
PY
)
[[ "$ERRMSG" == - ]] || fail "the platform answered the chat turn with an error: ${ERRMSG//_/ }"
[[ "$LID" != - ]] || fail "no session event in the chat stream: $(head -c 500 "$TMP/live-chat")"
[[ "$NTEXT" -ge 1 ]] || fail "no text event in the chat stream: $(head -c 500 "$TMP/live-chat")"
[[ "$LAST" == done ]] || fail "the chat stream did not end with done (last event: $LAST): $(tail -c 300 "$TMP/live-chat")"
pass "a real chat turn streamed session ($LID) -> $NTEXT text event(s) -> done; reply: $REPLY"
api GET "/remote/sessions/$LID?app=astonish" >/dev/null; expect_code 200 "GET the new chat"
[[ "$(jq '.messages | length' "$TMP/body")" -ge 2 ]] || fail "new chat history: $(head -c 300 "$TMP/body")"
api GET /remote/sessions >/dev/null; expect_code 200 "list after the chat turn"
jq -e --arg id "$LID" 'any(.[]; .id == $id)' "$TMP/body" >/dev/null || fail "new chat $LID not listed"
pass "the new chat is listed and its history holds the turn"

# 10. Tools: the sign-in must hold chat:tools and not tool:execute (MCP), and
# a turn that has to use a tool must not be refused (the platform's agent
# denies an OAuth caller's tool calls without chat:tools).
out="$(api GET /platform)"
jq -e '(.scopes | index("chat") and index("chat:tools")) and ((.scopes | index("tool:execute")) | not)' <<<"$out" >/dev/null || fail "the sign-in scopes are not chat + chat:tools without tool:execute: $(jq -c '.scopes' <<<"$out")"
pass "the sign-in was granted $(jq -r '.scopes | join(" ")' <<<"$out")"
# P5c: the sign-in must also hold apps (a sign-in made before P5c needs a new
# one; this script always signs in fresh) and the platform offers it.
jq -e '(.scopes | index("apps")) and (.offeredScopes | index("apps"))' <<<"$out" >/dev/null || fail "the sign-in or the platform offer lacks apps: $(jq -c '{scopes,offeredScopes}' <<<"$out")"
pass "the sign-in holds apps and the platform offers it"
curl -sN --max-time 300 "${AUTH[@]}" -X POST -H 'Content-Type: application/json' \
  -d "$(jq -cn --arg id "$LID" '{sessionId:$id, appName:"astonish", message:"Use the write_file tool to write the text desktop-smoke-ok to the file desktop-smoke.txt, then use read_file to read it back and reply with its content."}')" \
  "$BASE/remote/chat" >"$TMP/live-tool" || true
! grep -q 'authorization_denied\|lacks required scope' "$TMP/live-tool" || fail "a tool call was refused: $(grep -m1 'authorization_denied\|lacks required scope' "$TMP/live-tool" | head -c 300)"
NTOOL="$(grep -c '^event: tool_result' "$TMP/live-tool" || true)"
[[ "$NTOOL" -ge 1 ]] || fail "the turn ran no tool: $(grep '^event:' "$TMP/live-tool" | sort | uniq -c | tr '\n' ' ')"
[[ "$(grep '^event:' "$TMP/live-tool" | tail -1)" == "event: done" ]] || fail "the tool turn did not end with done: $(tail -c 300 "$TMP/live-tool")"
grep -q 'desktop-smoke-ok' "$TMP/live-tool" || fail "the reply does not contain the file content: $(tail -c 400 "$TMP/live-tool")"
pass "a turn that uses tools ran $NTOOL tool call(s) without authorization_denied and read the file back"
api DELETE "/remote/sessions/$LID" >/dev/null
[[ "$(code)" == 200 || "$(code)" == 204 ]] || fail "DELETE the new chat: got $(code): $(head -c 300 "$TMP/body")"
api GET /remote/sessions >/dev/null; expect_code 200 "list after delete"
jq -e --arg id "$LID" 'all(.[]; .id != $id)' "$TMP/body" >/dev/null || fail "deleted chat $LID still listed"
pass "the chat was deleted through the gateway"

# P5b: a report turn. The agent writes a Markdown file and marks it as the
# report; the session detail flags it isReport and its content and PDF read
# back through the gateway (what the report panel and its exports use).
RP=/tmp/p5b-smoke-report.md
curl -sN --max-time 300 "${AUTH[@]}" -X POST -H 'Content-Type: application/json' \
  -d "$(jq -cn --arg p "$RP" '{sessionId:"", appName:"astonish", message:("Use the write_file tool to create the file " + $p + " containing exactly the line: # P5b smoke\nThen reply with only this block and nothing else:\n```astonish-report\npath: " + $p + "\ntitle: P5b smoke\n```")}')" \
  "$BASE/remote/chat" >"$TMP/live-report" || true
grep -q '^event: error' "$TMP/live-report" && fail "the report turn answered an error: $(grep -A1 -m1 '^event: error' "$TMP/live-report" | tail -1 | head -c 300)"
grep -q '^event: artifact' "$TMP/live-report" || fail "the report turn wrote no artifact: $(grep '^event:' "$TMP/live-report" | sort | uniq -c | tr '\n' ' ')"
[[ "$(grep '^event:' "$TMP/live-report" | tail -1)" == "event: done" ]] || fail "the report turn did not end with done: $(tail -c 300 "$TMP/live-report")"
RID="$(grep -m1 -A1 '^event: session' "$TMP/live-report" | sed -n 's/^data: *//p' | jq -r .sessionId)"
[[ -n "$RID" && "$RID" != null ]] || fail "no session id in the report turn"
api GET "/remote/sessions/$RID?app=astonish" >/dev/null; expect_code 200 "report chat detail"
APATH="$(jq -r --arg p "$RP" '[.artifacts[]? | select(.path == $p or (.path | endswith("p5b-smoke-report.md")))][0].path // empty' "$TMP/body")"
[[ -n "$APATH" ]] || fail "the session detail does not list the report: $(jq -c '.artifacts' "$TMP/body" | head -c 400)"
jq -e --arg p "$APATH" 'any(.artifacts[]; .path == $p and .isReport == true)' "$TMP/body" >/dev/null || fail "the report is not flagged isReport: $(jq -c '.artifacts' "$TMP/body" | head -c 400)"
pass "a real report turn wrote $APATH and the session detail flags it isReport"
Q="path=$(jq -rn --arg p "$APATH" '$p|@uri')&session=$RID"
out="$(api GET "/remote/artifacts/content?$Q")"; expect_code 200 "report content"
grep -q '# P5b smoke' <<<"$out" || fail "report content: $(head -c 200 <<<"$out")"
code="$(curl -s --max-time 120 -o "$TMP/report.pdf" -w '%{http_code} %{content_type}' "${AUTH[@]}" "$BASE/remote/artifacts/pdf?$Q")"
[[ "$code" == "200 application/pdf"* ]] || fail "report PDF: $code $(head -c 200 "$TMP/report.pdf")"
pass "the report's content and PDF export read back through the gateway"

# P5b: the model picker's provider list (names and types only).
out="$(api GET /remote/providers/effective)"; expect_code 200 "providers alias"
jq -e '(.providers | length) > 0 and all(.providers[]; (keys - ["type"]) == [])' <<<"$out" >/dev/null || fail "providers alias: $(head -c 300 <<<"$out")"
pass "GET /remote/providers/effective lists $(jq '.providers | length' <<<"$out") provider(s) with their type only"

# P5b: teams and the team header (membership checked by the platform).
out="$(api GET /remote/teams)"; expect_code 200 "teams alias"
CUR="$(jq -r .current <<<"$out")"
[[ -n "$CUR" && "$CUR" != null ]] || fail "teams alias: $out"
st="$(curl -s --max-time 60 -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -H "X-Astonish-Team: $CUR" "$BASE/remote/sessions")"
[[ "$st" == 200 ]] || fail "sessions with the member team: $st $(head -c 200 "$TMP/body")"
st="$(curl -s --max-time 60 -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -H "X-Astonish-Team: p5b-not-a-member" "$BASE/remote/sessions")"
[[ "$st" == 403 ]] && grep -q 'not a member of this team' "$TMP/body" || fail "a non-member team: $st $(head -c 200 "$TMP/body")"
out="$(api GET /platform)"
[[ "$(jq -r .state <<<"$out")" == connected ]] || fail "state after the 403: $out"
pass "GET /remote/teams: $(jq '.teams | length' <<<"$(api GET /remote/teams)") team(s), current $CUR; a member team header works, a non-member one gets 403"
api DELETE "/remote/sessions/$RID" >/dev/null
[[ "$(code)" == 200 || "$(code)" == 204 ]] || fail "DELETE the report chat: got $(code)"

# P5c: Apps through /local/v1/remote-apps -> /api/apps with the apps scope.
APPN=p5c-smoke
apps() { # method path [body]
  local m="$1" p="$2" b="${3:-}"
  if [[ -n "$b" ]]; then
    curl -s --max-time 60 -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -X "$m" -H 'Content-Type: application/json' -d "$b" "$BASE/remote-apps/$p" >"$TMP/status"
  else
    curl -s --max-time 60 -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" -X "$m" "$BASE/remote-apps/$p" >"$TMP/status"
  fi
}
apps PUT "$APPN" '{"description":"P5c smoke","code":"export default function App(){return null}","version":1}'; expect_code 200 "save an app"
apps GET ""; expect_code 200 "list apps"
jq -e --arg n "$APPN" 'any(.apps[]; .slug == $n or .name == $n)' "$TMP/body" >/dev/null || fail "saved app not listed: $(head -c 300 "$TMP/body")"
apps GET "$APPN"; expect_code 200 "get the app"
grep -q 'export default function App' "$TMP/body" || fail "app code: $(head -c 300 "$TMP/body")"
apps POST state/exec "$(jq -cn --arg n "$APPN" '{appName:$n, sql:"CREATE TABLE IF NOT EXISTS kv (k TEXT, v TEXT)", requestId:"r1"}')"; expect_code 200 "state create"
jq -e '.error | not' "$TMP/body" >/dev/null || fail "state create: $(cat "$TMP/body")"
apps POST state/exec "$(jq -cn --arg n "$APPN" '{appName:$n, sql:"INSERT INTO kv (k, v) VALUES (?, ?)", params:["score","42"], requestId:"r2"}')"; expect_code 200 "state insert"
jq -e '.error | not' "$TMP/body" >/dev/null || fail "state insert: $(cat "$TMP/body")"
apps POST state/query "$(jq -cn --arg n "$APPN" '{appName:$n, sql:"SELECT v FROM kv WHERE k = ?", params:["score"], requestId:"r3"}')"; expect_code 200 "state query"
grep -q '42' "$TMP/body" || fail "state read back: $(cat "$TMP/body")"
apps GET org; [[ "$(code)" == 400 && "$(jq -r .code "$TMP/body")" == bad_path ]] || fail "org route through the engine: $(code) $(head -c 200 "$TMP/body")"
apps DELETE "$APPN"; expect_code 200 "delete the app"
pass "an app was saved, listed, read, its state written and read back, and deleted through /remote-apps; org is refused (bad_path)"

# P5d: Bots through /local/v1/remote-bots -> /api/studio/bots with the bots
# scope, and the Bot computer's viewer through an engine VNC ticket.
out="$(api GET /platform)"
jq -e '(.scopes | index("bots")) and (.offeredScopes | index("bots"))' <<<"$out" >/dev/null || fail "the sign-in or the platform offer lacks bots: $(jq -c '{scopes,offeredScopes}' <<<"$out")"
pass "the sign-in holds bots and the platform offers it"
bots() { # method path [json]
  local m="$1" p="$2" b="${3:-}"
  local args=(-s --max-time 60 -X "$m" -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}")
  [[ -n "$b" ]] && args+=(-H 'Content-Type: application/json' -d "$b")
  curl "${args[@]}" "$BASE/remote-bots/$p" >"$TMP/status" || echo 000 >"$TMP/status"
}
BOT_ID=""
bots POST "" '{"name":"p5d-smoke","message":"Say hello."}'; expect_code 201 "create a Bot"
BOT_ID="$(jq -r '.bot.id // empty' "$TMP/body")"
BOT_SID="$(jq -r '.session // empty' "$TMP/body")"
[[ -n "$BOT_ID" && -n "$BOT_SID" ]] || fail "create answer: $(head -c 400 "$TMP/body")"
# From here on a failure must not leave the Bot (and its computer) behind.
trap 'if [[ -n "$BOT_ID" ]]; then curl -s --max-time 60 -X DELETE "${AUTH[@]}" "$BASE/remote-bots/$BOT_ID" >/dev/null 2>&1 || true; fi; cleanup' EXIT
pass "created Bot $BOT_ID (session $BOT_SID)"
st=starting
for _ in $(seq 1 90); do
  bots GET "$BOT_ID"; expect_code 200 "get the Bot"
  st="$(jq -r '.session.status // "starting"' "$TMP/body")"
  [[ "$st" != starting ]] && break
  sleep 2
done
case "$st" in
  running) ;;
  starting) fail "the Bot's computer did not start within 180 s (session.status still starting): $(jq -c '{session}' "$TMP/body" | head -c 400)" ;;
  *) fail "the Bot's computer did not start (session.status $st): $(jq -c '{session}' "$TMP/body" | head -c 400)" ;;
esac
pass "the Bot's computer is $st"
bots GET ""; expect_code 200 "list Bots"
jq -e --arg id "$BOT_ID" 'any(.[]; .id == $id and .name == "p5d-smoke")' "$TMP/body" >/dev/null || fail "new Bot not listed: $(head -c 300 "$TMP/body")"
bots GET "$BOT_ID/files?path="; expect_code 200 "the Bot's files"
jq -e . "$TMP/body" >/dev/null || fail "files answer is not JSON: $(head -c 300 "$TMP/body")"
pass "the Bot is listed and its files read through /remote-bots"
bots POST "$BOT_ID/browser"
[[ "$(code)" == 200 || "$(code)" == 201 || "$(code)" == 202 ]] || fail "start the Bot's browser: got $(code): $(head -c 300 "$TMP/body")"
view=false
for _ in $(seq 1 60); do
  bots GET "$BOT_ID/browser"; expect_code 200 "the Bot's browser status"
  view="$(jq -r '.view_available // false' "$TMP/body")"
  [[ "$view" == true ]] && break
  sleep 2
done
[[ "$view" == true ]] || fail "the Bot's browser view did not become available within 120 s: $(head -c 400 "$TMP/body")"
pass "the Bot's browser is up (state $(jq -r .state "$TMP/body"), proxy $(jq -r '.proxy_url // empty' "$TMP/body"))"
out="$(api POST /vnc-tickets "$(jq -cn --arg s "$BOT_SID" '{sessionId:$s}')")"; expect_code 200 "VNC ticket"
VPATH="$(jq -r '.path // empty' <<<"$out")"
[[ "$VPATH" =~ ^/local/v1/vnc/[0-9a-f]{64}/$ ]] || fail "ticket path: $out"
ENGINE="${BASE%/local/v1}"
st="$(curl -s --max-time 60 -D "$TMP/vnc.headers" -o "$TMP/vnc.body" -w '%{http_code}' "$ENGINE$VPATH" || echo 000)"
[[ "$st" == 200 ]] || fail "VNC page through the ticket: $st $(head -c 300 "$TMP/vnc.body")"
grep -qi '<html' "$TMP/vnc.body" || fail "VNC page is not HTML: $(head -c 300 "$TMP/vnc.body")"
! grep -qi '^x-frame-options:' "$TMP/vnc.headers" || fail "X-Frame-Options relayed: $(cat "$TMP/vnc.headers")"
! grep -qi '^set-cookie:' "$TMP/vnc.headers" || fail "Set-Cookie relayed: $(cat "$TMP/vnc.headers")"
pass "the Bot's VNC page ($(wc -c <"$TMP/vnc.body" | tr -d ' ') bytes of HTML) loads through the engine ticket without the engine token, no X-Frame-Options"
bots DELETE "$BOT_ID"; expect_code 204 "delete the Bot"
bots GET ""; expect_code 200 "list after delete"
jq -e --arg id "$BOT_ID" 'all(.[]; .id != $id)' "$TMP/body" >/dev/null || fail "deleted Bot still listed"
BOT_ID=""
pass "the Bot was deleted through /remote-bots"

# P6a: Code Cloud through /local/v1/remote-code -> /api/code with the code
# scope: a real cloud session (a sandbox container) created, started, its
# files and git read, one chat turn through /remote/chat, the GitHub sign-in
# and secret declaration routes refused, then deleted.
out="$(api GET /platform)"
jq -e '(.scopes | index("code")) and (.offeredScopes | index("code"))' <<<"$out" >/dev/null || fail "the sign-in or the platform offer lacks code: $(jq -c '{scopes,offeredScopes}' <<<"$out")"
pass "the sign-in holds code and the platform offers it"
codec() { # method path [json]
  local m="$1" p="$2" b="${3:-}"
  local args=(-s --max-time 120 -X "$m" -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}")
  [[ -n "$b" ]] && args+=(-H 'Content-Type: application/json' -d "$b")
  curl "${args[@]}" "$BASE/remote-code/$p" >"$TMP/status" || echo 000 >"$TMP/status"
}
CODE_SID=""
codec POST sessions '{"title":"p6a-smoke"}'; expect_code 201 "create a Code Cloud session"
CODE_SID="$(jq -r '.id // empty' "$TMP/body")"
[[ -n "$CODE_SID" ]] || fail "create answer: $(head -c 400 "$TMP/body")"
# From here on a failure must not leave the session (and its container) behind.
trap 'if [[ -n "$CODE_SID" ]]; then curl -s --max-time 120 -X DELETE "${AUTH[@]}" "$BASE/remote-code/sessions/$CODE_SID" >/dev/null 2>&1 || true; fi; cleanup' EXIT
pass "created Code Cloud session $CODE_SID (status $(jq -r .status "$TMP/body"))"
st=starting
for _ in $(seq 1 90); do
  codec GET "sessions/$CODE_SID"; expect_code 200 "get the Code Cloud session"
  st="$(jq -r '.status // "starting"' "$TMP/body")"
  [[ "$st" == running || "$st" == error || "$st" == gone ]] && break
  sleep 2
done
case "$st" in
  running) ;;
  starting|paused) fail "the Code Cloud session did not reach running within 180 s (status $st): $(jq -c '{status,error,startup}' "$TMP/body" | head -c 600)" ;;
  *) fail "the Code Cloud session did not start (status $st): $(jq -c '{status,error,startup}' "$TMP/body" | head -c 600)" ;;
esac
pass "the Code Cloud session is running (container $(jq -r '.container // "-"' "$TMP/body"))"
codec GET sessions; expect_code 200 "list Code Cloud sessions"
jq -e --arg id "$CODE_SID" 'any(.[]; .id == $id and .title == "p6a-smoke")' "$TMP/body" >/dev/null || fail "new session not listed: $(head -c 300 "$TMP/body")"
codec GET "sessions/$CODE_SID/files?path="; expect_code 200 "the session's files"
jq -e 'has("entries")' "$TMP/body" >/dev/null || fail "files answer has no entries: $(head -c 300 "$TMP/body")"
NFILES="$(jq '.entries | length' "$TMP/body")"
codec GET "sessions/$CODE_SID/git"; expect_code 200 "the session's git status"
pass "the session is listed, its workspace lists $NFILES entr(y/ies) and its git status reads ($(jq -r '.message // (if .linked then "linked" else "not linked" end)' "$TMP/body"))"
curl -sN --max-time 300 "${AUTH[@]}" -X POST -H 'Content-Type: application/json' \
  -d "$(jq -cn --arg id "$CODE_SID" '{sessionId:$id, appName:"astonish_cloud", message:"Reply with just the word pong."}')" \
  "$BASE/remote/chat" >"$TMP/live-code" || true
! grep -q 'insufficient_scope\|authorization_denied' "$TMP/live-code" || fail "the Code Cloud turn was refused: $(head -c 300 "$TMP/live-code")"
grep -q '^event: error' "$TMP/live-code" && fail "the Code Cloud turn answered an error: $(grep -A1 -m1 '^event: error' "$TMP/live-code" | tail -1 | head -c 300)"
NTEXT="$(grep -c '^event: text' "$TMP/live-code" || true)"
[[ "$NTEXT" -ge 1 ]] || fail "no text event in the Code Cloud turn: $(head -c 500 "$TMP/live-code")"
[[ "$(grep '^event:' "$TMP/live-code" | tail -1)" == "event: done" ]] || fail "the Code Cloud turn did not end with done: $(tail -c 300 "$TMP/live-code")"
pass "a Code Cloud chat turn streamed $NTEXT text event(s) -> done through /remote/chat"
codec POST github/oauth/start '{}'
[[ "$(code)" == 403 ]] || fail "GitHub sign-in through the engine: got $(code), want 403: $(head -c 300 "$TMP/body")"
pass "GitHub sign-in is refused to the desktop sign-in (403 $(jq -r '.error // empty' "$TMP/body"))"
# Secret declarations are browser-only too: the platform's OAuth middleware
# refuses the PUT for any project id before routing, so an id that does not
# exist proves it without touching a real project.
codec PUT "projects/p6a-smoke-no-such-project/secrets" '{"requirements":[{"name":"X","type":"api_key","required":true}]}'
[[ "$(code)" == 403 && "$(jq -r '.error // empty' "$TMP/body")" == "this route needs a Studio session" ]] || fail "secret declarations through the engine: got $(code), want 403 Studio session: $(head -c 300 "$TMP/body")"
codec GET "projects/p6a-smoke-no-such-project/secrets"
[[ "$(code)" != 403 ]] || fail "reading secret statuses was refused: $(head -c 300 "$TMP/body")"
pass "secret declarations are refused to the desktop sign-in (403 this route needs a Studio session); reading statuses is not ($(code))"

# P6b: the session's Terminal, Preview and Computer through the engine.
ENGINE="${BASE%/local/v1}"
ENGINE_HOSTPORT="${ENGINE#http://}"
# Terminal: a ticket, then a real shell through /local/v1/code-terminal/<t>.
# The platform terminal takes raw input as binary frames (what wsprobe
# sends). The expected text is computed by the shell, so the echo of the
# typed input alone cannot match it.
out="$(api POST /code-terminal-tickets "$(jq -cn --arg s "$CODE_SID" '{sessionId:$s}')")"; expect_code 200 "Code Cloud terminal ticket"
TPATH="$(jq -r '.path // empty' <<<"$out")"
[[ "$TPATH" =~ ^/local/v1/code-terminal/[0-9a-f]{64}$ ]] || fail "terminal ticket path: $out"
"$TMP/wsprobe" -url "ws://$ENGINE_HOSTPORT$TPATH" -origin tauri://localhost -send 'echo p6b-$((6*7))-ok\n' -expect 'p6b-42-ok' -timeout 45s >"$TMP/ws.out" 2>&1 ||
  fail "the Code Cloud terminal did not run a command through the engine tunnel: $(cat "$TMP/ws.out" | head -c 800)"
pass "the Code Cloud terminal ran a command through the engine tunnel (p6b-42-ok)"

# Preview: a service listening on 8765 in the session, listed by the
# platform's port scan and served through an engine loopback listener.
PPORT=8765
codec POST "sessions/$CODE_SID/services" "$(jq -cn --argjson p "$PPORT" '{name:"p6b-web", command:("python3 -m http.server " + ($p|tostring) + " --bind 0.0.0.0"), port:$p}')"
[[ "$(code)" == 201 || "$(code)" == 200 ]] || fail "start a service in the Code Cloud session: got $(code): $(head -c 300 "$TMP/body")"
pass "started service p6b-web (python3 -m http.server $PPORT) in the session"
listed=false
for _ in $(seq 1 30); do
  codec GET "sessions/$CODE_SID/ports"; expect_code 200 "the session's ports"
  if jq -e --argjson p "$PPORT" 'any(.ports[]?; .port == $p)' "$TMP/body" >/dev/null; then listed=true; break; fi
  sleep 2
done
if [[ "$listed" != true ]]; then
  codec GET "sessions/$CODE_SID/services/p6b-web/logs?tail=40"
  fail "port $PPORT was not listed within 60 s (ports: $(jq -c '[.ports[]?.port]' "$TMP/body" 2>/dev/null)); service log: $(jq -r '.log // empty' "$TMP/body" | tail -c 600)"
fi
pass "the platform lists port $PPORT of the session"
out="$(api POST /code-previews "$(jq -cn --arg s "$CODE_SID" --argjson p "$PPORT" '{sessionId:$s, port:$p}')")"; expect_code 200 "open the Code Cloud preview"
PENTRY="$(jq -r '.url // empty' <<<"$out")"; PORIGIN="$(jq -r '.origin // empty' <<<"$out")"; PLPORT="$(jq -r '.port // empty' <<<"$out")"
[[ "$PORIGIN" == "http://127.0.0.1:$PLPORT" && "$PENTRY" =~ ^http://127\.0\.0\.1:[0-9]+/__astonish/enter\?k=[0-9a-f]{64}$ && "$PENTRY" == "$PORIGIN/"* ]] ||
  fail "preview answer is not a loopback entry URL: $(jq -c '{origin, port}' <<<"$out")"
PURL="$PORIGIN/"
st="$(curl -s --max-time 30 -D "$TMP/preview.headers" -o "$TMP/preview.body" -w '%{http_code} %{content_type}' "$PENTRY" || echo 000)"
[[ "$st" == "200 text/html"* ]] && grep -q "location.replace('/')" "$TMP/preview.body" || fail "the preview entry page: $st $(head -c 300 "$TMP/preview.body")"
grep -qi '^cache-control: *no-store' "$TMP/preview.headers" || fail "the preview entry is cacheable: $(cat "$TMP/preview.headers")"
pass "the engine answers the preview entry route itself (no-store page navigating to /)"
st="$(curl -s --max-time 60 -D "$TMP/preview.headers" -o "$TMP/preview.body" -w '%{http_code} %{content_type}' -H 'Sec-Fetch-Site: same-origin' "$PURL" || echo 000)"
[[ "$st" == "200 text/html"* ]] || fail "the preview through the engine listener: $st $(head -c 300 "$TMP/preview.body")"
grep -qi '<html' "$TMP/preview.body" || fail "the preview page is not HTML: $(head -c 300 "$TMP/preview.body")"
! grep -qi '^x-frame-options:' "$TMP/preview.headers" || fail "the preview relayed X-Frame-Options: $(cat "$TMP/preview.headers")"
! grep -qi '^set-cookie: *astonish_preview' "$TMP/preview.headers" || fail "the preview relayed the preview cookie"
grep -qi '^content-security-policy:.*frame-ancestors' "$TMP/preview.headers" || fail "the preview has no engine frame-ancestors: $(cat "$TMP/preview.headers")"
pass "the session's app ($(wc -c <"$TMP/preview.body" | tr -d ' ') bytes of HTML) loads at the root of the engine preview listener $PURL (same-origin), no X-Frame-Options, frame-ancestors set"
st="$(curl -s --max-time 30 -o /dev/null -w '%{http_code}' -H 'Sec-Fetch-Site: cross-site' "$PURL" || echo 000)"
[[ "$st" == 403 ]] || fail "the preview answered a cross-site request: $st"
st="$(curl -s --max-time 30 -o /dev/null -w '%{http_code}' "$PURL" || echo 000)"
[[ "$st" == 403 ]] || fail "the preview answered a request without Sec-Fetch-Site: $st"
pass "the preview listener refuses cross-site requests and requests without Sec-Fetch-Site (403)"
codec POST "sessions/$CODE_SID/services/p6b-web/stop"; expect_code 200 "stop the preview service"
pass "the preview service was stopped"

# Computer: the session's browser started and its VNC page loaded through a
# code-scoped engine ticket (the platform opens an own Code Cloud session's
# computer to an OAuth bearer with code).
codec POST "sessions/$CODE_SID/browser"
[[ "$(code)" == 200 || "$(code)" == 201 || "$(code)" == 202 ]] || fail "start the Code Cloud session's browser: got $(code): $(head -c 300 "$TMP/body")"
view=false
for _ in $(seq 1 60); do
  codec GET "sessions/$CODE_SID/browser"; expect_code 200 "the Code Cloud session's browser status"
  view="$(jq -r '.view_available // false' "$TMP/body")"
  [[ "$view" == true ]] && break
  sleep 2
done
[[ "$view" == true ]] || fail "the Code Cloud session's browser view did not become available within 120 s: $(head -c 400 "$TMP/body")"
pass "the Code Cloud session's browser is up (state $(jq -r .state "$TMP/body"), proxy $(jq -r '.proxy_url // empty' "$TMP/body"))"
out="$(api POST /vnc-tickets "$(jq -cn --arg s "$CODE_SID" '{sessionId:$s, scope:"code"}')")"; expect_code 200 "code VNC ticket"
VPATH="$(jq -r '.path // empty' <<<"$out")"
[[ "$VPATH" =~ ^/local/v1/vnc/[0-9a-f]{64}/$ ]] || fail "code VNC ticket path: $out"
st="$(curl -s --max-time 60 -D "$TMP/vnc.headers" -o "$TMP/vnc.body" -w '%{http_code}' "$ENGINE$VPATH" || echo 000)"
[[ "$st" == 200 ]] || fail "the Code Cloud session's VNC page through the code ticket: $st $(head -c 300 "$TMP/vnc.body")"
grep -qi '<html' "$TMP/vnc.body" || fail "the Code Cloud VNC page is not HTML: $(head -c 300 "$TMP/vnc.body")"
! grep -qi '^x-frame-options:' "$TMP/vnc.headers" || fail "X-Frame-Options relayed: $(cat "$TMP/vnc.headers")"
pass "the Code Cloud session's VNC page ($(wc -c <"$TMP/vnc.body" | tr -d ' ') bytes of HTML) loads through a code-scoped engine ticket, no X-Frame-Options"

codec DELETE "sessions/$CODE_SID"; expect_code 204 "delete the Code Cloud session"
codec GET sessions; expect_code 200 "list after delete"
jq -e --arg id "$CODE_SID" 'all(.[]; .id != $id)' "$TMP/body" >/dev/null || fail "deleted session still listed"
CODE_SID=""
pass "the Code Cloud session was deleted through /remote-code"

# P6c: project sessions on a branch (what Continue in Cloud starts). Needs a
# Code Cloud project backed by a GitHub repository. A first session pushes a
# throwaway branch from its terminal; a second session is created on that
# branch and must be checked out on it with upstream tracking; a branch that
# does not exist is refused with 404. Both sessions are removed afterwards,
# also on failure; the pushed branch is reported for deletion on GitHub.
codec GET projects; expect_code 200 "list Code Cloud projects"
P6C_PID="$(jq -r '[.[]? | select((.cloneUrl // "") != "" and .status == "ready")][0].id // empty' "$TMP/body")"
[[ -n "$P6C_PID" ]] || fail "connect-live needs a Code Cloud project backed by a GitHub repository on :9494 — import one in the browser (GitHub connected) and rerun"
P6C_PNAME="$(jq -r --arg id "$P6C_PID" '.[] | select(.id == $id) | .name' "$TMP/body")"
P6C_RAND="$(openssl rand -hex 4 2>/dev/null || head -c 4 /dev/urandom | xxd -p)"
P6C_BRANCH="astonish/p6c-smoke-$P6C_RAND"
P6C_SID1=""
P6C_SID2=""
P6C_WS=""
P6C_PUSHED=0
# p6c_term SID COMMAND EXPECT OUTFILE: runs COMMAND in the session's terminal
# through an engine terminal ticket and waits for EXPECT.
p6c_term() {
  local sid="$1" cmd="$2" want="$3" outf="$4" tp
  tp="$(curl -s --max-time 60 "${AUTH[@]}" -X POST -H 'Content-Type: application/json' \
    -d "$(jq -cn --arg s "$sid" '{sessionId:$s}')" "$BASE/code-terminal-tickets" | jq -r '.path // empty' 2>/dev/null)"
  [[ "$tp" =~ ^/local/v1/code-terminal/[0-9a-f]{64}$ ]] || { echo "no terminal ticket for $sid" >"$outf"; return 1; }
  "$TMP/wsprobe" -url "ws://$ENGINE_HOSTPORT$tp" -origin tauri://localhost -send "$cmd\\n" -expect "$want" -timeout 120s >"$outf" 2>&1
}
p6c_cleanup() {
  if [[ "$P6C_PUSHED" == 1 ]]; then
    echo "note: $P6C_BRANCH may remain on GitHub; delete it there" >&2
    P6C_PUSHED=0
  fi
  local s
  for s in "$P6C_SID2" "$P6C_SID1"; do
    [[ -n "$s" ]] && curl -s --max-time 120 -X DELETE "${AUTH[@]}" "$BASE/remote-code/sessions/$s" >/dev/null 2>&1 || true
  done
  P6C_SID1=""
  P6C_SID2=""
}
trap 'p6c_cleanup; cleanup' EXIT
# p6c_wait_running SID LABEL: polls the session for up to 240 s.
p6c_wait_running() {
  local sid="$1" label="$2" st=starting
  for _ in $(seq 1 120); do
    codec GET "sessions/$sid"; expect_code 200 "get $label"
    st="$(jq -r '.status // "starting"' "$TMP/body")"
    [[ "$st" == running || "$st" == error || "$st" == gone ]] && break
    sleep 2
  done
  case "$st" in
    running) ;;
    starting|paused) fail "$label did not reach running within 240 s (status $st): $(jq -c '{status,error,startup}' "$TMP/body" | head -c 600)" ;;
    *) fail "$label did not start (status $st): $(jq -c '{status,error,startup}' "$TMP/body" | head -c 600)" ;;
  esac
}
pass "using Code Cloud project $P6C_PNAME ($P6C_PID) for the branch checks"

codec POST "projects/$P6C_PID/sessions" '{"title":"p6c-push"}'; expect_code 201 "create a project session (default branch)"
P6C_SID1="$(jq -r '.id // empty' "$TMP/body")"
[[ -n "$P6C_SID1" ]] || fail "project session create answer: $(head -c 400 "$TMP/body")"
p6c_wait_running "$P6C_SID1" "the default-branch project session"
P6C_WS="$(jq -r '.workspace // empty' "$TMP/body")"
[[ -n "$P6C_WS" ]] || fail "the project session has no workspace: $(head -c 400 "$TMP/body")"
pass "project session $P6C_SID1 is running on the default branch (workspace $P6C_WS)"
# The expected text is printed by echo (the quotes split it), so the echo of
# the typed command cannot match it.
# The container holds no GitHub credentials (by design), so the branch is
# created in the terminal and pushed through the platform's own git push.
p6c_term "$P6C_SID1" "cd $(printf '%q' "$P6C_WS") && git checkout -q -b $P6C_BRANCH && echo p6c-branch-o''k" "p6c-branch-ok" "$TMP/p6c-branch.out" ||
  fail "creating $P6C_BRANCH in the Code Cloud container failed: $(head -c 1500 "$TMP/p6c-branch.out")"
P6C_PUSHED=1
codec POST "sessions/$P6C_SID1/git/push" '{}'; expect_code 200 "push $P6C_BRANCH through the platform"
[[ "$(jq -r '.branch // empty' "$TMP/body")" == "$P6C_BRANCH" ]] || fail "platform push answer: $(head -c 400 "$TMP/body")"
pass "pushed $P6C_BRANCH to the project's GitHub repository through the platform's git push"

codec POST "projects/$P6C_PID/sessions" "$(jq -cn --arg b "$P6C_BRANCH" '{title:"p6c-branch", branch:$b}')"; expect_code 201 "create a project session on $P6C_BRANCH"
P6C_SID2="$(jq -r '.id // empty' "$TMP/body")"
[[ -n "$P6C_SID2" ]] || fail "branch session create answer: $(head -c 400 "$TMP/body")"
p6c_wait_running "$P6C_SID2" "the project session on $P6C_BRANCH"
codec GET "sessions/$P6C_SID2/git"; expect_code 200 "the branch session's git status"
[[ "$(jq -r '.branch // empty' "$TMP/body")" == "$P6C_BRANCH" && "$(jq -r '.tracking' "$TMP/body")" == true ]] ||
  fail "the branch session is not on $P6C_BRANCH with tracking: $(jq -c '{branch,tracking,head,message}' "$TMP/body" | head -c 400)"
pass "project session $P6C_SID2 started on $P6C_BRANCH with upstream tracking"

codec POST "projects/$P6C_PID/sessions" "$(jq -cn --arg b "astonish/does-not-exist-$P6C_RAND" '{title:"p6c-missing", branch:$b}')"
if [[ "$(code)" == 201 ]]; then
  # Do not leave a session behind if the platform accepted it.
  s="$(jq -r '.id // empty' "$TMP/body")"
  [[ -n "$s" ]] && curl -s --max-time 120 -X DELETE "${AUTH[@]}" "$BASE/remote-code/sessions/$s" >/dev/null 2>&1 || true
fi
expect_code 404 "a project session on a branch that does not exist"
pass "a project session on a missing branch is refused (404 $(jq -r '.error // empty' "$TMP/body"))"

P6C_PUSHED=0
echo "note: $P6C_BRANCH stays on GitHub (the platform has no branch delete and the container has no credentials); delete it on GitHub"
for s in "$P6C_SID2" "$P6C_SID1"; do
  codec DELETE "sessions/$s"; expect_code 204 "delete project session $s"
done
P6C_SID1=""
P6C_SID2=""
pass "both project sessions were deleted through /remote-code"

# Path refusal on the real stack too.
out="$(curl -s --path-as-is --max-time 10 -o "$TMP/body" -w '%{http_code}' "${AUTH[@]}" "$BASE/remote/%2e%2e/oauth/token")"
[[ "$out" == 400 && "$(jq -r .code "$TMP/body")" == bad_path ]] || fail "encoded traversal: $out"
pass "encoded traversal refused (bad_path)"

! grep -q "$JWT" "$(LOG)" && ! grep -q 'eyJ' "$(LOG)" || fail "engine log contains a token"
pass "engine log holds no tokens"

# 11. Disconnect revokes the sign-in.
out="$(api POST /platform/disconnect)"; expect_code 200 "disconnect"
[[ "$(jq -r .state <<<"$out")" == disconnected ]] || fail "disconnect: $out"
CONNECTED=0
api GET /remote/sessions >/dev/null; expect_code 409 "gateway after disconnect"
[[ "$(jq -r .code "$TMP/body")" == not_connected ]] || fail "after disconnect: $(cat "$TMP/body")"
pass "disconnected; the gateway answers not_connected"

echo "PASS: desktop connect live smoke"

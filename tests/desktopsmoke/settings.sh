#!/usr/bin/env bash
# Live smoke test of the desktop engine's settings routes (Astonish Desktop
# Phase 3): providers with write-only secrets, connection tests, model lists,
# the default model, guided setup, session model switching and the agent's
# extensions. Builds the real binary, runs the engine against a throwaway
# config base and a local fake OpenAI-compatible model server. Never touches
# the user's config.
#
#   bash tests/desktopsmoke/settings.sh [providers|setup|auth|turn|extensions|cors|all]
set -euo pipefail

# Modes `all` runs (later phases add theirs).
IMPLEMENTED=(setup providers auth turn extensions cors)

MODE="${1:-all}"
case "$MODE" in
  providers|setup|auth|turn|extensions|cors|all) ;;
  *) echo "usage: $0 [providers|setup|auth|turn|extensions|cors|all]"; exit 2 ;;
esac

for cmd in go jq curl git; do
  command -v "$cmd" >/dev/null || { echo "FAIL: $cmd is required"; exit 1; }
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP="$(mktemp -d)"
ENGINE_PID=""
MODEL_PID=""
FIFO="$TMP/stdin.fifo"
KEY="sk-smoke-$(date +%s)-secret"

cleanup() {
  exec 9>&- 2>/dev/null || true
  for pid in "$ENGINE_PID" "$MODEL_PID"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then kill "$pid" 2>/dev/null || true; fi
  done
  sleep 0.3
  rm -rf "$TMP"
}
trap cleanup EXIT

LOG() { echo "$TMP/cfg/astonish/logs/desktop-engine.log"; }
fail() { echo "FAIL: $*"; [[ -f "$(LOG)" ]] && tail -30 "$(LOG)"; exit 1; }
pass() { echo "ok   $*"; }

echo "==> building astonish and the fake model"
(cd "$ROOT" && go build -o "$TMP/astonish" . && go build -o "$TMP/fakemodel" ./tests/desktopsmoke/fakemodel)
BIN="$TMP/astonish"
TOKEN="$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | xxd -p -c 64)"
AUTH=(-H "Authorization: Bearer $TOKEN")
BASE=""
CFG="$TMP/cfg/astonish"

start_model() {
  REQUIRE_KEY="$KEY" "$TMP/fakemodel" >"$TMP/model.out" 2>"$TMP/model.err" &
  MODEL_PID=$!
  for _ in $(seq 1 100); do
    [[ -s "$TMP/model.out" ]] && break
    sleep 0.05
  done
  MODEL_URL="http://127.0.0.1:$(jq -r .port "$TMP/model.out")/v1"
  pass "fake model on $MODEL_URL"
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
no_key() { ! grep -q "$KEY" "$1" || fail "$2 contains the API key"; }

mode_providers() {
  echo "==> providers"
  out="$(api GET /providers/types)"; expect_code 200 "types"
  jq -e '.types[] | select(.id=="openai_compat" and .auth=="api_key")' <<<"$out" >/dev/null || fail "openai_compat not in types"
  pass "provider types include openai_compat"

  out="$(api POST /providers "{\"name\":\"fake\",\"type\":\"openai_compat\",\"fields\":{\"base_url\":\"$MODEL_URL\",\"api_key\":\"$KEY\"}}")"
  expect_code 201 "create provider"; no_key "$TMP/body" "create response"
  pass "create openai_compat provider 201"

  out="$(api GET /providers)"; expect_code 200 "list"; no_key "$TMP/body" "provider list"
  [[ "$(jq -r '.providers[0].secretsSet.api_key' <<<"$out")" == "true" ]] || fail "secretsSet.api_key: $out"
  [[ "$(jq -r '.providers[0].fields.api_key // "none"' <<<"$out")" == "none" ]] || fail "key in fields: $out"
  pass "list shows secretsSet.api_key and no key"

  [[ -f "$CFG/config.yaml" ]] || fail "config.yaml not written"
  grep -q "$MODEL_URL" "$CFG/config.yaml" || fail "config.yaml lacks base_url"
  grep -q "$KEY" "$CFG/config.yaml" || fail "config.yaml lacks the key (same storage as /provider in astonish code)"
  pass "provider saved to config.yaml, as by /provider in astonish code"

  out="$(api POST /providers/test '{"name":"fake"}')"; expect_code 200 "test"
  [[ "$(jq -r .ok <<<"$out")" == "true" ]] || fail "test: $out"
  pass "connection test ok"
  out="$(api POST /providers/test "{\"type\":\"openai_compat\",\"fields\":{\"base_url\":\"$MODEL_URL\",\"api_key\":\"wrong\"}}")"; expect_code 200 "bad test"
  [[ "$(jq -r .ok <<<"$out")" == "false" ]] || fail "wrong key test: $out"
  pass "wrong key test reports ok:false"

  out="$(api GET /providers/fake/models)"; expect_code 200 "models"
  jq -e '.models[] | select(.id=="fake-a")' <<<"$out" >/dev/null || fail "models: $out"
  pass "models list fake-a"

  out="$(api PUT /config/default '{"provider":"fake","model":"fake-a"}')"; expect_code 200 "default"
  [[ "$(jq -r .configured <<<"$out")" == "true" && "$(jq -r .needsSetup <<<"$out")" == "false" ]] || fail "summary: $out"
  pass "default model saved, configured"

  api PUT /providers/fake "{\"fields\":{\"base_url\":\"$MODEL_URL\",\"api_key\":\"\"}}" >/dev/null; expect_code 200 "edit"
  out="$(api POST /providers/test '{"name":"fake"}')"
  [[ "$(jq -r .ok <<<"$out")" == "true" ]] || fail "test after blank edit: $out"
  pass "edit with an empty key keeps the stored key"

  local mode
  if [[ "$(uname)" == Darwin ]]; then mode="$(stat -f %Lp "$CFG/config.yaml")"; else mode="$(stat -c %a "$CFG/config.yaml")"; fi
  [[ "$mode" == 600 ]] || fail "config.yaml mode $mode, want 600"
  pass "config.yaml is owner-only (600)"

  # A draft for the same type but another base_url never gets the saved key.
  out="$(api POST /providers/test '{"name":"fake","type":"openai_compat","fields":{"base_url":"http://127.0.0.1:1"}}')"; expect_code 200 "draft other host"
  [[ "$(jq -r .ok <<<"$out")" == "false" ]] || fail "draft other host: $out"
  no_key "$TMP/body" "draft test for another host"
  pass "draft test against another base_url fails without the stored key"

  api DELETE /providers/fake >/dev/null; expect_code 204 "delete"
  out="$(api GET /config/summary)"
  [[ "$(jq -r .configured <<<"$out")" == "false" && "$(jq -r .needsSetup <<<"$out")" == "true" ]] || fail "summary after delete: $out"
  pass "delete 204, no longer configured"
}

# turn_text RID SID MESSAGE -> the SSE stream of one turn in $TMP/sse
turn_text() {
  curl -s -N --max-time 90 -X POST "${AUTH[@]}" -H 'Content-Type: application/json' \
    -d "$(jq -cn --arg m "$3" '{message:$m}')" "$BASE/repositories/$1/sessions/$2/turn" >"$TMP/sse" || true
  [[ "$(grep '^event: ' "$TMP/sse" | tail -n1)" == "event: done" ]] || fail "turn did not end with done: $(tail -c 2000 "$TMP/sse")"
}

mode_turn() {
  echo "==> turn"
  api POST /providers "{\"name\":\"fake\",\"type\":\"openai_compat\",\"fields\":{\"base_url\":\"$MODEL_URL\",\"api_key\":\"$KEY\"}}" >/dev/null
  [[ "$(code)" == 201 || "$(code)" == 409 ]] || fail "create provider: $(code) $(cat "$TMP/body")"
  api PUT /config/default '{"provider":"fake","model":"fake-a"}' >/dev/null; expect_code 200 "default fake-a"
  local repo rid sid
  repo="$TMP/turn-repo"; mkdir -p "$repo"
  git -C "$repo" init -q -b main && git -C "$repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init
  rid="$(api POST /repositories "$(jq -cn --arg p "$repo" '{path:$p}')" | jq -r .id)"; expect_code 201 "add repository"
  sid="$(api POST "/repositories/$rid/sessions" | jq -r .session.id)"; expect_code 201 "create session"
  pass "provider fake (fake-a), repository and session ready"

  turn_text "$rid" "$sid" "ping"
  grep -q "pong from fake-a" "$TMP/sse" || fail "turn 1 did not answer from fake-a: $(tail -c 2000 "$TMP/sse")"
  no_key "$TMP/sse" "turn stream"
  pass "turn answered 'pong from fake-a'"

  out="$(api PUT "/repositories/$rid/sessions/$sid/model" '{"provider":"fake","model":"fake-b"}')"; expect_code 200 "switch model"
  [[ "$(jq -r .model <<<"$out")" == "fake-b" ]] || fail "switch response: $out"
  # The switch belongs to this session only: the default stays fake-a.
  grep -q "default_model: fake-a" "$CFG/config.yaml" || fail "session switch changed the default: $(grep default_ "$CFG/config.yaml")"
  pass "live session switched to fake-b; default unchanged (fake-a)"
  turn_text "$rid" "$sid" "ping again"
  grep -q "pong from fake-b" "$TMP/sse" || fail "turn 2 did not answer from fake-b: $(tail -c 2000 "$TMP/sse")"
  pass "next turn answered 'pong from fake-b'"

  # A new session starts on the default, not on the other session's pick.
  local sid2
  sid2="$(api POST "/repositories/$rid/sessions" | jq -r .session.id)"; expect_code 201 "create second session"
  turn_text "$rid" "$sid2" "ping"
  grep -q "pong from fake-a" "$TMP/sse" || fail "new session did not start on the default fake-a: $(tail -c 2000 "$TMP/sse")"
  pass "new session answered 'pong from fake-a' (the default)"

  api POST /providers "{\"name\":\"fake2\",\"type\":\"openai_compat\",\"fields\":{\"base_url\":\"$MODEL_URL\",\"api_key\":\"$KEY\"}}" >/dev/null; expect_code 201 "second provider"
  turn_text "$rid" "$sid" "after settings change"
  grep -q "pong from fake-b" "$TMP/sse" || fail "turn after restart: $(tail -c 2000 "$TMP/sse")"
  grep -q "restarting session $sid for new settings" "$(LOG)" || fail "no restart logged"
  pass "idle stale child restarted for new settings; turn still answers"

  # A pasted image (1x1 PNG) reaches the model with the message.
  local png="iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
  curl -s -N --max-time 90 -X POST "${AUTH[@]}" -H 'Content-Type: application/json' \
    -d "$(jq -cn --arg d "$png" '{message:"what is in this image?",attachments:[{filename:"image-1.png",mimeType:"image/png",data:$d}]}')" \
    "$BASE/repositories/$rid/sessions/$sid/turn" >"$TMP/sse" || true
  grep -q "saw image" "$TMP/sse" || fail "pasted image did not reach the model: $(tail -c 1500 "$TMP/sse")"
  out="$(api GET "/repositories/$rid/sessions/$sid/history")"
  jq -e '[.messages[]? // .[]? | select(.type=="user") | .attachments[]? | select(.mimeType=="image/png")] | length > 0' <<<"$out" >/dev/null || fail "history lacks the image: $(head -c 600 <<<"$out")"
  pass "pasted image sent with the turn, seen by the model and kept in history"

  out="$(api GET "/repositories/$rid/sessions/$sid/permissions")"; expect_code 200 "permissions"
  [[ "$(jq -r .allFolders <<<"$out")" == "false" ]] || fail "permissions: $out"
  pass "session permissions: allFolders false"
}

mode_setup() {
  echo "==> setup"
  out="$(api GET /config/summary)"; expect_code 200 "summary"
  [[ "$(jq -r .needsSetup <<<"$out")" == "true" && "$(jq -r .configExists <<<"$out")" == "false" ]] || fail "fresh summary: $out"
  pass "fresh config: needsSetup true, no config.yaml"
  # The setup screen's sequence: create, test, list models, set the default.
  api POST /providers "{\"name\":\"setup-fake\",\"type\":\"openai_compat\",\"fields\":{\"base_url\":\"$MODEL_URL\",\"api_key\":\"$KEY\"}}" >/dev/null; expect_code 201 "create"
  out="$(api POST /providers/test '{"name":"setup-fake"}')"; [[ "$(jq -r .ok <<<"$out")" == "true" ]] || fail "test: $out"
  out="$(api GET /providers/setup-fake/models)"; jq -e '.models[] | select(.id=="fake-b")' <<<"$out" >/dev/null || fail "models: $out"
  out="$(api PUT /config/default '{"provider":"setup-fake","model":"fake-b"}')"; expect_code 200 "default"
  [[ "$(jq -r .needsSetup <<<"$out")" == "false" ]] || fail "after setup: $out"
  grep -q "default_provider: setup-fake" "$CFG/config.yaml" || fail "config.yaml default_provider"
  grep -q "default_model: fake-b" "$CFG/config.yaml" || fail "config.yaml default_model"
  pass "setup sequence: needsSetup false, config.yaml has the default"
  api DELETE /providers/setup-fake >/dev/null; expect_code 204 "cleanup"
}

mode_extensions() {
  echo "==> extensions"
  local secret="mcp-smoke-$(date +%s)-value" out
  # MCP: add, list (keys only), test error, disable, delete; built-in protected.
  out="$(api POST /settings/mcp "$(jq -cn --arg v "$secret" '{name:"smoke-mcp",transport:"stdio",command:"/nonexistent/mcp",args:["--flag"],env:[{key:"SMOKE_TOKEN",value:$v}]}')")"
  expect_code 201 "create MCP server"
  jq -e '.mcpServers["smoke-mcp"].command == "/nonexistent/mcp"' "$CFG/mcp_config.json" >/dev/null || fail "mcp_config.json: $(cat "$CFG/mcp_config.json")"
  out="$(api GET /settings/mcp)"; expect_code 200 "list MCP"
  jq -e '.servers[] | select(.name=="smoke-mcp" and .envKeys==["SMOKE_TOKEN"] and .enabled==true)' <<<"$out" >/dev/null || fail "list: $out"
  jq -e '.servers[] | select(.name=="codegraph" and .standard==true)' <<<"$out" >/dev/null || fail "built-in codegraph not listed: $out"
  ! grep -q "$secret" "$TMP/body" || fail "MCP list exposed an env value"
  pass "MCP server added to mcp_config.json; list shows only env keys"
  out="$(api POST /settings/mcp/smoke-mcp/test)"; expect_code 200 "test MCP"
  [[ "$(jq -r .status <<<"$out")" == "error" ]] && jq -r .error <<<"$out" | grep -q "/nonexistent/mcp" || fail "test result: $out"
  pass "Test reports an error naming the missing command"
  api PUT /settings/mcp/smoke-mcp '{"transport":"stdio","command":"/nonexistent/mcp","env":[{"key":"SMOKE_TOKEN","keep":true}]}' >/dev/null; expect_code 200 "edit MCP"
  [[ "$(jq -r '.mcpServers["smoke-mcp"].env.SMOKE_TOKEN' "$CFG/mcp_config.json")" == "$secret" ]] || fail "keep lost the env value"
  api POST /settings/mcp/smoke-mcp/enabled '{"enabled":false}' >/dev/null; expect_code 200 "disable MCP"
  jq -e '.mcpServers["smoke-mcp"].enabled == false' "$CFG/mcp_config.json" >/dev/null || fail "not disabled: $(cat "$CFG/mcp_config.json")"
  pass "edit kept the stored value; disable wrote enabled:false"
  api DELETE /settings/mcp/smoke-mcp >/dev/null; expect_code 204 "delete MCP"
  ! jq -e '.mcpServers["smoke-mcp"]' "$CFG/mcp_config.json" >/dev/null || fail "still present after delete"
  api DELETE /settings/mcp/codegraph >/dev/null; expect_code 409 "delete built-in"
  pass "MCP server deleted; built-in codegraph refused (409)"

  # Skills
  out="$(api POST /settings/skills '{"name":"demo","description":"Smoke demo"}')"; expect_code 201 "create skill"
  [[ -f "$CFG/skills/demo/SKILL.md" ]] || fail "SKILL.md not created: $out"
  out="$(api GET /settings/skills)"; jq -e '.skills[] | select(.name=="demo" and .source=="user")' <<<"$out" >/dev/null || fail "skills: $out"
  api GET /settings/skills/demo/content >/dev/null; expect_code 200 "skill content"; grep -q "Smoke demo" "$TMP/body" || fail "content"
  api DELETE /settings/skills/demo >/dev/null; expect_code 204 "delete skill"
  [[ ! -e "$CFG/skills/demo" ]] || fail "skill folder still exists"
  pass "skill demo created (user), read and deleted"

  # CodeGraph status for a repository.
  local repo rid
  repo="$TMP/ext-repo"; mkdir -p "$repo"
  rid="$(api POST /repositories "$(jq -cn --arg p "$repo" '{path:$p}')" | jq -r .id)"
  [[ "$(code)" == 201 ]] || fail "add repository: $(cat "$TMP/body")"
  out="$(api GET "/repositories/$rid/codegraph")"; expect_code 200 "codegraph status"
  [[ "$(jq -r .status <<<"$out")" =~ ^(none|unavailable)$ ]] || fail "codegraph status: $out"
  pass "repository codegraph status: $(jq -r .status <<<"$out") (Not indexed)"

  # Terminal theme and code intelligence.
  out="$(api PUT /settings/terminal-theme '{"id":"nord"}')"; expect_code 200 "terminal theme"
  jq -e '.theme_id == "nord"' "$CFG/code-ui-preferences.json" >/dev/null || fail "prefs: $(cat "$CFG/code-ui-preferences.json")"
  api PUT /settings/terminal-theme '{"id":"neon"}' >/dev/null; expect_code 400 "invalid theme"
  pass "terminal theme nord saved to code-ui-preferences.json"
  out="$(api PUT /settings/codeintel '{"builtinTools":false}')"; expect_code 200 "codeintel"
  [[ "$(jq -r .builtinTools <<<"$out")" == "false" ]] || fail "codeintel: $out"
  grep -A1 "^codeintel:" "$CFG/config.yaml" | grep -q "enabled: false" || fail "config.yaml codeintel: $(cat "$CFG/config.yaml")"
  pass "codeintel builtinTools false saved to config.yaml"

  # The open route accepts only the fixed folders.
  api POST /settings/open '{"target":"/etc"}' >/dev/null; expect_code 400 "open arbitrary path"
  pass "settings open refuses caller paths"
}

# Device-code sign-in needs GitHub/xAI; the engine has no production test
# hook, so its states are proven by the engine tests with injected flows.
mode_auth() {
  echo "==> auth"
  (cd "$ROOT" && go test ./pkg/desktop/engine -run AuthFlow -count=1) || fail "auth flow tests"
  (cd "$ROOT" && go test ./pkg/launcher -run DesktopSettingsDeviceAuth -count=1) || fail "launcher device auth tests"
  pass "device-code flows: done, failed, expired, cancelled, bad input"
}

# The webview calls the engine cross-origin (tauri://localhost), so every
# method it sends must pass the CORS preflight; curl without an Origin would
# not notice a missing method.
mode_cors() {
  echo "==> cors"
  local origin='tauri://localhost' hdr
  hdr="$(curl -s -D - -o /dev/null -X OPTIONS -H "Origin: $origin" -H 'Access-Control-Request-Method: PUT' "$BASE/config/default" | tr -d '\r')"
  head -n1 <<<"$hdr" | grep -q ' 204' || fail "PUT preflight status: $hdr"
  grep -i '^access-control-allow-methods:' <<<"$hdr" | grep -q 'PUT' || fail "PUT not allowed by the preflight: $hdr"
  pass "preflight for PUT from $origin: 204, PUT allowed"
  api POST /providers "{\"name\":\"corsfake\",\"type\":\"openai_compat\",\"fields\":{\"base_url\":\"$MODEL_URL\",\"api_key\":\"$KEY\"}}" >/dev/null
  expect_code 201 "create provider"
  hdr="$(curl -s -D - -o "$TMP/body" -X PUT "${AUTH[@]}" -H "Origin: $origin" -H 'Content-Type: application/json' \
    -d '{"provider":"corsfake","model":"fake-a"}' "$BASE/config/default" | tr -d '\r')"
  head -n1 <<<"$hdr" | grep -q ' 200' || fail "PUT /config/default with Origin: $hdr $(cat "$TMP/body")"
  grep -qi "^access-control-allow-origin: $origin\$" <<<"$hdr" || fail "no Allow-Origin on the PUT: $hdr"
  [[ "$(jq -r .defaultModel "$TMP/body")" == "fake-a" ]] || fail "default not set: $(cat "$TMP/body")"
  pass "PUT /config/default with Origin $origin: 200, default fake-a"
  api DELETE /providers/corsfake >/dev/null; expect_code 204 "delete provider"
}

run_mode() {
  case "$1" in
    cors) mode_cors ;;
    auth) mode_auth ;;
    extensions) mode_extensions ;;
    setup) mode_setup ;;
    providers) mode_providers ;;
    turn) mode_turn ;;
    *) echo "skip $1: not implemented yet" ;;
  esac
}

start_model
start_engine
if [[ "$MODE" == all ]]; then
  for m in "${IMPLEMENTED[@]}"; do run_mode "$m"; done
else
  run_mode "$MODE"
fi
echo "PASS settings smoke ($MODE)"

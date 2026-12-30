#!/usr/bin/env bash
# Live smoke test for the desktop local workbench (Astonish Desktop Phase 2):
# Files, Git, Ports, Services, Terminal and Open routes of `astonish desktop-engine` on
# a throwaway git repository with a local bare remote. No model is needed and
# the user's config is never touched.
#
# Usage: workbench.sh [files|git|ports|services|terminal|open|all]   (default: all)
set -euo pipefail

MODE="${1:-all}"
case "$MODE" in
  files|git|ports|services|terminal|open|all) ;;
  *) echo "usage: $0 [files|git|ports|services|terminal|open|all]"; exit 2 ;;
esac

for cmd in go jq curl git; do
  command -v "$cmd" >/dev/null || { echo "FAIL: $cmd is required"; exit 1; }
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP="$(mktemp -d)"
ENGINE_PID=""
EXTRA_PIDS=()

cleanup() {
  exec 7>&- 2>/dev/null || true
  for p in "${EXTRA_PIDS[@]:-}"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null || true; done
  if [[ -n "$ENGINE_PID" ]] && kill -0 "$ENGINE_PID" 2>/dev/null; then kill "$ENGINE_PID" 2>/dev/null || true; fi
  rm -rf "$TMP"
}
trap cleanup EXIT

LOGDIR="$TMP/cfg/astonish/logs"
fail() {
  echo "FAIL: $*"
  [[ -f "$LOGDIR/desktop-engine.log" ]] && tail -30 "$LOGDIR/desktop-engine.log"
  [[ -f "$TMP/engine.err" ]] && tail -20 "$TMP/engine.err"
  exit 1
}
pass() { echo "ok   $*"; }

export XDG_CONFIG_HOME="$TMP/cfg"
TOKEN="$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | xxd -p -c 64)"

echo "==> building astonish"
(cd "$ROOT" && go build -o "$TMP/astonish" .)
BIN="$TMP/astonish"

# A repository with one commit and a bare origin.
BARE="$TMP/origin.git"
REPO="$TMP/work-repo"
git init -q --bare -b main "$BARE"
mkdir -p "$REPO"
git -C "$REPO" init -q -b main
git -C "$REPO" config user.name "Smoke Tester"
git -C "$REPO" config user.email "smoke@example.test"
git -C "$REPO" config commit.gpgsign false
printf '# Smoke repo\n' >"$REPO/README.md"
git -C "$REPO" add README.md
git -C "$REPO" commit -q -m init
git -C "$REPO" remote add origin "$BARE"
REPO="$(cd "$REPO" && pwd -P)"

ENGINE_BASE=""
ENGINE_PORT=""
start_engine() {
  local efifo="$TMP/engine.fifo"
  mkfifo "$efifo"
  "$BIN" desktop-engine <"$efifo" >"$TMP/engine.out" 2>"$TMP/engine.err" &
  ENGINE_PID=$!
  exec 7>"$efifo"
  printf '%s\n' "$TOKEN" >&7
  for _ in $(seq 1 100); do
    [[ -s "$TMP/engine.out" ]] && break
    kill -0 "$ENGINE_PID" 2>/dev/null || fail "engine exited: $(cat "$TMP/engine.err")"
    sleep 0.1
  done
  local line
  line="$(head -n1 "$TMP/engine.out")"
  [[ "$(jq -r .event <<<"$line")" == "ready" ]] || fail "bad engine ready line: $line"
  ENGINE_PORT="$(jq -r .port <<<"$line")"
  ENGINE_BASE="http://127.0.0.1:$ENGINE_PORT/local/v1"
}

ereq() { # ereq METHOD PATH [curl args...] -> body on stdout, status in $TMP/estatus
  local method="$1" path="$2"; shift 2
  curl -s --max-time 60 -X "$method" -o "$TMP/ebody" -w '%{http_code}' \
    -H "Authorization: Bearer $TOKEN" "$@" "$ENGINE_BASE$path" >"$TMP/estatus" || true
  cat "$TMP/ebody"
}
estatus() { cat "$TMP/estatus"; }
jpost() { ereq POST "$1" -H 'Content-Type: application/json' -d "$2"; }

start_engine
pass "engine ready"
body="$(jpost /repositories "$(jq -cn --arg p "$REPO" '{path:$p}')")"
[[ "$(estatus)" == "201" ]] || fail "add repository: $(estatus) $body"
RID="$(jq -r .id <<<"$body")"
body="$(ereq POST "/repositories/$RID/sessions")"
[[ "$(estatus)" == "201" ]] || fail "create session: $(estatus) $body"
SID="$(jq -r .session.id <<<"$body")"
S="/repositories/$RID/sessions/$SID"
pass "repository added and session created ($SID)"

run_files() {
  echo "==> files"
  local body
  body="$(ereq GET "$S/files")"
  [[ "$(estatus)" == "200" ]] || fail "files: $(estatus) $body"
  jq -e '.entries | any(.name == "README.md")' <<<"$body" >/dev/null || fail "README.md not listed: $body"
  jq -e '.entries | any(.name == ".git") | not' <<<"$body" >/dev/null || fail ".git listed: $body"
  pass "listing contains README.md, hides .git"
  body="$(ereq GET "$S/files/content?path=README.md")"
  [[ "$(estatus)" == "200" && "$body" == "# Smoke repo" ]] || fail "content: $(estatus) $body"
  pass "README.md content 200"
  ereq GET "$S/files?path=../etc" >/dev/null
  [[ "$(estatus)" == "400" || "$(estatus)" == "403" ]] || fail "../etc: $(estatus), want 400/403"
  pass "../etc -> $(estatus)"
  printf '\x00\x01binary' >"$REPO/blob.bin"
  ereq GET "$S/files/content?path=blob.bin" >/dev/null
  [[ "$(estatus)" == "415" ]] || fail "binary: $(estatus), want 415"
  rm -f "$REPO/blob.bin"
  pass "binary -> 415"
  curl -s -o /dev/null -w '%{http_code}' "$ENGINE_BASE$S/files" >"$TMP/estatus" || true
  [[ "$(estatus)" == "401" ]] || fail "no token: $(estatus), want 401"
  pass "no token -> 401"
}

run_git() {
  echo "==> git"
  local body
  printf 'smoke change\n' >"$REPO/smoke.txt"
  body="$(ereq GET "$S/git/changes")"
  [[ "$(estatus)" == "200" ]] || fail "changes: $(estatus) $body"
  jq -e '.repo == true and .branch == "main" and (.changes | any(.path == "smoke.txt"))' <<<"$body" >/dev/null || fail "smoke.txt not in changes: $body"
  pass "changes lists smoke.txt"
  body="$(ereq GET "$S/git/diff?path=smoke.txt&staged=0")"
  grep -q '+smoke change' <<<"$body" || fail "diff: $(estatus) $body"
  pass "diff of an untracked file"
  body="$(jpost "$S/git/stage" '{"paths":["smoke.txt"]}')"
  [[ "$(estatus)" == "200" ]] && jq -e '.changes | any(.path == "smoke.txt" and .index == "A")' <<<"$body" >/dev/null || fail "stage: $(estatus) $body"
  pass "stage"
  body="$(jpost "$S/git/commit" '{"message":"Smoke commit"}')"
  [[ "$(estatus)" == "200" && "$(jq -r '.changes | length' <<<"$body")" == "0" ]] || fail "commit: $(estatus) $body"
  body="$(ereq GET "$S/git/log")"
  [[ "$(jq -r '.[0].subject' <<<"$body")" == "Smoke commit" && "$(jq -r '.[0].author' <<<"$body")" == "Smoke Tester" ]] || fail "log: $body"
  pass "commit with the user's identity, visible in log"
  body="$(jpost "$S/git/push" '{}')"
  [[ "$(estatus)" == "200" ]] || fail "push: $(estatus) $body"
  grep -q "Published main" <<<"$(jq -r .message <<<"$body")" || fail "push message: $body"
  git -C "$BARE" log --format=%s main | grep -qx "Smoke commit" || fail "bare remote lacks the commit"
  pass "push publishes main; the remote has the commit"
  body="$(jpost "$S/git/pull" '{}')"
  [[ "$(estatus)" == "200" && "$(jq -r .message <<<"$body")" == "Already up to date" ]] || fail "pull: $(estatus) $body"
  pass "pull"
  body="$(jpost "$S/git/stage" '{"paths":["../../etc/passwd"]}')"
  [[ "$(estatus)" == "400" ]] || fail "stage outside: $(estatus) $body"
  pass "stage outside the folder -> 400"
}

run_ports() {
  echo "==> ports"
  command -v python3 >/dev/null || fail "python3 is required for the ports smoke"
  local port=8765 body
  if curl -s -o /dev/null "http://127.0.0.1:$port/"; then fail "port $port is already in use"; fi
  (cd "$REPO" && exec python3 -m http.server "$port" --bind 127.0.0.1 >/dev/null 2>&1) &
  local srv=$!
  EXTRA_PIDS+=("$srv")
  local ok=0
  for _ in $(seq 1 100); do
    body="$(ereq GET "$S/ports")"
    if [[ "$(estatus)" == "200" ]] && jq -e --argjson p "$port" '.status == "ok" and (.ports | any(.port == $p and .url == ("http://localhost:" + ($p|tostring))))' <<<"$body" >/dev/null; then
      ok=1; break
    fi
    sleep 0.1
  done
  [[ "$ok" == "1" ]] || fail "port $port not listed within 10s: $(estatus) $body"
  pass "python3 -m http.server $port started in the repo is listed"
  kill "$srv" 2>/dev/null || true
  wait "$srv" 2>/dev/null || true
  for _ in $(seq 1 50); do
    body="$(ereq GET "$S/ports")"
    jq -e --argjson p "$port" '.ports | any(.port == $p) | not' <<<"$body" >/dev/null && break
    sleep 0.1
  done
  jq -e --argjson p "$port" '.ports | any(.port == $p) | not' <<<"$body" >/dev/null || fail "port $port still listed after the server stopped: $body"
  pass "stopped server disappears from the list"
}

run_services() {
  echo "==> services"
  command -v make >/dev/null || fail "make is required for the services smoke"
  command -v python3 >/dev/null || fail "python3 is required for the services smoke"
  local port=8766 body i
  if curl -s -o /dev/null "http://127.0.0.1:$port/"; then fail "port $port is already in use"; fi
  # Before any target ran here, listing must not evaluate the Makefile.
  rm -f "$REPO/.evaluated"
  printf 'X := $(shell touch %s/.evaluated)\nlint: ## Lint\n\t@true\n' "$REPO" >"$REPO/Makefile"
  body="$(ereq GET "$S/make/targets")"
  [[ "$(estatus)" == "200" ]] && jq -e '[.targets[].name] == ["lint"] and .targets[0].description == "Lint"' <<<"$body" >/dev/null \
    || fail "untrusted targets: $(estatus) $body"
  [[ ! -e "$REPO/.evaluated" ]] || fail "listing an untrusted folder ran the Makefile's \$(shell ...)"
  pass "listing targets of an untrusted folder does not run its \$(shell ...)"
  printf 'hello: ## Say hello\n\t@echo hello-from-make\nserve: ## Serve the folder\n\tpython3 -m http.server %s --bind 127.0.0.1\n' "$port" >"$REPO/Makefile"
  body="$(ereq GET "$S/make/targets")"
  [[ "$(estatus)" == "200" ]] && jq -e '.hasMakefile and .makeAvailable and .file == "Makefile" and ([.targets[].name] == ["hello","serve"]) and .targets[0].description == "Say hello"' <<<"$body" >/dev/null \
    || fail "targets: $(estatus) $body"
  pass "Makefile targets listed with descriptions"
  body="$(ereq POST "$S/make/targets/hello/run")"
  [[ "$(estatus)" == "202" ]] || fail "run hello: $(estatus) $body"
  for i in $(seq 1 100); do
    body="$(ereq GET "$S/make/targets")"
    jq -e '.targets[] | select(.name=="hello") | .service.status == "exited" and .service.exitCode == 0' <<<"$body" >/dev/null && break
    sleep 0.1
  done
  jq -e '.targets[] | select(.name=="hello") | .service.exitCode == 0' <<<"$body" >/dev/null || fail "hello did not finish: $body"
  body="$(ereq GET "$S/services/mk-hello/logs?tail=20")"
  jq -e '.log | contains("hello-from-make")' <<<"$body" >/dev/null || fail "hello log: $body"
  pass "task target runs on this computer, exits 0 and its log is shown"
  # Two quick Runs of serve: one process, one mk-serve.
  local c1 c2
  curl -s --max-time 60 -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $TOKEN" "$ENGINE_BASE$S/make/targets/serve/run" >"$TMP/run1" &
  local r1=$!
  curl -s --max-time 60 -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $TOKEN" "$ENGINE_BASE$S/make/targets/serve/run" >"$TMP/run2" &
  local r2=$!
  wait "$r1" "$r2" || true
  c1="$(cat "$TMP/run1")"; c2="$(cat "$TMP/run2")"
  [[ "$c1" == "202" || "$c2" == "202" ]] || fail "double run serve: $c1 $c2"
  [[ "$c1" =~ ^(202|409)$ && "$c2" =~ ^(202|409)$ ]] || fail "double run serve: $c1 $c2 (want 202 and 202/409)"
  for i in $(seq 1 100); do
    body="$(ereq GET "$S/make/targets")"
    jq -e --argjson p "$port" '.targets[] | select(.name=="serve") | .service.status == "running" and .service.port == $p' <<<"$body" >/dev/null && break
    sleep 0.1
  done
  jq -e --argjson p "$port" '.targets[] | select(.name=="serve") | .service.port == $p' <<<"$body" >/dev/null || fail "serve port not shown: $body"
  curl -fs -o /dev/null "http://127.0.0.1:$port/" || fail "served page not reachable"
  body="$(ereq GET "$S/services")"
  jq -e '[.services[] | select(.name=="mk-serve")] | length == 1' <<<"$body" >/dev/null || fail "mk-serve listed more than once: $body"
  local servers
  servers="$(pgrep -f "http.server $port" | wc -l | tr -d ' ')"
  [[ "$servers" == "1" ]] || fail "double run started $servers servers"
  pass "double Run starts one mk-serve; the server answers on port $port"
  body="$(ereq POST "$S/services/mk-serve/stop")"
  [[ "$(estatus)" == "200" ]] && jq -e '.service.status == "stopped"' <<<"$body" >/dev/null || fail "stop: $(estatus) $body"
  if curl -s -o /dev/null "http://127.0.0.1:$port/"; then fail "server still answers after stop"; fi
  pass "Stop ends the whole process tree (make and the server)"
  # A grandchild that leaves the process group and keeps the output pipe
  # open must not make Stop hang.
  printf 'stuck:\n\tpython3 -c '"'"'import os,time; os.setsid() if os.fork()==0 else None; time.sleep(60)'"'"'\n' >"$REPO/Makefile"
  body="$(ereq POST "$S/make/targets/stuck/run")"
  [[ "$(estatus)" == "202" ]] || fail "run stuck: $(estatus) $body"
  sleep 0.5
  local t0 t1
  t0="$(date +%s)"
  body="$(ereq POST "$S/services/mk-stuck/stop")"
  t1="$(date +%s)"
  pkill -f 'os.setsid() if os.fork()==0' 2>/dev/null || true
  [[ "$(estatus)" == "200" ]] && jq -e '.service.status == "stopped"' <<<"$body" >/dev/null || fail "stop stuck: $(estatus) $body"
  (( t1 - t0 < 8 )) || fail "Stop of stuck took $((t1 - t0))s"
  pass "Stop of a target whose child keeps stdout open returns in $((t1 - t0))s"
  rm -f "$REPO/Makefile" "$REPO/.evaluated"
}

run_terminal() {
  echo "==> terminal"
  local ws="ws://127.0.0.1:$ENGINE_PORT/local/v1$S/terminal"
  (cd "$ROOT" && go run ./tests/desktopsmoke/wsprobe -url "$ws?token=$TOKEN" -origin tauri://localhost \
    -send 'echo ASTONISH_SMOKE_""TERM; echo "CWD=$(pwd -P)"\n' -expect "CWD=$REPO" -timeout 20s) || fail "terminal did not run in $REPO"
  pass "terminal runs the login shell in the session folder"
  if (cd "$ROOT" && go run ./tests/desktopsmoke/wsprobe -url "$ws" -origin tauri://localhost -expect x -timeout 5s) 2>"$TMP/ws.err"; then
    fail "terminal without token connected"
  fi
  grep -q "status 401" "$TMP/ws.err" || fail "terminal without token: $(cat "$TMP/ws.err")"
  pass "terminal without token -> 401"
  if (cd "$ROOT" && go run ./tests/desktopsmoke/wsprobe -url "$ws?token=$TOKEN" -origin https://evil.example -expect x -timeout 5s) 2>"$TMP/ws.err"; then
    fail "terminal from a foreign origin connected"
  fi
  grep -q "status 403" "$TMP/ws.err" || fail "terminal foreign origin: $(cat "$TMP/ws.err")"
  pass "terminal from a foreign Origin -> 403"
}

run_open() {
  echo "==> open"
  jpost "$S/open" '{"target":"finder","path":"../x"}' >/dev/null
  [[ "$(estatus)" == "400" || "$(estatus)" == "403" ]] || fail "open ../x: $(estatus), want 400/403"
  pass "open ../x -> $(estatus)"
  jpost "$S/open" '{"target":"browser","url":"http://example.com"}' >/dev/null
  [[ "$(estatus)" == "400" ]] || fail "open remote url: $(estatus), want 400"
  pass "open non-local URL -> 400"
}

case "$MODE" in
  files) run_files ;;
  git) run_git ;;
  ports) run_ports ;;
  services) run_services ;;
  terminal) run_terminal ;;
  open) run_open ;;
  all) run_files; run_git; run_ports; run_services; run_terminal; run_open ;;
esac

exec 7>&-
for _ in $(seq 1 50); do kill -0 "$ENGINE_PID" 2>/dev/null || break; sleep 0.1; done
wait "$ENGINE_PID" 2>/dev/null || true
ENGINE_PID=""
echo "PASS: desktop workbench smoke ($MODE)"

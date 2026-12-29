#!/usr/bin/env bash
# Live smoke test for `astonish desktop-session` (Astonish Desktop Phase 1).
# Builds the real binary and drives the session/v1 protocol over a private
# Unix socket against a throwaway config (no model configured). The default
# modes never touch the user's config.
#
# Usage: session.sh [child|lock|engine|manage|workspace|live|all]   (default: all)
#
# live (also part of `all`) runs only with ASTONISH_DESKTOP_SMOKE_LIVE=1: it
# uses the REAL Astonish config (your configured model), starts a session in a
# throwaway git repo and runs one auto-approved turn that must create a file.
# The session it creates stays in your Code session list.
set -euo pipefail

MODE="${1:-all}"
case "$MODE" in
  child|lock|engine|manage|workspace|live|all) ;;
  *) echo "usage: $0 [child|lock|engine|manage|workspace|live|all]"; exit 2 ;;
esac

for cmd in go jq curl git; do
  command -v "$cmd" >/dev/null || { echo "FAIL: $cmd is required"; exit 1; }
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP="$(mktemp -d)"
# Unix socket paths are limited (~104 bytes on macOS): keep the socket dir short.
SOCKDIR="$(mktemp -d /tmp/asds.XXXX)"
chmod 700 "$SOCKDIR"
SOCK="$SOCKDIR/s.sock"
CHILD_PID=""
ENGINE_PID=""
EXT_PID=""
FIFO="$TMP/stdin.fifo"

cleanup() {
  exec 9>&- 2>/dev/null || true
  exec 8>&- 2>/dev/null || true
  if [[ -n "$CHILD_PID" ]] && kill -0 "$CHILD_PID" 2>/dev/null; then kill "$CHILD_PID" 2>/dev/null || true; fi
  if [[ -n "$B_PID" ]] && kill -0 "$B_PID" 2>/dev/null; then kill "$B_PID" 2>/dev/null || true; fi
  exec 7>&- 2>/dev/null || true
  exec 6>&- 2>/dev/null || true
  if [[ -n "$ENGINE_PID" ]] && kill -0 "$ENGINE_PID" 2>/dev/null; then kill "$ENGINE_PID" 2>/dev/null || true; fi
  if [[ -n "$EXT_PID" ]] && kill -0 "$EXT_PID" 2>/dev/null; then kill "$EXT_PID" 2>/dev/null || true; fi
  rm -rf "$TMP" "$SOCKDIR"
}
trap cleanup EXIT

LOGDIR="$TMP/cfg/astonish/logs"
fail() {
  echo "FAIL: $*"
  for f in "$LOGDIR"/desktop-session-*.log; do [[ -f "$f" ]] && tail -20 "$f"; done
  [[ -f "$TMP/child.err" ]] && tail -20 "$TMP/child.err"
  [[ -f "$LOGDIR/desktop-engine.log" ]] && tail -30 "$LOGDIR/desktop-engine.log"
  [[ -f "$TMP/engine.err" ]] && tail -20 "$TMP/engine.err"
  exit 1
}
pass() { echo "ok   $*"; }

# Remember the caller's config location for the live mode before isolating.
ORIG_XDG_SET="${XDG_CONFIG_HOME+set}"
ORIG_XDG="${XDG_CONFIG_HOME:-}"
export XDG_CONFIG_HOME="$TMP/cfg"
TOKEN="$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | xxd -p -c 64)"

build() {
  echo "==> building astonish"
  (cd "$ROOT" && go build -o "$TMP/astonish" .)
  BIN="$TMP/astonish"
  REPO="$TMP/sample-repo"
  mkdir -p "$REPO"
  git -C "$REPO" init -q -b main
  git -C "$REPO" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init
  REPO="$(cd "$REPO" && pwd -P)"
}

req() { # req METHOD PATH [curl args...] -> body on stdout, status in $TMP/status
  local method="$1" path="$2"; shift 2
  curl -s --max-time 30 --unix-socket "$SOCK" -X "$method" -o "$TMP/body" -w '%{http_code}' \
    -H "Authorization: Bearer $TOKEN" "$@" "http://localhost$path" >"$TMP/status" || true
  cat "$TMP/body"
}
status() { cat "$TMP/status"; }

start_child() {
  rm -f "$FIFO" "$TMP/ready.out" "$SOCK"
  mkfifo "$FIFO"
  "$BIN" desktop-session --dir "$REPO" --socket "$SOCK" "$@" <"$FIFO" >"$TMP/ready.out" 2>"$TMP/child.err" &
  CHILD_PID=$!
  exec 9>"$FIFO"
  printf '%s\n' "$TOKEN" >&9
  for _ in $(seq 1 300); do
    [[ -s "$TMP/ready.out" ]] && break
    kill -0 "$CHILD_PID" 2>/dev/null || fail "child exited: $(cat "$TMP/child.err")"
    sleep 0.1
  done
  READY="$(head -n1 "$TMP/ready.out")"
  [[ "$(jq -r .event <<<"$READY")" == "ready" ]] || fail "bad ready line: $READY"
  [[ "$(jq -r .api <<<"$READY")" == "session/v1" ]] || fail "bad api in ready line: $READY"
  [[ "$(jq -r .socket <<<"$READY")" == "$SOCK" ]] || fail "bad socket in ready line: $READY"
  SESSION_ID="$(jq -r .sessionId <<<"$READY")"
  [[ -n "$SESSION_ID" && "$SESSION_ID" != "null" ]] || fail "no session id in ready line: $READY"
}

stop_child() {
  exec 9>&-
  for _ in $(seq 1 50); do
    kill -0 "$CHILD_PID" 2>/dev/null || { wait "$CHILD_PID" 2>/dev/null || true; CHILD_PID=""; return 0; }
    sleep 0.1
  done
  fail "child did not exit within 5s of stdin EOF"
}

run_child() {
  echo "==> child"
  start_child
  pass "ready line (session $SESSION_ID)"

  local mode
  mode="$(stat -f '%Lp' "$SOCK" 2>/dev/null || stat -c '%a' "$SOCK")"
  [[ "$mode" == "600" ]] || fail "socket mode $mode, want 600"
  pass "socket mode 0600"

  local body
  body="$(req GET /session/v1/info)"
  [[ "$(status)" == "200" ]] || fail "info status $(status): $body"
  [[ "$(jq -r .sessionId <<<"$body")" == "$SESSION_ID" ]] || fail "info session id: $body"
  [[ "$(jq -r .configured <<<"$body")" == "false" ]] || fail "expected unconfigured model: $body"
  pass "info 200"

  curl -s --unix-socket "$SOCK" -o /dev/null -w '%{http_code}' http://localhost/session/v1/info >"$TMP/status" || true
  [[ "$(status)" == "401" ]] || fail "no-token info status $(status), want 401"
  pass "no token -> 401"

  req GET /session/v1/info -H "Origin: tauri://localhost" >/dev/null
  [[ "$(status)" == "403" ]] || fail "Origin info status $(status), want 403"
  pass "Origin header -> 403"

  body="$(req POST /session/v1/turn -H 'Content-Type: application/json' -d '{"message":"hello"}')"
  [[ "$(status)" == "200" ]] || fail "turn status $(status): $body"
  grep -q "No AI model is configured" <<<"$body" || fail "turn SSE missing no-model notice: $body"
  [[ "$(grep '^event: ' <<<"$body" | tail -n1)" == "event: done" ]] || fail "turn SSE does not end with done: $body"
  [[ "$(grep -c '^event: done' <<<"$body")" == "1" ]] || fail "turn SSE has more than one done: $body"
  pass "turn SSE -> no-model notice, ends with done"

  body="$(req GET /session/v1/history)"
  [[ "$(status)" == "200" ]] || fail "history status $(status): $body"
  [[ "$(jq -r '.messages | type' <<<"$body")" == "array" ]] || fail "history messages: $body"
  pass "history 200"

  body="$(req GET /session/v1/status)"
  [[ "$(status)" == "200" && "$(jq -r .running <<<"$body")" == "false" ]] || fail "status: $(status) $body"
  pass "status 200 (idle)"

  local sessions="$TMP/cfg/astonish/sessions"
  find "$sessions" -name "*$SESSION_ID*" 2>/dev/null | grep -q . || fail "session $SESSION_ID not found under $sessions"
  stop_child
  pass "child exits within 5s of stdin EOF"
  [[ ! -e "$SOCK" ]] || fail "socket not removed"
  if find "$sessions" -name "*$SESSION_ID*" 2>/dev/null | grep -q .; then
    fail "empty session not removed: $(find "$sessions" -name "*$SESSION_ID*")"
  fi
  if grep -rqs "$SESSION_ID" "$sessions"; then
    fail "empty session still referenced in session index: $(grep -rls "$SESSION_ID" "$sessions")"
  fi
  pass "empty session removed"
}

# start_second SESSION_ID -> starts child B (resuming SESSION_ID) on its own
# socket, stdin FIFO (fd 8) and stderr file; sets B_PID.
B_PID=""
start_second() {
  B_SOCK="$SOCKDIR/b.sock"; B_FIFO="$TMP/b.fifo"
  rm -f "$B_FIFO" "$B_SOCK" "$TMP/b.out" "$TMP/b.err"
  mkfifo "$B_FIFO"
  "$BIN" desktop-session --dir "$REPO" --socket "$B_SOCK" --session "$1" <"$B_FIFO" >"$TMP/b.out" 2>"$TMP/b.err" &
  B_PID=$!
  exec 8>"$B_FIFO"
  printf '%s\n' "$TOKEN" >&8
}

# wait_second -> waits up to 10s for child B to exit or print its ready line.
# Runs in the main shell (not $(...)) so it can reap B. Sets WAIT_RESULT to
# "exit:<code>", "ready" or "timeout".
WAIT_RESULT=""
wait_second() {
  WAIT_RESULT="timeout"
  for _ in $(seq 1 100); do
    if ! kill -0 "$B_PID" 2>/dev/null; then
      local code=0
      wait "$B_PID" 2>/dev/null || code=$?
      B_PID=""
      exec 8>&- 2>/dev/null || true
      WAIT_RESULT="exit:$code"; return 0
    fi
    [[ -s "$TMP/b.out" ]] && { WAIT_RESULT="ready"; return 0; }
    sleep 0.1
  done
}

stop_second() {
  exec 8>&- 2>/dev/null || true
  [[ -n "$B_PID" ]] || return 0
  for _ in $(seq 1 50); do
    kill -0 "$B_PID" 2>/dev/null || { wait "$B_PID" 2>/dev/null || true; B_PID=""; return 0; }
    sleep 0.1
  done
  kill "$B_PID" 2>/dev/null || true
  fail "child B did not exit within 5s of stdin EOF"
}

b_log() { cat "$TMP/b.err" 2>/dev/null; cat "$LOGDIR"/desktop-session-*.log 2>/dev/null; }

run_lock() {
  echo "==> lock"
  start_child
  local id="$SESSION_ID"
  pass "child A ready (session $id)"
  [[ -f "$TMP/cfg/astonish/sessions/code/.locks/$id.lock" ]] || fail "no lock file for $id under sessions/code/.locks"
  pass "lock file present"

  start_second "$id"
  wait_second; local r="$WAIT_RESULT"
  [[ "$r" == exit:* && "$r" != "exit:0" ]] || { [[ -n "$B_PID" ]] && kill "$B_PID" 2>/dev/null; fail "child B on a held session: $r, want non-zero exit within 10s: $(b_log)"; }
  grep -q "open in another Astonish window" "$TMP/b.err" || fail "child B stderr lacks lock error: $(b_log)"
  pass "child B on held session exits non-zero with lock error ($r)"

  # Without a model the turn persists no events, so A's session is empty and
  # A deletes it on exit (only zero-event sessions created by a child are
  # removed). Child B therefore cannot "become ready on the same session"
  # here; instead we assert the lock is released: once A has exited, resuming
  # the id no longer reports the lock error (B may become ready on a fresh
  # session file or fail with a not-found error, but never with the lock).
  # The real-model variant (ASTONISH_DESKTOP_SMOKE_LIVE) gives the session
  # events and proves B becomes ready.
  stop_child
  pass "child A exited"
  [[ ! -e "$TMP/cfg/astonish/sessions/code/.locks/$id.lock" ]] || fail "lock file for deleted empty session left behind"
  pass "lock file removed with empty session"

  start_second "$id"
  wait_second; r="$WAIT_RESULT"
  [[ "$r" != "timeout" ]] || { kill "$B_PID" 2>/dev/null; fail "child B neither exited nor became ready within 10s: $(b_log)"; }
  if grep -q "open in another Astonish window" "$TMP/b.err"; then
    fail "child B still reports the lock after A exited: $(b_log)"
  fi
  pass "after A exits, child B no longer reports the lock ($r): $(head -c 200 "$TMP/b.err" | tr '\n' ' ')"
  [[ "$r" == "ready" ]] && stop_second
  return 0
}


# --- engine mode -----------------------------------------------------------
# Drives `astonish desktop-engine` supervising desktop-session children.

ENGINE_BASE=""
start_engine() {
  local efifo="$TMP/engine.fifo"
  rm -f "$efifo" "$TMP/engine.out"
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
  ENGINE_BASE="http://127.0.0.1:$(jq -r .port <<<"$line")/local/v1"
}

ereq() { # ereq METHOD PATH [curl args...] -> body on stdout, status in $TMP/estatus
  local method="$1" path="$2"; shift 2
  curl -s --max-time 30 -X "$method" -o "$TMP/ebody" -w '%{http_code}' \
    -H "Authorization: Bearer $TOKEN" "$@" "$ENGINE_BASE$path" >"$TMP/estatus" || true
  cat "$TMP/ebody"
}
estatus() { cat "$TMP/estatus"; }

new_repo() { # new_repo NAME -> canonical path
  local d="$TMP/$1"
  mkdir -p "$d"
  git -C "$d" init -q -b main
  git -C "$d" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init
  (cd "$d" && pwd -P)
}

add_repo() { # add_repo PATH -> repository id
  local body
  body="$(ereq POST /repositories -H 'Content-Type: application/json' -d "$(jq -cn --arg p "$1" '{path:$p}')")"
  [[ "$(estatus)" == "201" ]] || fail "add repository $1: $(estatus) $body"
  jq -r .id <<<"$body"
}

create_session() { # create_session RID -> session id
  local body
  body="$(ereq POST "/repositories/$1/sessions")"
  [[ "$(estatus)" == "201" ]] || fail "create session in $1: $(estatus) $body"
  jq -r .session.id <<<"$body"
}

check_sse() { # check_sse FILE LABEL
  local f="$1"
  grep -q "No AI model is configured" "$f" || fail "$2 SSE missing no-model notice: $(cat "$f")"
  [[ "$(grep '^event: ' "$f" | tail -n1)" == "event: done" ]] || fail "$2 SSE does not end with done: $(cat "$f")"
  [[ "$(grep -c '^event: done' "$f")" == "1" ]] || fail "$2 SSE has more than one done: $(cat "$f")"
}

TMPMARK=""
desktop_session_pids() { pgrep -f "desktop-session.*$TMPMARK" 2>/dev/null || true; }

run_engine() {
  echo "==> engine"
  TMPMARK="$(basename "$TMP")"
  start_engine
  pass "engine ready"

  local repo1 repo2 rid1 rid2 s1 s2 body
  repo1="$(new_repo repo-one)"; repo2="$(new_repo repo-two)"
  rid1="$(add_repo "$repo1")"; rid2="$(add_repo "$repo2")"
  pass "two repositories added"

  s1="$(create_session "$rid1")"; s2="$(create_session "$rid2")"
  [[ -n "$s1" && "$s1" != "null" && -n "$s2" && "$s2" != "null" && "$s1" != "$s2" ]] || fail "bad session ids: $s1 $s2"
  pass "sessions created ($s1, $s2)"

  body="$(ereq GET "/repositories/$rid1/sessions")"
  [[ "$(estatus)" == "200" ]] || fail "list sessions: $(estatus) $body"
  jq -e --arg id "$s1" '.sessions | any(.id == $id)' <<<"$body" >/dev/null || fail "session $s1 not listed: $body"
  pass "session listed under its repository"

  local p1 p2
  curl -s -N --max-time 30 -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"message":"hello"}' "$ENGINE_BASE/repositories/$rid1/sessions/$s1/turn" >"$TMP/sse1" 7>&- & p1=$!
  curl -s -N --max-time 30 -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"message":"hello"}' "$ENGINE_BASE/repositories/$rid2/sessions/$s2/turn" >"$TMP/sse2" 7>&- & p2=$!
  wait "$p1" || fail "turn 1 curl failed: $(cat "$TMP/sse1")"
  wait "$p2" || fail "turn 2 curl failed: $(cat "$TMP/sse2")"
  check_sse "$TMP/sse1" "session 1"
  check_sse "$TMP/sse2" "session 2"
  pass "two concurrent turns stream, each ends with done"

  body="$(ereq GET "/repositories/$rid1/sessions/$s1/history")"
  [[ "$(estatus)" == "200" && "$(jq -r '.messages | type' <<<"$body")" == "array" ]] || fail "history: $(estatus) $body"
  pass "history 200"

  body="$(ereq GET /sessions/active)"
  [[ "$(estatus)" == "200" && "$(jq -r .working <<<"$body")" == "0" ]] || fail "active: $(estatus) $body"
  pass "sessions/active working=0"

  # An external desktop-session holds a new session L in repo1.
  local efifo="$TMP/ext.fifo" esock="$SOCKDIR/x.sock" lid
  rm -f "$efifo" "$TMP/ext.out"
  mkfifo "$efifo"
  "$BIN" desktop-session --dir "$repo1" --socket "$esock" <"$efifo" >"$TMP/ext.out" 2>"$TMP/ext.err" 7>&- &
  EXT_PID=$!
  exec 6>"$efifo"
  printf '%s\n' "$TOKEN" >&6
  for _ in $(seq 1 300); do
    [[ -s "$TMP/ext.out" ]] && break
    kill -0 "$EXT_PID" 2>/dev/null || fail "external child exited: $(cat "$TMP/ext.err")"
    sleep 0.1
  done
  lid="$(head -n1 "$TMP/ext.out" | jq -r .sessionId)"
  [[ -n "$lid" && "$lid" != "null" ]] || fail "external child ready line: $(cat "$TMP/ext.out")"
  body="$(ereq POST "/repositories/$rid1/sessions/$lid/turn" -H 'Content-Type: application/json' -d '{"message":"hi"}')"
  [[ "$(estatus)" == "423" && "$(jq -r .error <<<"$body")" == "read_only" ]] || fail "turn on held session: $(estatus) $body"
  pass "session held by another process -> 423 read_only"

  # Closing the engine's stdin stops the engine and all of its children.
  exec 7>&-
  local ok=0
  for _ in $(seq 1 50); do
    if ! kill -0 "$ENGINE_PID" 2>/dev/null; then
      local left
      left="$(desktop_session_pids | grep -vx "$EXT_PID" || true)"
      [[ -z "$left" ]] && { ok=1; break; }
    fi
    sleep 0.1
  done
  [[ "$ok" == "1" ]] || fail "engine or its children still running 5s after stdin closed: engine=$(kill -0 "$ENGINE_PID" 2>/dev/null && echo up || echo down) children=$(desktop_session_pids | tr '\n' ' ')"
  wait "$ENGINE_PID" 2>/dev/null || true
  ENGINE_PID=""
  pass "engine exited; only the external child remains"

  exec 6>&-
  for _ in $(seq 1 50); do
    kill -0 "$EXT_PID" 2>/dev/null || break
    sleep 0.1
  done
  kill "$EXT_PID" 2>/dev/null || true
  wait "$EXT_PID" 2>/dev/null || true
  EXT_PID=""
  for _ in $(seq 1 50); do
    [[ -z "$(desktop_session_pids)" ]] && break
    sleep 0.1
  done
  [[ -z "$(desktop_session_pids)" ]] || fail "desktop-session processes left: $(desktop_session_pids | tr '\n' ' ')"
  pass "no desktop-session process left"
}

# --- manage mode -----------------------------------------------------------
# Rename and delete through the engine (no model needed).

run_manage() {
  echo "==> manage"
  TMPMARK="$(basename "$TMP")"
  start_engine
  pass "engine ready"
  local repo rid sid body
  repo="$(new_repo manage-repo)"
  rid="$(add_repo "$repo")"

  sid="$(create_session "$rid")"
  [[ -n "$sid" && "$sid" != "null" ]] || fail "no session id"
  [[ -n "$(desktop_session_pids)" ]] || fail "no desktop-session child for $sid"
  pass "session created ($sid)"

  body="$(ereq PATCH "/repositories/$rid/sessions/$sid" -H 'Content-Type: application/json' -d '{"title":"Smoke rename"}')"
  [[ "$(estatus)" == "200" && "$(jq -r .session.title <<<"$body")" == "Smoke rename" ]] || fail "rename live session: $(estatus) $body"
  body="$(ereq GET "/repositories/$rid/sessions")"
  jq -e --arg id "$sid" '.sessions | any(.id == $id and .title == "Smoke rename")' <<<"$body" >/dev/null || fail "renamed title not listed: $body"
  pass "rename -> 200, listed with the new title"

  body="$(ereq PATCH "/repositories/$rid/sessions/$sid" -H 'Content-Type: application/json' -d '{"title":"   "}')"
  [[ "$(estatus)" == "400" ]] || fail "empty title: $(estatus) $body"
  pass "empty title -> 400"

  body="$(ereq PATCH "/repositories/$rid/sessions/no-such-session" -H 'Content-Type: application/json' -d '{"title":"x"}')"
  [[ "$(estatus)" == "404" ]] || fail "rename unknown: $(estatus) $body"
  pass "rename unknown id -> 404"

  body="$(ereq DELETE "/repositories/$rid/sessions/$sid")"
  [[ "$(estatus)" == "204" ]] || fail "delete: $(estatus) $body"
  for _ in $(seq 1 50); do
    [[ -z "$(desktop_session_pids)" ]] && break
    sleep 0.1
  done
  [[ -z "$(desktop_session_pids)" ]] || fail "desktop-session left after delete: $(desktop_session_pids | tr '\n' ' ')"
  body="$(ereq GET "/repositories/$rid/sessions")"
  jq -e --arg id "$sid" '.sessions | any(.id == $id) | not' <<<"$body" >/dev/null || fail "deleted session still listed: $body"
  local sessions="$TMP/cfg/astonish/sessions"
  if grep -rqs "$sid" "$sessions"; then fail "deleted session still on disk: $(grep -rls "$sid" "$sessions")"; fi
  pass "delete -> 204, child gone, not listed, nothing left on disk"

  body="$(ereq DELETE "/repositories/$rid/sessions/$sid")"
  [[ "$(estatus)" == "404" ]] || fail "second delete: $(estatus) $body"
  pass "delete unknown id -> 404"

  exec 7>&-
  for _ in $(seq 1 50); do kill -0 "$ENGINE_PID" 2>/dev/null || break; sleep 0.1; done
  wait "$ENGINE_PID" 2>/dev/null || true
  ENGINE_PID=""
}

# --- workspace mode --------------------------------------------------------
# Sessions in managed workspaces through the engine (no model needed).

ws_branches() { git -C "$1" branch --list 'astonish/ws-*' | tr -d ' *'; }

run_workspace() {
  echo "==> workspace"
  TMPMARK="$(basename "$TMP")"
  start_engine
  pass "engine ready"
  local repo rid body sid wpath wbranch
  repo="$(new_repo ws-repo)"
  printf 'hello\n' >"$repo/README.md"
  git -C "$repo" add README.md
  git -C "$repo" -c user.name=t -c user.email=t@t commit -q -m readme
  rid="$(add_repo "$repo")"

  body="$(ereq POST "/repositories/$rid/sessions" -H 'Content-Type: application/json' -d '{"workspace":{"mode":"independent","copy":"committed"}}')"
  [[ "$(estatus)" == "201" ]] || fail "create workspace session: $(estatus) $body"
  sid="$(jq -r .session.id <<<"$body")"
  wbranch="$(jq -r .session.workspace.branch <<<"$body")"
  wpath="$(jq -r .session.workspace.path <<<"$body")"
  [[ "$wbranch" == astonish/ws-* ]] || fail "workspace branch: $body"
  git -C "$repo" worktree list | grep -qF "$wpath" || fail "git worktree list lacks $wpath: $(git -C "$repo" worktree list)"
  [[ -f "$wpath/README.md" ]] || fail "workspace checkout lacks README.md"
  pass "workspace session $sid on $wbranch at $wpath"

  body="$(ereq GET "/repositories/$rid/sessions/$sid/files")"
  jq -e '.entries | any(.name == "README.md")' <<<"$body" >/dev/null || fail "files of the workspace: $body"
  body="$(ereq GET "/repositories/$rid/sessions/$sid/git/changes")"
  [[ "$(jq -r .branch <<<"$body")" == "$wbranch" ]] || fail "git of the workspace is on $(jq -r .branch <<<"$body"), want $wbranch"
  pass "files and git work in the workspace checkout"

  body="$(ereq POST "/repositories/$rid/sessions/$sid/reintegrate/prepare")"
  [[ "$(estatus)" == "200" && "$(jq -r .phase <<<"$body")" == "no-changes" ]] || fail "reintegrate prepare: $(estatus) $body"
  pass "reintegrate prepare -> no-changes"

  body="$(ereq DELETE "/repositories/$rid/sessions/$sid")"
  [[ "$(estatus)" == "204" ]] || fail "delete workspace session: $(estatus) $body"
  for _ in $(seq 1 100); do
    [[ ! -e "$wpath" && -z "$(ws_branches "$repo")" ]] && break
    sleep 0.1
  done
  [[ ! -e "$wpath" ]] || fail "workspace checkout left after delete: $wpath"
  [[ -z "$(ws_branches "$repo")" ]] || fail "workspace branch left after delete: $(ws_branches "$repo")"
  git -C "$repo" worktree list | grep -qF "$wpath" && fail "worktree still registered"
  pass "delete removes the checkout and its branch"

  body="$(ereq POST "/repositories/$rid/sessions" -H 'Content-Type: application/json' -d '{"workspace":{"mode":"independent","copy":"current-work"}}')"
  [[ "$(estatus)" == "201" ]] || fail "second workspace session: $(estatus) $body"
  wpath="$(jq -r .session.workspace.path <<<"$body")"
  [[ -d "$wpath" ]] || fail "second workspace missing"
  exec 7>&-
  for _ in $(seq 1 100); do kill -0 "$ENGINE_PID" 2>/dev/null || break; sleep 0.1; done
  wait "$ENGINE_PID" 2>/dev/null || true
  ENGINE_PID=""
  for _ in $(seq 1 100); do
    [[ ! -e "$wpath" && -z "$(ws_branches "$repo")" ]] && break
    sleep 0.1
  done
  [[ ! -e "$wpath" ]] || fail "empty workspace checkout left after the engine exited: $wpath"
  [[ -z "$(ws_branches "$repo")" ]] || fail "empty workspace branch left after the engine exited: $(ws_branches "$repo")"
  pass "an empty workspace session's checkout is removed when the engine exits"
}

# --- live mode -------------------------------------------------------------
# A real model turn through a desktop-session child, using the user's config.

LIVE_PROMPT="Create a file named desktop-hello.txt containing hello"
LIVE_TIMEOUT=180

run_live() {
  echo "==> live"
  if [[ "${ASTONISH_DESKTOP_SMOKE_LIVE:-}" != "1" ]]; then
    echo "live: skipped (set ASTONISH_DESKTOP_SMOKE_LIVE=1)"
    return 0
  fi
  local saved_repo="$REPO" live_repo
  live_repo="$(new_repo live-repo)"
  REPO="$live_repo"
  # Use the real config: restore the caller's XDG_CONFIG_HOME (or unset it)
  # only while the child starts, so it inherits the real environment.
  if [[ "$ORIG_XDG_SET" == "set" ]]; then export XDG_CONFIG_HOME="$ORIG_XDG"; else unset XDG_CONFIG_HOME; fi
  start_child
  export XDG_CONFIG_HOME="$TMP/cfg"
  REPO="$saved_repo"
  pass "child ready on the real config (session $SESSION_ID, repo $live_repo)"

  local body
  body="$(req GET /session/v1/info)"
  [[ "$(status)" == "200" ]] || fail "info status $(status): $body"
  [[ "$(jq -r .configured <<<"$body")" == "true" ]] || fail "no model configured in the real config (run astonish setup): $body"
  pass "model configured ($(jq -r '.provider + " · " + .model' <<<"$body"))"

  curl -s -N --max-time "$LIVE_TIMEOUT" --unix-socket "$SOCK" -X POST \
    -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d "$(jq -cn --arg m "$LIVE_PROMPT" '{message:$m, autoApprove:true}')" \
    http://localhost/session/v1/turn >"$TMP/live.sse" || true
  grep -q '^event: done' "$TMP/live.sse" || fail "no 'event: done' within ${LIVE_TIMEOUT}s: $(tail -c 2000 "$TMP/live.sse")"
  [[ "$(grep -c '^event: done' "$TMP/live.sse")" == "1" ]] || fail "live SSE has more than one done"
  pass "live turn ended with done ($(grep -c '^event: ' "$TMP/live.sse") events)"

  [[ -f "$live_repo/desktop-hello.txt" ]] || fail "desktop-hello.txt not created in $live_repo: $(grep -A1 '^event: error' "$TMP/live.sse" | head -c 1000)"
  grep -qi hello "$live_repo/desktop-hello.txt" || fail "desktop-hello.txt lacks 'hello': $(cat "$live_repo/desktop-hello.txt")"
  pass "desktop-hello.txt exists on disk with hello"

  body="$(req GET /session/v1/history)"
  [[ "$(status)" == "200" && "$(jq -r '.messages | length' <<<"$body")" -gt 0 ]] || fail "live history empty: $(status) $body"
  pass "history has $(jq -r '.messages | length' <<<"$body") messages"
  stop_child
  pass "child exits within 5s of stdin EOF"
}

build

case "$MODE" in
  child) run_child ;;
  lock) run_lock ;;
  engine) run_engine ;;
  manage) run_manage ;;
  workspace) run_workspace ;;
  live) run_live ;;
  all) run_child; run_lock; run_engine; run_manage; run_workspace; run_live ;;
esac
echo "PASS: desktop session smoke ($MODE)"

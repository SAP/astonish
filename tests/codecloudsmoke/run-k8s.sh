#!/usr/bin/env bash
# Run the Code Cloud smoke harness against the local Kubernetes stack
# (`make k8s-local-up`, http://localhost:9494) instead of a throwaway Docker
# daemon. A fake GitHub runs on this host and serves its repositories over
# git smart HTTP; the cluster reaches it at host.lima.internal (colima).
#
# The API/worker deployments get the test-only fake-GitHub settings with
# `kubectl set env` for the run and are restored afterwards (the next
# `make k8s-local-deploy` also resets them).
#
# Usage: bash tests/codecloudsmoke/run-k8s.sh <stages>
#   K8S_LOCAL_CONTEXT       kube context (default colima)
#   ASTONISH_CC_K8S_HOST    host name the cluster uses for this machine
#                           (default host.lima.internal)
#   ASTONISH_CC_K8S_KEEP_ENV=1 leaves the test settings on the deployments
set -euo pipefail

STAGES="${1:?stages}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
CTX="${K8S_LOCAL_CONTEXT:-colima}"
NS=astonish
SNS=astonish-sandbox
URL=http://localhost:9494
HOSTNAME_IN_CLUSTER="${ASTONISH_CC_K8S_HOST:-host.lima.internal}"
KC=(kubectl --context "$CTX")

curl -fsS -m 5 -o /dev/null "$URL/api/readyz" || { echo "$URL is not up; run make k8s-local-up" >&2; exit 2; }

FAKEGH_BIN="${TMPDIR:-/tmp}/astonish-cc-fakegithub"
FAKEGH_REPOS="${TMPDIR:-/tmp}/astonish-cc-k8s-fakegh"
FAKEGH_ADDR_FILE="${TMPDIR:-/tmp}/astonish-cc-k8s-fakegh.addr"
FAKEGH_LOG="${TMPDIR:-/tmp}/astonish-cc-k8s-fakegh.log"
PORT="${ASTONISH_CC_K8S_FAKEGH_PORT:-18765}"
go build -o "$FAKEGH_BIN" ./tests/codecloudsmoke/fakegithub
rm -rf "$FAKEGH_REPOS" "$FAKEGH_ADDR_FILE"
"$FAKEGH_BIN" -repos "$FAKEGH_REPOS" -addr "0.0.0.0:$PORT" -public-host "$HOSTNAME_IN_CLUSTER:$PORT" -http-git -addr-file "$FAKEGH_ADDR_FILE" >"$FAKEGH_LOG" 2>&1 &
FAKEGH_PID=$!
for _ in $(seq 1 50); do [ -s "$FAKEGH_ADDR_FILE" ] && break; sleep 0.2; done
[ -s "$FAKEGH_ADDR_FILE" ] || { echo "fake GitHub did not start" >&2; cat "$FAKEGH_LOG" >&2; exit 1; }

TEST_ENV=(
  ASTONISH_CODE_CLOUD=1
  ASTONISH_CODE_TEST_ROUTES=1
  ASTONISH_CODE_GITHUB_ALLOW_HTTP=1
  ASTONISH_GITHUB_URL="http://$HOSTNAME_IN_CLUSTER:$PORT"
  ASTONISH_GITHUB_API_URL="http://$HOSTNAME_IN_CLUSTER:$PORT"
  ASTONISH_GITHUB_CLIENT_ID=fake-client
  ASTONISH_CODE_REFRESH_INTERVAL=5s
)
# Short idle pause only for the idle stage (ASTONISH_CC_IDLE_PAUSE=30s).
if [ -n "${ASTONISH_CC_IDLE_PAUSE:-}" ]; then TEST_ENV+=(ASTONISH_CODE_IDLE_PAUSE="$ASTONISH_CC_IDLE_PAUSE"); fi
UNSET_ENV=(ASTONISH_CODE_TEST_ROUTES- ASTONISH_CODE_GITHUB_ALLOW_HTTP- ASTONISH_GITHUB_URL- ASTONISH_GITHUB_API_URL- ASTONISH_GITHUB_CLIENT_ID- ASTONISH_CODE_REFRESH_INTERVAL- ASTONISH_CODE_IDLE_PAUSE-)

cleanup() {
  status=$?
  kill "$FAKEGH_PID" 2>/dev/null || true
  if [ "${ASTONISH_CC_K8S_KEEP_ENV:-}" != "1" ]; then
    for d in astonish-api astonish-worker; do "${KC[@]}" -n "$NS" set env "deploy/$d" "${UNSET_ENV[@]}" >/dev/null 2>&1 || true; done
  fi
  if [ "$status" -ne 0 ]; then
    echo "--- api log (tail) ---" >&2
    "${KC[@]}" -n "$NS" logs deploy/astonish-api --tail=60 >&2 || true
  fi
  exit "$status"
}
trap cleanup EXIT

changed=0
for d in astonish-api astonish-worker; do
  out="$("${KC[@]}" -n "$NS" set env "deploy/$d" "${TEST_ENV[@]}")"
  case "$out" in *"env updated"*) changed=1 ;; esac
done
if [ "$changed" = 1 ]; then
  for d in astonish-api astonish-worker; do "${KC[@]}" -n "$NS" rollout status "deploy/$d" --timeout=5m; done
fi
for _ in $(seq 1 90); do
  curl -fsS -m 2 -o /dev/null "$URL/api/readyz" && break
  sleep 2
done

# Cookie sign-in like Studio (renewed by the harness): bearer login tokens
# are not accepted on /api/studio/* and expire after 15 minutes.
export ASTONISH_CC_LOGIN_EMAIL="${K8S_LOCAL_DEV_EMAIL:-dev@astonish.local}"
export ASTONISH_CC_LOGIN_PASSWORD="${K8S_LOCAL_DEV_PASSWORD:-AstonishDev123!}"
# Clone URLs name the cluster's host alias; the harness's host-side git
# (ls-remote, clones) reaches the same fake GitHub on the loopback.
export GIT_CONFIG_COUNT=1
export GIT_CONFIG_KEY_0="url.http://127.0.0.1:$PORT/.insteadOf"
export GIT_CONFIG_VALUE_0="http://$HOSTNAME_IN_CLUSTER:$PORT/"
ASTONISH_CC_FAKE_GITHUB="http://127.0.0.1:$PORT" ASTONISH_CC_IDLE_PAUSE="${ASTONISH_CC_IDLE_PAUSE:-}" ASTONISH_CC_K8S_CONTEXT="$CTX" ASTONISH_CC_K8S_SANDBOX_NS="$SNS" \
  go run "${ASTONISH_SMOKE_HARNESS:-./tests/codecloudsmoke}" -base "$URL" -stages "$STAGES"

#!/usr/bin/env bash
# k8s-local-seed-admin.sh — ensure the default dev admin exists on the local
# colima Kubernetes stack and record its credentials for the harness.
#
# Idempotent: registers the user once (the first registered user becomes the
# organization owner), then always proves the credentials with a real login.
#
# Env (defaults match AGENTS.md "Local development environments"):
#   K8S_LOCAL_URL           API URL on localhost    (default: http://localhost:9494)
#   K8S_LOCAL_STATE         state dir               (default: .k8s-local)
#   K8S_LOCAL_DEV_EMAIL     dev admin email         (default: dev@astonish.local)
#   K8S_LOCAL_DEV_PASSWORD  dev admin password      (default: AstonishDev123!)
#
# The API must already be published on localhost (`make k8s-local-expose`).
#
# Output: $K8S_LOCAL_STATE/credentials.env (gitignored) with
#   ASTONISH_K8S_URL, ASTONISH_K8S_EMAIL, ASTONISH_K8S_PASSWORD
set -euo pipefail

BASE="${K8S_LOCAL_URL:-http://localhost:9494}"
STATE="${K8S_LOCAL_STATE:-.k8s-local}"
EMAIL="${K8S_LOCAL_DEV_EMAIL:-dev@astonish.local}"
PASSWORD="${K8S_LOCAL_DEV_PASSWORD:-AstonishDev123!}"

for _ in $(seq 1 30); do
  curl -fsS -o /dev/null "$BASE/api/readyz" 2>/dev/null && break
  sleep 1
done
curl -fsS -o /dev/null "$BASE/api/readyz" || { echo "ERROR: API not reachable at $BASE (run 'make k8s-local-expose')" >&2; exit 1; }

json_body() {
  # $1=email $2=password $3=extra json fields (may be empty)
  python3 -c 'import json,sys; d={"email":sys.argv[1],"password":sys.argv[2]}; d.update(json.loads(sys.argv[3] or "{}")); print(json.dumps(d))' "$1" "$2" "${3:-}"
}

code=$(curl -sS -o /tmp/astonish-seed-register.json -w '%{http_code}' \
  -H 'Content-Type: application/json' \
  -d "$(json_body "$EMAIL" "$PASSWORD" '{"display_name":"Dev Admin"}')" \
  "$BASE/api/auth/register")
case "$code" in
  200|201) echo "Registered dev admin $EMAIL (organization owner)." ;;
  409) echo "Dev admin already provisioned (registration returned 409)." ;;
  *) echo "ERROR: register returned HTTP $code: $(cat /tmp/astonish-seed-register.json)" >&2; exit 1 ;;
esac

code=$(curl -sS -o /tmp/astonish-seed-login.json -w '%{http_code}' \
  -H 'Content-Type: application/json' \
  -d "$(json_body "$EMAIL" "$PASSWORD" '{"client_type":"cli"}')" \
  "$BASE/api/auth/login")
if [ "$code" != 200 ]; then
  echo "ERROR: login as $EMAIL failed (HTTP $code): $(cat /tmp/astonish-seed-login.json)" >&2
  echo "  The platform was probably initialized by a different first user." >&2
  echo "  Reset with: make k8s-local-destroy && make k8s-local-up" >&2
  exit 1
fi
rm -f /tmp/astonish-seed-register.json /tmp/astonish-seed-login.json

mkdir -p "$STATE"
umask 077
{
  echo "ASTONISH_K8S_URL=${BASE}"
  echo "ASTONISH_K8S_EMAIL=${EMAIL}"
  echo "ASTONISH_K8S_PASSWORD='${PASSWORD}'"
} > "$STATE/credentials.env"
echo "Dev admin login verified. Credentials: $STATE/credentials.env"

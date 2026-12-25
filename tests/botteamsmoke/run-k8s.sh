#!/usr/bin/env bash
# Run the Bot team smoke harness against the local Kubernetes stack
# (`make k8s-local-up`, http://localhost:9494). The deployments get the
# test-only settings from the Code Cloud Kubernetes runner, which runs this
# harness instead of its own.
#
# Usage: bash tests/botteamsmoke/run-k8s.sh <stages>   (e.g. team)
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
export ASTONISH_SMOKE_HARNESS=./tests/botteamsmoke
STAGES="$(IFS=,; echo "${*:?stages}")"
exec bash "$ROOT/tests/codecloudsmoke/run-k8s.sh" "$STAGES"

#!/usr/bin/env bash
# Start a fresh Astonish daemon from this checkout and run the Bot team smoke
# harness against it. The throwaway daemon, its isolated state, the restart
# watcher (kill -9 and restart) and the test-only routes come from the Code
# Cloud smoke runner (tests/codecloudsmoke/run.sh), which runs this harness
# instead of its own. Turns are scripted (no model).
#
# Usage: bash tests/botteamsmoke/run.sh <stages|all>
#   stages: team restart routine idle ui handoff code-bridge code-bridge-new upload works
#   ASTONISH_CC_PORT  port for the throwaway daemon (default 9494)
set -euo pipefail
# Stages may be given comma-separated or as separate arguments.
if [ "$#" -gt 0 ]; then STAGES="$(IFS=,; echo "$*")"; else STAGES=all; fi
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
case ",${STAGES}," in
  *,all,*|*,idle,*)
    # A short idle pause so the idle stage sees a Bot's computer pause.
    export ASTONISH_CC_IDLE_PAUSE="${ASTONISH_CC_IDLE_PAUSE:-40s}"
    ;;
esac
# Short leases and sweeps so a killed daemon's Bot runs recover quickly.
export ASTONISH_CODE_PROCESS_LEASE_TTL="${ASTONISH_CODE_PROCESS_LEASE_TTL:-10s}"
export ASTONISH_CODE_PROCESS_RECOVER_INTERVAL="${ASTONISH_CODE_PROCESS_RECOVER_INTERVAL:-2s}"
export ASTONISH_CODE_PROCESS_SCRIPTED_DELAY="${ASTONISH_CODE_PROCESS_SCRIPTED_DELAY:-200ms}"
export ASTONISH_SMOKE_HARNESS=./tests/botteamsmoke
exec bash "$ROOT/tests/codecloudsmoke/run.sh" "$STAGES"

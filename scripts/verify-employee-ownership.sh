#!/usr/bin/env bash
# Strict current-source Employee lifecycle; no downloads, layer mutation or daemon restart.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
: "${ASTONISH_TEST_DOCKER:?Set ASTONISH_TEST_DOCKER=1 explicitly}"
: "${ASTONISH_SANDBOX_IMAGE:?Set an existing local Docker image (never pulled)}"
: "${ASTONISH_BOT_HOME_TEST_LAYERS:?Set an absolute existing layers directory}"
: "${ASTONISH_BOT_HOME_TEST_BASE_LAYER:?Set an existing configured base layer ID}"
: "${ASTONISH_BOT_BROWSER_PATH:?Set an absolute installed headed browser executable}"
[[ "$ASTONISH_TEST_DOCKER" == 1 ]] || { echo 'ASTONISH_TEST_DOCKER=1 required' >&2; exit 2; }
[[ "$ASTONISH_BOT_BROWSER_PATH" == /* && -f "$ASTONISH_BOT_BROWSER_PATH" && -x "$ASTONISH_BOT_BROWSER_PATH" ]] || { echo 'Installed absolute headed browser unavailable' >&2; exit 2; }
[[ "$ASTONISH_BOT_HOME_TEST_LAYERS" == /* && -f "$ASTONISH_BOT_HOME_TEST_LAYERS/@base/rootfs/bin/sh" ]] || { echo 'Existing absolute @base layer unavailable' >&2; exit 2; }
[[ "$ASTONISH_BOT_HOME_TEST_BASE_LAYER" =~ ^[a-f0-9]{64}$ && -d "$ASTONISH_BOT_HOME_TEST_LAYERS/$ASTONISH_BOT_HOME_TEST_BASE_LAYER/rootfs" ]] || { echo 'Existing configured base layer unavailable' >&2; exit 2; }
[[ -z "${ASTONISH_BOT_HOME_TEST_TEMPLATE:-}" ]] || { echo 'Unchanged default template required' >&2; exit 2; }
docker info --format '{{.ServerVersion}}'
docker image inspect "$ASTONISH_SANDBOX_IMAGE" --format '{{.Id}}'
export ASTONISH_MEMORY_BROWSER_ACCEPTANCE=1
# Named roots/subcases, source hashes, mandatory diagnostic markers and no-skip
# validation are owned by the existing employee driver. Older gates remain intact.
bash tests/e2eboot/bots_acceptance.sh --stage employee --employee-phase ownership
# Separate built-Studio desktop/mobile/reconnect atomic outcome gate, exactly once.
bash scripts/verify-bot-final-outcome.sh

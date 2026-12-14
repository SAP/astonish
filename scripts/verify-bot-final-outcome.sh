#!/usr/bin/env bash
# Installed headed Chrome + isolated production HTTP/SQLite + built Studio.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
: "${ASTONISH_BOT_BROWSER_PATH:?Set ASTONISH_BOT_BROWSER_PATH to an installed Chrome executable}"
[[ -f "$ASTONISH_BOT_BROWSER_PATH" && -x "$ASTONISH_BOT_BROWSER_PATH" ]] || { printf 'Browser unavailable: %s\n' "$ASTONISH_BOT_BROWSER_PATH" >&2; exit 1; }
export ASTONISH_BOT_FINAL_BROWSER_ACCEPTANCE=1
npm --prefix web run build
results="$(mktemp "${TMPDIR:-/tmp}/astonish-bot-final.XXXXXX")"
trap 'rm -f "$results"' EXIT
go test ./pkg/api -count=1 -timeout=5m -run '^TestBotFinalOutcomeBrowserAcceptance$' -json | tee "$results"
python3 - "$results" <<'PY'
import json, sys
root = 'TestBotFinalOutcomeBrowserAcceptance'
required = {root, root + '/personal', root + '/team'}
running, passed = set(), set()
package_pass = False
for line in open(sys.argv[1], encoding='utf-8'):
    event = json.loads(line)
    name, action = event.get('Test'), event.get('Action')
    if action in ('skip', 'fail'):
        raise SystemExit(f'Strict final gate rejected {action}: {name or event.get("Package")}')
    if name:
        if name not in required:
            raise SystemExit('Unexpected strict test: ' + name)
        if action == 'run': running.add(name)
        if action == 'pass': passed.add(name)
    elif action == 'pass': package_pass = True
missing = required - (running & passed)
if missing or not package_pass:
    raise SystemExit('Missing executed passes (zero/skips forbidden): ' + ', '.join(sorted(missing)))
print('Strict atomic-final built Studio: personal/team executed and passed; no skips.')
PY

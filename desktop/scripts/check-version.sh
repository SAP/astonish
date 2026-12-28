#!/usr/bin/env bash
# Fails when the desktop app versions drift from web/package.json.
# Plain bash 3 compatible (macOS /bin/bash).
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

want="$(node -p "require('./web/package.json').version")"
status=0
check() {
  local file="$1" got="$2"
  if [[ "$got" != "$want" ]]; then
    echo "version mismatch: $file has '$got', web/package.json has '$want'"
    status=1
  fi
}
check desktop/package.json "$(node -p "require('./desktop/package.json').version")"
check desktop/src-tauri/tauri.conf.json "$(node -p "require('./desktop/src-tauri/tauri.conf.json').version")"
check desktop/src-tauri/Cargo.toml "$(sed -n 's/^version = "\(.*\)"/\1/p' desktop/src-tauri/Cargo.toml | head -1)"
if [[ $status == 0 ]]; then
  echo "desktop versions match $want"
fi
exit $status

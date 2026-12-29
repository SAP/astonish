#!/usr/bin/env bash
# Signs the updater archive written by build-dmg.sh (Astonish.app.tar.gz) and
# writes Astonish.app.tar.gz.sig next to it.
#
#   TAURI_SIGNING_PRIVATE_KEY=... [TAURI_SIGNING_PRIVATE_KEY_PASSWORD=...] \
#     bash desktop/scripts/sign-updater.sh [path/to/Astonish.app.tar.gz]
#
# This is the only step that needs the signing key. It runs the Tauri signer
# that build-dmg.sh already installed (desktop/node_modules/.bin/tauri) and
# nothing else: no npm install, no build scripts. The signature is bound to the
# app version from tauri.conf.json (--app-version).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

[[ -n "${TAURI_SIGNING_PRIVATE_KEY:-}" ]] || { echo "sign-updater.sh: TAURI_SIGNING_PRIVATE_KEY is not set"; exit 1; }
TAURI="desktop/node_modules/.bin/tauri"
[[ -x "$TAURI" ]] || { echo "sign-updater.sh: $TAURI not found; run build-dmg.sh first"; exit 1; }

ARCHIVE="${1:-}"
if [[ -z "$ARCHIVE" ]]; then
  ARCHIVE="$(ls -t desktop/src-tauri/target/universal-apple-darwin/release/bundle/macos/Astonish.app.tar.gz \
    desktop/src-tauri/target/release/bundle/macos/Astonish.app.tar.gz 2>/dev/null | head -1 || true)"
fi
[[ -n "$ARCHIVE" && -f "$ARCHIVE" ]] || { echo "sign-updater.sh: no Astonish.app.tar.gz found (build with TAURI_UPDATER_PUBKEY set)"; exit 1; }

VERSION="$(sed -n 's/^  "version": "\(.*\)",$/\1/p' desktop/src-tauri/tauri.conf.json | head -1)"
[[ -n "$VERSION" ]] || { echo "sign-updater.sh: could not read the version from tauri.conf.json"; exit 1; }

rm -f "$ARCHIVE.sig"
"$TAURI" signer sign --app-version "$VERSION" "$ARCHIVE" >/dev/null
[[ -s "$ARCHIVE.sig" ]] || { echo "sign-updater.sh: no signature written"; exit 1; }
echo "Signed $ARCHIVE (version $VERSION): $ARCHIVE.sig"

#!/usr/bin/env bash
# Builds an ad-hoc signed Astonish.app and Astonish_<version>_<arch>.dmg.
#
#   bash desktop/scripts/build-dmg.sh            # host architecture
#   DESKTOP_UNIVERSAL=1 bash desktop/scripts/build-dmg.sh   # arm64 + x86_64
#
# Updater: when TAURI_UPDATER_PUBKEY is set, a temporary --config injects the
# pubkey and createUpdaterArtifacts=true, and ASTONISH_UPDATER_CONFIGURED=1 is
# exported so the Rust shell enables update checks (see src/updater.rs).
# The private key (TAURI_SIGNING_PRIVATE_KEY[_PASSWORD]) is read by the Tauri
# CLI from the environment only; it is never written to disk here.
# Without a pubkey the build never contacts the update feed.
set -euo pipefail

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "build-dmg.sh requires macOS"
  exit 1
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

TAURI_ARGS=(build --bundles app,dmg)
if [[ "${DESKTOP_UNIVERSAL:-0}" == "1" ]]; then
  rustup target add aarch64-apple-darwin x86_64-apple-darwin >/dev/null
  bash desktop/scripts/prepare-sidecar.sh --universal
  TAURI_ARGS+=(--target universal-apple-darwin)
  BUNDLE_DIR="desktop/src-tauri/target/universal-apple-darwin/release/bundle"
else
  bash desktop/scripts/prepare-sidecar.sh
  BUNDLE_DIR="desktop/src-tauri/target/release/bundle"
fi

npm --prefix web ci

if [[ -n "${TAURI_UPDATER_PUBKEY:-}" ]]; then
  CONF="$TMP/updater.json"
  PUBKEY="$TAURI_UPDATER_PUBKEY" node -e '
    const fs = require("fs");
    fs.writeFileSync(process.argv[1], JSON.stringify({
      bundle: { createUpdaterArtifacts: true },
      plugins: { updater: { pubkey: process.env.PUBKEY } },
    }));' "$CONF"
  TAURI_ARGS+=(--config "$CONF")
  export ASTONISH_UPDATER_CONFIGURED=1
  echo "Updater enabled (pubkey configured)"
else
  unset ASTONISH_UPDATER_CONFIGURED || true
  echo "Updater not configured (TAURI_UPDATER_PUBKEY unset)"
fi

# Remove stale dmgs so the printed path is this build's.
rm -f "$BUNDLE_DIR"/dmg/*.dmg 2>/dev/null || true

(cd desktop && npm install --no-audit --no-fund && npx tauri "${TAURI_ARGS[@]}")

DMG="$(ls -t "$BUNDLE_DIR"/dmg/*.dmg 2>/dev/null | head -1 || true)"
[[ -n "$DMG" ]] || { echo "no dmg produced under $BUNDLE_DIR/dmg"; exit 1; }
echo "App: $BUNDLE_DIR/macos/Astonish.app"
echo "DMG: $ROOT/$DMG"

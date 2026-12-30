#!/usr/bin/env bash
# Builds an ad-hoc signed Astonish.app and Astonish_<version>_<arch>.dmg.
#
#   bash desktop/scripts/build-dmg.sh            # host architecture
#   DESKTOP_UNIVERSAL=1 bash desktop/scripts/build-dmg.sh   # arm64 + x86_64
#
# Updater: when TAURI_UPDATER_PUBKEY is set, a temporary --config injects the
# pubkey and ASTONISH_UPDATER_CONFIGURED=1 is exported so the Rust shell enables
# update checks (see src/updater.rs). The build then also writes the updater
# archive Astonish.app.tar.gz next to Astonish.app, UNSIGNED: the build runs npm
# installs and the web build, so it must never see the signing key. Sign the
# archive afterwards with desktop/scripts/sign-updater.sh, which reads
# TAURI_SIGNING_PRIVATE_KEY[_PASSWORD] and runs only the Tauri signer (the
# release workflow does this in its own step). Without a pubkey the build never
# contacts the update feed.
set -euo pipefail

if [[ -n "${TAURI_SIGNING_PRIVATE_KEY:-}${TAURI_SIGNING_PRIVATE_KEY_PATH:-}" ]]; then
  echo "build-dmg.sh: refusing to build with TAURI_SIGNING_PRIVATE_KEY set; build first, then run desktop/scripts/sign-updater.sh"
  exit 1
fi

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

# Tauri skips the Finder step that lays out the dmg window (window size, big
# icons, the app and Applications side by side) when CI=true, which GitHub
# Actions sets, so release dmgs opened as a plain icon list. Always apply it.
export TAURI_BUNDLER_DMG_IGNORE_CI=true

(cd desktop && npm ci --no-audit --no-fund && npx tauri "${TAURI_ARGS[@]}")

DMG="$(ls -t "$BUNDLE_DIR"/dmg/*.dmg 2>/dev/null | head -1 || true)"
[[ -n "$DMG" ]] || { echo "no dmg produced under $BUNDLE_DIR/dmg"; exit 1; }

# The updater archive (the same layout tauri's createUpdaterArtifacts makes:
# Astonish.app at the top of a gzip tar), left unsigned for sign-updater.sh.
rm -f "$BUNDLE_DIR"/macos/Astonish.app.tar.gz "$BUNDLE_DIR"/macos/Astonish.app.tar.gz.sig
if [[ -n "${TAURI_UPDATER_PUBKEY:-}" ]]; then
  COPYFILE_DISABLE=1 tar -czf "$BUNDLE_DIR/macos/Astonish.app.tar.gz" -C "$BUNDLE_DIR/macos" Astonish.app
  echo "Updater archive: $BUNDLE_DIR/macos/Astonish.app.tar.gz (unsigned; run desktop/scripts/sign-updater.sh)"
fi
echo "App: $BUNDLE_DIR/macos/Astonish.app"
echo "DMG: $ROOT/$DMG"

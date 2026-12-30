#!/usr/bin/env bash
# Smoke test for the packaged Astonish.dmg (macOS only).
# Mounts the newest dmg under desktop/src-tauri/target/**/bundle/dmg/, checks
# the bundle (main executable + sidecar, ad-hoc signature, architectures),
# copies the app out and launches it through tests/desktopsmoke/app.sh with a
# fresh config: one engine starts, none is left after quit.
set -euo pipefail

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "skipped (macOS only)"
  exit 0
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
fail() { echo "FAIL: $*"; exit 1; }
pass() { echo "ok   $*"; }

DMG="${DMG_PATH:-}"
if [[ -z "$DMG" ]]; then
  DMG="$(find "$ROOT/desktop/src-tauri/target" -path '*/bundle/dmg/*.dmg' -type f -print0 2>/dev/null \
    | xargs -0 ls -t 2>/dev/null | head -1 || true)"
fi
[[ -n "$DMG" && -f "$DMG" ]] || fail "no dmg found under desktop/src-tauri/target/**/bundle/dmg/; run make desktop-dmg"
pass "dmg $DMG"

MNT="$(mktemp -d)"
# Canonical path: macOS temp dirs sit behind symlinks (/var -> /private/var),
# and the Tauri sidecar lookup does not start the engine from a symlinked path.
TMP="$(cd "$(mktemp -d)" && pwd -P)"
cleanup() {
  hdiutil detach "$MNT" -quiet -force >/dev/null 2>&1 || true
  rm -rf "$TMP"
  rmdir "$MNT" 2>/dev/null || true
}
trap cleanup EXIT

hdiutil attach -nobrowse -readonly -noautoopen -mountpoint "$MNT" "$DMG" >/dev/null || fail "hdiutil attach failed"
pass "mounted at $MNT"

APP="$MNT/Astonish.app"
[[ -d "$APP" ]] || fail "Astonish.app not in the dmg: $(ls "$MNT")"
[[ -L "$MNT/Applications" || -e "$MNT/Applications" ]] && pass "Applications link present"
# The Finder layout (window size, icon size and positions) lives in the
# volume's .DS_Store. Tauri skips writing it when CI=true unless
# TAURI_BUNDLER_DMG_IGNORE_CI is set (build-dmg.sh does), so a missing file
# means users get a plain icon list instead of the drag-to-Applications window.
[[ -s "$MNT/.DS_Store" ]] || fail "no .DS_Store in the dmg: the Finder window layout was not applied"
pass "Finder window layout present (.DS_Store)"

MAIN="$APP/Contents/MacOS/astonish-desktop"
[[ -x "$MAIN" ]] || MAIN="$APP/Contents/MacOS/Astonish"
[[ -x "$MAIN" ]] || fail "main executable missing: $(ls "$APP/Contents/MacOS")"
SIDECAR="$APP/Contents/MacOS/astonish"
[[ -x "$SIDECAR" ]] || fail "sidecar missing: $SIDECAR"
pass "main executable $(basename "$MAIN") and sidecar astonish present"

codesign --verify --deep --strict "$APP" 2>&1 || fail "codesign --verify failed"
SIG="$(codesign -dv "$APP" 2>&1 || true)"
grep -q 'Signature=adhoc' <<<"$SIG" || fail "expected an ad-hoc signature, got: $SIG"
pass "codesign verified (Signature=adhoc)"

MAIN_ARCHS="$(lipo -archs "$MAIN")"
SIDE_ARCHS="$(lipo -archs "$SIDECAR")"
pass "archs: $(basename "$MAIN")=[$MAIN_ARCHS] astonish=[$SIDE_ARCHS]"
[[ "$MAIN_ARCHS" == "$SIDE_ARCHS" ]] || fail "main and sidecar archs differ"
if [[ "$DMG" == *universal* ]]; then
  for a in arm64 x86_64; do
    grep -qw "$a" <<<"$MAIN_ARCHS" || fail "universal dmg lacks $a"
  done
  pass "universal (arm64 + x86_64)"
fi

ditto "$APP" "$TMP/Astonish.app"
pass "copied app to $TMP/Astonish.app"
APP_PATH="$TMP/Astonish.app" bash "$ROOT/tests/desktopsmoke/app.sh" || fail "app smoke from the dmg failed"
echo "PASS: desktop dmg smoke"

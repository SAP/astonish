#!/usr/bin/env bash
# Builds the astonish binary as the Tauri sidecar:
#   desktop/src-tauri/binaries/astonish-<target triple>
# The Go binary embeds the Studio UI (web/dist), so build it first if missing.
#
# Usage:
#   prepare-sidecar.sh                     # Rust host triple (default)
#   prepare-sidecar.sh --target <triple>   # aarch64-apple-darwin | x86_64-apple-darwin | host
#   prepare-sidecar.sh --universal         # both macOS archs + lipo into
#                                          # astonish-universal-apple-darwin
# The built binaries are gitignored (desktop/src-tauri/binaries/).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

command -v rustc >/dev/null || { echo "rustc not found: install Rust with rustup (https://rustup.rs)"; exit 1; }
HOST_TRIPLE="$(rustc -vV | sed -n 's/^host: //p')"
[[ -n "$HOST_TRIPLE" ]] || { echo "could not determine the Rust host triple"; exit 1; }

TARGET="$HOST_TRIPLE"
UNIVERSAL=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --target) [[ $# -ge 2 ]] || { echo "--target needs a triple"; exit 2; }; TARGET="$2"; shift 2 ;;
    --target=*) TARGET="${1#--target=}"; shift ;;
    --universal) UNIVERSAL=1; shift ;;
    -h|--help) sed -n '2,11p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1"; exit 2 ;;
  esac
done

if [[ ! -d web/dist ]] || [[ -z "$(ls -A web/dist 2>/dev/null)" ]]; then
  echo "web/dist is missing; building the Studio UI first (make build-ui)"
  make build-ui
fi

# Stamp a real version (the engine reports it in its ready line and /health;
# later phases use it for the server compatibility handshake). The Makefile
# exports VERSION=dev by default, so fall back to git describe in that case.
VER="${VERSION:-}"
if [[ -z "$VER" || "$VER" == "dev" ]]; then
  VER="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"
fi
LDFLAGS="-X github.com/SAP/astonish/cmd/astonish.Version=$VER"
BIN_DIR="desktop/src-tauri/binaries"
mkdir -p "$BIN_DIR"

# build_for <triple>: builds $BIN_DIR/astonish-<triple>; fails loudly.
build_for() {
  local triple="$1" out="$BIN_DIR/astonish-$1"
  echo "Building sidecar $out (version $VER)"
  if [[ "$triple" == "$HOST_TRIPLE" ]]; then
    go build -ldflags="$LDFLAGS" -o "$out" .
    return
  fi
  case "$triple" in
    x86_64-apple-darwin)
      GOOS=darwin GOARCH=amd64 CGO_ENABLED=1 CC="clang -arch x86_64" \
        CGO_CFLAGS="-arch x86_64" CGO_LDFLAGS="-arch x86_64" \
        go build -ldflags="$LDFLAGS" -o "$out" . ;;
    aarch64-apple-darwin)
      GOOS=darwin GOARCH=arm64 CGO_ENABLED=1 CC="clang -arch arm64" \
        CGO_CFLAGS="-arch arm64" CGO_LDFLAGS="-arch arm64" \
        go build -ldflags="$LDFLAGS" -o "$out" . ;;
    *) echo "unsupported cross target: $triple (host is $HOST_TRIPLE)"; exit 1 ;;
  esac
}

if [[ $UNIVERSAL == 1 ]]; then
  [[ "$(uname -s)" == "Darwin" ]] || { echo "--universal requires macOS (lipo)"; exit 1; }
  build_for aarch64-apple-darwin
  build_for x86_64-apple-darwin
  OUT="$BIN_DIR/astonish-universal-apple-darwin"
  lipo -create -output "$OUT" "$BIN_DIR/astonish-aarch64-apple-darwin" "$BIN_DIR/astonish-x86_64-apple-darwin"
  echo "Sidecar ready: $OUT ($(lipo -archs "$OUT"))"
else
  build_for "$TARGET"
  echo "Sidecar ready: $BIN_DIR/astonish-$TARGET"
fi

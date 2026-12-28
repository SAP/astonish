#!/usr/bin/env bash
# Builds the astonish binary as the Tauri sidecar:
#   desktop/src-tauri/binaries/astonish-<rust host triple>
# The Go binary embeds the Studio UI (web/dist), so build it first if missing.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

command -v rustc >/dev/null || { echo "rustc not found: install Rust with rustup (https://rustup.rs)"; exit 1; }
TRIPLE="$(rustc -vV | sed -n 's/^host: //p')"
[[ -n "$TRIPLE" ]] || { echo "could not determine the Rust host triple"; exit 1; }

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

OUT="desktop/src-tauri/binaries/astonish-$TRIPLE"
mkdir -p "$(dirname "$OUT")"
echo "Building sidecar $OUT (version $VER)"
go build -ldflags="-X github.com/SAP/astonish/cmd/astonish.Version=$VER" -o "$OUT" .
echo "Sidecar ready: $OUT"

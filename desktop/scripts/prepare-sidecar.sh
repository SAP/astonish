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

OUT="desktop/src-tauri/binaries/astonish-$TRIPLE"
mkdir -p "$(dirname "$OUT")"
echo "Building sidecar $OUT"
go build -o "$OUT" .
echo "Sidecar ready: $OUT"

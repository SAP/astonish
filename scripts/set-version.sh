#!/usr/bin/env bash
# Stamps one product version into every file that carries one, so the CLI,
# the web UI and the desktop app of a release all report the same number.
#
#   scripts/set-version.sh v3.9.8        (a leading "v" is optional)
#
# The release tag is the source of truth: every release build (release.yml,
# docker-images.yml, beta-release.yml, desktop-release.yml) runs this on its
# fresh checkout before building. The CLI binary gets the same tag through
# -ldflags "-X .../cmd/astonish.Version=<tag>".
#
# Files: web/package.json, web/package-lock.json, desktop/package.json,
# desktop/package-lock.json, desktop/src-tauri/tauri.conf.json,
# desktop/src-tauri/Cargo.toml and desktop/src-tauri/Cargo.lock (so
# `cargo --locked` stays consistent). desktop/scripts/check-version.sh checks
# that they agree. Plain bash 3 compatible (macOS /bin/bash); needs node.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

raw="${1:-}"
version="${raw#v}"
if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "usage: scripts/set-version.sh vX.Y.Z[-pre] (got '${raw}')" >&2
  exit 2
fi

# JSON files: only the version values change, so formatting is kept.
# package.json / tauri.conf.json carry "version" at the top level;
# package-lock.json also carries it in packages[""].
VERSION="$version" node - <<'EOF'
const fs = require('fs');
const v = process.env.VERSION;
const files = [
  'web/package.json',
  'web/package-lock.json',
  'desktop/package.json',
  'desktop/package-lock.json',
  'desktop/src-tauri/tauri.conf.json',
];
for (const f of files) {
  let text = fs.readFileSync(f, 'utf8');
  const top = /^( {2}"version": )"[^"]*"/m;
  if (!top.test(text)) throw new Error(`${f}: no top-level "version"`);
  text = text.replace(top, `$1"${v}"`);
  // package-lock.json: the root package entry, packages[""].
  text = text.replace(/^( {4}"": \{\n(?: {6}.*\n)*? {6}"version": )"[^"]*"/m, `$1"${v}"`);
  const doc = JSON.parse(text);
  const root = doc.packages && doc.packages[''];
  if (doc.version !== v || (root && root.version !== v)) {
    throw new Error(`${f}: version not updated`);
  }
  fs.writeFileSync(f, text);
}
EOF

# Cargo.toml: the first `version = "…"` line is the [package] version.
tmp="$(mktemp)"
awk -v v="$version" '!done && /^version = "/ { print "version = \"" v "\""; done=1; next } { print }' \
  desktop/src-tauri/Cargo.toml > "$tmp"
cat "$tmp" > desktop/src-tauri/Cargo.toml

# Cargo.lock: the version line right after `name = "astonish-desktop"`.
awk -v v="$version" '
  /^name = "astonish-desktop"$/ { print; hit=1; next }
  hit && /^version = "/ { print "version = \"" v "\""; hit=0; next }
  { hit=0; print }' desktop/src-tauri/Cargo.lock > "$tmp"
cat "$tmp" > desktop/src-tauri/Cargo.lock
rm -f "$tmp"

bash desktop/scripts/check-version.sh
echo "version set to $version"

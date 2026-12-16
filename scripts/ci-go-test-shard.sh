#!/usr/bin/env bash
# Run one shard of the full untagged Go suite (main Build).
#
# Usage: scripts/ci-go-test-shard.sh <shard> [go test flags...]
#   <pkg>:<i>/<n>  tests of one package, round-robin shard i of n
#                  (e.g. pkg/daemon:1/2)
#   rest           every package except those named in SHARDED_PACKAGES
#
# Shards partition top-level Test functions by sorted name, so every test runs
# in exactly one shard. Names are read from *_test.go sources (no compile);
# names that a build tag excludes simply match nothing.
set -euo pipefail

SHARDED_PACKAGES="pkg/daemon pkg/api pkg/launcher"
shard="${1:?shard required}"
shift

if [[ "$shard" == "rest" ]]; then
  module="$(go list -m)"
  exclude=()
  # Guard the exclusion: each sharded package must exist, so a rename cannot
  # silently drop it from every shard.
  for p in $SHARDED_PACKAGES; do
    [[ "$(go list "./$p")" == "$module/$p" ]] || { echo "ci-go-test-shard: missing $p" >&2; exit 2; }
    exclude+=("$module/$p")
  done
  mapfile -t pkgs < <(go list ./... | grep -v -x -F "${exclude[@]/#/-e}")
  exec go test "$@" "${pkgs[@]}"
fi

pkg="${shard%%:*}"
spec="${shard#*:}"
index="${spec%%/*}"
total="${spec#*/}"
case " $SHARDED_PACKAGES " in
  *" $pkg "*) ;;
  *) echo "ci-go-test-shard: $pkg is not in SHARDED_PACKAGES" >&2; exit 2 ;;
esac
if ! [[ "$index" =~ ^[0-9]+$ && "$total" =~ ^[0-9]+$ ]] || (( index < 1 || index > total )); then
  echo "ci-go-test-shard: invalid shard $shard" >&2
  exit 2
fi

mapfile -t names < <(grep -h -o -E '^func Test[A-Za-z0-9_]*\(' "$pkg"/*_test.go | sed -E 's/^func (Test[A-Za-z0-9_]*)\(/\1/' | grep -v '^TestMain$' | sort -u)
selected=()
for i in "${!names[@]}"; do
  if (( i % total == index - 1 )); then
    selected+=("${names[$i]}")
  fi
done
if (( ${#selected[@]} == 0 )); then
  echo "ci-go-test-shard: $shard selects no tests" >&2
  exit 2
fi
echo "ci-go-test-shard: $shard runs ${#selected[@]} of ${#names[@]} top-level tests" >&2
regex="^($(IFS='|'; echo "${selected[*]}"))\$"
exec go test "$@" -run "$regex" "./$pkg"

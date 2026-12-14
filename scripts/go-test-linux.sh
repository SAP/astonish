#!/usr/bin/env bash
# Run a scoped `go test` invocation inside the same Linux runner used by
# scripts/test-pr-linux.sh. Linux-only fixtures (shared file service, mount
# namespaces, openat2 confinement) report BLOCKED on macOS; this executes the
# identical command on Linux instead.
#
# Usage: scripts/go-test-linux.sh ./pkg/sandbox/docker -run 'BotHome' -count=1
#
# Environment:
#   ASTONISH_TEST_RUNNER_IMAGE  image tag (default astonish-test-runner:local)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
IMAGE="${ASTONISH_TEST_RUNNER_IMAGE:-astonish-test-runner:local}"
cd "$ROOT"

command -v docker >/dev/null || { echo "go-test-linux: docker is required" >&2; exit 1; }
[[ $# -gt 0 ]] || { echo "go-test-linux: go test arguments required" >&2; exit 2; }
if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
  docker build -t "$IMAGE" docker/test-runner
fi

args=""
for a in "$@"; do args+=" $(printf '%q' "$a")"; done
INNER="set -eu
cd /work
git config --global --add safe.directory '*'
git init -q && git add -A && git -c user.name=t -c user.email=t@localhost commit -qm snapshot
go test$args"

container="astonish-go-test-$(date +%s)-$$"
cleanup() { docker rm -f -v "$container" >/dev/null 2>&1 || true; }
trap cleanup EXIT INT TERM

docker create --name "$container" --privileged \
  -v astonish-gomod-cache:/go/pkg/mod \
  -v astonish-gobuild-cache:/root/.cache/go-build \
  -e CI=1 -w /work "$IMAGE" bash -c "$INNER" >/dev/null

export COPYFILE_DISABLE=1
TAR_FLAGS=()
if tar --version 2>/dev/null | grep -q bsdtar; then
  TAR_FLAGS=(--no-xattrs --no-mac-metadata --no-acls --no-fflags)
fi
{
  git ls-files -co --exclude-standard -z -- . ':(exclude)tests/e2eboot/TestLive*' |
    while IFS= read -r -d '' path; do
      if [[ -e "$path" || -L "$path" ]]; then printf '%s\0' "$path"; fi
    done
  if [[ -d web/dist ]]; then find web/dist -type f -print0; fi
  find deploy/helm -path '*/charts/*.tgz' -type f -print0 2>/dev/null || true
} | tar ${TAR_FLAGS[@]+"${TAR_FLAGS[@]}"} --null -T - -cf - | docker cp - "$container:/work"

set +e
docker start -a "$container"
status=$?
set -e
if [[ $status -eq 0 ]]; then
  status="$(docker inspect -f '{{.State.ExitCode}}' "$container")"
fi
exit "$status"

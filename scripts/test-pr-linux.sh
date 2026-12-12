#!/usr/bin/env bash
# Run the `make test-pr` selection inside a Linux container.
#
# Several fast-tier roots (the shared file service, openat2 path confinement
# and the Linux fixture stages re-executed by tests/e2eboot/bots_acceptance_driver.py)
# only execute on Linux. CI is Linux; on macOS `make test-pr` delegates here so
# the identical commands run on Linux instead of reporting BLOCKED fixtures.
#
# The container is --privileged because the sandbox file-service fixtures need
# mount/namespace capabilities. It receives a copy of the git tracked +
# untracked (non-ignored) tree plus web/dist; the host tree is never mounted.
# Go module/build and npm caches live in named Docker volumes.
#
# Environment:
#   ASTONISH_TEST_RUNNER_IMAGE  image tag (default astonish-test-runner:local)
#   ASTONISH_TEST_RUNNER_REBUILD=1  force rebuilding the image
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
IMAGE="${ASTONISH_TEST_RUNNER_IMAGE:-astonish-test-runner:local}"
cd "$ROOT"

command -v docker >/dev/null || { echo "test-pr-linux: docker is required" >&2; exit 1; }

if [[ "${ASTONISH_TEST_RUNNER_REBUILD:-0}" == "1" ]] || ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
  echo "test-pr-linux: building $IMAGE from docker/test-runner/Dockerfile"
  docker build -t "$IMAGE" docker/test-runner
fi

# Keep this in sync with the Makefile test-pr-native recipe; npm ci installs Linux node_modules.
# The copy is turned into a one-commit git repository so git-aware tests
# (checkpoint HEAD filtering) see a real HEAD, as in a CI checkout. npm ci runs
# first because Go roots (slides PPTX worker) resolve web/node_modules.
INNER='set -eu
cd /work
git config --global --add safe.directory "*"
git init -q && git add -A && git -c user.name=test-pr -c user.email=test-pr@localhost commit -qm "test-pr snapshot"
(cd web && npm ci --no-audit --no-fund)
python3 -m unittest discover -s tests/testtiers -p "*_test.py"
python3 tests/testtiers/runner.py fast --count 1
cd web && npm test -- --run'

container="astonish-test-pr-$(date +%s)-$$"
cleanup() { docker rm -f -v "$container" >/dev/null 2>&1 || true; }
trap cleanup EXIT INT TERM

docker create --name "$container" --privileged \
  -v astonish-gomod-cache:/go/pkg/mod \
  -v astonish-gobuild-cache:/root/.cache/go-build \
  -v astonish-npm-cache:/root/.npm \
  -e CI=1 -w /work "$IMAGE" bash -c "$INNER" >/dev/null

# macOS tar must not emit AppleDouble (._*) sidecars into the copied tree.
# bsdtar must also drop extended attributes (com.apple.provenance etc.), which
# the Linux overlay filesystem rejects during docker cp extraction.
export COPYFILE_DISABLE=1
TAR_FLAGS=()
if tar --version 2>/dev/null | grep -q bsdtar; then
  TAR_FLAGS=(--no-xattrs --no-mac-metadata --no-acls --no-fflags)
fi
echo "test-pr-linux: copying source tree into $container"
{
  # Skip tracked paths deleted in the working tree; tar would otherwise fail.
  git ls-files -co --exclude-standard -z -- . ':(exclude)tests/e2eboot/TestLive*' |
    while IFS= read -r -d '' path; do
      if [[ -e "$path" || -L "$path" ]]; then printf '%s\0' "$path"; fi
    done
  if [[ -d web/dist ]]; then find web/dist -type f -print0; fi
  # Vendored Helm chart dependencies are gitignored but required by helm template.
  find deploy/helm -path '*/charts/*.tgz' -type f -print0 2>/dev/null || true
} | tar ${TAR_FLAGS[@]+"${TAR_FLAGS[@]}"} --null -T - -cf - | docker cp - "$container:/work"

echo "test-pr-linux: running test-pr inside Linux ($IMAGE)"
set +e
docker start -a "$container"
status=$?
set -e
if [[ $status -eq 0 ]]; then
  status="$(docker inspect -f '{{.State.ExitCode}}' "$container")"
fi
echo "test-pr-linux: exit=$status"
exit "$status"

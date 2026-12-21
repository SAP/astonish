#!/usr/bin/env bash
# Build the Astonish and sandbox-base images straight into colima's Docker
# engine (which is the k3s node's runtime) and helm-upgrade the local stack.
# Skips the ttl.sh push/pull of `make k8s-local-images`, which can stall for
# a long time on slow uplinks. Local images only work on single-node colima.
#
# Usage: bash scripts/k8s-local-dev-deploy.sh
set -euo pipefail
cd "$(dirname "$0")/.."
CTX="${K8S_LOCAL_CONTEXT:-colima}"
T="dev-$(git rev-parse --short HEAD)-$(date +%s)"
echo "Building astonish-local/{astonish,astonish-sandbox-base}:$T ..."
make build-linux-arm64 sandbox-entrypoint >/dev/null
docker buildx build --builder "$CTX" --platform linux/arm64 -f docker/astonish/Dockerfile -t "astonish-local/astonish:$T" --load .
docker buildx build --builder "$CTX" --platform linux/arm64 -f docker/sandbox-base/Dockerfile -t "astonish-local/astonish-sandbox-base:$T" --load .
helm --kube-context "$CTX" upgrade --install astonish deploy/helm/astonish -n astonish --create-namespace \
  -f deploy/helm/astonish/values-local.yaml \
  --set image.repository=astonish-local/astonish --set image.tag="$T" --set image.pullPolicy=IfNotPresent \
  --set sandbox.image.repository=astonish-local/astonish-sandbox-base --set sandbox.image.tag="$T" --set sandbox.image.pullPolicy=IfNotPresent \
  --history-max=3 --wait --timeout=10m
make --no-print-directory k8s-local-expose
echo "Deployed $T"

#!/usr/bin/env bash
# Quick backend loop for the local colima stack: rebuild both images into
# colima's engine (K8S_LOCAL_IMAGES=local, the default) reusing web/dist, then
# helm-upgrade. Thin wrapper so images.env, image pins and cleanup stay in
# one place (the Makefile k8s-local-* targets).
#
# Usage: bash scripts/k8s-local-dev-deploy.sh
set -euo pipefail
cd "$(dirname "$0")/.."
make --no-print-directory k8s-local-images K8S_LOCAL_SKIP_UI="${K8S_LOCAL_SKIP_UI:-1}"
make --no-print-directory k8s-local-deploy

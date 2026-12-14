# Linux test runner for `make test-pr` on non-Linux developer machines.
#
# Several fast-tier roots (shared file service, openat2 confinement, Linux
# fixture stages) only execute on Linux. CI runs on Linux natively; on macOS
# scripts/test-pr-linux.sh builds this image and runs the unchanged test-pr
# commands inside a privileged container. Tool versions are pinned and
# checksum-verified; nothing is fetched at test time.
FROM golang:1.26-bookworm

ARG TARGETARCH
ARG HELM_VERSION=v3.19.0
ARG HELM_SHA256_AMD64=a7f81ce08007091b86d8bd696eb4d86b8d0f2e1b9f6c714be62f82f96a594496
ARG HELM_SHA256_ARM64=440cf7add0aee27ebc93fada965523c1dc2e0ab340d4348da2215737fc0d76ad
ARG NODE_VERSION=v24.24.0
ARG NODE_SHA256_AMD64=e18f625c59096773a08eabc889e41a9b44a265478ca3ad36441b66f8216dde17
ARG NODE_SHA256_ARM64=1d72b6c0f94bed300f455af7a57c373b1b899cf6768c51176b336a200db5de31

# python3: tier selector; ripgrep + build-essential: same as the CI Build job.
RUN apt-get update \
 && apt-get install -y --no-install-recommends python3 ripgrep build-essential xz-utils ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*

RUN set -eu; \
    arch="${TARGETARCH:-$(dpkg --print-architecture)}"; \
    case "$arch" in \
      amd64) helm_sum="$HELM_SHA256_AMD64"; node_arch=x64; node_sum="$NODE_SHA256_AMD64" ;; \
      arm64) helm_sum="$HELM_SHA256_ARM64"; node_arch=arm64; node_sum="$NODE_SHA256_ARM64" ;; \
      *) echo "unsupported architecture: $arch" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/helm.tgz "https://get.helm.sh/helm-${HELM_VERSION}-linux-${arch}.tar.gz"; \
    echo "${helm_sum}  /tmp/helm.tgz" | sha256sum -c -; \
    tar -xzf /tmp/helm.tgz -C /tmp; \
    install -m 0755 "/tmp/linux-${arch}/helm" /usr/local/bin/helm; \
    curl -fsSL -o /tmp/node.tar.xz "https://nodejs.org/dist/${NODE_VERSION}/node-${NODE_VERSION}-linux-${node_arch}.tar.xz"; \
    echo "${node_sum}  /tmp/node.tar.xz" | sha256sum -c -; \
    tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1 --no-same-owner; \
    rm -rf /tmp/helm.tgz /tmp/linux-* /tmp/node.tar.xz; \
    helm version --short; node --version; npm --version

WORKDIR /work

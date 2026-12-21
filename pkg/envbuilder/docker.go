package envbuilder

// Nested Docker support for environments (sessions with Docker enabled). The engine is installed into the environment layer
// (never into @base); its data lives on a per-session volume outside the
// overlay (see sandbox.NestedDockerBackend), so images are never captured.

const (
	// StepDocker is the build/prove step that installs or starts Docker.
	StepDocker = "docker"

	// DockerUpPath starts dockerd idempotently and waits until it answers.
	DockerUpPath = "/usr/local/bin/astonish-dockerd-up"
	// DockerDownPath stops dockerd and scrubs its runtime files.
	DockerDownPath = "/usr/local/bin/astonish-dockerd-down"
)

// DockerUpCommand starts Docker when the environment installed the helper and
// is a no-op otherwise. The cgroup fix runs here too, so environments whose
// helper predates it still get working container limits.
func DockerUpCommand() string {
	return "if [ -x " + DockerUpPath + " ]; then " + dockerCgroupFix + DockerUpPath + "; fi"
}

// dockerCgroupFix prepares cgroup v2 for a nested dockerd (shell fragment).
const dockerCgroupFix = `# cgroup v2 nesting (as docker:dind does): the session's processes sit in the
# container's root cgroup, so dockerd cannot delegate memory/io controllers to
# its containers, and the hierarchy ends up "domain threaded" — where every
# container with --memory/--cpus fails to start. Move the processes into a
# leaf and enable all controllers first. Idempotent; once the root is threaded
# only a container restart (pause and resume the session) can undo it.
cg=/sys/fs/cgroup
if [ -f "$cg/cgroup.controllers" ]; then
  case "$(cat "$cg/cgroup.type" 2>/dev/null)" in
    domain)
      mkdir -p "$cg/init" 2>/dev/null
      for _ in 1 2 3; do
        for p in $(cat "$cg/cgroup.procs" 2>/dev/null); do echo "$p" > "$cg/init/cgroup.procs" 2>/dev/null; done
      done
      for c in $(cat "$cg/cgroup.controllers"); do echo "+$c" > "$cg/cgroup.subtree_control" 2>/dev/null; done
      ;;
    "domain threaded")
      echo "astonish-dockerd-up: the session's cgroup is in threaded mode, so containers with memory/CPU limits cannot start; pause and resume the session to reset it" >&2
      ;;
  esac
fi
`

const dockerUpScript = `#!/bin/sh
# astonish-dockerd-up: start the nested Docker engine (idempotent).
docker info >/dev/null 2>&1 && exit 0
mkdir -p /var/lib/docker
LOG=/tmp/astonish-dockerd.log
` + dockerCgroupFix + `wait_up() {
  i=0
  while [ $i -lt 30 ]; do
    docker info >/dev/null 2>&1 && return 0
    i=$((i+1)); sleep 1
  done
  return 1
}
rm -f /var/run/docker.pid /run/docker.pid
nohup dockerd --data-root /var/lib/docker >"$LOG" 2>&1 &
wait_up && exit 0
for p in $(pidof dockerd 2>/dev/null); do kill -TERM "$p" 2>/dev/null; done; sleep 2
for p in $(pidof dockerd 2>/dev/null); do kill -KILL "$p" 2>/dev/null; done
rm -f /var/run/docker.pid /run/docker.pid /var/run/docker.sock
echo "dockerd did not start with the default storage driver; retrying with vfs" >>"$LOG"
nohup dockerd --data-root /var/lib/docker --storage-driver=vfs >>"$LOG" 2>&1 &
wait_up && exit 0
echo "dockerd failed to start:" >&2
tail -n 30 "$LOG" >&2
exit 1
`

const dockerDownScript = `#!/bin/sh
# astonish-dockerd-down: stop the nested Docker engine and scrub runtime files.
for p in $(pidof dockerd containerd 2>/dev/null); do kill -TERM "$p" 2>/dev/null; done
i=0
while [ $i -lt 10 ] && pidof dockerd >/dev/null 2>&1; do i=$((i+1)); sleep 1; done
for p in $(pidof dockerd containerd 2>/dev/null); do kill -KILL "$p" 2>/dev/null; done
rm -f /var/run/docker.pid /var/run/docker.sock /run/docker.pid /run/docker.sock
rm -rf /run/docker /run/containerd /var/run/docker /var/run/containerd
exit 0
`

// DockerInstallScript installs the Docker engine from Docker's official apt
// repository (docker-ce, containerd.io and the buildx and compose plugins)
// and writes the up/down helpers. There is no fallback: when the repository
// is unreachable or the install fails, it exits non-zero with a clear
// message instead of installing a different Docker. It is idempotent: an
// existing install that already has buildx and compose is kept; one without
// them (for example Debian's docker.io) is replaced.
func DockerInstallScript() string {
	return `set -e
export DEBIAN_FRONTEND=noninteractive
fail() { echo "astonish: $*" >&2; exit 1; }
if ! command -v dockerd >/dev/null 2>&1 || ! docker buildx version >/dev/null 2>&1 || ! docker compose version >/dev/null 2>&1; then
  apt-get update || fail "apt-get update failed; cannot install Docker."
  apt-get install -y --no-install-recommends ca-certificates curl gnupg iptables || fail "installing curl/gnupg/iptables failed; cannot install Docker."
  install -m 0755 -d /etc/apt/keyrings
  . /etc/os-release
  curl -fsSL "https://download.docker.com/linux/${ID:-debian}/gpg" -o /etc/apt/keyrings/docker.asc \
    || fail "Docker's package repository (download.docker.com) is unreachable from this session. Docker was not installed. Allow access to download.docker.com and try again."
  chmod a+r /etc/apt/keyrings/docker.asc
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/${ID:-debian} ${VERSION_CODENAME} stable" > /etc/apt/sources.list.d/docker.list
  apt-get update || fail "reading Docker's package repository (download.docker.com) failed. Docker was not installed."
  apt-get install -y --no-install-recommends docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin \
    || fail "installing docker-ce, docker-buildx-plugin and docker-compose-plugin from download.docker.com failed. Docker was not installed."
  echo "installed Docker from download.docker.com"
fi
cat > ` + DockerUpPath + ` <<'ASTONISH_DOCKERD_UP'
` + dockerUpScript + `ASTONISH_DOCKERD_UP
cat > ` + DockerDownPath + ` <<'ASTONISH_DOCKERD_DOWN'
` + dockerDownScript + `ASTONISH_DOCKERD_DOWN
chmod 0755 ` + DockerUpPath + ` ` + DockerDownPath + `
rm -rf /var/lib/apt/lists/*
dockerd --version
docker buildx version || fail "docker buildx is missing after the install."
docker compose version || fail "docker compose is missing after the install."
`
}

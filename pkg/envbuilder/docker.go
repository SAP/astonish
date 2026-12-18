package envbuilder

// Nested Docker support for environments whose recipe declares
// `requires: [docker]`. The engine is installed into the environment layer
// (never into @base); its data lives on a per-session volume outside the
// overlay (see sandbox.NestedDockerBackend), so images are never captured.

const (
	// CapabilityDocker is the Recipe.Requires entry that asks for a Docker
	// engine inside the environment.
	CapabilityDocker = "docker"

	// StepDocker is the build/prove step that installs or starts Docker.
	StepDocker = "docker"

	// DockerUpPath starts dockerd idempotently and waits until it answers.
	DockerUpPath = "/usr/local/bin/astonish-dockerd-up"
	// DockerDownPath stops dockerd and scrubs its runtime files.
	DockerDownPath = "/usr/local/bin/astonish-dockerd-down"
)

// RequiresDocker reports whether the recipe asks for a Docker engine.
func (r *Recipe) RequiresDocker() bool {
	if r == nil {
		return false
	}
	for _, c := range r.Requires {
		if c == CapabilityDocker {
			return true
		}
	}
	return false
}

// DockerUpCommand starts Docker when the environment installed the helper and
// is a no-op otherwise.
func DockerUpCommand() string {
	return "if [ -x " + DockerUpPath + " ]; then " + DockerUpPath + "; fi"
}

const dockerUpScript = `#!/bin/sh
# astonish-dockerd-up: start the nested Docker engine (idempotent).
docker info >/dev/null 2>&1 && exit 0
mkdir -p /var/lib/docker
LOG=/tmp/astonish-dockerd.log
wait_up() {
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

// DockerInstallScript installs the Docker engine (official apt repository,
// falling back to Debian's docker.io) and writes the up/down helpers. It is
// idempotent: an existing dockerd skips the package install.
func DockerInstallScript() string {
	return `set -e
export DEBIAN_FRONTEND=noninteractive
if ! command -v dockerd >/dev/null 2>&1; then
  apt-get update
  apt-get install -y --no-install-recommends ca-certificates curl gnupg iptables
  if ( set -e
       install -m 0755 -d /etc/apt/keyrings
       . /etc/os-release
       curl -fsSL "https://download.docker.com/linux/${ID:-debian}/gpg" -o /etc/apt/keyrings/docker.asc
       chmod a+r /etc/apt/keyrings/docker.asc
       echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/${ID:-debian} ${VERSION_CODENAME} stable" > /etc/apt/sources.list.d/docker.list
       apt-get update
       apt-get install -y --no-install-recommends docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
     ); then
    echo "installed Docker from download.docker.com"
  else
    echo "Docker apt repository unavailable; falling back to docker.io"
    rm -f /etc/apt/sources.list.d/docker.list
    apt-get update
    apt-get install -y --no-install-recommends docker.io
  fi
fi
cat > ` + DockerUpPath + ` <<'ASTONISH_DOCKERD_UP'
` + dockerUpScript + `ASTONISH_DOCKERD_UP
cat > ` + DockerDownPath + ` <<'ASTONISH_DOCKERD_DOWN'
` + dockerDownScript + `ASTONISH_DOCKERD_DOWN
chmod 0755 ` + DockerUpPath + ` ` + DockerDownPath + `
rm -rf /var/lib/apt/lists/*
dockerd --version
`
}

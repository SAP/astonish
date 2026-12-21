package envbuilder

import (
	"strings"
	"testing"
)

func TestDockerScriptsShape(t *testing.T) {
	s := DockerInstallScript()
	for _, want := range []string{
		"command -v dockerd", "download.docker.com", "docker-ce", "docker-buildx-plugin", "docker-compose-plugin",
		"docker buildx version", "docker compose version", "Docker was not installed",
		"--data-root /var/lib/docker", "--storage-driver=vfs", DockerUpPath, DockerDownPath, "rm -rf /run/docker",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("install script missing %q", want)
		}
	}
	// No fallback to another Docker (e.g. Debian's docker.io without buildx).
	if strings.Contains(s, "install -y --no-install-recommends docker.io") || strings.Contains(s, "falling back") {
		t.Error("install script must not fall back to docker.io")
	}
	for _, bad := range []string{"-v /var/run/docker.sock", "docker.sock:"} {
		if strings.Contains(s, bad) {
			t.Errorf("install script must not mount a host Docker socket (%q)", bad)
		}
	}
	if got := DockerUpCommand(); !strings.Contains(got, "[ -x "+DockerUpPath+" ]") {
		t.Errorf("DockerUpCommand = %q", got)
	}
}

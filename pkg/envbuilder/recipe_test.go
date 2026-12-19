package envbuilder

import (
	"strings"
	"testing"
)

func TestDockerScriptsShape(t *testing.T) {
	s := DockerInstallScript()
	for _, want := range []string{
		"command -v dockerd", "download.docker.com", "docker-ce", "docker-compose-plugin", "docker.io",
		"--data-root /var/lib/docker", "--storage-driver=vfs", DockerUpPath, DockerDownPath, "rm -rf /run/docker",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("install script missing %q", want)
		}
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

func TestRecipeDirFor(t *testing.T) {
	if got := RecipeDirFor("/root/workspace"); got != "/root/.astonish/project" {
		t.Fatalf("docker = %q", got)
	}
	if got := RecipeDirFor("/sandbox/workspace"); got != "/sandbox/.astonish/project" {
		t.Fatalf("openshell = %q", got)
	}
}

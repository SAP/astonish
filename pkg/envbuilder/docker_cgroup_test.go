package envbuilder

import (
	"os/exec"
	"strings"
	"testing"
)

func TestDockerHelpersPrepareCgroupV2(t *testing.T) {
	for name, script := range map[string]string{"up": dockerUpScript, "install": DockerInstallScript(), "command": DockerUpCommand()} {
		if !strings.Contains(script, `"$cg/init/cgroup.procs"`) || !strings.Contains(script, `"$cg/cgroup.subtree_control"`) {
			t.Fatalf("%s: no cgroup v2 delegation", name)
		}
		if out, err := exec.Command("sh", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("%s: shell syntax: %v %s", name, err, out)
		}
	}
	// The fix runs before dockerd starts.
	if strings.Index(dockerUpScript, "cgroup.subtree_control") > strings.Index(dockerUpScript, "nohup dockerd") {
		t.Fatal("cgroup fix must precede dockerd")
	}
}

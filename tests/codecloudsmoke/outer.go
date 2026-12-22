package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// The harness inspects a session's outer container (outside the overlay
// chroot): `docker exec` on the Docker backend, `kubectl exec` on the
// session pod when ASTONISH_CC_K8S_CONTEXT is set (run-k8s.sh).

func k8sContext() string { return strings.TrimSpace(os.Getenv("ASTONISH_CC_K8S_CONTEXT")) }

func k8sSandboxNS() string {
	if ns := strings.TrimSpace(os.Getenv("ASTONISH_CC_K8S_SANDBOX_NS")); ns != "" {
		return ns
	}
	return "astonish-sandbox"
}

// outerAvailable reports whether the outer container can be inspected.
func outerAvailable() bool {
	tool := "docker"
	if k8sContext() != "" {
		tool = "kubectl"
	}
	_, err := exec.LookPath(tool)
	return err == nil
}

// outerTarget is the session's outer container (Docker) or pod (k8s).
func outerTarget(sessionID string) (string, error) {
	if k8sContext() == "" {
		return dockerContainer(sessionID)
	}
	out, err := exec.Command("kubectl", "--context", k8sContext(), "-n", k8sSandboxNS(), "get", "pods", // #nosec G204 -- test harness
		"-l", "astonish.io/session-id="+sessionID, "--field-selector=status.phase=Running", "-o", "name").Output()
	if err != nil {
		return "", fmt.Errorf("kubectl get pods: %w", err)
	}
	name := strings.TrimSpace(string(out))
	if name == "" || strings.Contains(name, "\n") {
		return "", fmt.Errorf("session pod for %s not found (%q)", sessionID, name)
	}
	return strings.TrimPrefix(name, "pod/"), nil
}

// outerExec runs a shell script in the outer container of target.
func outerExec(target, script string, stdin io.Reader) ([]byte, error) {
	var cmd *exec.Cmd
	if k8sContext() == "" {
		args := []string{"exec"}
		if stdin != nil {
			args = append(args, "-i")
		}
		cmd = exec.Command("docker", append(args, target, "sh", "-c", script)...) // #nosec G204 -- test harness
	} else {
		args := []string{"--context", k8sContext(), "-n", k8sSandboxNS(), "exec"}
		if stdin != nil {
			args = append(args, "-i")
		}
		cmd = exec.Command("kubectl", append(args, target, "-c", "sandbox", "--", "sh", "-c", script)...) // #nosec G204 -- test harness
	}
	cmd.Stdin = stdin
	return cmd.CombinedOutput()
}

// outerSpec is the session container's (Docker) or pod's (k8s) full spec as
// JSON, for checks that secrets never reach it.
func outerSpec(target string) ([]byte, error) {
	if k8sContext() == "" {
		return exec.Command("docker", "inspect", target).Output() // #nosec G204 -- test harness
	}
	return exec.Command("kubectl", "--context", k8sContext(), "-n", k8sSandboxNS(), "get", "pod", target, "-o", "json").Output() // #nosec G204 -- test harness
}

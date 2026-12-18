package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

// registerDockerStages is called from setup.go's init so the Docker stages
// run after github/setup (stages run in registration order).
func registerDockerStages() {
	register("docker-session", dockerSessionStage)
	register("docker-env", dockerEnvStage)
}

// dockerContainer is the outer session container of a sandbox session.
func dockerContainer(sessionID string) (string, error) {
	out, err := exec.Command("docker", "ps", "-q", "--filter", "label=astonish.session_id="+sessionID).Output()
	if err != nil {
		return "", fmt.Errorf("docker ps: %w", err)
	}
	id := strings.TrimSpace(string(out))
	if id == "" || strings.Contains(id, "\n") {
		return "", fmt.Errorf("session container for %s not found (%q)", sessionID, id)
	}
	return id, nil
}

// enableDocker calls POST /api/code/sessions/{id}/docker (the enable_docker
// tool's route). skip is true when the backend cannot run Docker.
func (h *harness) enableDocker(sid string, bodies *[]string) (skip bool, err error) {
	code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+sid+"/docker", nil)
	if err != nil || code != http.StatusOK {
		return false, fmt.Errorf("enable docker: HTTP %d %s %v", code, data, err)
	}
	*bodies = append(*bodies, string(data))
	var out struct {
		Enabled bool   `json:"enabled"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &out)
	if !out.Enabled {
		if strings.Contains(out.Message, "cannot run Docker") {
			return true, nil
		}
		return false, fmt.Errorf("enable docker: %s", out.Message)
	}
	return false, nil
}

// importDockerRepo seeds and imports a repository that uses Docker and
// starts its environment step session.
func (h *harness) importDockerRepo(content string, bodies *[]string) (*importedProject, string, error) {
	p, _, err := h.importRepo(map[string]string{
		"index.html": content + "\n",
		"Dockerfile": "FROM busybox\nCOPY index.html /www/index.html\n",
	}, bodies)
	if err != nil {
		return p, "", err
	}
	_, raw, err := h.importedProject(p.ID)
	if err != nil {
		return p, "", err
	}
	var hints struct {
		Setup struct {
			RepoMap struct {
				DockerHints []string `json:"dockerHints"`
			} `json:"repoMap"`
		} `json:"setup"`
	}
	_ = json.Unmarshal([]byte(raw), &hints)
	if len(hints.Setup.RepoMap.DockerHints) == 0 {
		return p, "", fmt.Errorf("repo map has no docker hints: %s", raw)
	}
	start, err := h.startSetup(p.ID, "environment", bodies)
	if err != nil {
		return p, "", err
	}
	if err := h.waitRunning(start.Session.ID, 180*time.Second); err != nil {
		return p, start.Session.ID, err
	}
	return p, start.Session.ID, nil
}

// dockerSessionStage enables Docker in an environment-step session and runs a
// container there; Docker's data must live outside the session overlay.
func dockerSessionStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	token, err := fakeGitHubToken()
	if err != nil {
		return h.fail("connect", err)
	}
	content := "hello-docker-" + randToken()
	p, sid, err := h.importDockerRepo(content, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import-and-start", err)
	}
	h.pass("import-docker-repo-hints-and-session")

	skip, err := h.enableDocker(sid, &bodies)
	if err != nil {
		return h.fail("enable-docker", err)
	}
	if skip {
		h.skip("enable-docker", "sandbox backend cannot run Docker")
		return nil
	}
	h.pass("enable-docker")

	out, err := h.termExec(sid, "docker info --format '{{.ServerVersion}}' >/dev/null && docker run --rm busybox echo ok-$((40+2)) && echo DOCKER-RUN-DONE", "DOCKER-RUN-DONE", 5*time.Minute)
	if err != nil || !strings.Contains(out, "ok-42") {
		return h.fail("docker-run", fmt.Errorf("%v: %s", err, out))
	}
	h.pass("docker-run-busybox")

	if _, err := h.termExec(sid, "grep -qs ' /var/lib/docker ' /proc/mounts && echo DOCKER-VOL-OK", "DOCKER-VOL-OK", 30*time.Second); err != nil {
		return h.fail("docker-data-volume", err)
	}
	cid, err := dockerContainer(sid)
	if err != nil {
		return h.fail("docker-data-volume", err)
	}
	// Only overlay whiteout markers (.wh.*) of the empty mount point may exist.
	upper, _ := exec.Command("docker", "exec", cid, "sh", "-c", "ls -A /var/astonish/overlay/upper/var/lib/docker 2>/dev/null | grep -v '^\\.wh\\.' | head").Output()
	if strings.TrimSpace(string(upper)) != "" {
		return h.fail("docker-data-volume", fmt.Errorf("docker data leaked into the overlay upper: %s", upper))
	}
	data, _ := exec.Command("docker", "exec", cid, "sh", "-c", "ls -A /var/astonish/docker | head").Output()
	if !strings.Contains(string(data), "overlay2") && !strings.Contains(string(data), "vfs") {
		return h.fail("docker-data-volume", fmt.Errorf("docker volume has no storage driver data: %q", data))
	}
	h.pass("docker-data-outside-overlay")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")
	if code, err := h.deleteSession(sid); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete session HTTP %d %v", code, err))
	}
	h.pass("cleanup")
	return nil
}

// dockerEnvStage saves a requires-docker recipe whose start script runs a
// busybox httpd container, proves it, and boots a new session on it.
func dockerEnvStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	token, err := fakeGitHubToken()
	if err != nil {
		return h.fail("connect", err)
	}
	content := "hello-docker-env-" + randToken()
	p, sid, err := h.importDockerRepo(content, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import-and-start", err)
	}
	skip, err := h.enableDocker(sid, &bodies)
	if err != nil {
		return h.fail("enable-docker", err)
	}
	if skip {
		h.skip("all", "sandbox backend cannot run Docker")
		return nil
	}
	h.pass("enable-docker")

	envYAML := fmt.Sprintf("version: 1\nrequires: [docker]\nready:\n  - port: %d\n    timeout_sec: 180\nsmoke:\n  - port: %d\n    path: /\n    expect: %s\n", previewPort, previewPort, content)
	start := fmt.Sprintf("#!/bin/sh\ncd /root/workspace\ndocker rm -f web >/dev/null 2>&1\ndocker run -d --name web -p %d:80 -v \"$PWD\":/www busybox httpd -f -p 80 -h /www\n", previewPort)
	cmd := "cd /root/workspace && printf '%s' " + shellSingle(envYAML) + " > .astonish/env.yaml && printf '%s' " + shellSingle(start) + " > .astonish/start-services.sh && echo DOCKER-RECIPE-OK"
	if _, err := h.termExec(sid, cmd, "DOCKER-RECIPE-OK", 60*time.Second); err != nil {
		return h.fail("write-recipe", err)
	}
	h.pass("write-requires-docker-recipe")

	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/environment", map[string]string{"sessionId": sid})
	if err != nil || code != http.StatusAccepted {
		return h.fail("save-environment", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	ready, err := h.waitProjectReady(p.ID, 1, &bodies)
	if err != nil {
		return h.fail("env-v1", err)
	}
	var buildLog, proveLog string
	for _, st := range ready.Steps {
		switch st.ID {
		case "build":
			buildLog = st.Log
		case "prove":
			proveLog = st.Log
		}
	}
	// Pipeline step logs carry the builder's lines without step prefixes.
	const dockerReady = "docker data volume ready"
	if !strings.Contains(buildLog, dockerReady) || !strings.Contains(proveLog, dockerReady) || !strings.Contains(proveLog, "smoke") {
		raw, _ := json.Marshal(ready.Steps)
		return h.fail("env-v1", fmt.Errorf("build/prove logs lack docker or smoke steps: %.3000s", raw))
	}
	h.pass("env-v1-built-and-proven-with-docker")

	psid, err := h.startProjectSessionAndCheck(p.ID, 1, content)
	if err != nil {
		return h.fail("project-session-env-v1", err)
	}
	h.pass("project-session-starts-docker-and-serves-container")

	cid, err := dockerContainer(psid)
	if err != nil {
		return h.fail("layer-has-no-images", err)
	}
	layerCheck := `IFS=,; for l in $ASTONISH_LAYER_CHAIN; do r=/mnt/astonish-layers/$l/rootfs; [ -d "$r" ] || r=$(readlink -f /mnt/astonish-layers/$l)/rootfs; for b in usr/bin/dockerd usr/sbin/dockerd; do [ -e "$r/$b" ] && echo HAS-DOCKERD; done; ls -A "$r/var/lib/docker" 2>/dev/null | grep -v '^[.]wh[.]' | head -3; done; echo LAYER-CHECK-DONE`
	out, err := exec.Command("docker", "exec", cid, "sh", "-c", layerCheck).CombinedOutput()
	got := strings.TrimSpace(string(out))
	rest := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(got, "HAS-DOCKERD", ""), "LAYER-CHECK-DONE", ""))
	if err != nil || !strings.Contains(got, "HAS-DOCKERD") || rest != "" {
		return h.fail("layer-has-no-images", fmt.Errorf("layer check: %q %v", got, err))
	}
	h.pass("layer-has-dockerd-but-no-image-data")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")
	for _, s := range []string{sid, psid} {
		if code, err := h.deleteSession(s); err != nil || code != http.StatusNoContent {
			return h.fail("cleanup", fmt.Errorf("delete session HTTP %d %v", code, err))
		}
	}
	h.pass("cleanup")
	return nil
}

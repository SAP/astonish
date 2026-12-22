package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type smokeResources struct {
	MemoryMiB    int  `json:"memoryMiB"`
	CPUs         int  `json:"cpus"`
	MaxMemoryMiB int  `json:"maxMemoryMiB"`
	MaxCPUs      int  `json:"maxCpus"`
	LiveResize   bool `json:"liveResize"`
}

// containerLimits returns HostConfig.Memory (bytes) and NanoCpus of a
// session's container.
func containerLimits(sessionID string) (mem, nano int64, err error) {
	cid, err := dockerContainer(sessionID)
	if err != nil {
		return 0, 0, err
	}
	out, err := exec.Command("docker", "inspect", "--format", "{{.HostConfig.Memory}} {{.HostConfig.NanoCpus}}", cid).Output()
	if err != nil {
		return 0, 0, fmt.Errorf("docker inspect: %w", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return 0, 0, fmt.Errorf("docker inspect output %q", out)
	}
	mem, _ = strconv.ParseInt(f[0], 10, 64)
	nano, _ = strconv.ParseInt(f[1], 10, 64)
	return mem, nano, nil
}

func (h *harness) newProjectSession(projectID string) (string, error) {
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+projectID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return "", fmt.Errorf("HTTP %d %s %v", code, data, err)
	}
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	return s.ID, h.waitRunning(s.ID, 180*time.Second)
}

// resourcesStage sets a project's memory/CPUs and checks the running session
// is resized in place, a new session starts with the same limits, and an
// over-capacity request is rejected.
func resourcesStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	p, _, err := h.importRepo(map[string]string{"index.html": "resources\n"}, &[]string{})
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	sid, err := h.newProjectSession(p.ID)
	if err != nil {
		return h.fail("session", err)
	}
	code, data, err := h.request(http.MethodGet, "/api/code/projects/"+p.ID, nil)
	if err != nil || code != http.StatusOK {
		return h.fail("view", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var view struct {
		Resources smokeResources `json:"resources"`
	}
	_ = json.Unmarshal(data, &view)
	res := view.Resources
	if k8sContext() != "" {
		return h.resourcesK8s(p.ID, sid, res)
	}
	if !res.LiveResize || res.MaxCPUs == 0 || res.MaxMemoryMiB == 0 {
		return h.fail("view", fmt.Errorf("resources view %+v", res))
	}
	h.pass("view-reports-host-capacity")

	cpus := 3
	if res.MaxCPUs-1 < cpus {
		cpus = res.MaxCPUs - 1
	}
	if cpus < 1 {
		cpus = 1
	}
	mem := 4096
	if res.MaxMemoryMiB < mem {
		mem = 1024
	}
	code, data, err = h.request(http.MethodPut, "/api/code/projects/"+p.ID+"/resources", map[string]int{"memoryMiB": mem, "cpus": cpus})
	if err != nil || code != http.StatusOK {
		return h.fail("put", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var put struct {
		Applied int `json:"applied"`
		Failed  int `json:"failed"`
	}
	_ = json.Unmarshal(data, &put)
	if put.Applied < 1 || put.Failed != 0 {
		return h.fail("put", fmt.Errorf("response %s", data))
	}
	wantMem, wantNano := int64(mem)*1024*1024, int64(cpus)*1_000_000_000
	gotMem, gotNano, err := containerLimits(sid)
	if err != nil || gotMem != wantMem || gotNano != wantNano {
		return h.fail("live-resize", fmt.Errorf("memory=%d nano=%d want %d/%d %v", gotMem, gotNano, wantMem, wantNano, err))
	}
	h.pass(fmt.Sprintf("running-session-resized-%dMiB-%dcpu", mem, cpus))

	sid2, err := h.newProjectSession(p.ID)
	if err != nil {
		return h.fail("new-session", err)
	}
	gotMem, gotNano, err = containerLimits(sid2)
	if err != nil || gotMem != wantMem || gotNano != wantNano {
		return h.fail("new-session-limits", fmt.Errorf("memory=%d nano=%d want %d/%d %v", gotMem, gotNano, wantMem, wantNano, err))
	}
	h.pass("new-session-has-project-limits")

	code, data, err = h.request(http.MethodPut, "/api/code/projects/"+p.ID+"/resources", map[string]int{"memoryMiB": (res.MaxMemoryMiB*10 + 1024) / 256 * 256})
	if err != nil || code != http.StatusBadRequest {
		return h.fail("over-capacity", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	h.pass("over-capacity-rejected")

	for _, id := range []string{sid, sid2} {
		if code, err := h.deleteSession(id); err != nil || code != http.StatusNoContent {
			return h.fail("cleanup", fmt.Errorf("HTTP %d %v", code, err))
		}
	}
	h.pass("cleanup")
	return nil
}

// resourcesK8s: Kubernetes has no live resize; a changed size is saved and
// applies to new sessions, whose pod limits match it.
func (h *harness) resourcesK8s(projectID, sid string, res smokeResources) error {
	if res.LiveResize {
		return h.fail("view", fmt.Errorf("kubernetes reported live resize: %+v", res))
	}
	h.pass("view-reports-no-live-resize")
	const mem, cpus = 1536, 1
	code, data, err := h.request(http.MethodPut, "/api/code/projects/"+projectID+"/resources", map[string]int{"memoryMiB": mem, "cpus": cpus})
	if err != nil || code != http.StatusOK || !strings.Contains(string(data), `"liveResize":false`) {
		return h.fail("put", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	h.pass("saved-for-new-sessions")
	sid2, err := h.newProjectSession(projectID)
	if err != nil {
		return h.fail("new-session", err)
	}
	pod, err := outerTarget(sid2)
	if err != nil {
		return h.fail("new-session-limits", err)
	}
	out, err := exec.Command("kubectl", "--context", k8sContext(), "-n", k8sSandboxNS(), "get", "pod", pod, "-o", // #nosec G204 -- test harness
		"jsonpath={.spec.containers[0].resources.limits.memory} {.spec.containers[0].resources.limits.cpu}").Output()
	if err != nil || strings.TrimSpace(string(out)) != fmt.Sprintf("%dMi %d", mem, cpus) {
		return h.fail("new-session-limits", fmt.Errorf("pod limits %q %v", out, err))
	}
	h.pass("new-session-has-project-limits")
	for _, id := range []string{sid, sid2} {
		if code, err := h.deleteSession(id); err != nil || code != http.StatusNoContent {
			return h.fail("cleanup", fmt.Errorf("HTTP %d %v", code, err))
		}
	}
	h.pass("cleanup")
	return nil
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

func init() { register("idle", idleStage) }

// idleStage proves idle pause with a short limit (ASTONISH_CC_IDLE_PAUSE,
// exported to the daemon as ASTONISH_CODE_IDLE_PAUSE by run.sh): terminal
// and preview activity keep a session running past the limit; once activity
// stops the daemon pauses it even while its status is polled; the container
// is stopped but kept; Resume restores files and the serving target.
func idleStage(h *harness) error {
	raw := os.Getenv("ASTONISH_CC_IDLE_PAUSE")
	if raw == "" {
		h.skip("all", "ASTONISH_CC_IDLE_PAUSE not set")
		return nil
	}
	limit, err := time.ParseDuration(raw)
	if err != nil || limit <= 0 {
		return h.fail("config", fmt.Errorf("bad ASTONISH_CC_IDLE_PAUSE %q", raw))
	}
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	content := "hello-idle-" + randToken()
	p, _, err := h.importRepo(map[string]string{"index.html": content + "\n", "Makefile": makefileSeed()}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail("session", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("session", err)
	}
	if ts, err := h.makeTargets(s.ID); err != nil {
		return h.fail("targets", err)
	} else if !ts.MakeAvailable {
		if _, err := h.termExec(s.ID, "(command -v make || (apt-get update -qq && apt-get install -y -qq make)) >/tmp/cc-make.log 2>&1; command -v make && echo MAKE-OK", "MAKE-OK", 300*time.Second); err != nil {
			return h.fail("install-make", err)
		}
	}
	if err := h.runTarget(s.ID, "serve"); err != nil {
		return h.fail("serve", err)
	}
	pp, err := h.waitPreviewPort(s.ID, makefilePort, 90*time.Second)
	if err != nil {
		return h.fail("serve", err)
	}

	// Busy: terminal and preview traffic past the limit keeps it running.
	busyUntil := time.Now().Add(limit + 15*time.Second)
	for i := 0; time.Now().Before(busyUntil); i++ {
		if i%2 == 0 {
			if _, err := h.termExec(s.ID, fmt.Sprintf("echo BUSY-%d", i), fmt.Sprintf("BUSY-%d", i), 30*time.Second); err != nil {
				return h.fail("activity-keeps-session-running", err)
			}
		} else if code, _, err := getBody(h.client, pp.PreviewURL, nil); err != nil || code != http.StatusOK {
			return h.fail("activity-keeps-session-running", fmt.Errorf("preview HTTP %d %v", code, err))
		}
		if _, cur, err := h.getSession(s.ID); err != nil || cur.Status != "running" {
			return h.fail("activity-keeps-session-running", fmt.Errorf("session %+v %v while active", cur, err))
		}
		time.Sleep(8 * time.Second)
	}
	h.pass("activity-keeps-session-running")

	// Idle: only Studio-like polling; the daemon pauses it.
	var paused struct {
		Status           string `json:"status"`
		PausedReason     string `json:"pausedReason"`
		IdleLimitMinutes int    `json:"idleLimitMinutes"`
		Container        string `json:"container"`
	}
	start := time.Now()
	err = waitFor(limit+5*time.Minute, func() (bool, error) {
		_, _, _ = h.ports(s.ID)
		code, data, err := h.request(http.MethodGet, "/api/code/sessions/"+s.ID, nil)
		if err != nil || code != http.StatusOK {
			return false, fmt.Errorf("HTTP %d %v", code, err)
		}
		_ = json.Unmarshal(data, &paused)
		time.Sleep(3 * time.Second)
		return paused.Status == "paused", fmt.Errorf("status %s", paused.Status)
	})
	if err != nil {
		return h.fail("idle-session-paused-despite-polling", err)
	}
	h.pass(fmt.Sprintf("idle-session-paused-despite-polling (after %s)", time.Since(start).Round(time.Second)))

	if paused.PausedReason != "idle" {
		return h.fail("container-stopped-data-kept", fmt.Errorf("pausedReason %q", paused.PausedReason))
	}
	container := paused.Container
	if container == "" {
		container = s.Container
	}
	if k8sContext() != "" {
		// Kubernetes pause persists the upper and deletes the pod.
		if pod, err := outerTarget(s.ID); err == nil {
			return h.fail("container-stopped-data-kept", fmt.Errorf("session pod %s still running", pod))
		}
	} else if container != "" {
		if _, err := exec.LookPath("docker"); err == nil {
			out, err := exec.Command("docker", "inspect", "-f", "{{.State.Running}}", container).CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "false" {
				return h.fail("container-stopped-data-kept", fmt.Errorf("docker inspect %s: %s %v", container, out, err))
			}
		}
	}
	h.pass("container-stopped-data-kept")

	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/resume", nil)
	if code != http.StatusOK {
		return h.fail("resume-restores-files-and-targets", fmt.Errorf("resume HTTP %d %s", code, data))
	}
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("resume-restores-files-and-targets", err)
	}
	if _, err := h.termExec(s.ID, "grep -q "+content+" /root/workspace/index.html && echo FILES-OK", "FILES-OK", 30*time.Second); err != nil {
		return h.fail("resume-restores-files-and-targets", err)
	}
	if _, err := h.waitTarget(s.ID, "serve", 90*time.Second, func(t *makeTarget) bool { return t.Service != nil && t.Service.Status == "running" }); err != nil {
		return h.fail("resume-restores-files-and-targets", err)
	}
	pp, err = h.waitPreviewPort(s.ID, makefilePort, 90*time.Second)
	if err != nil {
		return h.fail("resume-restores-files-and-targets", err)
	}
	if err := waitFor(60*time.Second, func() (bool, error) {
		code, body, err := getBody(h.client, pp.PreviewURL, nil)
		return err == nil && code == http.StatusOK && strings.Contains(body, content), fmt.Errorf("HTTP %d %v", code, err)
	}); err != nil {
		return h.fail("resume-restores-files-and-targets", err)
	}
	_, data, _ = h.request(http.MethodGet, "/api/code/sessions/"+s.ID, nil)
	if strings.Contains(string(data), "pausedReason") {
		return h.fail("resume-restores-files-and-targets", fmt.Errorf("pausedReason after resume: %s", data))
	}
	h.pass("resume-restores-files-and-targets")
	return nil
}

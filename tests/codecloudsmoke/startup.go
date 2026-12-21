package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

func init() { register("startup", startupStage) }

// startupStage proves a new project session is created at once in the
// "starting" state, reports its startup steps, becomes ready, and that
// nothing was built or run on start (no make, no start script).
func startupStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	content := "hello-startup-" + randToken()
	files := map[string]string{
		"index.html": content + "\n",
		"Makefile":   "build: ## Build it\n\techo built > /tmp/built\n",
	}
	p, _, err := h.importRepo(files, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	tipOut, _ := exec.Command("git", "ls-remote", p.CloneURL, "refs/heads/main").Output()
	tip := ""
	if f := strings.Fields(string(tipOut)); len(f) > 0 {
		tip = f[0]
	}

	start := time.Now()
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	took := time.Since(start)
	if err != nil || code != http.StatusCreated {
		return h.fail("create-returns-at-once", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var s struct {
		codeSession
		Startup *struct {
			Steps []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"steps"`
			Done bool `json:"done"`
		} `json:"startup"`
	}
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	if took > 2*time.Second || s.Status != "starting" || s.Startup == nil || len(s.Startup.Steps) < 4 {
		return h.fail("create-returns-at-once", fmt.Errorf("took %s: %s", took, data))
	}
	h.pass("create-returns-starting-at-once")

	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("ready", err)
	}
	_, raw, _ := h.request(http.MethodGet, "/api/code/sessions/"+s.ID, nil)
	_ = json.Unmarshal(raw, &s)
	if s.Startup == nil || !s.Startup.Done {
		return h.fail("ready", fmt.Errorf("startup not done: %s", raw))
	}
	for _, st := range s.Startup.Steps {
		if st.Status != "done" {
			return h.fail("ready", fmt.Errorf("step %s = %s", st.ID, st.Status))
		}
	}
	h.pass("steps-reach-ready")

	check := "cd /root/workspace && test ! -e /tmp/built && ! pgrep -x make >/dev/null && test ! -e /tmp/astonish-start-services.log && [ \"$(git rev-parse HEAD)\" = " + tip + " ] && echo IDLE-OK"
	if _, err := h.termExec(s.ID, check, "IDLE-OK", 60*time.Second); err != nil {
		return h.fail("nothing-runs-on-start", err)
	}
	h.pass("nothing-built-or-run-on-start")

	if code, err := h.deleteSession(s.ID); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("HTTP %d %v", code, err))
	}
	h.pass("cleanup")
	return nil
}

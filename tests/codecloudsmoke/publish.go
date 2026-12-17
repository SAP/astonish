package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func init() { register("publish", publishStage) }

type publishStep struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Log    string `json:"log"`
	Error  string `json:"error"`
}

type publishProject struct {
	ID         string        `json:"id"`
	Status     string        `json:"status"`
	CurrentEnv int           `json:"currentEnv"`
	CloneURL   string        `json:"cloneUrl"`
	Steps      []publishStep `json:"steps"`
	Sessions   []string      `json:"sessions"`
}

func (h *harness) getProject(id string) (*publishProject, string, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/projects/"+id, nil)
	if err != nil {
		return nil, "", err
	}
	if code != http.StatusOK {
		return nil, string(data), fmt.Errorf("project: HTTP %d %s", code, data)
	}
	var p publishProject
	return &p, string(data), json.Unmarshal(data, &p)
}

// publishStage publishes a session to the fake GitHub, waits for the whole
// pipeline (repo, push, codify, build, capture, prove, publish), checks the
// bare repo and that no token leaked, then boots a project session from Env v1.
func publishStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	if st, err := h.githubStatus(&bodies); err != nil || !st.Connected {
		if err := h.githubConnect(&bodies); err != nil {
			return h.fail("connect", err)
		}
	}
	token, err := fakeGitHubToken()
	if err != nil {
		return h.fail("connect", err)
	}
	h.pass("connect")

	s, err := h.createSession("smoke publish")
	if err != nil {
		return h.fail("create", err)
	}
	if err := h.waitRunning(s.ID, 120*time.Second); err != nil {
		return h.fail("create", err)
	}
	content := "hello-published-" + randToken()
	envYAML := "version: 1\ninstall:\n  - touch /root/.astonish-install-ran\nready:\n  - port: " + fmt.Sprint(previewPort) + "\n"
	marker := "files-ready-" + randToken()
	cmd := "mkdir -p /root/workspace/.astonish && cd /root/workspace && echo " + content + " > index.html && " +
		"printf '%s\\n' " + shellSingle(startServicesScript()) + " > .astonish/start-services.sh && " +
		"printf '%s' " + shellSingle(envYAML) + " > .astonish/env.yaml && echo " + marker
	if _, err := h.termExec(s.ID, cmd, marker, 60*time.Second); err != nil {
		return h.fail("write-files", err)
	}
	h.pass("write-files")

	name := "cc-smoke-" + randToken()
	code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/publish", map[string]any{"owner": "codecloud-tester", "ownerType": "user", "name": name, "private": true})
	if err != nil || code != http.StatusAccepted {
		return h.fail("publish", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	var created publishProject
	if err := json.Unmarshal(data, &created); err != nil || created.ID == "" {
		return h.fail("publish", fmt.Errorf("bad body %s", data))
	}
	h.pass("publish-accepted")
	defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+created.ID, nil) }()

	seen := map[string]string{}
	var proj *publishProject
	err = waitFor(15*time.Minute, func() (bool, error) {
		p, raw, err := h.getProject(created.ID)
		if err != nil {
			return false, err
		}
		bodies = append(bodies, raw)
		for _, st := range p.Steps {
			if seen[st.ID] != st.Status {
				seen[st.ID] = st.Status
				fmt.Printf("  step %-12s %s\n", st.ID, st.Status)
			}
			if st.Status == "failed" {
				return false, fmt.Errorf("step %s failed: %s\n%s", st.ID, st.Error, st.Log)
			}
		}
		proj = p
		return p.Status == "ready", fmt.Errorf("status %s", p.Status)
	})
	if err != nil {
		if strings.Contains(err.Error(), "failed:") {
			return h.fail("pipeline", fmt.Errorf("%s", strings.TrimPrefix(err.Error(), "timed out after 15m0s: ")))
		}
		return h.fail("pipeline", err)
	}
	if proj.CurrentEnv != 1 {
		return h.fail("pipeline", fmt.Errorf("currentEnv %d", proj.CurrentEnv))
	}
	h.pass("pipeline-all-done")

	dir, err := os.MkdirTemp("", "cc-publish-clone-")
	if err != nil {
		return h.fail("clone", err)
	}
	defer os.RemoveAll(dir)
	if out, err := exec.Command("git", "clone", "-q", proj.CloneURL, filepath.Join(dir, "repo")).CombinedOutput(); err != nil {
		return h.fail("clone", fmt.Errorf("%v: %s", err, out))
	}
	for _, f := range []string{"index.html", ".astonish/env.yaml", ".astonish/start-services.sh"} {
		if _, err := os.Stat(filepath.Join(dir, "repo", f)); err != nil {
			return h.fail("clone", fmt.Errorf("missing %s in pushed repo", f))
		}
	}
	if out, _ := exec.Command("grep", "-rIl", "-F", "--", token, filepath.Join(dir, "repo")).Output(); len(strings.TrimSpace(string(out))) > 0 {
		return h.fail("clone", fmt.Errorf("token found in repo: %s", out))
	}
	h.pass("repo-contents-no-token")

	for _, b := range bodies {
		if strings.Contains(b, token) {
			return h.fail("no-token-in-api", fmt.Errorf("token returned by the API"))
		}
	}
	h.pass("no-token-in-api")

	code, data, _ = h.request(http.MethodGet, "/api/code/projects", nil)
	if code != http.StatusOK || !strings.Contains(string(data), created.ID) {
		return h.fail("list", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("list")

	code, data, err = h.request(http.MethodPost, "/api/code/projects/"+created.ID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail("project-session", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var ps codeSession
	_ = json.Unmarshal(data, &ps)
	h.created[ps.ID] = true
	if err := h.waitRunning(ps.ID, 180*time.Second); err != nil {
		return h.fail("project-session", err)
	}
	if !strings.Contains(string(data), `"projectId":"`+created.ID+`"`) || !strings.Contains(string(data), `"envVersion":1`) {
		return h.fail("project-session", fmt.Errorf("session not bound: %s", data))
	}
	h.pass("project-session-running")

	// The install marker was baked into Env v1 by the clean build; the
	// project session itself never ran the install command.
	ok := "env-ok-" + randToken()
	if _, err := h.termExec(ps.ID, "test -f /root/workspace/index.html && test -f /root/.astonish-install-ran && echo "+ok, ok, 60*time.Second); err != nil {
		return h.fail("env-from-template", err)
	}
	h.pass("env-from-template")

	pp, err := h.waitPreviewPort(ps.ID, previewPort, 90*time.Second)
	if err != nil {
		return h.fail("preview", err)
	}
	if code, body, err := getBody(h.client, pp.PreviewURL, nil); err != nil || code != http.StatusOK || !strings.Contains(body, content) {
		return h.fail("preview", fmt.Errorf("HTTP %d err=%v body=%.200q", code, err, body))
	}
	h.pass("preview-200-from-start-services")

	if code, err := h.deleteSession(ps.ID); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete project session HTTP %d %v", code, err))
	}
	if code, err := h.deleteSession(s.ID); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete origin session HTTP %d %v", code, err))
	}
	if code, data, _ := h.request(http.MethodDelete, "/api/code/projects/"+created.ID, nil); code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete project HTTP %d %s", code, data))
	}
	h.pass("cleanup")
	return nil
}

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func init() {
	register("import", importStage)
	register("import-agent", importAgentStage)
}

// fakeGitHubPost posts a JSON body to the fake GitHub's control API.
func fakeGitHubPost(path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(http.MethodPost, fakeGitHubURL()+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, nil
}

// importStage seeds a repository with a start script but no env.yaml,
// imports it, waits at the onboarding PR gate, merges the PR on the fake
// GitHub and checks that the project becomes ready on Env v1 and a project
// session serves the repository's page.
func importStage(h *harness) error {
	return h.runImport(map[string]string{".astonish/start-services.sh": startServicesScript() + "\n"}, 20*time.Minute)
}

// importAgentStage imports a repository without .astonish/, so the
// onboarding agent writes the environment. It needs a configured LLM.
func importAgentStage(h *harness) error {
	if os.Getenv("ASTONISH_CC_LLM") != "1" {
		h.skip("all", "set ASTONISH_CC_LLM=1 to run the onboarding agent against the configured model")
		return nil
	}
	return h.runImport(map[string]string{}, 40*time.Minute)
}

func (h *harness) runImport(extra map[string]string, timeout time.Duration) error {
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

	name := "cc-" + h.stage + "-" + randToken()
	content := "hello-imported-" + randToken()
	files := map[string]string{"index.html": content + "\n"}
	for k, v := range extra {
		files[k] = v
	}
	if code, data, err := fakeGitHubPost("/__fake/seed?owner=codecloud-tester&name="+name, files); err != nil || code != http.StatusCreated {
		return h.fail("seed", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	h.pass("seed")

	code, data, err := h.request(http.MethodGet, "/api/code/github/repos", nil)
	if err != nil || code != http.StatusOK || !strings.Contains(string(data), `"fullName":"codecloud-tester/`+name+`"`) {
		return h.fail("list-repos", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	h.pass("list-repos")

	code, data, err = h.request(http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "codecloud-tester", "name": name})
	if err != nil || code != http.StatusAccepted {
		return h.fail("import-accepted", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	var created publishProject
	if err := json.Unmarshal(data, &created); err != nil || created.ID == "" || created.Source != "import" {
		return h.fail("import-accepted", fmt.Errorf("bad body %s", data))
	}
	var origin struct {
		OriginSessionID string `json:"originSessionId"`
	}
	_ = json.Unmarshal(data, &origin)
	if origin.OriginSessionID != "" {
		h.created[origin.OriginSessionID] = true
	}
	defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+created.ID, nil) }()
	h.pass("import-accepted")

	gate, err := h.waitProjectStatus(created.ID, timeout, &bodies, func(p *publishProject) bool { return p.Status == "awaiting_merge" })
	if err != nil {
		return h.fail("pipeline-to-pr", err)
	}
	if gate.PR == nil || gate.PR.Number == 0 || gate.PR.URL == "" {
		return h.fail("pipeline-to-pr", fmt.Errorf("no PR: %+v", gate))
	}
	for _, st := range gate.Steps {
		if st.ID == "merge" && st.Status != "waiting" {
			return h.fail("pipeline-to-pr", fmt.Errorf("merge step %s", st.Status))
		}
	}
	h.pass("awaiting-merge-with-pr")

	code, data, _ = h.request(http.MethodPost, "/api/code/projects/"+created.ID+"/sessions", map[string]string{})
	if code != http.StatusConflict || !strings.Contains(string(data), "onboarding PR is merged") {
		return h.fail("sessions-blocked", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("sessions-blocked-until-merge")

	if code, data, err := fakeGitHubPost(fmt.Sprintf("/__fake/merge?owner=codecloud-tester&name=%s&number=%d", name, gate.PR.Number), nil); err != nil || code != http.StatusOK {
		return h.fail("merge", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	code, data, err = h.request(http.MethodPost, "/api/code/projects/"+created.ID+"/check", nil)
	if err != nil || code != http.StatusOK {
		return h.fail("check", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	ready, err := h.waitProjectReady(created.ID, 1, &bodies)
	if err != nil {
		return h.fail("ready-after-merge", err)
	}
	if ready.Source != "import" || len(ready.Envs) != 1 || ready.Envs[0].Status != "proven" {
		return h.fail("ready-after-merge", fmt.Errorf("project %+v", ready))
	}
	h.pass("ready-env-v1-after-merge")

	dir, err := os.MkdirTemp("", "cc-import-clone-")
	if err != nil {
		return h.fail("main-has-recipe", err)
	}
	defer os.RemoveAll(dir)
	if out, err := exec.Command("git", "clone", "-q", ready.CloneURL, filepath.Join(dir, "repo")).CombinedOutput(); err != nil {
		return h.fail("main-has-recipe", fmt.Errorf("%v: %s", err, out))
	}
	if _, err := os.Stat(filepath.Join(dir, "repo", ".astonish", "env.yaml")); err != nil {
		return h.fail("main-has-recipe", fmt.Errorf("main has no .astonish/env.yaml after the merge"))
	}
	if out, _ := exec.Command("grep", "-rIl", "-F", "--", token, filepath.Join(dir, "repo")).Output(); len(strings.TrimSpace(string(out))) > 0 {
		return h.fail("main-has-recipe", fmt.Errorf("token found in repo: %s", out))
	}
	h.pass("main-has-recipe-no-token")

	sid, err := h.startProjectSessionAndCheck(created.ID, 1, content)
	if err != nil {
		return h.fail("project-session-preview", err)
	}
	h.pass("project-session-preview")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")

	if code, err := h.deleteSession(sid); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete project session HTTP %d %v", code, err))
	}
	if origin.OriginSessionID != "" {
		if code, err := h.deleteSession(origin.OriginSessionID); err != nil || code != http.StatusNoContent {
			return h.fail("cleanup", fmt.Errorf("delete onboarding session HTTP %d %v", code, err))
		}
	}
	if code, data, _ := h.request(http.MethodDelete, "/api/code/projects/"+created.ID, nil); code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete project HTTP %d %s", code, data))
	}
	h.pass("cleanup")
	return nil
}

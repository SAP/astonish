package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

func init() {
	register("setup", setupStage)
	registerDockerStages()
	register("procs", procsStage)
	register("services", servicesStage)
	register("resources", resourcesStage)
	register("checklist", checklistStage)
}

type setupStartResponse struct {
	Session codeSession `json:"session"`
	Kickoff string      `json:"kickoff"`
}

func (h *harness) importedProject(id string) (*importedProject, string, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/projects/"+id, nil)
	if err != nil || code != http.StatusOK {
		return nil, string(data), fmt.Errorf("project: HTTP %d %s %v", code, data, err)
	}
	var p importedProject
	return &p, string(data), json.Unmarshal(data, &p)
}

func setupStep(p *importedProject, id string) (status, advice, sessionID string) {
	for _, s := range p.Setup.Steps {
		if s.ID == id {
			return s.Status, s.Advice, s.SessionID
		}
	}
	return "", "", ""
}

func (h *harness) startSetup(projectID, step string, bodies *[]string) (*setupStartResponse, error) {
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+projectID+"/setup/"+step, nil)
	if err != nil || code != http.StatusCreated {
		return nil, fmt.Errorf("start %s: HTTP %d %s %v", step, code, data, err)
	}
	*bodies = append(*bodies, string(data))
	var out setupStartResponse
	if err := json.Unmarshal(data, &out); err != nil || out.Session.ID == "" || out.Kickoff == "" {
		return nil, fmt.Errorf("start %s: bad body %s", step, data)
	}
	h.created[out.Session.ID] = true
	return &out, nil
}

// setupStage imports a docs-only and a code repository, checks the setup
// advice, then runs the environment step: the recipe is written in the
// step session, saved, built from the session branch and proven (with a
// smoke check), and a new project session boots on Env v1.
func setupStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	token, err := fakeGitHubToken()
	if err != nil {
		return h.fail("connect", err)
	}

	docs, _, err := h.importRepo(map[string]string{"README.md": "# docs\n", "docs/guide.md": "hello\n"}, &bodies)
	if docs != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+docs.ID, nil) }()
	}
	if err != nil {
		return h.fail("docs-advice", err)
	}
	if docs.Setup.RepoMap == nil || docs.Setup.RepoMap.Shape != "docs" || len(docs.Setup.Steps) != 5 {
		return h.fail("docs-advice", fmt.Errorf("setup %+v", docs.Setup))
	}
	for _, id := range []string{"environment", "preview", "checks", "refresh"} {
		if _, advice, _ := setupStep(docs, id); advice != "not_needed" && advice != "after_environment" {
			return h.fail("docs-advice", fmt.Errorf("%s advice %q", id, advice))
		}
	}
	if _, advice, _ := setupStep(docs, "understand"); advice != "recommended" {
		return h.fail("docs-advice", fmt.Errorf("understand advice %q", advice))
	}
	h.pass("docs-repo-advice")

	content := "hello-setup-" + randToken()
	p, _, err := h.importRepo(map[string]string{"index.html": content + "\n", ".astonish/start-services.sh": startServicesScript() + "\n"}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	h.pass("import")

	mainOut, _ := exec.Command("git", "ls-remote", p.CloneURL, "refs/heads/main").Output()
	mainBefore := ""
	if f := strings.Fields(string(mainOut)); len(f) > 0 {
		mainBefore = f[0]
	}
	start, err := h.startSetup(p.ID, "environment", &bodies)
	if err != nil {
		return h.fail("start-environment", err)
	}
	sid := start.Session.ID
	if err := h.waitRunning(sid, 180*time.Second); err != nil {
		return h.fail("start-environment", err)
	}
	cur, _, _ := h.importedProject(p.ID)
	if st, _, ssid := setupStep(cur, "environment"); st != "in_progress" || ssid != sid {
		return h.fail("start-environment", fmt.Errorf("step %s session %s", st, ssid))
	}
	h.pass("environment-step-session")

	// The session is on its own setup branch; the user only edits files —
	// Save commits, pushes the branch and opens the pull request.
	envYAML := fmt.Sprintf("version: 1\nready:\n  - port: %d\nsmoke:\n  - port: %d\n    path: /\n    expect: %s\n", previewPort, previewPort, content)
	wantBranch := "astonish/environment-" + sid[:8]
	cmd := "cd /root/workspace && [ \"$(git symbolic-ref --short HEAD)\" = " + wantBranch + " ] && printf '%s' " + shellSingle(envYAML) + " > .astonish/env.yaml && echo RECIPE-OK"
	if _, err := h.termExec(sid, cmd, "RECIPE-OK", 60*time.Second); err != nil {
		return h.fail("write-recipe-on-setup-branch", err)
	}
	h.pass("write-recipe-on-setup-branch")

	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/environment", map[string]string{"sessionId": sid})
	if err != nil || code != http.StatusAccepted {
		return h.fail("save-environment", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	h.pass("save-environment-accepted")

	ready, err := h.waitProjectReady(p.ID, 1, &bodies)
	if err != nil {
		return h.fail("env-v1", err)
	}
	var proveLog string
	for _, st := range ready.Steps {
		if st.ID == "prove" {
			proveLog = st.Log
		}
	}
	if !strings.Contains(proveLog, "smoke") {
		return h.fail("env-v1", fmt.Errorf("prove log has no smoke check: %q", proveLog))
	}
	cur, _, err = h.importedProject(p.ID)
	if err != nil {
		return h.fail("env-v1", err)
	}
	if st, _, _ := setupStep(cur, "environment"); st != "done" {
		return h.fail("env-v1", fmt.Errorf("environment step %s", st))
	}
	if st, _, _ := setupStep(cur, "checks"); st != "done" {
		return h.fail("env-v1", fmt.Errorf("checks step %s", st))
	}
	h.pass("env-v1-from-session-branch-steps-done")

	// Save pushed the setup branch and opened a PR; the default branch is untouched.
	remote, err := exec.Command("git", "ls-remote", ready.CloneURL).Output()
	if err != nil || !strings.Contains(string(remote), "refs/heads/"+wantBranch) {
		return h.fail("branch-and-pr", fmt.Errorf("remote refs %s %v", remote, err))
	}
	if out, _ := exec.Command("git", "ls-remote", ready.CloneURL, "refs/heads/main").Output(); mainBefore == "" || !strings.Contains(string(out), mainBefore) {
		return h.fail("branch-and-pr", fmt.Errorf("main moved: %s (was %s)", out, mainBefore))
	}
	var prView struct {
		PR *struct {
			Number int    `json:"number"`
			URL    string `json:"url"`
		} `json:"pr"`
	}
	_, pdata, _ := h.importedProject(p.ID)
	_ = json.Unmarshal([]byte(pdata), &prView)
	if prView.PR == nil || prView.PR.Number == 0 {
		return h.fail("branch-and-pr", fmt.Errorf("no pull request: %s", pdata))
	}
	h.pass("setup-branch-pushed-pr-opened-main-untouched")

	psid, err := h.startProjectSessionAndCheck(p.ID, 1, content)
	if err != nil {
		return h.fail("project-session-env-v1", err)
	}
	h.pass("project-session-env-v1-preview")

	redo, err := h.startSetup(p.ID, "environment", &bodies)
	if err != nil {
		return h.fail("redo", err)
	}
	cur, _, _ = h.importedProject(p.ID)
	if st, _, ssid := setupStep(cur, "environment"); ssid != redo.Session.ID || redo.Session.ID == sid || st == "pending" {
		return h.fail("redo", fmt.Errorf("step %s session %s", st, ssid))
	}
	h.pass("redo-new-session")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")

	for _, s := range []string{sid, psid, redo.Session.ID} {
		if code, err := h.deleteSession(s); err != nil || code != http.StatusNoContent {
			return h.fail("cleanup", fmt.Errorf("delete session HTTP %d %v", code, err))
		}
	}
	for _, id := range []string{p.ID, docs.ID} {
		if code, data, _ := h.request(http.MethodDelete, "/api/code/projects/"+id, nil); code != http.StatusNoContent {
			return h.fail("cleanup", fmt.Errorf("delete project HTTP %d %s", code, data))
		}
	}
	h.pass("cleanup")
	return nil
}

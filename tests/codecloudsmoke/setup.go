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
	if err := h.waitRunning(out.Session.ID, 180*time.Second); err != nil {
		return nil, fmt.Errorf("start %s: %w", step, err)
	}
	return &out, nil
}

// envPreview mirrors CodeEnvironmentPreview.
type envPreview struct {
	Supported           bool     `json:"supported"`
	SizeBytes           int64    `json:"sizeBytes"`
	Excludes            []string `json:"excludes"`
	TotalTrackedChanges int      `json:"totalTrackedChanges"`
	Services            []string `json:"services"`
}

func (h *harness) environmentPreview(projectID, sid string) (*envPreview, string, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/projects/"+projectID+"/environment/preview?sessionId="+sid, nil)
	if err != nil || code != http.StatusOK {
		return nil, string(data), fmt.Errorf("preview: HTTP %d %s %v", code, data, err)
	}
	var out envPreview
	return &out, string(data), json.Unmarshal(data, &out)
}

// saveEnvironment clicks Save as environment for sid and waits for Env vN.
func (h *harness) saveEnvironment(projectID, sid string, want int, bodies *[]string) (*publishProject, error) {
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+projectID+"/environment", map[string]string{"sessionId": sid})
	if err != nil || code != http.StatusAccepted {
		return nil, fmt.Errorf("save: HTTP %d %s %v", code, data, err)
	}
	*bodies = append(*bodies, string(data))
	return h.waitProjectReady(projectID, want, bodies)
}

// setupStage imports a docs-only and a web repository. In the web
// project's environment step session it installs a file under /opt, leaves
// a gitignored build output, a /tmp marker and shell history, writes an
// uncommitted workspace Makefile, runs its serve target and saves the
// session as the environment: Env v1 is a proven snapshot whose proof lists
// the Makefile targets, the repository gets no branch, commit or pull
// request, and a new session on Env v1 has /opt, the build output and the
// untracked Makefile but not /tmp or the history, is on the default branch
// tip and serves the page only after the serve target is run. The docs
// repo saves too, with no Makefile.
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
	if docs.Setup.RepoMap == nil || docs.Setup.RepoMap.Shape != "docs" || len(docs.Setup.Steps) != 3 {
		return h.fail("docs-advice", fmt.Errorf("setup %+v", docs.Setup))
	}
	if _, advice, _ := setupStep(docs, "preview"); advice != "not_needed" {
		return h.fail("docs-advice", fmt.Errorf("preview advice %q", advice))
	}
	if _, advice, _ := setupStep(docs, "understand"); advice != "recommended" {
		return h.fail("docs-advice", fmt.Errorf("understand advice %q", advice))
	}
	h.pass("docs-repo-three-steps")

	content := "hello-setup-" + randToken()
	p, _, err := h.importRepo(map[string]string{"index.html": content + "\n", ".gitignore": "build/\n"}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	refsBefore, _ := exec.Command("git", "ls-remote", p.CloneURL).Output()
	mainOut, _ := exec.Command("git", "ls-remote", p.CloneURL, "refs/heads/main").Output()
	mainBefore := ""
	if f := strings.Fields(string(mainOut)); len(f) > 0 {
		mainBefore = f[0]
	}
	h.pass("import")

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

	// Work in the session: install something outside the workspace, build
	// output (ignored), throwaway state, and a workspace Makefile (not
	// committed) whose serve target runs the page as a service.
	work := "cd /root/workspace && [ \"$(git symbolic-ref --short HEAD)\" = main ] && mkdir -p /opt build && echo keep > /opt/cc-marker && echo built > build/out.txt && echo tmp > /tmp/cc-tmp && echo cc-hist-marker >> /root/.bash_history && " +
		writeMakefileCmd() + " && [ -z \"$(git status --porcelain --untracked-files=no)\" ] && echo WORK-OK"
	if _, err := h.termExec(sid, work, "WORK-OK", 300*time.Second); err != nil {
		return h.fail("work-in-session", err)
	}
	if err := h.runServeTarget(sid); err != nil {
		return h.fail("work-in-session", err)
	}
	if _, err := h.waitPreviewPort(sid, previewPort, 60*time.Second); err != nil {
		return h.fail("work-in-session", fmt.Errorf("%w; %s", err, h.serveLog(sid)))
	}
	h.pass("work-in-session")

	pv, raw, err := h.environmentPreview(p.ID, sid)
	if err != nil || !pv.Supported || pv.SizeBytes <= 0 || len(pv.Excludes) == 0 || pv.TotalTrackedChanges != 0 || strings.Join(pv.Services, ",") != "mk-serve" {
		return h.fail("save-preview", fmt.Errorf("preview %s %v", raw, err))
	}
	bodies = append(bodies, raw)
	h.pass("save-preview-size-and-services")

	ready, err := h.saveEnvironment(p.ID, sid, 1, &bodies)
	if err != nil {
		return h.fail("env-v1", err)
	}
	var ids []string
	for _, st := range ready.Steps {
		ids = append(ids, st.ID)
	}
	if strings.Join(ids, ",") != "snapshot,prove,publish" {
		return h.fail("env-v1", fmt.Errorf("steps %v", ids))
	}
	if len(ready.Envs) == 0 || !strings.Contains(ready.Envs[0].ProofLog, "makefile: 1 targets") || strings.Contains(ready.Envs[0].ProofLog, "Ports:") || ready.Envs[0].CommitSHA != mainBefore {
		return h.fail("env-v1", fmt.Errorf("env %+v", ready.Envs))
	}
	cur, _, err = h.importedProject(p.ID)
	if err != nil {
		return h.fail("env-v1", err)
	}
	if st, _, _ := setupStep(cur, "environment"); st != "done" {
		return h.fail("env-v1", fmt.Errorf("environment step %s", st))
	}
	h.pass("env-v1-snapshot-proven-lists-makefile-targets")

	if code, _, _ := h.request(http.MethodGet, "/api/code/projects/"+p.ID+"/recipe", nil); code != http.StatusNotFound {
		return h.fail("startscript-gone", fmt.Errorf("recipe route HTTP %d, want 404", code))
	}
	h.pass("startscript-gone")
	// The session's service was restarted after the snapshot.
	if _, err := h.termExec(sid, "astonish-service list --json | grep -q '\"status\":\"running\"' && echo SVC-OK", "SVC-OK", 30*time.Second); err != nil {
		return h.fail("services-restarted", err)
	}
	h.pass("services-restarted")
	if err := h.repoUntouched(ready.CloneURL, string(refsBefore), mainBefore); err != nil {
		return h.fail("repo-untouched", err)
	}
	h.pass("repo-untouched")

	psid, err := h.startProjectSessionAndCheck(p.ID, 1, content)
	if err != nil {
		return h.fail("project-session-env-v1", err)
	}
	check := "cd /root/workspace && test -f /opt/cc-marker && test -f build/out.txt && grep -q '^serve:' Makefile && git status --porcelain | grep -q '?? Makefile' && ! test -e /tmp/cc-tmp && ! grep -qs 'cc-hist-[m]arker' /root/.bash_history && ! test -e " + recipeDir + "/env.yaml && [ \"$(git rev-parse HEAD)\" = " + mainBefore + " ] && echo SNAP-OK"
	if _, err := h.termExec(psid, check, "SNAP-OK", 60*time.Second); err != nil {
		return h.fail("project-session-env-v1", fmt.Errorf("snapshot contents: %w", err))
	}
	h.pass("new-session-has-installs-not-tmp-or-history-and-serves-page")

	// A docs-only repository saves with no start script.
	dstart, err := h.startSetup(docs.ID, "environment", &bodies)
	if err != nil {
		return h.fail("docs-save", err)
	}
	if err := h.waitRunning(dstart.Session.ID, 180*time.Second); err != nil {
		return h.fail("docs-save", err)
	}
	dready, err := h.saveEnvironment(docs.ID, dstart.Session.ID, 1, &bodies)
	if err != nil {
		return h.fail("docs-save", err)
	}
	if len(dready.Envs) == 0 || !strings.Contains(dready.Envs[0].ProofLog, "no Makefile") || strings.Contains(dready.Envs[0].ProofLog, "Warnings:") {
		return h.fail("docs-save", fmt.Errorf("env %+v", dready.Envs))
	}
	h.pass("docs-repo-saves-without-makefile")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")

	for _, s := range []string{sid, psid, dstart.Session.ID} {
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

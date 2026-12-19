package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

// recipeRevision mirrors CodeRecipeRevisionView.
type recipeRevision struct {
	Revision    int    `json:"revision"`
	RecipeYAML  string `json:"recipeYaml"`
	StartScript string `json:"startScript"`
	Source      string `json:"source"`
	SessionID   string `json:"sessionId"`
	Note        string `json:"note"`
}

type projectRecipeView struct {
	Current   *recipeRevision  `json:"current"`
	Revisions []recipeRevision `json:"revisions"`
}

func (h *harness) projectRecipe(id string) (*projectRecipeView, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/projects/"+id+"/recipe", nil)
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("recipe: HTTP %d %s %v", code, data, err)
	}
	var out projectRecipeView
	return &out, json.Unmarshal(data, &out)
}

func (h *harness) putStartScript(id, script string) (int, recipeRevision, string, error) {
	code, data, err := h.request(http.MethodPut, "/api/code/projects/"+id+"/recipe", map[string]string{"startScript": script, "note": "smoke edit"})
	var out struct {
		Revision recipeRevision `json:"revision"`
	}
	_ = json.Unmarshal(data, &out)
	return code, out.Revision, string(data), err
}

// fakeGitHubPulls lists the fake GitHub's pull requests for a repository.
func fakeGitHubPulls(cloneURL string) (int, error) {
	token, err := fakeGitHubToken()
	if err != nil {
		return 0, err
	}
	owner, name := "codecloud-tester", strings.TrimSuffix(cloneURL[strings.LastIndex(cloneURL, "/")+1:], ".git")
	req, _ := http.NewRequest(http.MethodGet, fakeGitHubURL()+"/repos/"+owner+"/"+name+"/pulls?state=all", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var pulls []map[string]any
	if err := json.Unmarshal(data, &pulls); err != nil {
		return 0, fmt.Errorf("pulls: HTTP %d %s", resp.StatusCode, data)
	}
	return len(pulls), nil
}

// repoUntouched checks the remote has the same refs as before (no new
// branch, main unchanged) and no pull requests.
func (h *harness) repoUntouched(cloneURL, refsBefore, mainBefore string) error {
	after, err := exec.Command("git", "ls-remote", cloneURL).Output()
	if err != nil {
		return err
	}
	if strings.Contains(string(after), "refs/heads/astonish/") {
		return fmt.Errorf("setup branch pushed: %s", after)
	}
	if refsBefore != "" && string(after) != refsBefore {
		return fmt.Errorf("remote refs changed:\n%s\nwas:\n%s", after, refsBefore)
	}
	if mainBefore != "" && !strings.Contains(string(after), mainBefore) {
		return fmt.Errorf("main moved: %s (was %s)", after, mainBefore)
	}
	n, err := fakeGitHubPulls(cloneURL)
	if err != nil {
		return err
	}
	if n != 0 {
		return fmt.Errorf("%d pull request(s) opened", n)
	}
	return nil
}

// startScriptStage imports a repository with a legacy
// .astonish/start-services.sh (imported once as revision 1), saves Env v1
// from a session, then edits the start script in Project settings: a new
// session runs the edited script with no rebuild, restore makes a new
// revision, and the repository is never written to.
func startScriptStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	token, err := fakeGitHubToken()
	if err != nil {
		return h.fail("connect", err)
	}
	content := "hello-start-" + randToken()
	p, _, err := h.importRepo(map[string]string{
		"index.html":                  content + "\n",
		".astonish/start-services.sh": startServicesScript() + "\n",
	}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	refsBefore, _ := exec.Command("git", "ls-remote", p.CloneURL).Output()
	r1, err := h.projectRecipe(p.ID)
	if err != nil || r1.Current == nil || r1.Current.Revision != 1 || r1.Current.Source != "imported" || r1.Current.RecipeYAML != "" || !strings.Contains(r1.Current.StartScript, "http.server") {
		return h.fail("legacy-imported-rev1", fmt.Errorf("%+v %v", r1, err))
	}
	h.pass("legacy-start-script-imported-rev1")

	start, err := h.startSetup(p.ID, "environment", &bodies)
	if err != nil {
		return h.fail("env-v1", err)
	}
	sid := start.Session.ID
	if err := h.waitRunning(sid, 180*time.Second); err != nil {
		return h.fail("env-v1", err)
	}
	// The daemon put revision 1 in the session's recipe dir.
	if _, err := h.termExec(sid, "grep -q http.server "+recipeDir+"/start-services.sh && test -x "+recipeDir+"/start-services.sh && echo PUSHED-OK", "PUSHED-OK", 60*time.Second); err != nil {
		return h.fail("env-v1", fmt.Errorf("revision 1 not in the session recipe dir: %w", err))
	}
	v1, err := h.saveEnvironment(p.ID, sid, 1, &bodies)
	if err != nil {
		return h.fail("env-v1", err)
	}
	if v1.Envs[0].RecipeRevision != 1 {
		return h.fail("env-v1", fmt.Errorf("Env v1 start script revision %d", v1.Envs[0].RecipeRevision))
	}
	h.pass("env-v1-uses-rev1")

	edited := startServicesScript() + "\ntouch /root/.cc-start-rev2\n"
	code, rev, body, err := h.putStartScript(p.ID, edited)
	if err != nil || code != http.StatusOK || rev.Revision != 2 || rev.Source != "settings" {
		return h.fail("edit-rev2", fmt.Errorf("HTTP %d %s %v", code, body, err))
	}
	bodies = append(bodies, body)
	h.pass("edit-rev2")

	psid, err := h.startProjectSessionAndCheck(p.ID, 1, content)
	if err != nil {
		return h.fail("new-session-runs-rev2", err)
	}
	if _, err := h.termExec(psid, "test -f /root/.cc-start-rev2 && grep -q cc-start-rev2 "+recipeDir+"/start-services.sh && echo REV2-OK", "REV2-OK", 60*time.Second); err != nil {
		return h.fail("new-session-runs-rev2", err)
	}
	if cur, _, _ := h.getProject(p.ID); cur == nil || cur.CurrentEnv != 1 || len(cur.Envs) != 1 {
		return h.fail("new-session-runs-rev2", fmt.Errorf("editing the start script rebuilt: %+v", cur))
	}
	h.pass("new-session-runs-rev2-without-rebuild")

	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/recipe/revisions/1/restore", nil)
	var restored struct {
		Revision recipeRevision `json:"revision"`
	}
	_ = json.Unmarshal(data, &restored)
	if err != nil || code != http.StatusOK || restored.Revision.Revision != 3 || restored.Revision.Source != "restored" || strings.Contains(restored.Revision.StartScript, "cc-start-rev2") {
		return h.fail("restore", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	if cur, _ := h.projectRecipe(p.ID); cur == nil || cur.Current == nil || cur.Current.Revision != 3 || len(cur.Revisions) != 3 {
		return h.fail("restore", fmt.Errorf("history %+v", cur))
	}
	h.pass("restore-rev1-as-rev3")

	if err := h.repoUntouched(p.CloneURL, string(refsBefore), ""); err != nil {
		return h.fail("repo-untouched", err)
	}
	h.pass("repo-untouched")
	if code, data, _ := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/rebuild", nil); code != http.StatusGone {
		return h.fail("rebuild-gone", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("rebuild-gone")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")
	for _, s := range []string{sid, psid} {
		if code, err := h.deleteSession(s); err != nil || code != http.StatusNoContent {
			return h.fail("cleanup", fmt.Errorf("delete session HTTP %d %v", code, err))
		}
	}
	if code, data, _ := h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil); code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete project HTTP %d %s", code, data))
	}
	h.pass("cleanup")
	return nil
}

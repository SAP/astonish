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

func (h *harness) putRecipe(id, yaml, script string) (int, recipeRevision, string, error) {
	code, data, err := h.request(http.MethodPut, "/api/code/projects/"+id+"/recipe", map[string]string{"recipeYaml": yaml, "startScript": script, "note": "smoke edit"})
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

// recipeStage imports a repository that still carries a legacy
// .astonish/env.yaml: it is imported once as revision 1 and never written
// back. An API edit makes revision 2, invalid YAML is rejected, Rebuild
// builds Env v2 with revision 2, and restoring revision 1 makes revision 3.
func recipeStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	token, err := fakeGitHubToken()
	if err != nil {
		return h.fail("connect", err)
	}
	content := "hello-recipe-" + randToken()
	legacy := fmt.Sprintf("version: 1\nready:\n  - port: %d\n", previewPort)
	p, _, err := h.importRepo(map[string]string{
		"index.html":                  content + "\n",
		".astonish/env.yaml":          legacy,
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
	if err != nil || r1.Current == nil || r1.Current.Revision != 1 || r1.Current.Source != "imported" || r1.Current.RecipeYAML != legacy || !strings.Contains(r1.Current.StartScript, "http.server") {
		return h.fail("legacy-imported-rev1", fmt.Errorf("%+v %v", r1, err))
	}
	h.pass("legacy-imported-rev1")

	edited := fmt.Sprintf("version: 1\ninstall:\n  - touch /root/.astonish-recipe-rev2\nready:\n  - port: %d\nsmoke:\n  - port: %d\n    path: /\n    expect: %s\n", previewPort, previewPort, content)
	code, rev, body, err := h.putRecipe(p.ID, edited, startServicesScript()+"\n")
	if err != nil || code != http.StatusOK || rev.Revision != 2 || rev.Source != "settings" {
		return h.fail("edit-rev2", fmt.Errorf("HTTP %d %s %v", code, body, err))
	}
	bodies = append(bodies, body)
	h.pass("edit-rev2")

	if code, _, body, _ := h.putRecipe(p.ID, "version: 99\n", ""); code != http.StatusBadRequest || !strings.Contains(body, "version") {
		return h.fail("invalid-400", fmt.Errorf("HTTP %d %s", code, body))
	}
	if cur, _ := h.projectRecipe(p.ID); cur == nil || cur.Current == nil || cur.Current.Revision != 2 {
		return h.fail("invalid-400", fmt.Errorf("invalid recipe changed the current revision: %+v", cur))
	}
	h.pass("invalid-400")

	// Rebuild needs an environment: the first build uses revision 2 via
	// Save from a step session; then a manual Rebuild after editing again.
	start, err := h.startSetup(p.ID, "environment", &bodies)
	if err != nil {
		return h.fail("env-v1", err)
	}
	sid := start.Session.ID
	if err := h.waitRunning(sid, 180*time.Second); err != nil {
		return h.fail("env-v1", err)
	}
	// The daemon put revision 2 in the session's recipe dir.
	if _, err := h.termExec(sid, "grep -q astonish-recipe-rev2 "+recipeDir+"/env.yaml && test -x "+recipeDir+"/start-services.sh && echo PUSHED-OK", "PUSHED-OK", 60*time.Second); err != nil {
		return h.fail("env-v1", fmt.Errorf("revision 2 not in the session recipe dir: %w", err))
	}
	if code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/environment", map[string]string{"sessionId": sid}); err != nil || code != http.StatusAccepted {
		return h.fail("env-v1", fmt.Errorf("save HTTP %d %s %v", code, data, err))
	}
	v1, err := h.waitProjectReady(p.ID, 1, &bodies)
	if err != nil {
		return h.fail("env-v1", err)
	}
	if v1.Envs[0].RecipeRevision != 2 {
		return h.fail("env-v1", fmt.Errorf("Env v1 recipe revision %d", v1.Envs[0].RecipeRevision))
	}
	h.pass("env-v1-uses-rev2")

	edited3 := strings.Replace(edited, "astonish-recipe-rev2", "astonish-recipe-rev3", 1)
	if code, rev, body, err := h.putRecipe(p.ID, edited3, startServicesScript()+"\n"); err != nil || code != http.StatusOK || rev.Revision != 3 {
		return h.fail("edit-rev3", fmt.Errorf("HTTP %d %s %v", code, body, err))
	}
	if code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/rebuild", nil); err != nil || code != http.StatusAccepted {
		return h.fail("rebuild-rev3", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	v2, err := h.waitProjectReady(p.ID, 2, &bodies)
	if err != nil {
		return h.fail("rebuild-rev3", err)
	}
	if v2.Envs[0].Version != 2 || v2.Envs[0].RecipeRevision != 3 {
		return h.fail("rebuild-rev3", fmt.Errorf("envs %+v", v2.Envs))
	}
	psid, err := h.startProjectSessionAndCheck(p.ID, 2, content)
	if err != nil {
		return h.fail("rebuild-rev3", err)
	}
	if _, err := h.termExec(psid, "test -f /root/.astonish-recipe-rev3 && test -f "+recipeDir+"/start-services.sh && echo REV3-OK", "REV3-OK", 60*time.Second); err != nil {
		return h.fail("rebuild-rev3", err)
	}
	h.pass("rebuild-env-v2-rev3-serves-page")

	if err := h.repoUntouched(p.CloneURL, string(refsBefore), ""); err != nil {
		return h.fail("repo-untouched", err)
	}
	h.pass("repo-untouched")

	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/recipe/revisions/1/restore", nil)
	var restored struct {
		Revision recipeRevision `json:"revision"`
	}
	_ = json.Unmarshal(data, &restored)
	if err != nil || code != http.StatusOK || restored.Revision.Revision != 4 || restored.Revision.Source != "restored" || restored.Revision.RecipeYAML != legacy {
		return h.fail("restore", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	if cur, _ := h.projectRecipe(p.ID); cur == nil || cur.Current == nil || cur.Current.Revision != 4 || len(cur.Revisions) != 4 {
		return h.fail("restore", fmt.Errorf("history %+v", cur))
	}
	h.pass("restore-rev1-as-rev4")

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

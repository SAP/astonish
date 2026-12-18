package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

func init() { register("import", importStage) }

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

// importedProject is the import response with its setup state.
type importedProject struct {
	publishProject
	OriginSessionID string `json:"originSessionId"`
	PR              *struct {
		Number int `json:"number"`
	} `json:"pr"`
	Setup struct {
		RepoMap *struct {
			Shape     string `json:"shape"`
			FileCount int    `json:"fileCount"`
		} `json:"repoMap"`
		Steps []struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			Advice    string `json:"advice"`
			SessionID string `json:"sessionId"`
		} `json:"steps"`
	} `json:"setup"`
}

// importRepo seeds a repository on the fake GitHub and imports it; the
// project must be ready with no environment right away.
func (h *harness) importRepo(files map[string]string, bodies *[]string) (*importedProject, string, error) {
	var none []string
	if st, err := h.githubStatus(&none); err != nil || !st.Connected {
		if err := h.githubConnect(&none); err != nil {
			return nil, "", fmt.Errorf("connect: %w", err)
		}
	}
	name := "cc-" + h.stage + "-" + randToken()
	if code, data, err := fakeGitHubPost("/__fake/seed?owner=codecloud-tester&name="+name, files); err != nil || code != http.StatusCreated {
		return nil, "", fmt.Errorf("seed: HTTP %d %s %v", code, data, err)
	}
	start := time.Now()
	code, data, err := h.request(http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "codecloud-tester", "name": name})
	if err != nil || code != http.StatusCreated {
		return nil, "", fmt.Errorf("import: HTTP %d %s %v", code, data, err)
	}
	if d := time.Since(start); d > 30*time.Second {
		return nil, "", fmt.Errorf("import took %s", d)
	}
	*bodies = append(*bodies, string(data))
	var p importedProject
	if err := json.Unmarshal(data, &p); err != nil || p.ID == "" {
		return nil, "", fmt.Errorf("bad import body %s", data)
	}
	return &p, name, nil
}

// importStage imports a repository, checks it is ready at once with no
// environment, then edits, commits and pushes from a project session.
func importStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	token, err := fakeGitHubToken()
	if err != nil {
		return h.fail("connect", err)
	}
	content := "hello-imported-" + randToken()
	p, _, err := h.importRepo(map[string]string{"index.html": content + "\n", ".astonish/start-services.sh": startServicesScript() + "\n"}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import-ready", err)
	}
	if p.Status != "ready" || p.CurrentEnv != 0 || p.Source != "import" || p.PR != nil || p.OriginSessionID != "" || len(p.Steps) != 0 {
		return h.fail("import-ready", fmt.Errorf("project %+v", p))
	}
	if p.Setup.RepoMap == nil || p.Setup.RepoMap.FileCount != 2 || p.Setup.RepoMap.Shape == "" {
		return h.fail("import-ready", fmt.Errorf("repo map %+v", p.Setup.RepoMap))
	}
	h.pass("import-ready-no-env")

	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail("session", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	if s.Error != "" || strings.Contains(string(data), `"envVersion":`) && !strings.Contains(string(data), `"envVersion":0`) {
		return h.fail("session", fmt.Errorf("session %s", data))
	}
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("session", err)
	}
	if _, err := h.termExec(s.ID, "cd /root/workspace && grep -q "+content+" index.html && echo SEED-OK", "SEED-OK", 30*time.Second); err != nil {
		return h.fail("checkout", err)
	}
	h.pass("session-has-checkout")

	edit := "edited-" + randToken()
	cmd := "cd /root/workspace && echo " + edit + " > NOTES.md && git add NOTES.md && git -c user.email=smoke@example.com -c user.name=smoke commit -qm 'smoke: edit' && echo COMMIT-OK"
	if _, err := h.termExec(s.ID, cmd, "COMMIT-OK", 30*time.Second); err != nil {
		return h.fail("commit", err)
	}
	before, _ := exec.Command("git", "ls-remote", p.CloneURL, "refs/heads/main").Output()
	code, data, err = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/git/push", map[string]string{})
	if err != nil || code != http.StatusOK {
		return h.fail("push", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	err = waitFor(30*time.Second, func() (bool, error) {
		out, err := exec.Command("git", "ls-remote", p.CloneURL).Output()
		if err != nil {
			return false, err
		}
		return len(out) > 0 && string(out) != string(before) && strings.Count(string(out), "\n") >= 1, fmt.Errorf("remote unchanged: %s", out)
	})
	if err != nil {
		return h.fail("push", err)
	}
	h.pass("commit-and-push")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")

	if code, err := h.deleteSession(s.ID); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete session HTTP %d %v", code, err))
	}
	if code, data, _ := h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil); code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete project HTTP %d %s", code, data))
	}
	h.pass("cleanup")
	return nil
}

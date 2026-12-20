package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

func init() { register("ghe", gheStage) }

// fakeGHEURL is the second fake GitHub (REST under /api/v3), standing in for
// a GitHub Enterprise server.
func fakeGHEURL() string { return strings.TrimRight(os.Getenv("ASTONISH_CC_FAKE_GHE"), "/") }

func fakeGHEDo(method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, fakeGHEURL()+path, rd)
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

// gheStage connects a second GitHub server with a personal access token and
// checks that import, project sessions, push and publish all use that
// server and its token (the default host's token is never accepted there).
func gheStage(h *harness) error {
	if fakeGHEURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GHE not set")
		return nil
	}
	host := fakeGHEURL()
	var bodies []string
	code, data, err := fakeGHEDo(http.MethodGet, "/__fake/token", nil)
	if err != nil || code != http.StatusOK {
		return h.fail("token", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var tk struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(data, &tk)
	pat := tk.Token

	// A wrong token is rejected; the right one connects the host.
	code, data, _ = h.request(http.MethodPost, "/api/code/github/connections", map[string]string{"url": host, "token": "wrong-token"})
	if code != http.StatusBadRequest || !strings.Contains(string(data), "rejected the token") {
		return h.fail("pat-rejected", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("wrong-pat-rejected")
	code, data, _ = h.request(http.MethodPost, "/api/code/github/connections", map[string]string{"url": host + "/", "token": pat})
	bodies = append(bodies, string(data))
	if code != http.StatusOK || !strings.Contains(string(data), `"kind":"pat"`) || !strings.Contains(string(data), host+`/api/v3`) {
		return h.fail("pat-connect", fmt.Errorf("HTTP %d %s", code, data))
	}
	code, data, _ = h.request(http.MethodGet, "/api/code/github/status?host="+host, nil)
	bodies = append(bodies, string(data))
	if code != http.StatusOK || !strings.Contains(string(data), `"connected":true`) || !strings.Contains(string(data), `"configured":false`) {
		return h.fail("pat-connect", fmt.Errorf("status HTTP %d %s", code, data))
	}
	code, data, _ = h.request(http.MethodGet, "/api/code/github/connections", nil)
	bodies = append(bodies, string(data))
	if code != http.StatusOK || !strings.Contains(string(data), `"host":"`+host+`"`) {
		return h.fail("pat-connect", fmt.Errorf("connections HTTP %d %s", code, data))
	}
	h.pass("pat-connects-enterprise-host")

	// Import from the enterprise host.
	name := "cc-ghe-" + randToken()
	content := "hello-ghe-" + randToken()
	if code, data, err := fakeGHEDo(http.MethodPost, "/__fake/seed?owner=codecloud-tester&name="+name, map[string]string{"index.html": content + "\n"}); err != nil || code != http.StatusCreated {
		return h.fail("seed", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	code, data, _ = h.request(http.MethodGet, "/api/code/github/repos?host="+host, nil)
	bodies = append(bodies, string(data))
	if code != http.StatusOK || !strings.Contains(string(data), "codecloud-tester/"+name) {
		return h.fail("repos", fmt.Errorf("HTTP %d %.300s", code, data))
	}
	code, data, _ = h.request(http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "codecloud-tester", "name": name, "host": host})
	bodies = append(bodies, string(data))
	if code != http.StatusCreated {
		return h.fail("import", fmt.Errorf("HTTP %d %s", code, data))
	}
	var p struct {
		ID       string `json:"id"`
		CloneURL string `json:"cloneUrl"`
		GitHost  string `json:"gitHost"`
	}
	_ = json.Unmarshal(data, &p)
	defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	if p.GitHost != host || !strings.Contains(p.CloneURL, "astonish-cc-fakeghe") {
		return h.fail("import", fmt.Errorf("project %+v", p))
	}
	h.pass("import-from-enterprise-host")

	// A project session checks out from it and pushes back to it.
	code, data, _ = h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	if code != http.StatusCreated {
		return h.fail("session", fmt.Errorf("HTTP %d %s", code, data))
	}
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("session", err)
	}
	if _, err := h.termExec(s.ID, "cd /root/workspace && grep -q "+content+" index.html && echo SEED-OK", "SEED-OK", 30*time.Second); err != nil {
		return h.fail("checkout", err)
	}
	cmd := "cd /root/workspace && echo ghe > GHE.md && git add GHE.md && git -c user.email=smoke@example.com -c user.name=smoke commit -qm 'smoke: ghe' && echo COMMIT-OK"
	if _, err := h.termExec(s.ID, cmd, "COMMIT-OK", 30*time.Second); err != nil {
		return h.fail("commit", err)
	}
	before, _ := exec.Command("git", "ls-remote", p.CloneURL, "refs/heads/main").Output()
	code, data, _ = h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/git", nil)
	if code != http.StatusOK || !strings.Contains(string(data), `"githubConnected":true`) || !strings.Contains(string(data), `"gitHost":"`+host+`"`) {
		return h.fail("git-status", fmt.Errorf("HTTP %d %s", code, data))
	}
	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/git/push", map[string]string{})
	bodies = append(bodies, string(data))
	if code != http.StatusOK {
		return h.fail("push", fmt.Errorf("HTTP %d %s", code, data))
	}
	after, _ := exec.Command("git", "ls-remote", p.CloneURL, "refs/heads/main").Output()
	if len(after) == 0 || string(after) == string(before) {
		return h.fail("push", fmt.Errorf("remote unchanged: %s", after))
	}
	h.pass("session-checkout-and-push-to-enterprise-host")

	// A pull request on the enterprise host, with the enterprise token.
	prBranch := "ghe-pr-" + randToken()
	if _, err := h.termExec(s.ID, "cd /root/workspace && git switch -q -c "+prBranch+" && echo pr > GHE-PR.md && echo BRANCH-OK", "BRANCH-OK", 30*time.Second); err != nil {
		return h.fail("pr", err)
	}
	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/git/pr", map[string]string{"title": "GHE PR"})
	bodies = append(bodies, string(data))
	if code != http.StatusCreated || !strings.Contains(string(data), `"head":"`+prBranch+`"`) || !strings.Contains(string(data), `"created":true`) {
		return h.fail("pr", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("pull-request-on-enterprise-host")

	// Publish a standalone session to the enterprise host.
	sp, err := h.createSession("smoke ghe publish")
	if err != nil {
		return h.fail("publish", err)
	}
	defer func() { _, _ = h.deleteSession(sp.ID) }()
	if err := h.waitRunning(sp.ID, 120*time.Second); err != nil {
		return h.fail("publish", err)
	}
	if _, err := h.termExec(sp.ID, "cd /root/workspace && echo published > index.html && echo FILES-OK", "FILES-OK", 30*time.Second); err != nil {
		return h.fail("publish", err)
	}
	pubName := "cc-ghe-pub-" + randToken()
	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+sp.ID+"/publish", map[string]any{"owner": "codecloud-tester", "ownerType": "user", "name": pubName, "private": true, "host": host})
	bodies = append(bodies, string(data))
	if code != http.StatusAccepted {
		return h.fail("publish", fmt.Errorf("HTTP %d %s", code, data))
	}
	var pub struct {
		ID      string `json:"id"`
		GitHost string `json:"gitHost"`
	}
	_ = json.Unmarshal(data, &pub)
	defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+pub.ID, nil) }()
	if pub.GitHost != host {
		return h.fail("publish", fmt.Errorf("project %s", data))
	}
	proj, err := h.waitProjectStatus(pub.ID, 15*time.Minute, &bodies, func(p *publishProject) bool {
		for _, st := range p.Steps {
			if st.ID == "push" && st.Status == "done" {
				return true
			}
		}
		return p.Status == "failed"
	})
	if err != nil || proj == nil || proj.Status == "failed" || !strings.Contains(proj.CloneURL, "astonish-cc-fakeghe") {
		return h.fail("publish", fmt.Errorf("project %+v %v", proj, err))
	}
	if out, err := exec.Command("git", "ls-remote", proj.CloneURL, "refs/heads/main").Output(); err != nil || len(out) == 0 {
		return h.fail("publish", fmt.Errorf("published repo has no main: %s %v", out, err))
	}
	h.pass("publish-creates-repo-on-enterprise-host")

	// Without the connection the project asks for that host.
	if code, _, _ := h.request(http.MethodDelete, "/api/code/github?host="+host, nil); code != http.StatusNoContent {
		return h.fail("disconnect", fmt.Errorf("HTTP %d", code))
	}
	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/git/push", map[string]string{})
	if code != http.StatusPreconditionRequired || !strings.Contains(string(data), "Connect GitHub") {
		return h.fail("disconnect", fmt.Errorf("push without connection: HTTP %d %s", code, data))
	}
	h.pass("disconnected-host-asks-to-connect")

	if err := noTokenIn(bodies, pat); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")
	return nil
}

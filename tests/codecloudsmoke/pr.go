package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

func init() { register("pr", prStage) }

type smokePR struct {
	PR *struct {
		Number  int    `json:"number"`
		URL     string `json:"url"`
		Head    string `json:"head"`
		Base    string `json:"base"`
		Created bool   `json:"created"`
	} `json:"pr"`
}

// prStage opens a pull request from a project session: the default branch
// is refused, a feature branch with an uncommitted change is pushed and
// gets a PR, a second request returns the same PR, and GET reports it.
func prStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	token, err := fakeGitHubToken()
	if err != nil {
		return h.fail("connect", err)
	}
	p, _, err := h.importRepo(map[string]string{"index.html": "hello-pr\n"}, &bodies)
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

	// On the default branch: refused, GitHub untouched.
	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/git/pr", map[string]string{"title": "nope"})
	if code != http.StatusConflict || !strings.Contains(string(data), "create a branch") {
		return h.fail("default-branch-refused", fmt.Errorf("HTTP %d %s", code, data))
	}
	if n, err := fakeGitHubPulls(p.CloneURL); err != nil || n != 0 {
		return h.fail("default-branch-refused", fmt.Errorf("pulls=%d %v", n, err))
	}
	h.pass("default-branch-refused")

	// A feature branch with an uncommitted change: pushed and opened.
	branch := "feature/smoke-" + randToken()
	if _, err := h.termExec(s.ID, "cd /root/workspace && git switch -q -c "+branch+" && echo pr > PR.md && echo BRANCH-OK", "BRANCH-OK", 30*time.Second); err != nil {
		return h.fail("branch", err)
	}
	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/git/pr", map[string]any{"title": "Smoke PR", "body": "From the smoke test"})
	bodies = append(bodies, string(data))
	var created smokePR
	_ = json.Unmarshal(data, &created)
	if code != http.StatusCreated || created.PR == nil || !created.PR.Created || created.PR.Head != branch || created.PR.Base != "main" || created.PR.URL == "" {
		return h.fail("create", fmt.Errorf("HTTP %d %s", code, data))
	}
	if out, err := exec.Command("git", "ls-remote", p.CloneURL, "refs/heads/"+branch).Output(); err != nil || len(out) == 0 {
		return h.fail("create", fmt.Errorf("branch not pushed: %s %v", out, err))
	}
	if n, err := fakeGitHubPulls(p.CloneURL); err != nil || n != 1 {
		return h.fail("create", fmt.Errorf("pulls=%d %v", n, err))
	}
	h.pass("push-and-open-pr")

	// Again: the same PR, no duplicate.
	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/git/pr", map[string]any{"title": "Smoke PR again"})
	bodies = append(bodies, string(data))
	var again smokePR
	_ = json.Unmarshal(data, &again)
	if code != http.StatusOK || again.PR == nil || again.PR.Created || again.PR.Number != created.PR.Number {
		return h.fail("reuse", fmt.Errorf("HTTP %d %s", code, data))
	}
	if n, _ := fakeGitHubPulls(p.CloneURL); n != 1 {
		return h.fail("reuse", fmt.Errorf("pulls=%d", n))
	}
	h.pass("second-request-returns-same-pr")

	code, data, _ = h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/git/pr", nil)
	bodies = append(bodies, string(data))
	var got smokePR
	_ = json.Unmarshal(data, &got)
	if code != http.StatusOK || got.PR == nil || got.PR.Number != created.PR.Number {
		return h.fail("get", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("session-shows-pr")

	// An unknown session id (as anyone else's would) is 404, not GitHub.
	if code, _, _ := h.request(http.MethodPost, "/api/code/sessions/not-a-session-"+randToken()+"/git/pr", map[string]string{}); code != http.StatusNotFound {
		return h.fail("foreign-session", fmt.Errorf("HTTP %d", code))
	}
	h.pass("foreign-session-404")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")
	return nil
}

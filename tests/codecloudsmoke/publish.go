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

type publishEnv struct {
	Version   int    `json:"version"`
	Status    string `json:"status"`
	CommitSHA string `json:"commitSha"`
	Reason    string `json:"reason"`
	ProofLog  string `json:"proofLog"`
}

type publishProject struct {
	ID         string        `json:"id"`
	Status     string        `json:"status"`
	Source     string        `json:"source"`
	CurrentEnv int           `json:"currentEnv"`
	CloneURL   string        `json:"cloneUrl"`
	RemoteSHA  string        `json:"remoteSha"`
	Behind     bool          `json:"behind"`
	Steps      []publishStep `json:"steps"`
	Sessions   []string      `json:"sessions"`
	Envs       []publishEnv  `json:"envs"`
	PR         *struct {
		Number int    `json:"number"`
		URL    string `json:"url"`
	} `json:"pr"`
}

// waitProjectStatus polls the project until cond holds, printing step
// transitions and failing fast on a failed step.
func (h *harness) waitProjectStatus(id string, timeout time.Duration, bodies *[]string, cond func(*publishProject) bool) (*publishProject, error) {
	seen := map[string]string{}
	var proj *publishProject
	err := waitFor(timeout, func() (bool, error) {
		p, raw, err := h.getProject(id)
		if err != nil {
			return false, err
		}
		if bodies != nil {
			*bodies = append(*bodies, raw)
		}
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
		return cond(p), fmt.Errorf("status %s env %d", p.Status, p.CurrentEnv)
	})
	if err != nil && strings.Contains(err.Error(), "failed:") {
		if i := strings.Index(err.Error(), "step "); i >= 0 {
			return proj, fmt.Errorf("%s", err.Error()[i:])
		}
	}
	return proj, err
}

// waitProjectReady waits for status ready with currentEnv == wantEnv.
func (h *harness) waitProjectReady(id string, wantEnv int, bodies *[]string) (*publishProject, error) {
	return h.waitProjectStatus(id, 15*time.Minute, bodies, func(p *publishProject) bool {
		return p.Status == "ready" && p.CurrentEnv == wantEnv
	})
}

// startProjectSessionAndCheck creates a project session, checks it is bound
// to wantEnv and that its preview serves wantBody. Returns the session ID.
func (h *harness) startProjectSessionAndCheck(projectID string, wantEnv int, wantBody string) (string, error) {
	return h.startProjectSessionAndServe(projectID, wantEnv, wantBody, "serve")
}

// startProjectSessionAndServe creates a project session; once it is ready
// it checks nothing listens yet (nothing runs on start), runs the Makefile
// target and waits for the preview to serve wantBody.
func (h *harness) startProjectSessionAndServe(projectID string, wantEnv int, wantBody, target string) (string, error) {
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+projectID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return "", fmt.Errorf("create project session: HTTP %d %s %v", code, data, err)
	}
	var ps codeSession
	_ = json.Unmarshal(data, &ps)
	h.created[ps.ID] = true
	if err := h.waitRunning(ps.ID, 180*time.Second); err != nil {
		return ps.ID, err
	}
	if target != "" {
		idle := fmt.Sprintf("! (ss -ltn 2>/dev/null || netstat -ltn 2>/dev/null) | grep -q ':%d ' && echo IDLE-OK", previewPort)
		if _, err := h.termExec(ps.ID, idle, "IDLE-OK", 30*time.Second); err != nil {
			return ps.ID, fmt.Errorf("something listens before the target ran: %w", err)
		}
		code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+ps.ID+"/make/targets/"+target+"/run", nil)
		if err != nil || code != http.StatusAccepted {
			return ps.ID, fmt.Errorf("run %s: HTTP %d %s %v", target, code, data, err)
		}
	}
	if !strings.Contains(string(data), `"projectId":"`+projectID+`"`) || !strings.Contains(string(data), fmt.Sprintf(`"envVersion":%d`, wantEnv)) {
		return ps.ID, fmt.Errorf("session not bound to Env v%d: %s", wantEnv, data)
	}
	pp, err := h.waitPreviewPort(ps.ID, previewPort, 90*time.Second)
	if err != nil {
		return ps.ID, err
	}
	err = waitFor(60*time.Second, func() (bool, error) {
		code, body, err := getBody(h.client, pp.PreviewURL, nil)
		if err != nil {
			return false, err
		}
		return code == http.StatusOK && strings.Contains(body, wantBody), fmt.Errorf("HTTP %d body=%.200q", code, body)
	})
	return ps.ID, err
}

// hostCommit clones cloneURL on the host, writes files, commits and pushes
// main. Returns the new head sha.
func hostCommit(cloneURL string, files map[string]string, msg string) (string, error) {
	dir, err := os.MkdirTemp("", "cc-host-commit-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	repo := filepath.Join(dir, "repo")
	run := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=smoke", "GIT_AUTHOR_EMAIL=smoke@example.com", "GIT_COMMITTER_NAME=smoke", "GIT_COMMITTER_EMAIL=smoke@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if out, err := exec.Command("git", "clone", "-q", cloneURL, repo).CombinedOutput(); err != nil {
		return "", fmt.Errorf("clone: %v: %s", err, out)
	}
	for name, content := range files {
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return "", err
		}
	}
	if _, err := run("add", "-A"); err != nil {
		return "", err
	}
	if _, err := run("commit", "-q", "-m", msg); err != nil {
		return "", err
	}
	if _, err := run("push", "-q", "origin", "HEAD:main"); err != nil {
		return "", err
	}
	return run("rev-parse", "HEAD")
}

// recipeDir is the old session dir that held the removed start script.
const recipeDir = "/root/.astonish/project"

// envMarker is a file outside the workspace that only a saved environment
// snapshot can carry into a new session.
const envMarker = "/opt/cc-env-marker"

// publishToEnv connects GitHub, creates a session with index.html (content),
// a Makefile with a serve target and envMarker, publishes it and waits for Env v1 (a
// snapshot of that session). Returns the project, origin session ID and
// the fake token.
func (h *harness) publishToEnv(content string, bodies *[]string) (*publishProject, string, string, error) {
	if st, err := h.githubStatus(bodies); err != nil || !st.Connected {
		if err := h.githubConnect(bodies); err != nil {
			return nil, "", "", err
		}
	}
	token, err := fakeGitHubToken()
	if err != nil {
		return nil, "", "", err
	}
	s, err := h.createSession("smoke " + h.stage)
	if err != nil {
		return nil, "", token, err
	}
	if err := h.waitRunning(s.ID, 120*time.Second); err != nil {
		return nil, s.ID, token, err
	}
	marker := "files-ready-" + randToken()
	cmd := "cd /root/workspace && echo " + content + " > index.html && mkdir -p /opt && echo env > " + envMarker + " && " +
		writeMakefileCmd() + " && echo " + marker
	if _, err := h.termExec(s.ID, cmd, marker, 60*time.Second); err != nil {
		return nil, s.ID, token, err
	}
	name := "cc-" + h.stage + "-" + randToken()
	code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/publish", map[string]any{"owner": "codecloud-tester", "ownerType": "user", "name": name, "private": true})
	if err != nil || code != http.StatusAccepted {
		return nil, s.ID, token, fmt.Errorf("publish: HTTP %d %s %v", code, data, err)
	}
	*bodies = append(*bodies, string(data))
	var created publishProject
	if err := json.Unmarshal(data, &created); err != nil || created.ID == "" {
		return nil, s.ID, token, fmt.Errorf("publish: bad body %s", data)
	}
	proj, err := h.waitProjectReady(created.ID, 1, bodies)
	if proj == nil {
		proj = &created
	}
	return proj, s.ID, token, err
}

func noTokenIn(bodies []string, token string) error {
	for _, b := range bodies {
		if token != "" && strings.Contains(b, token) {
			return fmt.Errorf("token returned by the API")
		}
	}
	return nil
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
// pipeline (repo, push, snapshot, prove, publish), checks the bare repo and
// that no token leaked, then boots a project session from Env v1 (a
// snapshot of the origin session).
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
	marker := "files-ready-" + randToken()
	cmd := "cd /root/workspace && echo " + content + " > index.html && mkdir -p /opt && echo env > " + envMarker + " && " +
		writeMakefileCmd() + " && echo " + marker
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
	var ids []string
	for _, st := range proj.Steps {
		ids = append(ids, st.ID)
	}
	if strings.Join(ids, ",") != "create_repo,push,snapshot,prove,publish" {
		return h.fail("pipeline", fmt.Errorf("steps %v", ids))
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
	if _, err := os.Stat(filepath.Join(dir, "repo", "index.html")); err != nil {
		return h.fail("clone", fmt.Errorf("missing index.html in pushed repo"))
	}
	// The recipe lives in Astonish, never in the repository.
	if _, err := os.Stat(filepath.Join(dir, "repo", ".astonish")); err == nil {
		return h.fail("clone", fmt.Errorf("pushed repo has a .astonish folder"))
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

	// The origin session's files outside the workspace came with the
	// snapshot; no env.yaml exists anywhere.
	ok := "env-ok-" + randToken()
	if _, err := h.termExec(ps.ID, "test -f /root/workspace/index.html && test -f "+envMarker+" && ! test -e "+recipeDir+"/env.yaml && echo "+ok, ok, 60*time.Second); err != nil {
		return h.fail("env-from-template", err)
	}
	h.pass("env-from-template")

	// Nothing runs on start: the page is served once the serve target runs.
	if err := h.runServeTarget(ps.ID); err != nil {
		return h.fail("preview", err)
	}
	pp, err := h.waitPreviewPort(ps.ID, previewPort, 90*time.Second)
	if err != nil {
		return h.fail("preview", err)
	}
	if code, body, err := getBody(h.client, pp.PreviewURL, nil); err != nil || code != http.StatusOK || !strings.Contains(body, content) {
		return h.fail("preview", fmt.Errorf("HTTP %d err=%v body=%.200q", code, err, body))
	}
	h.pass("preview-200-from-serve-target")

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

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

func init() { register("makefile", makefileStage) }

const makefilePort = 8765

// makefileSeed is the stage's repository Makefile.
func makefileSeed() string {
	return "build: ## Build it\n\techo built > out.txt\n" +
		fmt.Sprintf("serve: ## Serve the page\n\tpython3 -m http.server %d --bind 0.0.0.0\n", makefilePort) +
		"fail:\n\texit 3\n"
}

type makeTarget struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Pinned      bool   `json:"pinned"`
	Service     *struct {
		Name      string `json:"name"`
		Status    string `json:"status"`
		PID       int    `json:"pid"`
		StartedAt string `json:"startedAt"`
		ExitCode  *int   `json:"exitCode"`
		Target    string `json:"target"`
	} `json:"service"`
}

type makeTargets struct {
	HasMakefile   bool         `json:"hasMakefile"`
	MakeAvailable bool         `json:"makeAvailable"`
	File          string       `json:"file"`
	Targets       []makeTarget `json:"targets"`
}

func (h *harness) makeTargets(sid string) (*makeTargets, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/sessions/"+sid+"/make/targets", nil)
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("targets: HTTP %d %s %v", code, data, err)
	}
	var out makeTargets
	return &out, json.Unmarshal(data, &out)
}

func (h *harness) runTarget(sid, target string) error {
	code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+sid+"/make/targets/"+target+"/run", nil)
	if err != nil || code != http.StatusAccepted {
		return fmt.Errorf("run %s: HTTP %d %s %v", target, code, data, err)
	}
	return nil
}

// waitTarget waits until the target's service matches cond.
func (h *harness) waitTarget(sid, target string, timeout time.Duration, cond func(*makeTarget) bool) (*makeTarget, error) {
	var last *makeTarget
	err := waitFor(timeout, func() (bool, error) {
		ts, err := h.makeTargets(sid)
		if err != nil {
			return false, err
		}
		for i := range ts.Targets {
			if ts.Targets[i].Name == target {
				last = &ts.Targets[i]
				return cond(last), fmt.Errorf("target %s: %+v", target, last.Service)
			}
		}
		return false, fmt.Errorf("target %s not listed", target)
	})
	return last, err
}

// makefileStage lists a repository's Makefile targets, runs a finishing,
// a failing and a serving target, pins one, and checks pause/resume
// restarts only the target that was running.
func makefileStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	content := "hello-makefile-" + randToken()
	p, _, err := h.importRepo(map[string]string{"index.html": content + "\n", "Makefile": makefileSeed()}, &bodies)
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

	ts, err := h.makeTargets(s.ID)
	if err != nil {
		return h.fail("list-targets", err)
	}
	// The sandbox @base may lack make: the targets are still listed from the
	// file, and running needs make installed (as an environment would have).
	if !ts.MakeAvailable {
		if len(ts.Targets) != 3 {
			return h.fail("list-targets-without-make", fmt.Errorf("targets %+v", ts))
		}
		if code, _, _ := h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/make/targets/build/run", nil); code != http.StatusConflict {
			return h.fail("run-without-make", fmt.Errorf("HTTP %d, want 409", code))
		}
		h.pass("lists-targets-without-make-and-refuses-run")
		if _, err := h.termExec(s.ID, "(command -v make || (apt-get update -qq && apt-get install -y -qq make)) >/tmp/cc-make.log 2>&1; command -v make && echo MAKE-OK", "MAKE-OK", 300*time.Second); err != nil {
			return h.fail("install-make", err)
		}
		if ts, err = h.makeTargets(s.ID); err != nil || !ts.MakeAvailable {
			return h.fail("install-make", fmt.Errorf("%+v %v", ts, err))
		}
	}
	desc := map[string]string{}
	for _, t := range ts.Targets {
		desc[t.Name] = t.Description
	}
	if !ts.HasMakefile || ts.File != "Makefile" || len(ts.Targets) != 3 || desc["build"] != "Build it" || desc["serve"] != "Serve the page" {
		return h.fail("list-targets", fmt.Errorf("targets %+v", ts))
	}
	h.pass("lists-targets-with-descriptions")

	if err := h.runTarget(s.ID, "build"); err != nil {
		return h.fail("finishing-target", err)
	}
	if _, err := h.waitTarget(s.ID, "build", 60*time.Second, func(t *makeTarget) bool {
		return t.Service != nil && t.Service.Status == "exited" && t.Service.ExitCode != nil && *t.Service.ExitCode == 0
	}); err != nil {
		return h.fail("finishing-target", err)
	}
	if _, err := h.termExec(s.ID, "cd /root/workspace && grep -q built out.txt && echo BUILD-OK", "BUILD-OK", 30*time.Second); err != nil {
		return h.fail("finishing-target", err)
	}
	code, data, _ = h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/services/mk-build/logs", nil)
	if code != http.StatusOK || !strings.Contains(string(data), "echo built") {
		return h.fail("finishing-target", fmt.Errorf("logs HTTP %d %s", code, data))
	}
	h.pass("finishing-target-exits-0-with-log")

	if err := h.runTarget(s.ID, "fail"); err != nil {
		return h.fail("failing-target", err)
	}
	if _, err := h.waitTarget(s.ID, "fail", 60*time.Second, func(t *makeTarget) bool {
		// make exits 2 when a recipe fails.
		return t.Service != nil && t.Service.Status == "exited" && t.Service.ExitCode != nil && *t.Service.ExitCode != 0
	}); err != nil {
		return h.fail("failing-target", err)
	}
	h.pass("failing-target-exits-nonzero")

	if err := h.runTarget(s.ID, "serve"); err != nil {
		return h.fail("serving-target", err)
	}
	pp, err := h.waitPreviewPort(s.ID, makefilePort, 90*time.Second)
	if err != nil {
		return h.fail("serving-target", err)
	}
	if err := waitFor(60*time.Second, func() (bool, error) {
		code, body, err := getBody(h.client, pp.PreviewURL, nil)
		if err != nil {
			return false, err
		}
		return code == http.StatusOK && strings.Contains(body, content), fmt.Errorf("HTTP %d body=%.200q", code, body)
	}); err != nil {
		return h.fail("serving-target", err)
	}
	serve, err := h.waitTarget(s.ID, "serve", 10*time.Second, func(t *makeTarget) bool { return t.Service != nil && t.Service.Status == "running" })
	if err != nil {
		return h.fail("serving-target", err)
	}
	h.pass("serving-target-listens-and-previews")

	code, data, _ = h.request(http.MethodPut, "/api/code/projects/"+p.ID+"/pinned-targets", map[string]any{"targets": []string{"serve"}})
	if code != http.StatusOK || !strings.Contains(string(data), `"pinnedTargets":["serve"]`) {
		return h.fail("pin", fmt.Errorf("HTTP %d %s", code, data))
	}
	if _, err := h.waitTarget(s.ID, "serve", 10*time.Second, func(t *makeTarget) bool { return t.Pinned }); err != nil {
		return h.fail("pin", err)
	}
	h.pass("pin-round-trips")

	before, _ := h.termExec(s.ID, "echo MT=$(stat -c %Y /root/workspace/out.txt)=MT; echo MT-OK", "MT-OK", 30*time.Second)
	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/pause", nil)
	if code != http.StatusOK {
		return h.fail("pause-resume", fmt.Errorf("pause HTTP %d %s", code, data))
	}
	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/resume", nil)
	if code != http.StatusOK {
		return h.fail("pause-resume", fmt.Errorf("resume HTTP %d %s", code, data))
	}
	if _, err := h.waitTarget(s.ID, "serve", 60*time.Second, func(t *makeTarget) bool {
		// A resumed Kubernetes pod is a fresh PID namespace, so the restarted
		// target may reuse the PID; a new start time also proves the restart.
		return t.Service != nil && t.Service.Status == "running" && (t.Service.PID != serve.Service.PID || t.Service.StartedAt != serve.Service.StartedAt)
	}); err != nil {
		return h.fail("pause-resume", err)
	}
	if _, err := h.waitTarget(s.ID, "build", 5*time.Second, func(t *makeTarget) bool { return t.Service != nil && t.Service.Status == "exited" }); err != nil {
		return h.fail("pause-resume", err)
	}
	after, _ := h.termExec(s.ID, "echo MT=$(stat -c %Y /root/workspace/out.txt)=MT; echo MT-OK", "MT-OK", 30*time.Second)
	if mtime(before) == "" || mtime(before) != mtime(after) {
		return h.fail("pause-resume", fmt.Errorf("build re-ran: %q vs %q", mtime(before), mtime(after)))
	}
	h.pass("resume-restarts-only-running-target")

	// A repository without a Makefile reports none.
	q, _, err := h.importRepo(map[string]string{"README.md": "docs\n"}, &bodies)
	if q != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+q.ID, nil) }()
	}
	if err != nil {
		return h.fail("no-makefile", err)
	}
	code, data, _ = h.request(http.MethodPost, "/api/code/projects/"+q.ID+"/sessions", map[string]string{})
	var s2 codeSession
	_ = json.Unmarshal(data, &s2)
	h.created[s2.ID] = true
	defer func() { _, _ = h.deleteSession(s2.ID) }()
	if code != http.StatusCreated {
		return h.fail("no-makefile", fmt.Errorf("HTTP %d %s", code, data))
	}
	if err := h.waitRunning(s2.ID, 180*time.Second); err != nil {
		return h.fail("no-makefile", err)
	}
	none, err := h.makeTargets(s2.ID)
	if err != nil || none.HasMakefile || len(none.Targets) != 0 {
		return h.fail("no-makefile", fmt.Errorf("%+v %v", none, err))
	}
	h.pass("no-makefile-reported")
	return nil
}

var mtimeRE = regexp.MustCompile(`MT=([0-9]{9,})=MT`)

// mtime extracts the printed modification time.
func mtime(out string) string {
	if m := mtimeRE.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

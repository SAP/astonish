package main

import (
	"fmt"
	"net/http"
	"time"
)

func init() { register("rebuild", rebuildStage) }

// rebuildStage publishes to Env v1, pushes a new commit from the host,
// clicks Rebuild and checks that Env v2 is proven, v1 superseded and a new
// project session boots on v2 serving the new page.
func rebuildStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	content := "hello-rebuild-v1-" + randToken()
	envYAML := "version: 1\ninstall:\n  - touch /root/.astonish-install-ran\nready:\n  - port: " + fmt.Sprint(previewPort) + "\n"
	proj, origin, token, err := h.publishToEnv(content, envYAML, &bodies)
	if origin != "" {
		h.created[origin] = true
	}
	if proj != nil && proj.ID != "" {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+proj.ID, nil) }()
	}
	if err != nil {
		return h.fail("publish-v1", err)
	}
	h.pass("publish-v1")

	content2 := "hello-rebuild-v2-" + randToken()
	head, err := hostCommit(proj.CloneURL, map[string]string{"index.html": content2 + "\n"}, "smoke: new page")
	if err != nil {
		return h.fail("host-commit", err)
	}
	h.pass("host-commit")

	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+proj.ID+"/rebuild", nil)
	if err != nil || code != http.StatusAccepted {
		return h.fail("rebuild-accepted", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	h.pass("rebuild-accepted")

	p2, err := h.waitProjectReady(proj.ID, 2, &bodies)
	if err != nil {
		return h.fail("rebuild-pipeline", err)
	}
	if len(p2.Envs) < 2 || p2.Envs[0].Version != 2 || p2.Envs[0].Status != "proven" || p2.Envs[0].Reason != "Manual rebuild" || p2.Envs[1].Status != "superseded" {
		return h.fail("env-history", fmt.Errorf("envs %+v", p2.Envs))
	}
	if p2.Envs[0].CommitSHA != head {
		return h.fail("env-history", fmt.Errorf("v2 commit %s, want %s", p2.Envs[0].CommitSHA, head))
	}
	h.pass("env-v2-proven-v1-superseded")

	sid, err := h.startProjectSessionAndCheck(proj.ID, 2, content2)
	if err != nil {
		return h.fail("project-session-v2", err)
	}
	h.pass("project-session-v2-preview")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")

	if code, err := h.deleteSession(sid); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete project session HTTP %d %v", code, err))
	}
	if code, err := h.deleteSession(origin); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete origin session HTTP %d %v", code, err))
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		code, data, _ := h.request(http.MethodDelete, "/api/code/projects/"+proj.ID, nil)
		if code == http.StatusNoContent {
			break
		}
		if time.Now().After(deadline) {
			return h.fail("cleanup", fmt.Errorf("delete project HTTP %d %s", code, data))
		}
		time.Sleep(2 * time.Second)
	}
	if code, _, _ := h.request(http.MethodGet, "/api/code/projects/"+proj.ID, nil); code != http.StatusNotFound {
		return h.fail("cleanup", fmt.Errorf("project still present: HTTP %d", code))
	}
	h.pass("cleanup")
	return nil
}

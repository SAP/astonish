package main

import (
	"fmt"
	"net/http"
	"time"
)

func init() { register("refresh", refreshStage) }

// refreshStage publishes to Env v1 and pushes commits from the host with no
// API call: an app-only commit must only update the project's remote SHA;
// a lockfile commit must make the daemon's refresh loop (5s interval in
// run.sh) build, prove and publish Env v2 by itself.
func refreshStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	content := "hello-refresh-v1-" + randToken()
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

	appOnly := "hello-refresh-app-" + randToken()
	head, err := hostCommit(proj.CloneURL, map[string]string{"index.html": appOnly + "\n"}, "smoke: app-only change")
	if err != nil {
		return h.fail("app-only-commit", err)
	}
	if _, err := h.waitProjectStatus(proj.ID, 2*time.Minute, &bodies, func(p *publishProject) bool { return p.RemoteSHA == head }); err != nil {
		return h.fail("app-only-remote-sha", err)
	}
	// Give a wrongly started rebuild a moment to show up.
	time.Sleep(8 * time.Second)
	seen, _, err := h.getProject(proj.ID)
	if err != nil {
		return h.fail("app-only-no-rebuild", err)
	}
	if seen.CurrentEnv != 1 || len(seen.Envs) != 1 || seen.Status != "ready" {
		return h.fail("app-only-no-rebuild", fmt.Errorf("status %s env %d versions %d", seen.Status, seen.CurrentEnv, len(seen.Envs)))
	}
	h.pass("app-only-push-updates-remote-sha-without-rebuild")

	// The recipe lives in Astonish: only a lockfile change on the default
	// branch rebuilds the environment.
	head2, err := hostCommit(proj.CloneURL, map[string]string{"package-lock.json": `{"lockfileVersion":3,"smoke":"` + randToken() + `"}` + "\n"}, "smoke: lockfile change")
	if err != nil {
		return h.fail("lockfile-commit", err)
	}
	p2, err := h.waitProjectReady(proj.ID, 2, &bodies)
	if err != nil {
		return h.fail("auto-rebuild", err)
	}
	if len(p2.Envs) < 2 || p2.Envs[0].Reason != "lockfile changed" || p2.Envs[0].CommitSHA != head2 || p2.Envs[1].Status != "superseded" || p2.Envs[0].RecipeRevision != p2.Envs[1].RecipeRevision || p2.Envs[0].RecipeRevision == 0 {
		return h.fail("auto-rebuild", fmt.Errorf("envs %+v", p2.Envs))
	}
	h.pass("lockfile-push-rebuilds-env-v2")

	sid, err := h.startProjectSessionAndCheck(proj.ID, 2, appOnly)
	if err != nil {
		return h.fail("project-session-v2", err)
	}
	ok := "v2-marker-" + randToken()
	if _, err := h.termExec(sid, "test -f /root/workspace/package-lock.json && test -f /root/.astonish-install-ran && echo "+ok, ok, 60*time.Second); err != nil {
		return h.fail("project-session-v2", fmt.Errorf("Env v2 does not carry the new commit: %w", err))
	}
	h.pass("project-session-v2-latest-page")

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
	h.pass("cleanup")
	return nil
}

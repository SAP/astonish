package main

import (
	"fmt"
	"net/http"
	"time"
)

func init() { register("refresh", refreshStage) }

// refreshStage publishes to Env v1 and pushes a commit from the host with no
// API call: the daemon's refresh loop (5s interval in run.sh) only records
// the new tip and marks the project behind — it never rebuilds — and a new
// project session still boots on Env v1 with its checkout on the new tip.
func refreshStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	content := "hello-refresh-v1-" + randToken()
	proj, origin, token, err := h.publishToEnv(content, &bodies)
	if origin != "" {
		h.created[origin] = true
	}
	if proj != nil && proj.ID != "" {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+proj.ID, nil) }()
	}
	if err != nil {
		return h.fail("publish-v1", err)
	}
	if proj.Behind {
		return h.fail("publish-v1", fmt.Errorf("fresh project reported behind"))
	}
	h.pass("publish-v1")

	next := "hello-refresh-next-" + randToken()
	head, err := hostCommit(proj.CloneURL, map[string]string{"index.html": next + "\n", "package-lock.json": `{"lockfileVersion":3}` + "\n"}, "smoke: new commit")
	if err != nil {
		return h.fail("host-commit", err)
	}
	if _, err := h.waitProjectStatus(proj.ID, 2*time.Minute, &bodies, func(p *publishProject) bool { return p.RemoteSHA == head }); err != nil {
		return h.fail("remote-sha", err)
	}
	// Give a wrongly started rebuild a moment to show up.
	time.Sleep(8 * time.Second)
	seen, _, err := h.getProject(proj.ID)
	if err != nil {
		return h.fail("no-rebuild", err)
	}
	if seen.CurrentEnv != 1 || len(seen.Envs) != 1 || seen.Status != "ready" || !seen.Behind || len(seen.Steps) != 5 {
		return h.fail("no-rebuild", fmt.Errorf("status %s env %d versions %d behind %v steps %d", seen.Status, seen.CurrentEnv, len(seen.Envs), seen.Behind, len(seen.Steps)))
	}
	h.pass("commit-marks-behind-without-rebuild")

	sid, err := h.startProjectSessionAndCheck(proj.ID, 1, next)
	if err != nil {
		return h.fail("project-session-latest-code", err)
	}
	ok := "aligned-" + randToken()
	if _, err := h.termExec(sid, "cd /root/workspace && [ \"$(git rev-parse HEAD)\" = "+head+" ] && test -f "+envMarker+" && echo "+ok, ok, 60*time.Second); err != nil {
		return h.fail("project-session-latest-code", fmt.Errorf("checkout not on the default branch tip: %w", err))
	}
	h.pass("new-session-env-v1-on-latest-commit")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")

	for _, s := range []string{sid, origin} {
		if code, err := h.deleteSession(s); err != nil || code != http.StatusNoContent {
			return h.fail("cleanup", fmt.Errorf("delete session HTTP %d %v", code, err))
		}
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

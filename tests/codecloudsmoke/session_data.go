package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func init() { register("session-data", sessionDataStage) }

// sessionDataStage proves the session data folder: /astonish/session-data is
// a bind mount outside the fuse-overlayfs root, accepts overlay whiteout
// names the root refuses, survives pause/resume and never lands in the
// session's upper (so not in snapshots or environments).
func sessionDataStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	if !outerAvailable() {
		h.skip("all", "docker/kubectl CLI not available on the host")
		return nil
	}
	var bodies []string
	p, _, err := h.importRepo(map[string]string{"index.html": "hello-session-data-" + randToken() + "\n"}, &bodies)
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

	outerMounted := func() error {
		cid, err := outerTarget(s.ID)
		if err != nil {
			return err
		}
		out, err := outerExec(cid, "grep ' /sandbox/rootfs/astonish/session-data ' /proc/mounts", nil)
		if err != nil {
			return fmt.Errorf("no bind mount in outer container: %s %v", out, err)
		}
		return nil
	}
	if _, err := h.termExec(s.ID, "test -d /astonish/session-data && echo SD-$((40+2))", "SD-42", 30*time.Second); err != nil {
		return h.fail("session-data-mounted", err)
	}
	if err := outerMounted(); err != nil {
		return h.fail("session-data-mounted", err)
	}
	h.pass("session-data-mounted")

	if _, err := h.termExec(s.ID, "touch /astonish/session-data/.wh.probe && mkdir -p /astonish/session-data/l && touch /astonish/session-data/l/.wh..wh..opq && echo WH-$((40+2))", "WH-42", 30*time.Second); err != nil {
		return h.fail("whiteout-names-allowed", err)
	}
	h.pass("whiteout-names-allowed")

	out, err := h.termExec(s.ID, "touch /root/.wh.probe 2>&1; echo ROOT-WH-$((40+2))", "ROOT-WH-42", 30*time.Second)
	if err != nil || !strings.Contains(strings.ToLower(out), "invalid argument") {
		return h.fail("root-still-rejects-whiteouts", fmt.Errorf("%v: %q", err, out))
	}
	h.pass("root-still-rejects-whiteouts")

	if _, err := h.termExec(s.ID, "printf hello > /astonish/session-data/keep.txt && echo KEEP-$((40+2))", "KEEP-42", 30*time.Second); err != nil {
		return h.fail("data-survives-pause-resume", err)
	}
	if code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/pause", nil); err != nil || code != http.StatusOK {
		return h.fail("data-survives-pause-resume", fmt.Errorf("pause HTTP %d %s %v", code, data, err))
	}
	if code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/resume", nil); err != nil || code != http.StatusOK {
		return h.fail("data-survives-pause-resume", fmt.Errorf("resume HTTP %d %s %v", code, data, err))
	}
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("data-survives-pause-resume", err)
	}
	if _, err := h.termExec(s.ID, `[ "$(cat /astonish/session-data/keep.txt)" = hello ] && echo KEPT-$((40+2))`, "KEPT-42", 30*time.Second); err != nil {
		return h.fail("data-survives-pause-resume", err)
	}
	if err := outerMounted(); err != nil {
		return h.fail("data-survives-pause-resume", err)
	}
	h.pass("data-survives-pause-resume")

	cid, err := outerTarget(s.ID)
	if err != nil {
		return h.fail("data-not-in-upper", err)
	}
	// Docker keeps the folder in the -overlay volume, Kubernetes in the
	// session's uppers PVC folder; both are outside the upper.
	dataDir := "/var/astonish/overlay/session-data"
	if k8sContext() != "" {
		dataDir = "/mnt/astonish-uppers/session-data"
	}
	check := `u=/var/astonish/overlay/upper/astonish/session-data; d=` + dataDir + `; echo "upper:"; ls -la $u 2>&1; echo "data:"; ls -la $d 2>&1; grep session-data /proc/mounts; test ! -e $u/keep.txt && test -z "$(ls -A $u 2>/dev/null | grep -v '^[.]wh[.]')" && test -f $d/keep.txt && echo UPPER-CLEAN`
	if out, err := outerExec(cid, check, nil); err != nil || !strings.Contains(string(out), "UPPER-CLEAN") {
		return h.fail("data-not-in-upper", fmt.Errorf("%s %v", out, err))
	}
	h.pass("data-not-in-upper")

	// The repository Makefile points an inner Astonish at the folder.
	if err := sessionMakefileProbe(h, s.ID, cid); err != nil {
		return h.fail("makefile-points-inner-astonish-at-session-data", err)
	}
	h.pass("makefile-points-inner-astonish-at-session-data")

	if code, err := h.deleteSession(s.ID); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete session HTTP %d %v", code, err))
	}
	h.pass("cleanup")
	return nil
}

// sessionMakefileProbe copies this checkout's Makefile into the session and
// checks that make exports ASTONISH_SANDBOX_DIR=/astonish/session-data/astonish
// to recipes there.
func sessionMakefileProbe(h *harness, sid, cid string) error {
	if _, err := h.termExec(sid, "(command -v make || (apt-get update -qq && apt-get install -y -qq make)) >/tmp/cc-make.log 2>&1; mkdir -p /tmp/mk && command -v make && echo MAKE-OK", "MAKE-OK", 300*time.Second); err != nil {
		return fmt.Errorf("install make: %w", err)
	}
	mk, err := os.ReadFile("Makefile")
	if err != nil {
		return err
	}
	// docker cp cannot reach inside the fuse-overlayfs root; stream it in.
	if out, err := outerExec(cid, "cat > /sandbox/rootfs/tmp/mk/Makefile", bytes.NewReader(mk)); err != nil {
		return fmt.Errorf("copy Makefile: %s %v", out, err)
	}
	probe := "printf 'cc-sd-probe:\\n\\t@echo SDDIR=$$ASTONISH_SANDBOX_DIR\\n' > /tmp/mk/probe.mk && cd /tmp/mk && env -u ASTONISH_SANDBOX_DIR make -s -f Makefile -f probe.mk cc-sd-probe 2>/dev/null; echo MK-DONE"
	out, err := h.termExec(sid, probe, "MK-DONE", 120*time.Second)
	if err != nil {
		return err
	}
	if !strings.Contains(out, "SDDIR=/astonish/session-data/astonish") {
		return fmt.Errorf("make did not export ASTONISH_SANDBOX_DIR: %q", out)
	}
	return nil
}

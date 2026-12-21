package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

func init() { register("lifecycle", lifecycleStage) }

// lifecycleStage proves create → terminal → pause → resume → isolation → delete.
func lifecycleStage(h *harness) error {
	s1, err := h.createSession("smoke lifecycle 1")
	if err != nil {
		return h.fail("create", err)
	}
	if err := h.waitRunning(s1.ID, 120*time.Second); err != nil {
		return h.fail("create", err)
	}
	h.pass("create")

	code, data, err := h.request(http.MethodGet, "/api/code/sessions", nil)
	var list []codeSession
	_ = json.Unmarshal(data, &list)
	found := false
	for _, s := range list {
		found = found || s.ID == s1.ID
	}
	if err != nil || code != http.StatusOK || !found {
		return h.fail("list", fmt.Errorf("HTTP %d, found=%v, err=%v", code, found, err))
	}
	h.pass("list")

	marker := "codecloud-" + randToken()
	if _, err := h.termExec(s1.ID, "echo "+marker, marker, 30*time.Second); err != nil {
		return h.fail("terminal-echo", err)
	}
	h.pass("terminal-echo")

	written := "marker-written-" + randToken()
	if _, err := h.termExec(s1.ID, "pwd && mkdir -p /root/workspace/.astonish && touch /root/workspace/.astonish/marker-1 && echo "+written, written, 30*time.Second); err != nil {
		return h.fail("write-file", err)
	}
	h.pass("write-file")

	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s1.ID+"/pause", nil)
	var paused codeSession
	_ = json.Unmarshal(data, &paused)
	if code != http.StatusOK || paused.Status != "paused" {
		return h.fail("pause", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("pause")

	if _, status, err := h.dialTerminal(s1.ID); err == nil || status != http.StatusConflict {
		return h.fail("terminal-paused", fmt.Errorf("expected HTTP 409, got %d (err=%v)", status, err))
	}
	h.pass("terminal-paused-409")

	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s1.ID+"/resume", nil)
	var resumed struct {
		Status    string `json:"status"`
		Bootstrap string `json:"bootstrap"`
	}
	_ = json.Unmarshal(data, &resumed)
	if code != http.StatusOK || resumed.Status != "running" || (resumed.Bootstrap != "none" && resumed.Bootstrap != "docker") {
		return h.fail("resume", fmt.Errorf("HTTP %d %s", code, data))
	}
	kept := "kept-" + randToken()
	if _, err := h.termExec(s1.ID, "test -e /root/workspace/.astonish/marker-1 && echo "+kept, kept, 30*time.Second); err != nil {
		return h.fail("resume-keeps-files", err)
	}
	h.pass("resume-keeps-files")

	s2, err := h.createSession("smoke lifecycle 2")
	if err != nil {
		return h.fail("isolation", err)
	}
	if err := h.waitRunning(s2.ID, 120*time.Second); err != nil {
		return h.fail("isolation", err)
	}
	if s2.Container != "" && s2.Container == s1.Container {
		return h.fail("isolation", fmt.Errorf("sessions share container %s", s1.Container))
	}
	iso := "isolated-" + randToken()
	if _, err := h.termExec(s2.ID, "test -e /root/workspace/.astonish/marker-1 || echo "+iso, iso, 30*time.Second); err != nil {
		return h.fail("isolation", err)
	}
	h.pass("filesystem-isolation")

	for _, id := range []string{s1.ID, s2.ID} {
		if code, err := h.deleteSession(id); err != nil || code != http.StatusNoContent {
			return h.fail("delete", fmt.Errorf("HTTP %d err=%v", code, err))
		}
		if code, _, _ := h.getSession(id); code != http.StatusNotFound {
			return h.fail("delete", fmt.Errorf("GET after delete = %d", code))
		}
	}
	h.pass("delete")
	return nil
}

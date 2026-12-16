package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// The ui-session stage proves the served bundle ships the session workspace
// (transcript, plan approval, Sandbox panel) and that the APIs the Sandbox
// panel reads — workspace files and ports — answer for a live session.
func init() { register("ui-session", uiSessionStage) }

// scanBundle follows index.html entry scripts and their chunk references and
// reports which markers were found.
func (h *harness) scanBundle(markers []string) (map[string]bool, error) {
	found := map[string]bool{}
	code, body, err := h.request(http.MethodGet, "/", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("GET / returned HTTP %d", code)
	}
	queue, seen := []string{}, map[string]bool{}
	for _, m := range uiScriptSrc.FindAllStringSubmatch(string(body), -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			queue = append(queue, m[1])
		}
	}
	for fetched := 0; len(queue) > 0 && fetched < uiMaxAssets && len(found) < len(markers); fetched++ {
		path := queue[0]
		queue = queue[1:]
		status, js, err := h.request(http.MethodGet, path, nil)
		if err != nil || status != http.StatusOK {
			return nil, fmt.Errorf("GET %s: HTTP %d %v", path, status, err)
		}
		text := string(js)
		for _, m := range markers {
			if strings.Contains(text, m) {
				found[m] = true
			}
		}
		for _, ref := range uiChunkRef.FindAllStringSubmatch(text, -1) {
			p := "/assets/" + ref[1]
			if !seen[p] {
				seen[p] = true
				queue = append(queue, p)
			}
		}
	}
	return found, nil
}

func uiSessionStage(h *harness) error {
	markers := []string{"No app running yet", "Approve", "Container stopped", "Delete session and container", "/terminal"}
	found, err := h.scanBundle(markers)
	if err != nil {
		return h.fail("bundle", err)
	}
	for _, m := range markers {
		if !found[m] {
			return h.fail("bundle", fmt.Errorf("marker %q not in served bundle", m))
		}
	}
	h.pass("bundle (session view, sandbox panel, plan approval)")

	s, err := h.createSession("ui-session smoke")
	if err != nil {
		return h.fail("create", err)
	}
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 120*time.Second); err != nil {
		return h.fail("running", err)
	}
	h.pass("create")

	if code, _, err := h.request(http.MethodGet, "/#/code/s/"+s.ID, nil); err != nil || code != http.StatusOK {
		return h.fail("route", fmt.Errorf("GET /#/code/s/<id>: HTTP %d %v", code, err))
	}
	h.pass("route")

	marker := "files-" + randToken()
	if _, err := h.termExec(s.ID, "mkdir -p /root/workspace/src && echo "+marker+" > /root/workspace/src/hello.txt && echo done-"+marker, "done-"+marker, 30*time.Second); err != nil {
		return h.fail("write-file", err)
	}
	code, body, err := h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/files", nil)
	if err != nil || code != http.StatusOK {
		return h.fail("files-list", fmt.Errorf("HTTP %d %v: %s", code, err, body))
	}
	var listing struct {
		Entries []struct {
			Name string `json:"name"`
			Dir  bool   `json:"dir"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(body, &listing); err != nil {
		return h.fail("files-list", err)
	}
	hasSrc := false
	for _, e := range listing.Entries {
		if e.Name == "src" && e.Dir {
			hasSrc = true
		}
	}
	if !hasSrc {
		return h.fail("files-list", fmt.Errorf("workspace listing lacks src/: %s", body))
	}
	h.pass("files-list")

	code, body, err = h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/files/content?path=src/hello.txt", nil)
	if err != nil || code != http.StatusOK || !strings.Contains(string(body), marker) {
		return h.fail("files-content", fmt.Errorf("HTTP %d %v: %q", code, err, body))
	}
	h.pass("files-content")

	if code, _, _ := h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/files?path=../../etc", nil); code != http.StatusBadRequest {
		return h.fail("files-traversal", fmt.Errorf("traversal returned HTTP %d, want 400", code))
	}
	h.pass("files-traversal-400")

	if _, err := h.termExec(s.ID, "ln -sf /etc/passwd /root/workspace/escape && echo linked-"+marker, "linked-"+marker, 30*time.Second); err != nil {
		return h.fail("files-symlink", err)
	}
	if code, body, _ := h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/files/content?path=escape", nil); code == http.StatusOK || strings.Contains(string(body), "root:") {
		return h.fail("files-symlink", fmt.Errorf("symlink escape readable: HTTP %d", code))
	}
	h.pass("files-symlink-confined")

	if code, _, err := h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/ports", nil); err != nil || code != http.StatusOK {
		return h.fail("ports", fmt.Errorf("HTTP %d %v", code, err))
	}
	h.pass("ports")

	if code, err := h.deleteSession(s.ID); err != nil || code != http.StatusNoContent {
		return h.fail("delete", fmt.Errorf("HTTP %d %v", code, err))
	}
	h.pass("delete")
	return nil
}

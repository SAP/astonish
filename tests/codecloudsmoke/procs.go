package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// nodeTool runs one sandbox node tool call through the test-only _tool route.
func (h *harness) nodeTool(sid, tool string, args map[string]any) (map[string]any, error) {
	// Long foreground calls outlive the harness client's default timeout.
	saved := h.client.Timeout
	h.client.Timeout = 20 * time.Minute
	code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+sid+"/_tool", map[string]any{"tool": tool, "args": args})
	h.client.Timeout = saved
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d %s %v", tool, code, data, err)
	}
	var out struct {
		Result map[string]any `json:"result"`
		Error  string         `json:"error"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("%s: bad body %s", tool, data)
	}
	if out.Error != "" {
		return nil, fmt.Errorf("%s: %s", tool, out.Error)
	}
	return out.Result, nil
}

func (h *harness) waitProcOutput(sid, pid, want string, timeout time.Duration) (map[string]any, error) {
	var last map[string]any
	err := waitFor(timeout, func() (bool, error) {
		r, err := h.nodeTool(sid, "process_read", map[string]any{"session_id": pid})
		if err != nil {
			return false, err
		}
		last = r
		out, _ := r["output"].(string)
		return strings.Contains(out, want), fmt.Errorf("output %q lacks %q", out, want)
	})
	return last, err
}

// procsStage proves background shell commands survive across separate tool
// calls (each a new `astonish node` process), and that a long foreground
// command is not cut at the old 5-minute node exec cap.
func procsStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	p, _, err := h.importRepo(map[string]string{"index.html": "procs\n"}, &bodies)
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
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("session", err)
	}

	started, err := h.nodeTool(s.ID, "shell_command", map[string]any{"command": "echo ready; read l; echo L:$l; sleep 300", "background": true})
	if err != nil {
		return h.fail("background-start", err)
	}
	pid, _ := started["session_id"].(string)
	if pid == "" {
		return h.fail("background-start", fmt.Errorf("no session_id: %v", started))
	}
	if r, err := h.waitProcOutput(s.ID, pid, "ready", 20*time.Second); err != nil {
		return h.fail("read-in-later-call", err)
	} else if running, _ := r["running"].(bool); !running {
		return h.fail("read-in-later-call", fmt.Errorf("not running: %v", r))
	}
	h.pass("background-survives-and-reads-in-later-call")

	if _, err := h.nodeTool(s.ID, "process_write", map[string]any{"session_id": pid, "input": "xyz\n"}); err != nil {
		return h.fail("write", err)
	}
	if _, err := h.waitProcOutput(s.ID, pid, "L:xyz", 20*time.Second); err != nil {
		return h.fail("write", err)
	}
	h.pass("write-in-later-call")

	k, err := h.nodeTool(s.ID, "process_kill", map[string]any{"session_id": pid})
	if err != nil || k["status"] != "killed" {
		return h.fail("kill", fmt.Errorf("%v %v", k, err))
	}
	l, err := h.nodeTool(s.ID, "process_list", map[string]any{"filter": pid})
	if err != nil {
		return h.fail("list", err)
	}
	raw, _ := json.Marshal(l)
	if !strings.Contains(string(raw), pid) || !strings.Contains(string(raw), `"running":false`) {
		return h.fail("list", fmt.Errorf("list %s", raw))
	}
	h.pass("kill-and-list-in-later-calls")

	start := time.Now()
	fg, err := h.nodeTool(s.ID, "shell_command", map[string]any{"command": "sleep 330; echo long-ok", "timeout": 400})
	if err != nil {
		return h.fail("long-foreground", err)
	}
	if out, _ := fg["stdout"].(string); !strings.Contains(out, "long-ok") {
		return h.fail("long-foreground", fmt.Errorf("result %v", fg))
	}
	h.pass(fmt.Sprintf("long-foreground-%s", time.Since(start).Truncate(time.Second)))

	if code, err := h.deleteSession(s.ID); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("HTTP %d %v", code, err))
	}
	h.pass("cleanup")
	return nil
}

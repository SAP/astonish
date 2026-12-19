package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func init() { register("browser", browserStage) }

type browserStatus struct {
	State         string `json:"state"`
	ViewAvailable bool   `json:"view_available"`
	ProxyURL      string `json:"proxy_url"`
}

func (h *harness) browserStatus(sid string) (*browserStatus, error) {
	code, data, err := h.request(http.MethodGet, "/api/sessions/"+sid+"/browser", nil)
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("status: HTTP %d %s %v", code, data, err)
	}
	var st browserStatus
	return &st, json.Unmarshal(data, &st)
}

// browserStage: opening the Browser tab starts the container browser of a
// Code Cloud session without a tool call, and the VNC viewer is served. With
// ASTONISH_CC_LLM=1 a model turn then drives the same browser with
// browser_navigate, and the Browser tab still shows it running.
func browserStage(h *harness) error {
	s, err := h.createSession("smoke browser")
	if err != nil {
		return h.fail("create", err)
	}
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("create", err)
	}
	code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/browser", nil)
	var st browserStatus
	_ = json.Unmarshal(data, &st)
	if err != nil || code != http.StatusOK || !st.ViewAvailable || st.State != "running" {
		return h.fail("tab-wakes-browser", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	if again, err := h.browserStatus(s.ID); err != nil || !again.ViewAvailable {
		return h.fail("tab-wakes-browser", fmt.Errorf("status %+v %v", again, err))
	}
	vcode, body, err := h.request(http.MethodGet, st.ProxyURL+"vnc.html", nil)
	if err != nil || vcode != http.StatusOK || !strings.Contains(strings.ToLower(string(body)), "<html") {
		return h.fail("vnc-viewer", fmt.Errorf("HTTP %d err=%v body=%.200q", vcode, err, body))
	}
	h.pass("tab-wakes-browser-and-serves-viewer")
	// Idempotent: a second open reuses the running browser.
	if code, data, _ := h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/browser", nil); code != http.StatusOK || !strings.Contains(string(data), `"view_available":true`) {
		return h.fail("tab-reuses-browser", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("tab-reuses-browser")

	if os.Getenv("ASTONISH_CC_LLM") != "1" {
		h.skip("agent-drives-same-browser", "set ASTONISH_CC_LLM=1")
		return nil
	}
	marker := "browser-ok-" + randToken()
	if _, err := h.termExec(s.ID, "cd /root/workspace && echo '<title>"+marker+"</title><h1>"+marker+"</h1>' > index.html && (nohup python3 -m http.server 8765 --bind 0.0.0.0 >/tmp/srv.log 2>&1 &) && sleep 1 && echo SRV-OK", "SRV-OK", 60*time.Second); err != nil {
		return h.fail("serve", err)
	}
	events, err := h.chatSSE(map[string]any{
		"sessionId": s.ID, "appName": "astonish_cloud", "autoApprove": true,
		"message": "Call the browser_navigate tool with url http://localhost:8765 and then tell me the page heading. Do not use any other tool.",
	}, 6*time.Minute)
	if err != nil {
		return h.fail("turn", err)
	}
	nav := ""
	for _, e := range events {
		if e.event == "tool_result" && strings.Contains(e.data, "browser_navigate") {
			nav = e.data
		}
	}
	if nav == "" || !strings.Contains(nav, marker) {
		return h.fail("agent-drives-same-browser", fmt.Errorf("navigate result: %.800s", nav))
	}
	if after, err := h.browserStatus(s.ID); err != nil || !after.ViewAvailable {
		return h.fail("agent-drives-same-browser", fmt.Errorf("browser tab after the tool call: %+v %v", after, err))
	}
	// The agent used the tab's browser: exactly one Chromium runs.
	// Main browser processes only (renderers etc. carry --type=).
	cmd := `n=0; for p in /proc/[0-9]*/cmdline; do c=$(tr '\0' ' ' < $p 2>/dev/null); case "$c" in *remote-debugging-port=9223*) case "$c" in *--type=*) ;; *) n=$((n+1));; esac;; esac; done; echo "MAIN-CHROME-COUNT=$n"; echo "COUNT-$(echo DONE)"`
	if out, err := h.termExec(s.ID, cmd, "COUNT-DONE", 30*time.Second); err != nil || !strings.Contains(out, "MAIN-CHROME-COUNT=1\r") {
		return h.fail("agent-drives-same-browser", fmt.Errorf("chromium processes: %q %v", out, err))
	}
	h.pass("agent-drives-same-browser")
	return nil
}

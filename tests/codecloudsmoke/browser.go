package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

func init() { register("browser", browserStage) }

// browserStage runs one real model turn (ASTONISH_CC_LLM=1) in a standalone
// Code Cloud session that calls browser_navigate against a page served in
// the session. Regression: the tool failed with "browser requires an
// admitted Chat run context" because Code Cloud turns never bound the
// browser manager to a run.
func browserStage(h *harness) error {
	if os.Getenv("ASTONISH_CC_LLM") != "1" {
		h.skip("all", "set ASTONISH_CC_LLM=1")
		return nil
	}
	s, err := h.createSession("smoke browser")
	if err != nil {
		return h.fail("create", err)
	}
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("create", err)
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
	called, failed := false, ""
	for _, e := range events {
		if e.event == "tool_result" && strings.Contains(e.data, "browser_navigate") {
			called = true
			if strings.Contains(e.data, "admitted Chat run context") || strings.Contains(e.data, "failed to get browser page") {
				failed = e.data
			}
		}
	}
	if failed != "" {
		return h.fail("browser-navigate", fmt.Errorf("%.600s", failed))
	}
	if !called {
		return h.fail("browser-navigate", fmt.Errorf("no browser_navigate result in %d events", len(events)))
	}
	nav := ""
	for _, e := range events {
		if e.event == "tool_result" && strings.Contains(e.data, "browser_navigate") {
			nav = e.data
		}
	}
	if !strings.Contains(nav, marker) {
		return h.fail("browser-navigate", fmt.Errorf("page title %s not in the navigate result: %.800s", marker, nav))
	}
	h.pass("browser-navigate-in-code-session")
	return nil
}

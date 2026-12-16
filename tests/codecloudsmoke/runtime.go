package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func init() { register("runtime", runtimeStage) }

// runtimeStage proves the per-turn mode contract of /api/studio/chat for Code
// Cloud. With ASTONISH_CC_LLM=1 it also runs one real Graph Plan turn.
func runtimeStage(h *harness) error {
	code, data, err := h.request(http.MethodPost, "/api/studio/chat", map[string]any{
		"appName": "astonish_cloud", "planMode": true, "graphPlanMode": true, "message": "x",
	})
	if err != nil || code != http.StatusBadRequest || !strings.Contains(string(data), "mutually exclusive") {
		return h.fail("modes-exclusive", fmt.Errorf("HTTP %d %s err=%v", code, data, err))
	}
	h.pass("modes-exclusive-400")

	code, data, err = h.request(http.MethodPost, "/api/studio/chat", map[string]any{"graphPlanMode": true, "message": "x"})
	if err != nil || code != http.StatusBadRequest || !strings.Contains(string(data), "Code Cloud") {
		return h.fail("graph-plan-app-only", fmt.Errorf("HTTP %d %s err=%v", code, data, err))
	}
	h.pass("graph-plan-app-only-400")

	if os.Getenv("ASTONISH_CC_LLM") != "1" {
		h.skip("model-turn", "set ASTONISH_CC_LLM=1")
		return nil
	}
	s, err := h.createSession("smoke graph plan")
	if err != nil {
		return h.fail("model-turn", err)
	}
	if err := h.waitRunning(s.ID, 120*time.Second); err != nil {
		return h.fail("model-turn", err)
	}
	events, err := h.chatSSE(map[string]any{
		"sessionId": s.ID, "appName": "astonish_cloud", "graphPlanMode": true, "autoApprove": true,
		"message": "Inspect the empty workspace and propose a plan to add an index.html that says hello.",
	}, 8*time.Minute)
	if err != nil {
		return h.fail("model-turn", err)
	}
	planSeen := false
	for _, e := range events {
		// A phase transition must never fail: "no active graph plan" meant the
		// gplan_* tools were not bound to the turn's plan state.
		if e.event == "tool_result" && strings.Contains(e.data, "gplan_") && strings.Contains(e.data, `"status":"error"`) {
			return h.fail("model-turn", fmt.Errorf("gplan transition failed: %s", e.data))
		}
		if strings.Contains(e.data, "plan_snapshot") {
			planSeen = true
		}
	}
	if !planSeen {
		return h.fail("model-turn", fmt.Errorf("Plan turn produced no plan card in %d events", len(events)))
	}
	h.pass("model-turn-plan-announced")
	ok := "cg-" + randToken()
	if _, err := h.termExec(s.ID, "test -d /root/workspace/.codegraph && echo "+ok, ok, 30*time.Second); err != nil {
		return h.fail("codegraph-in-container", err)
	}
	h.pass("codegraph-in-container")
	_, _ = h.deleteSession(s.ID)
	return nil
}

type sseEvent struct{ event, data string }

// chatSSE posts a chat turn and collects SSE events until "done".
func (h *harness) chatSSE(body map[string]any, timeout time.Duration) ([]sseEvent, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, h.base+"/api/studio/chat", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.token != "" {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	client := &http.Client{Timeout: timeout, Transport: h.client.Transport}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("chat HTTP %d", resp.StatusCode)
	}
	var out []sseEvent
	cur := sseEvent{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			cur.event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			cur.data += strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		case line == "":
			if cur.event != "" || cur.data != "" {
				out = append(out, cur)
				if cur.event == "done" {
					return out, nil
				}
				if cur.event == "error" {
					return out, fmt.Errorf("chat error event: %s", cur.data)
				}
			}
			cur = sseEvent{}
		}
	}
	return out, sc.Err()
}

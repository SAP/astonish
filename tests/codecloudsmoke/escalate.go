package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func init() { register("escalate", escalateStage) }

var escalateScript = json.RawMessage(`[
 {"op":"create","label":"req","kind":"REQ","title":"Requirements"},
 {"op":"assign","role":"po","items":["req"],"text":"Write the requirements from the request.","report":{"status":"done","summary":"Requirements written."}},
 {"op":"wait"},
 {"op":"create","label":"code","kind":"CODE","title":"Finish the toggle"},
 {"op":"assign","role":"dev","items":["code"],"text":"Finish it.","report":{"status":"done","summary":"Done."}},
 {"op":"wait"},
 {"op":"create","label":"rev","kind":"REV","title":"Review","parent":"code"},
 {"op":"assign","role":"qa","items":["rev"],"text":"Review it.","report":{"status":"done","summary":"Looks good.","verdict":"approved"}},
 {"op":"wait"},
 {"op":"deliver","text":"Dark mode toggle."}
]`)

// escalateStage proves "Take it from here (Factory)": a run started from
// the session's conversation; the Orchestrator gets it, the roles do not.
func escalateStage(h *harness) error {
	step := "escalate-needs-conversation"
	s, err := h.createSession("process escalate")
	if err != nil {
		return h.fail(step, err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail(step, err)
	}
	body := map[string]any{"fromConversation": true, "scripted": true, "gates": "off", "script": escalateScript}
	if code, data := h.startProcess(s.ID, body); code != http.StatusBadRequest || !strings.Contains(string(data), "no conversation") {
		return h.fail(step, fmt.Errorf("start without messages: HTTP %d %s", code, data))
	}
	h.pass(step)

	step = "escalate-start"
	for _, m := range [][2]string{{"user", "Let's add a dark mode toggle to the settings page"}, {"model", "I added a ThemeToggle component."}} {
		if code, err := h.seedMessage(s.ID, m[0], m[1]); err != nil || code != http.StatusNoContent {
			return h.fail(step, fmt.Errorf("seed %s: HTTP %d %v", m[0], code, err))
		}
	}
	if code, data := h.startProcess(s.ID, body); code != http.StatusAccepted {
		return h.fail(step, fmt.Errorf("start: HTTP %d %s", code, data))
	}
	run, err := h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	if !run.FromConversation || !strings.Contains(run.Request, "dark mode") {
		return h.fail(step, fmt.Errorf("request %q fromConversation %v", run.Request, run.FromConversation))
	}
	h.pass(step)

	step = "escalate-orchestrator-only"
	msgs, err := h.sessionMessages(s.ID)
	joined := strings.Join(msgs, "\n")
	if err != nil || !strings.Contains(joined, "Conversation so far") || !strings.Contains(joined, "ThemeToggle") {
		return h.fail(step, fmt.Errorf("main session lacks the conversation: %v %s", err, joined))
	}
	for _, role := range []string{"po", "dev", "qa"} {
		rm, err := h.sessionMessages(run.Roles[role].SessionID)
		if err != nil || strings.Contains(strings.Join(rm, "\n"), "ThemeToggle") {
			return h.fail(step, fmt.Errorf("role %s sees the conversation: %v", role, err))
		}
	}
	h.pass(step)
	return nil
}

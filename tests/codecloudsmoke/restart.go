package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func init() { register("restart", restartStage) }

// restartScript is a short software-dev run (requirements, code, review,
// delivery). The first role turn takes 4 s so the daemon can be killed in
// the middle of it.
var restartScript = json.RawMessage(`[
  {"op":"create","label":"req","kind":"REQ","title":"Requirements"},
  {"op":"assign","role":"po","items":["req"],"text":"Write the requirements.","delay":"4s","report":{"status":"done","summary":"Requirements written."}},
  {"op":"wait"},
  {"op":"create","label":"code","kind":"CODE","title":"Implement it"},
  {"op":"assign","role":"dev","items":["code"],"text":"Implement it.","report":{"status":"done","summary":"Implemented."}},
  {"op":"wait"},
  {"op":"create","label":"rev","kind":"REV","title":"Review","parent":"code"},
  {"op":"assign","role":"qa","items":["rev"],"text":"Review it.","report":{"status":"done","summary":"Looks good.","verdict":"approved"}},
  {"op":"wait"},
  {"op":"deliver","text":"done"}
]`)

// requestRestart asks run.sh's watcher to kill the daemon with kill -9 and
// restart it in mode, and waits until it is back.
func (h *harness) requestRestart(mode string, timeout time.Duration) error {
	dir := os.Getenv("ASTONISH_CC_RESTART_DIR")
	if dir == "" {
		return fmt.Errorf("ASTONISH_CC_RESTART_DIR not set (run through run.sh)")
	}
	done := filepath.Join(dir, "restart.done")
	_ = os.Remove(done)
	if err := os.WriteFile(filepath.Join(dir, "restart.req"), []byte(mode), 0o600); err != nil {
		return err
	}
	var result string
	err := waitFor(timeout, func() (bool, error) {
		data, err := os.ReadFile(done) // #nosec G304 -- harness-owned dir
		if err != nil {
			return false, fmt.Errorf("daemon not restarted yet")
		}
		result = strings.TrimSpace(string(data))
		return true, nil
	})
	if err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("restart %s: %s", mode, result)
	}
	return nil
}

// restartStage proves that a Factory run survives its daemon being killed
// with kill -9: the recovery sweep continues it with no user request, a
// turn cut off mid-way re-runs once with an "interrupted" note, and a
// report saved just before the crash is applied instead of re-run.
func restartStage(h *harness) error {
	if os.Getenv("ASTONISH_CC_RESTART_DIR") == "" {
		h.skip("all", "ASTONISH_CC_RESTART_DIR not set")
		return nil
	}
	s, err := h.createSession("process restart")
	if err != nil {
		return h.fail("restart-mid-turn-recovers", err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("restart-mid-turn-recovers", err)
	}

	// 1. kill -9 while the first handoff's role turn is running.
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add a settings page", "scripted": true, "gates": "off", "script": restartScript}); code != http.StatusAccepted {
		return h.fail("restart-mid-turn-recovers", fmt.Errorf("start: HTTP %d %s", code, data))
	}
	if _, err := h.waitProcess(s.ID, 120*time.Second, func(r *smokeProcessRun) bool {
		return len(r.Handoffs) > 0 && r.Handoffs[0].Status == "running"
	}); err != nil {
		return h.fail("restart-mid-turn-recovers", err)
	}
	if err := h.requestRestart("kill9", 120*time.Second); err != nil {
		return h.fail("restart-mid-turn-recovers", err)
	}
	// Only GET requests from here on: nothing but the server continues it.
	run, err := h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail("restart-mid-turn-recovers", err)
	}
	h1 := run.Handoffs[0]
	if h1.Attempt < 2 || h1.Recoveries < 1 || h1.Status != "done" || run.RecoveredAt == nil || run.Recoveries < 1 {
		return h.fail("restart-mid-turn-recovers", fmt.Errorf("H-1 %+v run recoveries %d at %v", h1, run.Recoveries, run.RecoveredAt))
	}
	h.pass("restart-mid-turn-recovers")

	role := h1.Role
	msgs, err := h.sessionMessages(run.Roles[role].SessionID)
	if err != nil || !strings.Contains(strings.Join(msgs, "\n"), "interrupted by a server restart") {
		return h.fail("restart-interrupted-note", fmt.Errorf("%s history lacks the note: %v %v", role, msgs, err))
	}
	main, _ := h.sessionMessages(s.ID)
	if !strings.Contains(strings.Join(main, "\n"), "interrupted by a server restart") {
		return h.fail("restart-interrupted-note", fmt.Errorf("the Orchestrator was not told about the restart"))
	}
	h.pass("restart-interrupted-note")

	// 2. The daemon dies right after the Developer's report is saved and
	// before it is applied: the report is applied, the Developer not re-run.
	s2, err := h.createSession("process restart saved report")
	if err != nil {
		return h.fail("restart-saved-report-applied", err)
	}
	h.created[s2.ID] = true
	defer func() { _, _ = h.deleteSession(s2.ID) }()
	if err := h.waitRunning(s2.ID, 180*time.Second); err != nil {
		return h.fail("restart-saved-report-applied", err)
	}
	if code, data := h.startProcess(s2.ID, map[string]any{"request": "Add a profile page", "scripted": true, "gates": "off", "script": restartScript}); code != http.StatusAccepted {
		return h.fail("restart-saved-report-applied", fmt.Errorf("start: HTTP %d %s", code, data))
	}
	if err := h.requestRestart("kill9-crash:dev", 300*time.Second); err != nil {
		return h.fail("restart-saved-report-applied", err)
	}
	run2, err := h.waitProcess(s2.ID, 240*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail("restart-saved-report-applied", err)
	}
	dev := run2.handoffsFor("dev")
	if len(dev) == 0 || dev[0].Attempt != 1 || dev[0].Status != "done" || dev[0].Interrupted {
		return h.fail("restart-saved-report-applied", fmt.Errorf("first Developer handoff %+v", dev))
	}
	if !strings.Contains(strings.Join(mustMessages(h, s2.ID), "\n"), "its report was applied") {
		return h.fail("restart-saved-report-applied", fmt.Errorf("the Orchestrator was not told the saved report was applied"))
	}
	h.pass("restart-saved-report-applied")

	return h.restartUserMessageWakes()
}

// restartUserMessageWakes: with the recovery sweep disabled after the
// restart, nothing but the user's message continues the run. The message
// recovers it first, so the Orchestrator reads the restart notice together
// with the message instead of a stale board.
func (h *harness) restartUserMessageWakes() error {
	const step = "restart-user-message-wakes"
	s, err := h.createSession("process restart user message")
	if err != nil {
		return h.fail(step, err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail(step, err)
	}
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add an about page", "scripted": true, "gates": "off", "script": restartScript}); code != http.StatusAccepted {
		return h.fail(step, fmt.Errorf("start: HTTP %d %s", code, data))
	}
	if _, err := h.waitProcess(s.ID, 120*time.Second, func(r *smokeProcessRun) bool {
		return len(r.Handoffs) > 0 && r.Handoffs[0].Status == "running"
	}); err != nil {
		return h.fail(step, err)
	}
	if err := h.requestRestart("kill9-nosweep", 120*time.Second); err != nil {
		return h.fail(step, err)
	}
	// The dead driver's lease expires; the run reads as interrupted and
	// stays so (no sweep).
	if _, err := h.waitProcess(s.ID, 60*time.Second, func(r *smokeProcessRun) bool { return r.Status == "interrupted" }); err != nil {
		return h.fail(step, err)
	}
	// A negative check: for a few sweep intervals (2 s each) nothing may
	// move the run on its own.
	time.Sleep(5 * time.Second)
	if v, err := h.getProcess(s.ID); err != nil || v.Run == nil || v.Run.Status != "interrupted" || v.Run.Handoffs[0].Attempt != 1 {
		return h.fail(step, fmt.Errorf("the run moved without the sweep or a message: %+v %v", v, err))
	}
	const text = "Please carry on with the about page"
	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s.ID+"/process/input", map[string]string{"text": text}); code != http.StatusOK {
		return h.fail(step, fmt.Errorf("input: HTTP %d %s", code, data))
	}
	if _, err := h.waitProcess(s.ID, 240*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" }); err != nil {
		return h.fail(step, err)
	}
	var seen bool
	for _, m := range mustMessages(h, s.ID) {
		if strings.Contains(m, text) && strings.Contains(m, "interrupted by a server restart") {
			seen = true
		}
	}
	if !seen {
		return h.fail(step, fmt.Errorf("the Orchestrator turn after the message lacks the restart notice"))
	}
	h.pass(step)
	return nil
}

func mustMessages(h *harness, sid string) []string {
	msgs, _ := h.sessionMessages(sid)
	return msgs
}

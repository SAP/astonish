package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func init() { register("interrupt", interruptStage) }

// interruptScript is a short software-dev run whose Developer turn is long
// enough (60 s) to be interrupted while it works.
var interruptScript = json.RawMessage(`[
  {"op":"create","label":"req","kind":"REQ","title":"Requirements"},
  {"op":"assign","role":"po","items":["req"],"text":"Write the requirements.","report":{"status":"done","summary":"Requirements written."}},
  {"op":"wait"},
  {"op":"create","label":"code","kind":"CODE","title":"Implement authentication"},
  {"op":"assign","role":"dev","items":["code"],"text":"Implement it.","delay":"60s","report":{"status":"done","summary":"Implemented."}},
  {"op":"wait"},
  {"op":"create","label":"rev","kind":"REV","title":"Review","parent":"code"},
  {"op":"assign","role":"qa","items":["rev"],"text":"Review it.","report":{"status":"done","summary":"Looks good.","verdict":"approved"}},
  {"op":"wait"},
  {"op":"deliver","text":"done"}
]`)

// devHandoff returns the latest Developer handoff of a run.
func devHandoff(r *smokeProcessRun) *smokeProcessHandoff {
	dev := r.handoffsFor("dev")
	if len(dev) == 0 {
		return nil
	}
	return &dev[len(dev)-1]
}

// interruptStage proves the Orchestrator can redirect or stop a working
// agent: while the Developer works, the run shows its elapsed time and
// progress; a redirect stops it within seconds and re-runs the handoff with
// the correction; a stop fails the handoff.
func interruptStage(h *harness) error {
	s, err := h.createSession("process interrupt")
	if err != nil {
		return h.fail("interrupt-progress-visible", err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("interrupt-progress-visible", err)
	}
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add login", "scripted": true, "gates": "off", "script": interruptScript}); code != http.StatusAccepted {
		return h.fail("interrupt-progress-visible", fmt.Errorf("start: HTTP %d %s", code, data))
	}
	run, err := h.waitProcess(s.ID, 120*time.Second, func(r *smokeProcessRun) bool {
		d := devHandoff(r)
		return d != nil && d.Status == "running" && d.ElapsedSeconds > 0 && d.Progress != nil && len(d.Progress.Actions) > 0
	})
	if err != nil {
		return h.fail("interrupt-progress-visible", fmt.Errorf("%w; run %+v", err, run))
	}
	h.pass("interrupt-progress-visible")

	dev := devHandoff(run)
	const reason = "Use API keys, not OAuth"
	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s.ID+"/process/_interrupt", map[string]string{"handoff": dev.ID, "mode": "redirect", "reason": reason}); code != http.StatusOK {
		return h.fail("interrupt-redirect-reruns", fmt.Errorf("interrupt: HTTP %d %s", code, data))
	}
	start := time.Now()
	if _, err := h.waitProcess(s.ID, 15*time.Second, func(r *smokeProcessRun) bool {
		d := devHandoff(r)
		return d != nil && d.ID == dev.ID && d.Attempt >= 2 && d.Redirects == 1
	}); err != nil {
		return h.fail("interrupt-redirect-reruns", fmt.Errorf("not redirected within 15 s: %w", err))
	}
	stopTook := time.Since(start)
	run, err = h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail("interrupt-redirect-reruns", err)
	}
	fmt.Printf("  redirect took effect after %s\n", stopTook.Round(time.Second))
	h.pass("interrupt-redirect-reruns")

	msgs, err := h.sessionMessages(run.Roles["dev"].SessionID)
	all := strings.Join(msgs, "\n")
	if err != nil || !strings.Contains(all, "Orchestrator correction") || !strings.Contains(all, reason) {
		return h.fail("interrupt-redirect-note", fmt.Errorf("dev history lacks the correction: %v", err))
	}
	h.pass("interrupt-redirect-note")

	// A second run: stop the Developer outright.
	s2, err := h.createSession("process interrupt stop")
	if err != nil {
		return h.fail("interrupt-stop-fails", err)
	}
	h.created[s2.ID] = true
	defer func() { _, _ = h.deleteSession(s2.ID) }()
	if err := h.waitRunning(s2.ID, 180*time.Second); err != nil {
		return h.fail("interrupt-stop-fails", err)
	}
	if code, data := h.startProcess(s2.ID, map[string]any{"request": "Add logout", "scripted": true, "gates": "off", "script": interruptScript}); code != http.StatusAccepted {
		return h.fail("interrupt-stop-fails", fmt.Errorf("start: HTTP %d %s", code, data))
	}
	run2, err := h.waitProcess(s2.ID, 120*time.Second, func(r *smokeProcessRun) bool {
		d := devHandoff(r)
		return d != nil && d.Status == "running"
	})
	if err != nil {
		return h.fail("interrupt-stop-fails", err)
	}
	dev2 := devHandoff(run2)
	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s2.ID+"/process/_interrupt", map[string]string{"handoff": dev2.ID, "mode": "stop", "reason": "no longer needed"}); code != http.StatusOK {
		return h.fail("interrupt-stop-fails", fmt.Errorf("interrupt: HTTP %d %s", code, data))
	}
	if _, err := h.waitProcess(s2.ID, 30*time.Second, func(r *smokeProcessRun) bool {
		d := devHandoff(r)
		return d != nil && d.Status == "failed" && strings.Contains(d.Error, "stopped by the Orchestrator") && r.Status != "running"
	}); err != nil {
		return h.fail("interrupt-stop-fails", err)
	}
	h.pass("interrupt-stop-fails")
	return nil
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func init() { register("gates", gatesStage) }

// gatesScript plays the approval-gate flow on the default pack: the
// requirements raise G-1; the user's request changes re-runs the Product
// Owner (on_changes writes v2) and raises G-2; after approval, an answer
// that leaves requirements.md unchanged raises nothing and one that changes
// it (v3) raises G-3; after its approval the run delivers.
var gatesScript = json.RawMessage(`[
 {"op":"create","label":"req","kind":"REQ","title":"Requirements"},
 {"op":"assign","role":"po","items":["req"],"text":"Write the requirements.","report":{"status":"done","summary":"Requirements v1."}},
 {"op":"wait"},
 {"op":"create","label":"code","kind":"CODE","title":"Implement the coupon field"},
 {"op":"expect_refusal","role":"dev","items":["code"],"expect":"approved by the user before"},
 {"op":"wait_gates"},
 {"op":"on_changes","items":["req"],"report":{"status":"done","summary":"Requirements v2."},"writes":{"requirements.md":"# Requirements v2\n\nCoupons, including guest checkout.\n"}},
 {"op":"assign","role":"dev","items":["code"],"text":"Implement it.","report":{"status":"blocked","summary":"Question.","questions":[{"topic":"po","text":"Guest checkout?"}]}},
 {"op":"wait"},
 {"op":"assign","role":"po","items":["CLAR-1"],"text":"Answer it.","report":{"status":"done","summary":"Yes."}},
 {"op":"wait"},
 {"op":"assign","role":"dev","items":["code"],"text":"Continue.","report":{"status":"blocked","summary":"Question.","questions":[{"topic":"po","text":"Max coupon value?"}]}},
 {"op":"wait"},
 {"op":"assign","role":"po","items":["CLAR-2"],"text":"Answer it.","report":{"status":"done","summary":"50 EUR."},"writes":{"requirements.md":"# Requirements v3\n\nCoupons, including guest checkout.\nAt most 50 EUR per coupon.\n"}},
 {"op":"wait"},
 {"op":"wait_gates"},
 {"op":"assign","role":"dev","items":["code"],"text":"Continue.","report":{"status":"done","summary":"Implemented."}},
 {"op":"wait"},
 {"op":"create","label":"rev","kind":"REV","title":"Review","parent":"code"},
 {"op":"assign","role":"qa","items":["rev"],"text":"Review it.","report":{"status":"done","summary":"Looks good.","verdict":"approved"}},
 {"op":"wait"},
 {"op":"deliver","text":"Coupon field."}
]`)

// gatesStage proves approval gates end to end on a standalone session.
func gatesStage(h *harness) error {
	step := "gates-raised"
	s, err := h.createSession("process gates")
	if err != nil {
		return h.fail(step, err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail(step, err)
	}
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add a coupon field", "scripted": true, "script": gatesScript}); code != http.StatusAccepted {
		return h.fail(step, fmt.Errorf("start: HTTP %d %s", code, data))
	}
	run, err := h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool {
		g := r.gate("G-1")
		return g != nil && g.Status == "pending" && r.Status == "waiting_user"
	})
	if err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	refused := false
	for _, rf := range run.Refusals {
		refused = refused || rf.Rule == "gates[0].requirements"
	}
	if !refused || run.PendingGates != 1 {
		return h.fail(step, fmt.Errorf("refusals %+v pending %d", run.Refusals, run.PendingGates))
	}
	if code, d := h.getGate(s.ID, "G-1"); code != http.StatusOK || len(d.Documents) != 1 || !strings.Contains(d.Documents[0].Text, "Add a coupon field") {
		return h.fail(step, fmt.Errorf("G-1 detail HTTP %d %+v", code, d))
	}
	h.pass(step)

	step = "gates-request-changes"
	if code, body := h.decideGate(s.ID, "G-1", "request_changes", ""); code != http.StatusBadRequest {
		return h.fail(step, fmt.Errorf("empty feedback: HTTP %d %s", code, body))
	}
	if code, body := h.decideGate(s.ID, "G-1", "request_changes", "Add guest checkout"); code != http.StatusOK {
		return h.fail(step, fmt.Errorf("request changes: HTTP %d %s", code, body))
	}
	run, err = h.waitProcess(s.ID, 120*time.Second, func(r *smokeProcessRun) bool {
		g := r.gate("G-2")
		return g != nil && g.Status == "pending"
	})
	if err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	po := run.Roles["po"].SessionID
	msgs, err := h.sessionMessages(po)
	if err != nil {
		return h.fail(step, err)
	}
	joined := strings.Join(msgs, "\n")
	if !strings.Contains(joined, "Changes requested by the user (gate G-1)") || !strings.Contains(joined, "Add guest checkout") {
		return h.fail(step, fmt.Errorf("PO history lacks the feedback: %s", joined))
	}
	h.pass(step)

	step = "gates-approve"
	if code, body := h.decideGate(s.ID, "G-2", "approve", ""); code != http.StatusOK {
		return h.fail(step, fmt.Errorf("approve: HTTP %d %s", code, body))
	}
	if code, body := h.decideGate(s.ID, "G-2", "approve", ""); code != http.StatusConflict {
		return h.fail(step, fmt.Errorf("second decision: HTTP %d %s", code, body))
	}
	run, err = h.waitProcess(s.ID, 120*time.Second, func(r *smokeProcessRun) bool { return len(r.handoffsFor("dev")) > 0 })
	if err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	h.pass(step)

	step = "gates-unchanged-no-gate"
	run, err = h.waitProcess(s.ID, 120*time.Second, func(r *smokeProcessRun) bool {
		c := r.item("CLAR-1")
		return c != nil && c.Status == "done"
	})
	if err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	if len(run.Gates) != 2 {
		return h.fail(step, fmt.Errorf("an unchanged answer raised a gate: %+v", run.Gates))
	}
	h.pass(step)

	step = "gates-changed-raises"
	run, err = h.waitProcess(s.ID, 120*time.Second, func(r *smokeProcessRun) bool {
		g := r.gate("G-3")
		return g != nil && g.Status == "pending"
	})
	if err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	if g := run.gate("G-3"); len(g.Documents) != 1 || !g.Documents[0].Changed {
		return h.fail(step, fmt.Errorf("G-3 %+v", g))
	}
	code, d := h.getGate(s.ID, "G-3")
	if code != http.StatusOK || len(d.Documents) != 1 || !strings.Contains(d.Documents[0].ApprovedText, "v2") || !strings.Contains(d.Documents[0].Text, "v3") {
		return h.fail(step, fmt.Errorf("G-3 detail HTTP %d %+v", code, d))
	}
	h.pass(step)

	step = "gates-delivered"
	if code, body := h.decideGate(s.ID, "G-3", "approve", ""); code != http.StatusOK {
		return h.fail(step, fmt.Errorf("approve G-3: HTTP %d %s", code, body))
	}
	run, err = h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	h.pass(step)
	return nil
}

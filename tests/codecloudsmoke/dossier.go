package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func init() { register("dossier", dossierStage) }

// dossierScript: requirements (gate G-1), code, a QA finding fixed by the
// Developer, an approved review, delivery.
var dossierScript = json.RawMessage(`[
 {"op":"create","label":"req","kind":"REQ","title":"Requirements"},
 {"op":"assign","role":"po","items":["req"],"text":"Write the requirements.","report":{"status":"done","summary":"Requirements written."}},
 {"op":"wait"},
 {"op":"wait_gates"},
 {"op":"create","label":"code","kind":"CODE","title":"Implement the coupon field"},
 {"op":"assign","role":"dev","items":["code"],"text":"Implement it.","report":{"status":"done","summary":"Coupon field implemented."}},
 {"op":"wait"},
 {"op":"create","label":"rev1","kind":"REV","title":"Review","parent":"code"},
 {"op":"assign","role":"qa","items":["rev1"],"text":"Review it.","report":{"status":"findings","summary":"One problem.","verdict":"changes_requested","findings":[{"title":"Empty codes are accepted"}]}},
 {"op":"wait"},
 {"op":"assign","role":"dev","items":["BUG-1"],"text":"Fix the finding.","report":{"status":"done","summary":"Empty codes are rejected."}},
 {"op":"wait"},
 {"op":"create","label":"rev2","kind":"REV","title":"Review the fix","parent":"BUG-1"},
 {"op":"assign","role":"qa","items":["rev2"],"text":"Review the fix.","report":{"status":"done","summary":"Fixed.","verdict":"approved"}},
 {"op":"wait"},
 {"op":"deliver","text":"Coupon field."}
]`)

// dossierStage proves the Delivery Dossier on a delivered standalone run
// and that an earlier run keeps it in history.
func dossierStage(h *harness) error {
	step := "dossier-delivered"
	s, err := h.createSession("process dossier")
	if err != nil {
		return h.fail(step, err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail(step, err)
	}
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add a coupon field", "scripted": true, "script": dossierScript}); code != http.StatusAccepted {
		return h.fail(step, fmt.Errorf("start: HTTP %d %s", code, data))
	}
	if _, err := h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { g := r.gate("G-1"); return g != nil && g.Status == "pending" }); err != nil {
		return h.fail(step, err)
	}
	if code, body := h.decideGate(s.ID, "G-1", "approve", ""); code != http.StatusOK {
		return h.fail(step, fmt.Errorf("approve: HTTP %d %s", code, body))
	}
	run, err := h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	d := run.Dossier
	if d == nil || d.Outcome != "in_place" || d.Delivery != 1 || d.Request != "Add a coupon field" || d.LeadSeconds < 0 {
		return h.fail(step, fmt.Errorf("dossier %+v", d))
	}
	h.pass(step)

	step = "dossier-content"
	codeOK, revOK := false, false
	for _, it := range d.Items {
		codeOK = codeOK || (it.Kind == "CODE" && it.OwnerName == "Developer" && it.Loops == 1)
		revOK = revOK || (it.Kind == "REV" && it.Verdict == "approved")
	}
	turns := map[string]int{}
	for _, r := range d.Roles {
		turns[r.Role] = r.Turns
	}
	docOK := false
	for _, p := range d.Documents {
		docOK = docOK || strings.HasSuffix(p, "/requirements.md")
	}
	gateOK := len(d.Gates) == 1 && d.Gates[0].ID == "G-1" && d.Gates[0].Status == "approved"
	if !codeOK || !revOK || turns["po"] == 0 || turns["dev"] < 2 || turns["qa"] < 2 || !docOK || !gateOK {
		return h.fail(step, fmt.Errorf("code %v review %v turns %v docs %v gates %+v items %+v", codeOK, revOK, turns, d.Documents, d.Gates, d.Items))
	}
	h.pass(step)

	step = "dossier-history"
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add a second coupon field", "scripted": true, "gates": "off", "script": escalateScript}); code != http.StatusAccepted {
		return h.fail(step, fmt.Errorf("second start: HTTP %d %s", code, data))
	}
	v, err := h.getProcess(s.ID)
	if err != nil || len(v.History) == 0 || v.History[0].Dossier == nil || v.History[0].Dossier.Delivery != 1 || v.History[0].ID != run.ID {
		return h.fail(step, fmt.Errorf("history %+v %v", v, err))
	}
	if v.Run == nil || v.Run.Dossier != nil {
		return h.fail(step, fmt.Errorf("the new run already has a dossier: %+v", v.Run))
	}
	if _, err := h.waitProcess(s.ID, 240*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" }); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)
	return nil
}

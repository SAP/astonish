package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

func init() { register("ui-gates", uiGatesStage) }

// uiGatesScript stops at the requirements gate until the user approves.
var uiGatesScript = json.RawMessage(`[
 {"op":"create","label":"req","kind":"REQ","title":"Requirements"},
 {"op":"assign","role":"po","items":["req"],"text":"Write the requirements.","report":{"status":"done","summary":"Requirements written."}},
 {"op":"wait"},
 {"op":"wait_gates"},
 {"op":"create","label":"code","kind":"CODE","title":"Implement it"},
 {"op":"assign","role":"dev","items":["code"],"text":"Implement it.","report":{"status":"done","summary":"Implemented."}},
 {"op":"wait"},
 {"op":"create","label":"rev","kind":"REV","title":"Review","parent":"code"},
 {"op":"assign","role":"qa","items":["rev"],"text":"Review it.","report":{"status":"done","summary":"Looks good.","verdict":"approved"}},
 {"op":"wait"},
 {"op":"deliver","text":"done"}
]`)

// uiGatesStage proves the approval card in a headless browser: it shows in
// the session chat and the Process tab, the sidebar says the session needs
// approval, and Approve continues the run to delivery.
func uiGatesStage(h *harness) error {
	step := "ui-gates-chat-card"
	_, page, closeFn, err := h.uiBrowser()
	if err != nil {
		return h.fail(step, fmt.Errorf("browser stages need Chrome: %w", err))
	}
	defer closeFn()
	s, err := h.createSession("ui gates")
	if err != nil {
		return h.fail(step, err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail(step, err)
	}
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add a contact page", "scripted": true, "script": uiGatesScript}); code != http.StatusAccepted {
		return h.fail(step, fmt.Errorf("start: HTTP %d %s", code, data))
	}
	if _, err := h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { return r.PendingGates > 0 }); err != nil {
		return h.fail(step, err)
	}
	if _, err := page.Eval(`(id) => { location.hash = '#/code/s/' + encodeURIComponent(id); return 1 }`, s.ID); err != nil {
		return h.fail(step, err)
	}
	card := `(()=>{const c=document.querySelector('[data-testid="session-gates"] [data-testid="process-gate-card"]');return c&&c.innerText.includes('Approval needed')&&c.innerText.includes('Requirements')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, card); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-gates-sidebar"
	// The status is the session row's accessible name (the sidebar shows
	// it as the row's label, e.g. "session <title> Factory · …").
	side := `(()=>{return [...document.querySelectorAll('button[aria-label^="session "]')].some(b=>b.getAttribute('aria-label').includes('Factory · needs your approval'))?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, side); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-gates-doc-link-opens-file"
	// The card's document chip opens the document itself in the Files tab,
	// rendered as markdown (not the file list, not plain text): the PO's
	// requirements.md ("# Requirements" + the request).
	chip := `(()=>{const b=[...document.querySelectorAll('[data-testid="session-gates"] [data-testid="process-gate-card"] button')].find(x=>x.title&&x.title.endsWith('requirements.md'));if(!b||b.disabled)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 30*time.Second, chip); err != nil {
		return h.fail(step, err)
	}
	opened := `(()=>{const p=document.querySelector('[data-testid="files-path"]');const m=document.querySelector('[data-testid="file-markdown"]');const t=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim().startsWith('Files'));return p&&p.textContent.endsWith('requirements.md')&&m&&m.querySelector('h1')&&m.querySelector('h1').textContent.includes('Requirements')&&m.innerText.includes('Add a contact page')&&t&&t.getAttribute('aria-selected')==='true'?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, opened); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-gates-process-tab"
	tab := `(()=>{const t=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim().startsWith('Process'));if(t)t.click();const g=document.querySelector('[data-testid="process-gates"]');return g&&g.innerText.includes('G-1')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, tab); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-gates-approve-delivers"
	approve := `(()=>{const b=document.querySelector('[data-testid="session-gates"] [data-testid="process-gate-approve"]');if(!b||b.disabled)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 30*time.Second, approve); err != nil {
		return h.fail(step, err)
	}
	delivered := `(()=>{const t=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim().startsWith('Process'));if(t&&t.getAttribute('aria-selected')!=='true')t.click();const d=document.querySelector('[data-testid="process-delivered"]');return d&&d.innerText.includes('Delivered')&&d.innerText.includes('sandbox')?'ok':''})()`
	if _, err := waitJS(page, 180*time.Second, delivered); err != nil {
		v, _ := h.getProcess(s.ID)
		return h.fail(step, fmt.Errorf("%w; run %+v", err, v))
	}
	h.pass(step)
	return nil
}

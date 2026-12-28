package main

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

func init() { register("ui-dossier", uiDossierStage) }

// uiDossierStage proves "Take it from here (Factory)" and the Delivery
// Dossier in a headless browser: a seeded conversation offers the escalate
// bar, the run starts from it (scripted: run.sh sets
// ASTONISH_CODE_PROCESS_SCRIPTED for this stage), the first gate is approved
// on the card, and the delivered run posts a summary message whose link opens
// the full Dossier in the Process tab; Publish opens the publish dialog.
func uiDossierStage(h *harness) error {
	step := "ui-dossier-escalate-visible"
	_, page, closeFn, err := h.uiBrowser()
	if err != nil {
		return h.fail(step, fmt.Errorf("browser stages need Chrome: %w", err))
	}
	defer closeFn()
	s, err := h.createSession("ui dossier")
	if err != nil {
		return h.fail(step, err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail(step, err)
	}
	for _, m := range [][2]string{{"user", "Please add a contact page"}, {"model", "Sure, I drafted ContactPage.tsx."}} {
		if code, err := h.seedMessage(s.ID, m[0], m[1]); err != nil || code != http.StatusNoContent {
			return h.fail(step, fmt.Errorf("seed %s: HTTP %d %v", m[0], code, err))
		}
	}
	if _, err := page.Eval(`(id) => { location.hash = '#/code/s/' + encodeURIComponent(id); return 1 }`, s.ID); err != nil {
		return h.fail(step, err)
	}
	open := `(()=>{const b=document.querySelector('[data-testid="escalate-open"]');if(!b)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 60*time.Second, open); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-dossier-escalate-start"
	start := `(()=>{const b=document.querySelector('[data-testid="escalate-start"]');if(!b||b.disabled)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 30*time.Second, start); err != nil {
		return h.fail(step, err)
	}
	if run, err := h.waitProcess(s.ID, 60*time.Second, func(r *smokeProcessRun) bool { return r.FromConversation }); err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	h.pass(step)

	step = "ui-dossier-approve"
	approve := `(()=>{const b=document.querySelector('[data-testid="session-gates"] [data-testid="process-gate-approve"]');if(!b||b.disabled)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 180*time.Second, approve); err != nil {
		return h.fail(step, err)
	}
	// Later gates (the built-in script raises more) are approved over HTTP.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.autoApprove(ctx, s.ID)
	if run, err := h.waitProcess(s.ID, 300*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" }); err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	cancel()
	h.pass(step)

	step = "ui-dossier-chat-summary"
	// The chat gets a summary message (tables) linking to the full Dossier;
	// no Dossier card takes chat space.
	summary := `(()=>{const l=[...document.querySelectorAll('a[data-dossier-link]')].find(a=>a.textContent.includes('full Delivery Dossier'));if(!l)return '';const m=l.closest('[data-testid="code-agent-bubble"]');if(!m||!m.querySelector('table')||!m.innerText.includes('Delivered in the sandbox'))return '';if(document.querySelector('[data-testid="session-dossier"]'))return '';return 'ok'})()`
	if _, err := waitJS(page, 60*time.Second, summary); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-dossier-link-opens-process"
	click := `(()=>{const l=document.querySelector('a[data-dossier-link]');if(!l)return '';l.click();return 'ok'})()`
	if _, err := waitJS(page, 10*time.Second, click); err != nil {
		return h.fail(step, err)
	}
	opened := `(()=>{const t=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim().startsWith('Process'));const c=document.querySelector('[data-testid="process-pane"] [data-testid="process-dossier"] [data-testid="dossier-card"]');return t&&t.getAttribute('aria-selected')==='true'&&c&&c.innerText.includes('Delivery Dossier')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, opened); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-dossier-publish"
	publish := `(()=>{const b=document.querySelector('[data-testid="process-dossier"] [data-testid="dossier-publish"]')||[...document.querySelectorAll('button')].find(x=>x.textContent.trim()==='Publish to GitHub');if(!b||b.disabled)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 30*time.Second, publish); err != nil {
		return h.fail(step, err)
	}
	dialog := `(()=>{const d=document.querySelector('[role="dialog"]');return d&&d.innerText.includes('Publish to GitHub')?'ok':''})()`
	if _, err := waitJS(page, 30*time.Second, dialog); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)
	return nil
}

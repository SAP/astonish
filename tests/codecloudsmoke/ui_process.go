package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-rod/rod"
)

func init() { register("ui-process", uiProcessStage) }

const uiProcessRequest = "Add a coupon field to the checkout page"

// uiProcessStage starts a Factory run from the Code home in a headless
// browser: the role selector, read-only role views, live attach to a
// server-started role turn, the item board and delivery.
func uiProcessStage(h *harness) error {
	_, page, closeFn, err := h.uiBrowser()
	if err != nil {
		return h.fail("browser", fmt.Errorf("browser stages need Chrome: %w", err))
	}
	defer closeFn()
	sid, err := uiStartFactory(page)
	if sid != "" {
		h.created[sid] = true
		defer func() { _, _ = h.deleteSession(sid) }()
	}
	if err != nil {
		return h.fail("ui-factory-start", err)
	}
	// The composer starts the built-in script with the pack's gates on:
	// approve them over HTTP like a user on the approval card.
	approveCtx, stopApprove := context.WithCancel(context.Background())
	defer stopApprove()
	go h.autoApprove(approveCtx, sid)
	if _, err := h.waitProcess(sid, 240*time.Second, func(r *smokeProcessRun) bool { return r.ID != "" }); err != nil {
		return h.fail("ui-factory-start-runs", err)
	}
	h.pass("ui-factory-start-runs")

	// The role selector lists the Orchestrator and the pack's roles.
	tabs := `(()=>{const l=document.querySelector('[role="tablist"][aria-label="Agents"]');if(!l)return '';return [...l.querySelectorAll('[role="tab"]')].map(t=>t.textContent.trim()).join('|')})()`
	got, err := waitJS(page, 60*time.Second, tabs)
	if err != nil || !strings.HasPrefix(got, "Orchestrator|Product Owner|Architect|UX Designer|Developer|QA Engineer") {
		return h.fail("ui-role-view-shows-dev-session", fmt.Errorf("tabs %q %v", got, err))
	}

	// Live attach: while the Developer works (scripted turns stream when
	// ASTONISH_CODE_PROCESS_SCRIPTED_STREAM=1), its tab shows text arriving
	// without a reload.
	if _, err := h.waitProcess(sid, 240*time.Second, func(r *smokeProcessRun) bool { return r.Roles["dev"].SessionID != "" }); err != nil {
		return h.fail("ui-role-view-shows-dev-session", err)
	}
	selectDev := `(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Agents"] [role="tab"]')].find(x=>x.textContent.trim().startsWith('Developer'));if(!t||t.disabled)return '';t.click();return t.getAttribute('aria-selected')==='true'?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, selectDev); err != nil {
		return h.fail("ui-role-view-shows-dev-session", fmt.Errorf("select Developer: %w", err))
	}
	handoff := `(()=>{const t=document.body.innerText;return t.includes('Orchestrator → Developer')&&!t.includes('**New request**')?'ok':''})()`
	if _, err := waitJS(page, 90*time.Second, handoff); err != nil {
		return h.fail("ui-role-view-shows-dev-session", err)
	}
	h.pass("ui-role-view-shows-dev-session")

	readOnly := `(()=>{const t=document.querySelector('textarea[aria-label="Message Astonish"]');return t&&t.disabled&&(t.getAttribute('placeholder')||'').includes('Talk to the Orchestrator')?'ok':''})()`
	if _, err := waitJS(page, 10*time.Second, readOnly); err != nil {
		return h.fail("ui-role-view-read-only", err)
	}
	h.pass("ui-role-view-read-only")

	if os.Getenv("ASTONISH_CODE_PROCESS_SCRIPTED_STREAM") == "1" {
		// A role turn streams into the open view: the word count of the
		// transcript grows between two samples taken while the Developer
		// is running, and the page never reloaded.
		if _, err := page.Eval(`() => { window.__ccNoReload = 1; return 1 }`); err != nil {
			return h.fail("ui-live-attach", err)
		}
		live := `(()=>{const t=document.body.innerText;const m=t.match(/is working on [^\n]*/g);if(!m)return '';const s=m[m.length-1];if(!window.__ccLive){window.__ccLive=s;return ''}return s.length>window.__ccLive.length&&window.__ccNoReload===1?'ok':(window.__ccLive=s,'')})()`
		if _, err := waitJS(page, 180*time.Second, live); err != nil {
			return h.fail("ui-live-attach", err)
		}
		h.pass("ui-live-attach")
	} else {
		h.skip("ui-live-attach", "ASTONISH_CODE_PROCESS_SCRIPTED_STREAM not set")
	}

	// Back to the Orchestrator, then the Process tab board.
	selectOrch := `(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Agents"] [role="tab"]')].find(x=>x.textContent.trim()==='Orchestrator');if(!t)return '';t.click();return t.getAttribute('aria-selected')==='true'?'ok':''})()`
	if _, err := waitJS(page, 10*time.Second, selectOrch); err != nil {
		return h.fail("ui-process-board", err)
	}
	board := `(()=>{const tab=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim().startsWith('Process'));if(tab)tab.click();const b=document.querySelector('[data-testid="process-board"]');if(!b)return '';const t=b.innerText;return t.includes('REQ-1')&&t.includes('Requirements')&&document.querySelector('[data-testid="process-roles"]')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, board); err != nil {
		return h.fail("ui-process-board", err)
	}
	h.pass("ui-process-board")

	run, err := h.waitProcess(sid, 420*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail("ui-factory-delivered", err)
	}
	if !run.Standalone || !strings.HasPrefix(run.FeatureDir, "docs/") {
		return h.fail("ui-factory-delivered", fmt.Errorf("%+v", run))
	}
	delivered := `(()=>{const d=document.querySelector('[data-testid="process-delivered"]');return d&&d.innerText.includes('Delivered')?d.innerText:''})()`
	if txt, err := waitJS(page, 60*time.Second, delivered); err != nil {
		return h.fail("ui-process-delivered-link", err)
	} else if !strings.Contains(txt, "sandbox") {
		return h.fail("ui-process-delivered-link", fmt.Errorf("delivered text %q", txt))
	}
	h.pass("ui-process-delivered-link")
	if err := h.uiRecoveredBanner(page); err != nil {
		return err
	}
	if err := h.uiAgentProgress(page); err != nil {
		return err
	}
	if err := h.uiCustomPackSelector(page); err != nil {
		return err
	}
	return h.uiProcessProjectPR(page)
}

// uiRecoveredBanner kills the daemon with kill -9 during a run opened in
// the browser: once the server continued and delivered it, the Process tab
// says it was recovered after a server restart.
func (h *harness) uiRecoveredBanner(page *rod.Page) error {
	const step = "ui-process-recovered-banner"
	if os.Getenv("ASTONISH_CC_RESTART_DIR") == "" {
		h.skip(step, "ASTONISH_CC_RESTART_DIR not set")
		return nil
	}
	s, err := h.createSession("ui recovered banner")
	if err != nil {
		return h.fail(step, err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail(step, err)
	}
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add a contact page", "scripted": true, "gates": "off", "script": restartScript}); code != http.StatusAccepted {
		return h.fail(step, fmt.Errorf("start: HTTP %d %s", code, data))
	}
	if _, err := page.Eval(`(id) => { location.hash = '#/code/s/' + encodeURIComponent(id); return 1 }`, s.ID); err != nil {
		return h.fail(step, err)
	}
	if _, err := h.waitProcess(s.ID, 120*time.Second, func(r *smokeProcessRun) bool {
		return len(r.Handoffs) > 0 && r.Handoffs[0].Status == "running"
	}); err != nil {
		return h.fail(step, err)
	}
	if err := h.requestRestart("kill9", 120*time.Second); err != nil {
		return h.fail(step, err)
	}
	if _, err := h.waitProcess(s.ID, 240*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" }); err != nil {
		return h.fail(step, err)
	}
	banner := `(()=>{const tab=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim().startsWith('Process'));if(tab)tab.click();const b=document.querySelector('[data-testid="process-recovered"]');return b&&b.innerText.includes('Recovered after a server restart')?'ok':''})()`
	if _, err := waitJS(page, 90*time.Second, banner); err != nil {
		// The page may hold a connection to the killed daemon: reload once.
		_ = page.Reload()
		if _, err := waitJS(page, 60*time.Second, banner); err != nil {
			txt, _ := page.Eval(`() => (document.querySelector('[data-testid="process-pane"]')?.innerText || 'no pane').slice(0, 600)`)
			return h.fail(step, fmt.Errorf("%w; pane=%v", err, txt))
		}
	}
	h.pass(step)
	return nil
}

// uiAgentProgress opens a run whose Developer works for a while: the
// Process tab's roles strip shows "working · <time>", and once the
// Orchestrator's interrupt (the test route) stops it, the item shows
// "stopping…" or the run leaves running.
func (h *harness) uiAgentProgress(page *rod.Page) error {
	const step = "ui-process-agent-progress"
	s, err := h.createSession("ui agent progress")
	if err != nil {
		return h.fail(step, err)
	}
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail(step, err)
	}
	script := json.RawMessage(strings.Replace(string(interruptScript), `"delay":"60s"`, `"delay":"30s"`, 1))
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add a profile page", "scripted": true, "gates": "off", "script": script}); code != http.StatusAccepted {
		return h.fail(step, fmt.Errorf("start: HTTP %d %s", code, data))
	}
	if _, err := page.Eval(`(id) => { location.hash = '#/code/s/' + encodeURIComponent(id); return 1 }`, s.ID); err != nil {
		return h.fail(step, err)
	}
	run, err := h.waitProcess(s.ID, 120*time.Second, func(r *smokeProcessRun) bool {
		d := devHandoff(r)
		return d != nil && d.Status == "running"
	})
	if err != nil {
		return h.fail(step, err)
	}
	working := `(()=>{const tab=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim().startsWith('Process'));if(tab)tab.click();const r=document.querySelector('[data-testid="process-role-status-dev"]');return r&&/working · (<1|\d+) min/.test(r.textContent)?r.textContent:''})()`
	if _, err := waitJS(page, 60*time.Second, working); err != nil {
		txt, _ := page.Eval(`() => (document.querySelector('[data-testid="process-roles"]')?.innerText || 'no roles').slice(0, 400)`)
		return h.fail(step, fmt.Errorf("%w; roles=%v", err, txt))
	}
	dev := devHandoff(run)
	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s.ID+"/process/_interrupt", map[string]string{"handoff": dev.ID, "mode": "stop", "reason": "no longer needed"}); code != http.StatusOK {
		return h.fail(step, fmt.Errorf("interrupt: HTTP %d %s", code, data))
	}
	// The stop takes effect within one poll, so the "stopping…" badge may
	// be gone before the tab refreshes; then the item shows as blocked
	// (stopped) or the run has left running.
	stopping := `(()=>{if(document.querySelector('[data-testid="process-item-stopping"]'))return 'stopping';if(document.querySelector('[data-testid^="process-item-CODE"][data-status="blocked"]'))return 'blocked';const t=document.querySelector('[data-testid="process-pane"]')?.innerText||'';return /Waiting for your reply|Failed:/.test(t)?'ended':''})()`
	if _, err := waitJS(page, 60*time.Second, stopping); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)
	return nil
}

// uiCustomPackSelector opens a run of the test-only two-role pack: the
// selector shows exactly its roles.
func (h *harness) uiCustomPackSelector(page *rod.Page) error {
	if os.Getenv("ASTONISH_CODE_PROCESS_EXTRA_PACKS") == "" {
		h.skip("ui-custom-pack-selector", "ASTONISH_CODE_PROCESS_EXTRA_PACKS not set")
		return nil
	}
	s, err := h.createSession("ui custom pack")
	if err != nil {
		return h.fail("ui-custom-pack-selector", err)
	}
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("ui-custom-pack-selector", err)
	}
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Write a haiku", "scripted": true, "packId": "two-role", "script": twoRoleScript}); code != http.StatusAccepted {
		return h.fail("ui-custom-pack-selector", fmt.Errorf("HTTP %d %s", code, data))
	}
	if _, err := page.Eval(`(id) => { location.hash = '#/code/s/' + encodeURIComponent(id); return 1 }`, s.ID); err != nil {
		return h.fail("ui-custom-pack-selector", err)
	}
	tabs := `(()=>{const l=document.querySelector('[role="tablist"][aria-label="Agents"]');if(!l)return '';const n=[...l.querySelectorAll('[role="tab"]')].map(t=>t.textContent.trim());return n.join('|')==='Orchestrator|Writer|Reviewer'?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, tabs); err != nil {
		txt, _ := page.Eval(`() => document.querySelector('[role="tablist"][aria-label="Agents"]')?.innerText || 'no selector'`)
		return h.fail("ui-custom-pack-selector", fmt.Errorf("%w; tabs=%v", err, txt))
	}
	if _, err := h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" }); err != nil {
		return h.fail("ui-custom-pack-selector", err)
	}
	h.pass("ui-custom-pack-selector")
	return nil
}

// uiProcessProjectPR runs a Factory run on a project session opened in the
// browser and checks the Process tab shows the PR link once delivered.
func (h *harness) uiProcessProjectPR(page *rod.Page) error {
	if fakeGitHubURL() == "" {
		h.skip("ui-process-pr-link", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	p, _, err := h.importRepo(map[string]string{"index.html": "<h1>ui-process</h1>\n"}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("ui-process-pr-link", err)
	}
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail("ui-process-pr-link", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("ui-process-pr-link", err)
	}
	if _, err := page.Eval(`(id) => { location.hash = '#/code/s/' + encodeURIComponent(id); return 1 }`, s.ID); err != nil {
		return h.fail("ui-process-pr-link", err)
	}
	prApproveCtx, stopPRApprove := context.WithCancel(context.Background())
	defer stopPRApprove()
	go h.autoApprove(prApproveCtx, s.ID)
	// Start from the Process tab's form (an existing session with no run).
	openTab := `(()=>{const t=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim().startsWith('Process'));if(!t)return '';t.click();return document.querySelector('[data-testid="process-start-form"]')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, openTab); err != nil {
		return h.fail("ui-process-pr-link", fmt.Errorf("start form: %w", err))
	}
	fill := `(text) => {
		const t = document.querySelector('textarea[aria-label="Factory request"]');
		const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set;
		set.call(t, text);
		t.dispatchEvent(new Event('input', { bubbles: true }));
		return 1
	}`
	if _, err := page.Eval(fill, "Add a coupon banner to the home page"); err != nil {
		return h.fail("ui-process-pr-link", err)
	}
	start := `(()=>{const f=document.querySelector('[data-testid="process-start-form"]');const b=f&&[...f.querySelectorAll('button')].find(x=>x.textContent.trim()==='Start');if(!b||b.disabled)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 30*time.Second, start); err != nil {
		return h.fail("ui-process-pr-link", fmt.Errorf("start: %w", err))
	}
	link := `(()=>{const a=document.querySelector('[data-testid="process-pr-link"]');return a&&a.href.includes('/pull/')?'ok':''})()`
	if _, err := waitJS(page, 420*time.Second, link); err != nil {
		txt, _ := page.Eval(`() => (document.querySelector('[data-testid="process-pane"]')?.innerText || 'no pane').slice(0, 600)`)
		return h.fail("ui-process-pr-link", fmt.Errorf("%w; pane=%v", err, txt))
	}
	h.pass("ui-process-pr-link")
	return nil
}

// uiStartFactory selects Factory on the home composer, types the request
// and presses Start. It returns the new session id from the URL.
func uiStartFactory(page *rod.Page) (string, error) {
	ready := `(()=>{const r=[...document.querySelectorAll('[role="radio"]')].find(x=>x.textContent.trim()==='Factory');const t=document.querySelector('textarea[aria-label="Message Astonish"]');return r&&t&&!t.disabled?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, ready); err != nil {
		return "", fmt.Errorf("home composer: %w", err)
	}
	if _, err := page.Eval(`() => { [...document.querySelectorAll('[role="radio"]')].find(x=>x.textContent.trim()==='Factory').click(); return 1 }`); err != nil {
		return "", err
	}
	if _, err := waitJS(page, 10*time.Second, `document.querySelector('select[aria-label="Track"]')?'ok':''`); err != nil {
		return "", fmt.Errorf("track select: %w", err)
	}
	typeJS := `(text) => {
		const t = document.querySelector('textarea[aria-label="Message Astonish"]');
		const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set;
		set.call(t, text);
		t.dispatchEvent(new Event('input', { bubbles: true }));
		return 1
	}`
	if _, err := page.Eval(typeJS, uiProcessRequest); err != nil {
		return "", err
	}
	click := `(()=>{const b=document.querySelector('button[aria-label="Start"]');if(!b||b.disabled)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 10*time.Second, click); err != nil {
		return "", fmt.Errorf("start button: %w", err)
	}
	sid, err := waitJS(page, 60*time.Second, `(()=>{const m=location.hash.match(/#\/code\/s\/([^/?]+)/);return m?decodeURIComponent(m[1]):''})()`)
	if err != nil {
		return "", fmt.Errorf("navigate to session: %w", err)
	}
	return sid, nil
}

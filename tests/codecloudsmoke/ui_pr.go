package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

func init() { register("ui-pr", uiPRStage) }

// uiPRStage opens a project session on a feature branch in the browser,
// creates a pull request from the header, and checks the header then links
// the PR (also after a reload).
func uiPRStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	p, _, err := h.importRepo(map[string]string{"index.html": "ui-pr-" + randToken() + "\n"}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail("session", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("session", err)
	}
	branch := "ui-pr-" + randToken()
	if _, err := h.termExec(s.ID, "cd /root/workspace && git switch -q -c "+branch+" && echo ui > UI.md && echo BRANCH-OK", "BRANCH-OK", 30*time.Second); err != nil {
		return h.fail("branch", err)
	}

	_, page, closeFn, err := h.uiBrowser()
	if err != nil {
		return h.fail("browser", fmt.Errorf("browser stages need Chrome: %w", err))
	}
	defer closeFn()
	if _, err := page.Eval(`(id) => { location.hash = '#/code/s/' + encodeURIComponent(id); return 1 }`, s.ID); err != nil {
		return h.fail("open-session", err)
	}
	button := `(()=>{const b=[...document.querySelectorAll('header button')].find(x=>x.textContent.trim()==='Create PR');if(!b||b.disabled)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 60*time.Second, button); err != nil {
		hdr, _ := page.Eval(`() => (document.querySelector('header')?.innerText || 'no header').slice(0, 400)`)
		_, st, _ := h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/git", nil)
		return h.fail("create-pr-button", fmt.Errorf("%w; header=%v; git=%s", err, hdr, st))
	}
	dialog := fmt.Sprintf(`(()=>{const d=document.querySelector('[role="dialog"]');return d&&d.textContent.includes(%q)&&document.querySelector('#pr-base')?.value==='main'?'ok':''})()`, branch)
	if _, err := waitJS(page, 15*time.Second, dialog); err != nil {
		return h.fail("dialog", err)
	}
	h.pass("create-pr-button-opens-dialog")
	submit := `(()=>{const b=[...document.querySelectorAll('[role="dialog"] button')].find(x=>x.textContent.trim()==='Create pull request');if(!b||b.disabled)return '';b.click();return 'ok'})()`
	if _, err := waitJS(page, 10*time.Second, submit); err != nil {
		return h.fail("submit", err)
	}
	link := `(()=>{const a=document.querySelector('[data-testid="session-pr-link"]');return a&&a.textContent.includes('#1')&&a.href.includes('/pull/1')?'ok':''})()`
	if _, err := waitJS(page, 90*time.Second, link); err != nil {
		dlg, _ := page.Eval(`() => (document.querySelector('[role="dialog"]')?.innerText || 'no dialog') + ' | ' + (document.querySelector('header')?.innerText || '')`)
		return h.fail("pr-link", fmt.Errorf("%w; page=%v", err, dlg))
	}
	if n, err := fakeGitHubPulls(p.CloneURL); err != nil || n != 1 {
		return h.fail("pr-link", fmt.Errorf("pulls=%d %v", n, err))
	}
	h.pass("header-shows-pr-link")

	if _, err := page.Eval(`() => { location.reload(); return 1 }`); err != nil {
		return h.fail("reload", err)
	}
	if _, err := waitJS(page, 60*time.Second, link); err != nil {
		return h.fail("pr-link-after-reload", err)
	}
	h.pass("pr-link-after-reload")
	return nil
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-rod/rod"
)

func init() { register("ui-studio", uiStudioStage) }

const uiStudioCopy = "ui-copy"

// uiSetValue sets a React-controlled input, textarea or select by selector.
const uiSetValue = `(sel, value) => {
	const el = document.querySelector(sel);
	if (!el || el.disabled) return '';
	const proto = el instanceof HTMLSelectElement ? HTMLSelectElement.prototype : el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
	Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, value);
	el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? 'change' : 'input', { bubbles: true }));
	return 'ok'
}`

func uiSet(page *rod.Page, sel, value string) error {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		res, err := page.Eval(uiSetValue, sel, value)
		if err == nil && res.Value.Str() == "ok" {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("could not set %s", sel)
}

// uiClickText clicks the first enabled button under scope whose text is text.
func uiClickText(page *rod.Page, scope, text string) error {
	js := fmt.Sprintf(`(()=>{const s=document.querySelector(%q);const b=s&&[...s.querySelectorAll('button')].find(x=>x.textContent.trim()===%q);if(!b||b.disabled)return '';b.click();return 'ok'})()`, scope, text)
	_, err := waitJS(page, 30*time.Second, js)
	return err
}

func (h *harness) uiStudioCleanup(projectID string) {
	if projectID != "" {
		_, _, _ = h.request(http.MethodPut, "/api/code/projects/"+projectID+"/process", map[string]any{"packIds": []string{}, "packId": ""})
	}
	if code, d, _ := h.libraryDetail(http.MethodGet, "/api/code/processes/"+uiStudioCopy, nil); code == http.StatusOK {
		_, _, _ = h.request(http.MethodDelete, "/api/code/processes/"+uiStudioCopy+"?digest="+d.View.Digest, nil)
	}
}

// uiStudioStage drives Process Studio in a headless browser: open it from
// the sidebar, fork software-dev, rename a role and save (1.0.1), check the
// flow's lock on Requirements, make the copy a project's default on the
// project page, and see it preselected by the home composer's process
// picker for that project.
func uiStudioStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	h.uiStudioCleanup("")
	// The home composer offers only projects with an environment.
	var bodies []string
	proj, origin, _, err := h.publishToEnv("ui-studio-"+randToken(), &bodies)
	if origin != "" {
		h.created[origin] = true
		defer func() { _, _ = h.deleteSession(origin) }()
	}
	projectID := ""
	if proj != nil {
		projectID = proj.ID
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+proj.ID, nil) }()
	}
	defer h.uiStudioCleanup(projectID)
	if err != nil {
		return h.fail("ui-studio-project", err)
	}

	step := "ui-studio-open"
	_, page, closeFn, err := h.uiBrowser()
	if err != nil {
		return h.fail(step, fmt.Errorf("browser stages need Chrome: %w", err))
	}
	defer closeFn()
	if _, err := waitJS(page, 60*time.Second, `(()=>{const b=document.querySelector('button[aria-label="Process Studio"]');if(!b)return '';b.click();return 'ok'})()`); err != nil {
		return h.fail(step, err)
	}
	if _, err := waitJS(page, 60*time.Second, `(()=>location.hash.startsWith('#/code/processes')&&document.querySelector('[data-testid="studio-pack-software-dev"]')&&document.querySelectorAll('input[aria-label="Role name"]').length>0?'ok':'')()`); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-studio-fork"
	if err := uiClickText(page, "main", "Fork"); err != nil {
		return h.fail(step, err)
	}
	if err := uiSet(page, `[role="dialog"] input[aria-label="Process id"]`, uiStudioCopy); err != nil {
		return h.fail(step, err)
	}
	if err := uiClickText(page, `[role="dialog"]`, "Fork"); err != nil {
		return h.fail(step, err)
	}
	if _, err := waitJS(page, 60*time.Second, `(()=>location.hash==='#/code/processes/`+uiStudioCopy+`'&&document.querySelector('[data-testid="studio-pack-`+uiStudioCopy+`"]')&&document.body.innerText.includes('`+uiStudioCopy+`@1.0.0')?'ok':'')()`); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-studio-edit"
	if err := uiSet(page, `input[aria-label="Role name"]`, "Product Lead"); err != nil {
		return h.fail(step, err)
	}
	if err := uiClickText(page, "main", "Save"); err != nil {
		return h.fail(step, err)
	}
	if _, err := waitJS(page, 60*time.Second, `(()=>{const s=document.querySelector('[data-testid="studio-saved"]');return s&&s.textContent.includes('1.0.1')?'ok':''})()`); err != nil {
		return h.fail(step, err)
	}
	if code, d, raw := h.libraryDetail(http.MethodGet, "/api/code/processes/"+uiStudioCopy, nil); code != http.StatusOK || d.View.Version != "1.0.1" || !strings.Contains(raw, "Product Lead") {
		return h.fail(step, fmt.Errorf("stored: HTTP %d version %s", code, d.View.Version))
	}
	h.pass(step)

	step = "ui-studio-flow"
	if _, err := waitJS(page, 30*time.Second, `(()=>document.querySelector('[data-testid="pack-flow-REQ"][data-gated="true"]')&&document.querySelector('[data-testid="pack-flow-CODE"][data-gated="false"]')?'ok':'')()`); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-studio-conditions"
	// The UX design is shown as conditional, with the condition in words,
	// and the condition is edited on the Rules tab.
	if _, err := waitJS(page, 30*time.Second, `(()=>{const o=document.querySelector('[data-testid="pack-flow-only-UX"]');return o&&o.textContent.includes('only when:')&&!document.body.innerText.includes('Preview with:')?'ok':''})()`); err != nil {
		return h.fail(step, err)
	}
	if _, err := waitJS(page, 30*time.Second, `(()=>{const t=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim()==='Rules');if(!t)return '';t.dispatchEvent(new MouseEvent('mousedown',{bubbles:true}));t.click();return document.querySelector('input[aria-label="Condition touches_ui"]')?'ok':''})()`); err != nil {
		return h.fail(step, err)
	}
	if err := uiSet(page, `input[aria-label="Condition touches_ui"]`, "The request changes the UI"); err != nil {
		return h.fail(step, err)
	}
	if _, err := waitJS(page, 30*time.Second, `(()=>{const o=document.querySelector('[data-testid="pack-flow-only-UX"]');return o&&o.textContent.includes('The request changes the UI')&&document.querySelector('button[aria-label="Describe a change"], button')&&[...document.querySelectorAll('button')].some(b=>b.textContent.includes('Describe a change'))?'ok':''})()`); err != nil {
		return h.fail(step, err)
	}
	if err := uiClickText(page, "main", "Save"); err != nil {
		return h.fail(step, err)
	}
	if _, err := waitJS(page, 60*time.Second, `(()=>{const s=document.querySelector('[data-testid="studio-saved"]');return s&&s.textContent.includes('1.0.2')?'ok':''})()`); err != nil {
		return h.fail(step, err)
	}
	h.pass(step)

	step = "ui-studio-project-default"
	if _, err := page.Eval(`(id) => { location.hash = '#/code/p/' + encodeURIComponent(id); return 1 }`, projectID); err != nil {
		return h.fail(step, err)
	}
	all := `(()=>{const c=document.querySelector('input[aria-label="Offer all processes"]');if(!c||!c.checked)return '';c.click();return 'ok'})()`
	if _, err := waitJS(page, 60*time.Second, all); err != nil {
		return h.fail(step, err)
	}
	offer := `(()=>{const c=[...document.querySelectorAll('[data-testid="project-processes"] input[type="checkbox"]')].find(x=>(x.getAttribute('aria-label')||'').includes('(copy)'));if(!c||c.disabled)return '';if(!c.checked)c.click();return 'ok'})()`
	if _, err := waitJS(page, 30*time.Second, offer); err != nil {
		return h.fail(step, err)
	}
	if err := uiSet(page, `select[aria-label="Default process"]`, uiStudioCopy); err != nil {
		return h.fail(step, err)
	}
	if err := uiClickText(page, `[data-testid="project-process-settings"]`, "Save"); err != nil {
		return h.fail(step, err)
	}
	if _, err := waitJS(page, 30*time.Second, `(()=>{const s=document.querySelector('[data-testid="project-process-settings"] [role="status"]');return s&&s.textContent.includes('(copy) by default')?'ok':''})()`); err != nil {
		return h.fail(step, err)
	}
	code, data, _ := h.request(http.MethodGet, "/api/code/projects/"+projectID, nil)
	var got struct {
		Process struct {
			PackID  string   `json:"packId"`
			PackIDs []string `json:"packIds"`
		} `json:"process"`
	}
	_ = json.Unmarshal(data, &got)
	if code != http.StatusOK || got.Process.PackID != uiStudioCopy || len(got.Process.PackIDs) != 2 {
		return h.fail(step, fmt.Errorf("project: HTTP %d %s", code, data))
	}
	h.pass(step)

	step = "ui-studio-composer"
	if _, err := page.Eval(`() => { location.hash = '#/code'; return 1 }`); err != nil {
		return h.fail(step, err)
	}
	factory := `(()=>{const r=[...document.querySelectorAll('[role="radio"]')].find(x=>x.textContent.trim()==='Factory');if(!r)return '';if(r.getAttribute('aria-checked')!=='true')r.click();return 'ok'})()`
	if _, err := waitJS(page, 60*time.Second, factory); err != nil {
		return h.fail(step, err)
	}
	if err := uiSet(page, `select[aria-label="Project"]`, projectID); err != nil {
		return h.fail(step, err)
	}
	picked := `(()=>{const s=document.querySelector('select[aria-label="Process"]');if(!s||s.disabled)return '';const o=s.options[s.selectedIndex];return s.value===''&&o&&o.textContent.includes('(copy)')&&[...s.options].some(x=>x.value==='software-dev')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, picked); err != nil {
		txt, _ := page.Eval(`() => document.querySelector('select[aria-label="Process"]')?.outerHTML || 'no picker'`)
		return h.fail(step, fmt.Errorf("%w; picker=%v", err, txt))
	}
	h.pass(step)
	return nil
}

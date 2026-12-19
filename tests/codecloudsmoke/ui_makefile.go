package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

func init() { register("ui-makefile", uiMakefileStage) }

// uiMakefileStage opens a session's Services tab in the browser and checks
// the Makefile targets are listed with descriptions, Run on a task shows
// ✓ done, pinning a target adds a header button, and that button starts the
// serving target.
func uiMakefileStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	p, _, err := h.importRepo(map[string]string{"index.html": "ui-makefile-" + randToken() + "\n", "Makefile": makefileSeed()}, &bodies)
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
	// The sandbox @base may lack make; an environment would have it.
	if ts, err := h.makeTargets(s.ID); err != nil {
		return h.fail("list-targets", err)
	} else if !ts.MakeAvailable {
		if _, err := h.termExec(s.ID, "(command -v make || (apt-get update -qq && apt-get install -y -qq make)) >/tmp/cc-make.log 2>&1; command -v make && echo MAKE-OK", "MAKE-OK", 300*time.Second); err != nil {
			return h.fail("install-make", err)
		}
	}

	_, page, closeFn, err := h.uiBrowser()
	if err != nil {
		return h.fail("browser", fmt.Errorf("browser stages need Chrome: %w", err))
	}
	defer closeFn()
	if _, err := page.Eval(`(id) => { location.hash = '#/code/s/' + encodeURIComponent(id); return 1 }`, s.ID); err != nil {
		return h.fail("open-session", err)
	}
	tab := `(()=>{const t=[...document.querySelectorAll('[role="tab"]')].find(x=>x.textContent.trim().startsWith('Services'));if(!t)return '';t.click();return 'ok'})()`
	if _, err := waitJS(page, 60*time.Second, tab); err != nil {
		return h.fail("services-tab", err)
	}
	rows := `(()=>{const r=n=>document.querySelector('[data-testid="target-'+n+'"]');const b=r('build'),s=r('serve'),f=r('fail');return b&&s&&f&&b.textContent.includes('Build it')&&s.textContent.includes('Serve the page')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, rows); err != nil {
		return h.fail("targets-listed", err)
	}
	h.pass("targets-listed-with-descriptions")

	if _, err := page.Eval(`() => { document.querySelector('[aria-label="Run build"]').click(); return 1 }`); err != nil {
		return h.fail("run-build", err)
	}
	if _, err := waitJS(page, 60*time.Second, `(document.querySelector('[data-testid="target-build"]')?.textContent||'').includes('✓ done')?'ok':''`); err != nil {
		return h.fail("run-build-done", err)
	}
	h.pass("run-build-shows-done")

	if _, err := waitJS(page, 10*time.Second, `(()=>{const b=document.querySelector('[aria-label="Pin serve"]');if(!b)return '';b.click();return 'ok'})()`); err != nil {
		return h.fail("pin-serve", err)
	}
	header := `(()=>{const h=document.querySelector('header [data-testid="pinned-targets"] [aria-label="Run serve"]');return h&&!h.disabled?'ok':''})()`
	if _, err := waitJS(page, 15*time.Second, header); err != nil {
		return h.fail("pin-header-button", err)
	}
	h.pass("pin-adds-header-button")

	if _, err := page.Eval(`() => { document.querySelector('header [data-testid="pinned-targets"] [aria-label="Run serve"]').click(); return 1 }`); err != nil {
		return h.fail("header-run-serve", err)
	}
	serving := fmt.Sprintf(`(()=>{const t=document.querySelector('[data-testid="target-serve"]')?.textContent||'';return t.includes('running')&&t.includes(':%d')?'ok':''})()`, makefilePort)
	if _, err := waitJS(page, 90*time.Second, serving); err != nil {
		return h.fail("header-run-serve", err)
	}
	h.pass("header-button-runs-serve-on-port")
	return nil
}

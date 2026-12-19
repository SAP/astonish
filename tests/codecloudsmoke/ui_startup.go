package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// Browser-driven UI stages share one headless Chrome.

// uiBrowser opens the Studio at #/code in a headless Chrome.
func (h *harness) uiBrowser() (*rod.Browser, *rod.Page, func(), error) {
	l := launcher.New().Headless(os.Getenv("ASTONISH_CC_HEADED") != "1")
	if bin, ok := launcher.LookPath(); ok {
		l = l.Bin(bin)
	}
	u, err := l.Launch()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("launch chrome: %w", err)
	}
	b := rod.New().ControlURL(u)
	if err := b.Connect(); err != nil {
		l.Kill()
		return nil, nil, nil, err
	}
	page, err := b.Page(proto.TargetCreateTarget{URL: h.base + "/#/code"})
	if err != nil {
		_ = b.Close()
		l.Kill()
		return nil, nil, nil, err
	}
	_ = page.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 1440, Height: 900, DeviceScaleFactor: 1})
	return b, page, func() { _ = b.Close(); l.Kill() }, nil
}

// waitJS polls a JS predicate (returning a string; "" = not yet) on the page.
func waitJS(p *rod.Page, timeout time.Duration, js string) (string, error) {
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		res, err := p.Eval("() => (" + js + ")")
		if err == nil {
			if s := res.Value.Str(); s != "" {
				return s, nil
			}
		} else {
			last = err.Error()
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", fmt.Errorf("timed out after %s waiting for %s %s", timeout, strings.TrimSpace(js), last)
}

func init() { register("ui-startup", uiStartupStage) }

// uiStartupStage clicks a project's + in the sidebar and checks the new
// session shows up at once as "starting", the startup overlay ticks its
// steps, and the composer becomes enabled once the session is ready.
func uiStartupStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	p, name, err := h.importRepo(map[string]string{"index.html": "ui-startup\n", "Makefile": "build: ## Build it\n\techo built\n"}, &bodies)
	if p != nil {
		defer func() {
			code, data, _ := h.request(http.MethodGet, "/api/code/projects/"+p.ID, nil)
			if code == http.StatusOK {
				for _, id := range sessionIDs(data) {
					_, _ = h.deleteSession(id)
				}
			}
			_, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil)
		}()
	}
	if err != nil {
		return h.fail("import", err)
	}
	_, page, closeFn, err := h.uiBrowser()
	if err != nil {
		return h.fail("browser", fmt.Errorf("browser stages need Chrome: %w", err))
	}
	defer closeFn()
	plus := fmt.Sprintf(`[aria-label="New session in %s"]`, name)
	if _, err := waitJS(page, 30*time.Second, `(()=>{const b=document.querySelector('`+plus+`');return b&&!b.disabled?'ok':''})()`); err != nil {
		return h.fail("sidebar-project", err)
	}
	if _, err := page.Eval(`() => { document.querySelector('` + plus + `').click(); window.__ccClicked = Date.now(); return 1 }`); err != nil {
		return h.fail("click-plus", err)
	}
	row := fmt.Sprintf(`(()=>{const l=document.querySelector('[aria-label="%s sessions"]');if(!l)return '';const b=[...l.querySelectorAll('button')].find(x=>/starting/.test(x.getAttribute('aria-label')||''));return b?String(Date.now()-window.__ccClicked):''})()`, name)
	ms, err := waitJS(page, 5*time.Second, row)
	if err != nil {
		return h.fail("sidebar-row-at-once", err)
	}
	if n, _ := strconv.Atoi(ms); n > 1000 {
		return h.fail("sidebar-row-at-once", fmt.Errorf("row appeared after %sms", ms))
	}
	h.pass("sidebar-row-at-once (" + ms + "ms)")

	if _, err := waitJS(page, 30*time.Second, `document.body.innerText.includes('Starting your session')?'ok':''`); err != nil {
		return h.fail("startup-overlay", err)
	}
	h.pass("startup-overlay-shown")
	ready := `(()=>{const t=document.querySelector('textarea[aria-label="Message Astonish"]');return t&&!t.disabled&&!document.querySelector('[data-testid="session-startup-overlay"]')?'ok':''})()`
	if _, err := waitJS(page, 180*time.Second, ready); err != nil {
		return h.fail("ready-composer-enabled", err)
	}
	h.pass("overlay-gone-composer-enabled")
	if txt, _ := page.Eval(`() => document.body.innerText`); txt != nil && strings.Contains(txt.Value.Str(), "start-services") {
		return h.fail("no-start-script", fmt.Errorf("page mentions start-services"))
	}
	h.pass("no-start-script-text")
	return nil
}

// sessionIDs extracts a project view's session ids.
func sessionIDs(data []byte) []string {
	var v struct {
		Sessions []string `json:"sessions"`
	}
	_ = json.Unmarshal(data, &v)
	return v.Sessions
}

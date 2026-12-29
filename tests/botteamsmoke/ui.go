package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

func init() { register("ui", uiStage) }

func (h *harness) uiBrowser(hash string) (*rod.Page, func(), error) {
	l := launcher.New().Headless(os.Getenv("ASTONISH_CC_HEADED") != "1")
	if bin, ok := launcher.LookPath(); ok {
		l = l.Bin(bin)
	}
	u, err := l.Launch()
	if err != nil {
		return nil, nil, fmt.Errorf("launch chrome: %w", err)
	}
	b := rod.New().ControlURL(u)
	if err := b.Connect(); err != nil {
		l.Kill()
		return nil, nil, err
	}
	page, err := b.Page(proto.TargetCreateTarget{URL: h.base + "/" + hash})
	if err != nil {
		_ = b.Close()
		l.Kill()
		return nil, nil, err
	}
	_ = page.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 1440, Height: 900, DeviceScaleFactor: 1})
	return page, func() { _ = b.Close(); l.Kill() }, nil
}

// waitJS polls a JS expression (returning a string; "" = not yet).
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
		time.Sleep(150 * time.Millisecond)
	}
	return "", fmt.Errorf("timed out after %s waiting for %s %s", timeout, strings.TrimSpace(js), last)
}

func bodyText(p *rod.Page, n int) string {
	res, err := p.Eval(`(n) => document.body.innerText.slice(0, n)`, n)
	if err != nil {
		return err.Error()
	}
	return res.Value.Str()
}

// uiStage opens a Bot in Studio in a headless browser: the Bots area and
// New Bot form, the Lead transcript, the specialist proposal approved
// from the Team panel, the Researcher's tab and working line, the read-only
// agent tab, delivery on the board, reload restoring tabs and board, the
// Files / Routines / Identity panels, and plain Chat still sending.
func uiStage(h *harness) error {
	page, closeFn, err := h.uiBrowser("#/bots")
	if err != nil {
		return h.fail("browser", fmt.Errorf("browser stages need Chrome: %w", err))
	}
	defer closeFn()

	// The Bots area and its New Bot form.
	newForm := `(()=>{const f=document.querySelector('form[aria-label="New Bot"]');return f&&f.querySelector('textarea[aria-label="What should it do?"]')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, newForm); err != nil {
		return h.fail("bots-area", fmt.Errorf("%w; page=%q", err, bodyText(page, 400)))
	}
	h.pass("bots-area-new-bot-form")

	// A Bot with scripted turns (created through the API: the browser
	// form would start real model turns).
	b, err := h.createBot("UI Travel "+randToken(), "Find me cheap flights to Lisbon in May", teamScript)
	if err != nil {
		return h.fail("create", err)
	}
	defer h.deleteBot(b.ID)
	if _, err := page.Eval(`(id) => { location.hash = '#/bots/personal/' + encodeURIComponent(id); return 1 }`, b.ID); err != nil {
		return h.fail("open", err)
	}
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("computer-starts", err)
	}
	roster := fmt.Sprintf(`(()=>document.querySelector('[data-testid="bot-row-%s"]')?'ok':'')()`, b.ID)
	if _, err := waitJS(page, 60*time.Second, roster); err != nil {
		return h.fail("roster-row", err)
	}
	h.pass("roster-row")
	reply := `(()=>document.body.innerText.includes('I suggest adding a Researcher')?'ok':'')()`
	if _, err := waitJS(page, 90*time.Second, reply); err != nil {
		return h.fail("lead-transcript", fmt.Errorf("%w; page=%q", err, bodyText(page, 800)))
	}
	h.pass("lead-transcript")

	// Approve the proposed specialist from the Team panel.
	approve := `(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Bot panel"] [role="tab"]')].find(x=>x.textContent.trim().startsWith('Team'));if(!t)return '';t.click();const p=document.querySelector('[data-testid^="bot-proposal-"]');if(!p)return '';const btn=[...p.querySelectorAll('button')].find(x=>x.textContent.includes('Approve'));if(!btn||btn.disabled)return '';btn.click();return 'ok'})()`
	if _, err := waitJS(page, 60*time.Second, approve); err != nil {
		return h.fail("approve-card", fmt.Errorf("%w; page=%q", err, bodyText(page, 800)))
	}
	if _, err := h.waitTeam(b.ID, 60*time.Second, func(v *teamView) bool {
		return v.Run != nil && len(v.Run.Handoffs) > 0 && v.Run.Handoffs[0].Role == "researcher" && v.Run.Handoffs[0].Status == "running"
	}); err != nil {
		return h.fail("approve-card", err)
	}
	h.pass("approve-card")

	// Lead + Researcher tabs; the Activity working line.
	tabs := `(()=>{const l=document.querySelector('[role="tablist"][aria-label="Agents"]');if(!l)return '';const n=[...l.querySelectorAll('[role="tab"]')].map(t=>t.textContent.trim());return n[0]==='Lead'&&n.some(x=>x.startsWith('Researcher'))?n.join('|'):''})()`
	if _, err := waitJS(page, 30*time.Second, tabs); err != nil {
		return h.fail("agent-tabs", err)
	}
	h.pass("agent-tabs")
	working := `(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Bot panel"] [role="tab"]')].find(x=>x.textContent.trim().startsWith('Activity'));if(t)t.click();const r=document.querySelector('[data-testid="process-role-status-researcher"]');return r&&/working/.test(r.textContent)?r.textContent:''})()`
	if _, err := waitJS(page, 30*time.Second, working); err != nil {
		return h.fail("activity-working-line", fmt.Errorf("%w; page=%q", err, bodyText(page, 800)))
	}
	h.pass("activity-working-line")

	// The Researcher's tab is read-only and shows its handoff.
	selectRole := `(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Agents"] [role="tab"]')].find(x=>x.textContent.trim().startsWith('Researcher'));if(!t||t.disabled)return '';t.click();return t.getAttribute('aria-selected')==='true'?'ok':''})()`
	if _, err := waitJS(page, 30*time.Second, selectRole); err != nil {
		return h.fail("agent-tab-read-only", err)
	}
	readOnly := `(()=>{const r=document.querySelector('[data-testid="bot-agent-read-only"]');const t=[...document.querySelectorAll('[data-testid="code-transcript"]')].find(x=>x.innerText.includes('Find cheap flights to Lisbon'));return r&&r.textContent.includes('Talk to the Lead')&&t&&t.clientHeight>100?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, readOnly); err != nil {
		return h.fail("agent-tab-read-only", fmt.Errorf("%w; page=%q", err, bodyText(page, 800)))
	}
	h.pass("agent-tab-read-only")

	// Delivery: the board's task is done and the Lead posts the result.
	if _, err := h.waitTeam(b.ID, 120*time.Second, func(v *teamView) bool { return v.Run != nil && v.Run.Status == "delivered" }); err != nil {
		return h.fail("delivered", err)
	}
	selectLead := `(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Agents"] [role="tab"]')].find(x=>x.textContent.trim()==='Lead');if(!t)return '';t.click();return t.getAttribute('aria-selected')==='true'?'ok':''})()`
	if _, err := waitJS(page, 10*time.Second, selectLead); err != nil {
		return h.fail("delivered", err)
	}
	// A finished work is folded under Done on the works board: open it and
	// the work's card to see its task.
	delivered := `(()=>{const d=document.querySelector('[data-testid="bot-works-done"] button');if(d&&d.getAttribute('aria-expanded')!=='true')d.click();` +
		`for(const c of document.querySelectorAll('[data-testid="bot-works"] section[aria-label]:not([aria-label="Done works"]) > div > button[aria-expanded="false"]'))c.click();` +
		`const b=document.querySelector('[data-testid="process-board"]');return b&&b.innerText.includes('Find flights to Lisbon')&&document.body.innerText.includes('Here are three flights to Lisbon')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, delivered); err != nil {
		return h.fail("delivered", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	h.pass("delivered")

	// The delivery message links the produced file as a download card.
	// Exactly one card: the deliverable, not the working notes.
	card := `(()=>{const cs=[...document.querySelectorAll('[data-testid="workspace-file-link"]')];const c=cs.filter(x=>x.innerText.includes('Flights.md'));return c.length===1&&!cs.some(x=>x.innerText.includes('flight-notes.md'))&&c[0].querySelector('button[aria-label="Download Flights.md"]')?'ok':''})()`
	if _, err := waitJS(page, 30*time.Second, card); err != nil {
		return h.fail("delivered-file-card", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	h.pass("delivered-file-card")

	if err := uiWorksBoard(h, page); err != nil {
		return err
	}
	if err := uiCodeCard(h, page); err != nil {
		return err
	}
	if _, err := page.Eval(`(id) => { location.hash = '#/bots/personal/' + encodeURIComponent(id); return 1 }`, b.ID); err != nil {
		return h.fail("reopen", err)
	}

	// Reload restores the tabs and the board.
	if err := page.Reload(); err != nil {
		return h.fail("reload-restores", err)
	}
	if _, err := waitJS(page, 60*time.Second, tabs); err != nil {
		return h.fail("reload-restores", err)
	}
	if _, err := waitJS(page, 60*time.Second, delivered); err != nil {
		return h.fail("reload-restores", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	h.pass("reload-restores")

	// The other panel tabs render.
	for _, tc := range []struct{ tab, js string }{
		{"Files", `document.querySelector('[role="tabpanel"][aria-label="Files"]:not([hidden])')&&/IDENTITY\.md|outputs/.test(document.querySelector('[role="tabpanel"][aria-label="Files"]').innerText)`},
		{"Routines", `document.querySelector('[data-testid="bot-routines-empty"],[data-testid="bot-routines"]')`},
		{"Identity", `document.querySelector('[data-testid="bot-identity"]')&&document.querySelector('[data-testid="bot-identity"]').innerText.includes('IDENTITY.md')`},
	} {
		js := fmt.Sprintf(`(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Bot panel"] [role="tab"]')].find(x=>x.textContent.trim().startsWith('%s'));if(!t)return '';t.click();return (%s)?'ok':''})()`, tc.tab, tc.js)
		if _, err := waitJS(page, 60*time.Second, js); err != nil {
			return h.fail("panel-"+strings.ToLower(tc.tab), fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
		}
		h.pass("panel-" + strings.ToLower(tc.tab))
	}

	// Computer: Code Cloud's Computer pane on the Bot's container. Launching
	// starts the Bot computer's browser and shows the live viewer.
	computer := `(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Bot panel"] [role="tab"]')].find(x=>x.textContent.trim().startsWith('Computer'));if(!t)return '';t.click();` +
		`if(document.querySelector('iframe[title="Container browser"]'))return 'ok';const b=[...document.querySelectorAll('button')].find(x=>/Launch browser|Show browser/.test(x.textContent));if(b&&!b.disabled)b.click();return ''})()`
	if _, err := waitJS(page, 150*time.Second, computer); err != nil {
		return h.fail("panel-computer", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	h.pass("panel-computer")

	// Plain Studio Chat still sends: the user's message shows in the
	// transcript (the reply needs a model; checked with a real model only).
	if _, err := page.Eval(`() => { location.hash = '#/chat'; return 1 }`); err != nil {
		return h.fail("plain-chat-sends", err)
	}
	marker := "plain chat " + randToken()
	if _, err := waitJS(page, 60*time.Second, `(()=>document.querySelector('[data-testid="chat-input"]')?'ok':'')()`); err != nil {
		return h.fail("plain-chat-sends", err)
	}
	el, err := page.Element(`[data-testid="chat-input"]`)
	if err != nil {
		return h.fail("plain-chat-sends", err)
	}
	if err := el.Input(marker); err != nil {
		return h.fail("plain-chat-sends", err)
	}
	if err := page.Keyboard.Press(input.Enter); err != nil {
		return h.fail("plain-chat-sends", err)
	}
	sent := fmt.Sprintf(`(()=>{const i=document.querySelector('[data-testid="chat-input"]');return i&&i.value===''&&document.body.innerText.includes(%q)?'ok':''})()`, marker)
	if _, err := waitJS(page, 60*time.Second, sent); err != nil {
		return h.fail("plain-chat-sends", fmt.Errorf("%w; page=%q", err, bodyText(page, 800)))
	}
	h.pass("plain-chat-sends")
	if os.Getenv("ASTONISH_BOT_TEAM_LLM") == "1" {
		streamed := fmt.Sprintf(`(()=>{const t=document.body.innerText;const i=t.lastIndexOf(%q);return i>=0&&t.slice(i+%d).trim().length>20&&!document.querySelector('[aria-label="Stop"]')?'ok':''})()`, marker, len(marker))
		if _, err := waitJS(page, 180*time.Second, streamed); err != nil {
			return h.fail("plain-chat-streams", err)
		}
		h.pass("plain-chat-streams")
	} else {
		h.skip("plain-chat-streams", "set ASTONISH_BOT_TEAM_LLM=1")
	}
	return nil
}

// uiWorksBoard opens a second Bot that ran two works (worksScript): the
// Activity panel groups its tasks by work, folds the finished works, offers a
// confirmed Delete and opens a specialist's conversation for one work.
func uiWorksBoard(h *harness, page *rod.Page) error {
	b, err := h.createBot("UI Trips "+randToken(), "Plan a Lisbon trip and a Porto trip", worksScript)
	if err != nil {
		return h.fail("works-board", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("works-board", err)
	}
	v, err := h.waitTeam(b.ID, 60*time.Second, func(v *teamView) bool {
		for _, p := range v.Proposals {
			if p.Status == "pending" && p.Role.ID == "researcher" {
				return true
			}
		}
		return false
	})
	if err != nil {
		return h.fail("works-board", err)
	}
	if err := h.decide(b.ID, v.Proposals[len(v.Proposals)-1].ID, "approve"); err != nil {
		return h.fail("works-board", err)
	}
	if err := h.input(b.ID, "Approve"); err != nil {
		return h.fail("works-board", err)
	}
	if _, err := h.waitTeam(b.ID, 120*time.Second, func(v *teamView) bool { return v.Run.Status == "delivered" }); err != nil {
		return h.fail("works-board", err)
	}
	if _, err := page.Eval(`(id) => { location.hash = '#/bots/personal/' + encodeURIComponent(id); return 1 }`, b.ID); err != nil {
		return h.fail("works-board", err)
	}
	activity := `const t=[...document.querySelectorAll('[role="tablist"][aria-label="Bot panel"] [role="tab"]')].find(x=>x.textContent.trim().startsWith('Activity'));if(t&&t.getAttribute('aria-selected')!=='true')t.click();`
	// Both works finished: they sit folded under Done until it is opened.
	folded := `(()=>{` + activity + `const w=document.querySelector('[data-testid="bot-works"]');const d=document.querySelector('[data-testid="bot-works-done"]');return w&&d&&/Done \(2\)/i.test(d.innerText)&&!document.querySelector('[data-testid="bot-work-lisbon"]')?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, folded); err != nil {
		return h.fail("works-done-folded", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	h.pass("works-done-folded")
	open := `(()=>{const d=document.querySelector('[data-testid="bot-works-done"] button');if(d&&d.getAttribute('aria-expanded')!=='true')d.click();const l=document.querySelector('[data-testid="bot-work-lisbon"]');const p=document.querySelector('[data-testid="bot-work-porto"]');return l&&p&&l.innerText.includes('Lisbon trip')&&p.innerText.includes('Porto trip')?'ok':''})()`
	if _, err := waitJS(page, 30*time.Second, open); err != nil {
		return h.fail("works-board", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	h.pass("works-board")
	confirm := `(()=>{const c=document.querySelector('[data-testid="bot-work-confirm-porto"]');if(!c){const d=document.querySelector('[data-testid="bot-work-delete-porto"]');if(d)d.click();return ''}if(!c.innerText.includes('removed for good'))return '';const x=[...c.querySelectorAll('button')].find(b=>b.textContent.trim()==='Cancel');x.click();return 'ok'})()`
	if _, err := waitJS(page, 30*time.Second, confirm); err != nil {
		return h.fail("work-delete-confirm", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	if _, err := waitJS(page, 10*time.Second, `(()=>!document.querySelector('[data-testid="bot-work-confirm-porto"]')&&document.querySelector('[data-testid="bot-work-porto"]')?'ok':'')()`); err != nil {
		return h.fail("work-delete-confirm", err)
	}
	if v, err := h.team(b.ID); err != nil || len(v.Run.Works) != 2 {
		return h.fail("work-delete-confirm", fmt.Errorf("cancel must keep both works: %+v %v", v, err))
	}
	h.pass("work-delete-confirm")
	// Expand Lisbon and open its Researcher conversation.
	conv := `(()=>{const l=document.querySelector('[data-testid="bot-work-lisbon"]');if(!l)return '';const b=[...l.querySelectorAll('button')].find(x=>x.textContent.includes('Open Researcher conversation'));if(!b){const t=l.querySelector('button[aria-expanded]');if(t&&t.getAttribute('aria-expanded')!=='true')t.click();return ''}b.click();return 'ok'})()`
	if _, err := waitJS(page, 30*time.Second, conv); err != nil {
		return h.fail("work-open-conversation", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	shown := `(()=>{const w=document.querySelector('[data-testid="bot-role-work"]');const t=[...document.querySelectorAll('[data-testid="code-transcript"]')].find(x=>x.innerText.includes('Plan the Lisbon trip'));return w&&w.innerText.includes('Lisbon trip')&&t?'ok':''})()`
	if _, err := waitJS(page, 60*time.Second, shown); err != nil {
		return h.fail("work-open-conversation", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	h.pass("work-open-conversation")
	return nil
}

// uiCodeCard opens a Bot that sent a request to a new Code Cloud session
// (Normal mode): the Activity panel lists it on top, with its target, mode,
// done state and the Open in Code Cloud link, without expanding anything.
func uiCodeCard(h *harness, page *rod.Page) error {
	script := []byte(`[
  {"op":"reply","text":"I am asking Code Cloud to build it."},
  {"op":"code_request","target":"new","text":"Build a hello page"},
  {"op":"wait"},
  {"op":"deliver","text":"Code Cloud built the page."}
]`)
	b, err := h.createBot("UI Builder "+randToken(), "Build me a hello page.", script)
	if err != nil {
		return h.fail("ui-code-card", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("ui-code-card", err)
	}
	it, err := h.codeItem(b.ID, 300*time.Second, func(it teamItem) bool { return it.External.State == "done" })
	if err != nil {
		return h.fail("ui-code-card", err)
	}
	defer func() { _, _, _ = h.request("DELETE", "/api/code/sessions/"+it.External.SessionID, nil) }()
	if _, err := page.Eval(`(id) => { location.hash = '#/bots/personal/' + encodeURIComponent(id); return 1 }`, b.ID); err != nil {
		return h.fail("ui-code-card", err)
	}
	card := fmt.Sprintf(`(()=>{const t=[...document.querySelectorAll('[role="tablist"][aria-label="Bot panel"] [role="tab"]')].find(x=>x.textContent.trim().startsWith('Activity'));if(t&&t.getAttribute('aria-selected')!=='true')t.click();`+
		`const s=document.querySelector('[data-testid="bot-code-requests"]');if(!s)return '';`+
		`const st=s.querySelector('[data-testid^="process-item-external-state-"][data-state="done"]');`+
		`const a=[...s.querySelectorAll('a[href^="#/code/s/"]')].find(x=>x.textContent.includes('Open in Code Cloud')&&x.getAttribute('href')==='#/code/s/'+%q);`+
		`const tg=s.querySelector('[data-testid^="process-item-external-target-"]');const md=s.querySelector('[data-testid^="process-item-external-mode-"]');`+
		`return st&&a&&tg&&tg.textContent.includes('New session')&&md&&md.textContent.includes('Normal')&&a.offsetParent!==null?'ok':''})()`, it.External.SessionID)
	if _, err := waitJS(page, 60*time.Second, card); err != nil {
		return h.fail("ui-code-card", fmt.Errorf("%w; page=%q", err, bodyText(page, 1200)))
	}
	h.pass("ui-code-card")
	return nil
}

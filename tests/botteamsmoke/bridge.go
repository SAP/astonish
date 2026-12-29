package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func init() {
	register("handoff", handoffStage)
	register("code-bridge", codeBridgeStage)
	register("code-bridge-new", codeBridgeNewStage)
}

type teamItemExternal struct {
	Type      string `json:"type"`
	BotID     string `json:"botId"`
	SessionID string `json:"sessionId"`
	ProjectID string `json:"projectId"`
	URL       string `json:"url"`
	Mode      string `json:"mode"`
	Process   string `json:"process"`
	State     string `json:"state"`
	Note      string `json:"note"`
}

type teamItem struct {
	ID       string            `json:"id"`
	Status   string            `json:"status"`
	Title    string            `json:"title"`
	Answer   string            `json:"answer"`
	Work     string            `json:"work"`
	External *teamItemExternal `json:"external"`
}

// teamItems reads the board items of a Bot (the shared view decodes only
// what the stages need).
func (h *harness) teamItems(id string) ([]teamItem, string, error) {
	code, data, err := h.request(http.MethodGet, "/api/studio/bots/"+id+"/team", nil)
	if err != nil || code != http.StatusOK {
		return nil, "", fmt.Errorf("team: HTTP %d %s %v", code, data, err)
	}
	var v struct {
		Run *struct {
			Status string     `json:"status"`
			Items  []teamItem `json:"items"`
		} `json:"run"`
	}
	if err := json.Unmarshal(data, &v); err != nil || v.Run == nil {
		return nil, "", fmt.Errorf("team: %s %v", data, err)
	}
	return v.Run.Items, v.Run.Status, nil
}

// handoffScript: the primary Bot hands the request to Expenses and delivers
// once Expenses replied.
func handoffScript(target string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`[
  {"op":"reply","text":"Expenses handles receipts; I am giving this to it."},
  {"op":"bot_handoff","bot":%q,"text":"File the Lisbon hotel receipt (182 EUR)."},
  {"op":"wait"},
  {"op":"deliver","text":"Expenses filed the receipt."}
]`, target))
}

var expensesScript = json.RawMessage(`[
  {"op":"reply","text":"Ready to file receipts."},
  {"op":"wait"},
  {"op":"create","label":"t","kind":"TASK","title":"File the receipt","owner":"generalist"},
  {"op":"assign","role":"generalist","items":["t"],"text":"File the hotel receipt.","report":{"status":"done","summary":"Filed."}},
  {"op":"wait"},
  {"op":"deliver","text":"Filed: 182 EUR, Hotel Lisboa, expense EX-7."}
]`)

// handoffStage proves a primary Bot hands a request to another Bot, the
// other Bot does it with its own team, and its reply reaches the primary
// Bot, closing the tracked item.
func handoffStage(h *harness) error {
	tok := randToken()
	exp, err := h.createBot("Expenses "+tok, "You file my expense receipts.", expensesScript)
	if err != nil {
		return h.fail("create", err)
	}
	defer h.deleteBot(exp.ID)
	// Expenses answers its first message and then waits; the handoff wakes
	// it again.
	if err := h.waitBotRunning(exp.ID, 180*time.Second); err != nil {
		return h.fail("create", err)
	}
	if err := waitFor(120*time.Second, func() (bool, error) {
		msgs, err := h.messages(exp.SessionID)
		if err != nil {
			return false, err
		}
		return strings.Contains(msgs, "Ready to file receipts."), fmt.Errorf("expenses did not answer its first message")
	}); err != nil {
		return h.fail("create", err)
	}
	primary, err := h.createBot("Assistant "+tok, "Please file my hotel receipt from Lisbon.", handoffScript("Expenses "+tok))
	if err != nil {
		return h.fail("create", err)
	}
	defer h.deleteBot(primary.ID)
	if err := h.waitBotRunning(primary.ID, 180*time.Second); err != nil {
		return h.fail("create", err)
	}
	h.pass("two-bots")

	// The primary Bot tracks the handoff as an external item.
	var tracked teamItem
	if err := waitFor(90*time.Second, func() (bool, error) {
		items, _, err := h.teamItems(primary.ID)
		if err != nil {
			return false, err
		}
		for _, it := range items {
			if it.External != nil && it.External.Type == "bot" && it.External.BotID == exp.ID {
				tracked = it
				return true, nil
			}
		}
		return false, fmt.Errorf("no tracked handoff yet: %+v", items)
	}); err != nil {
		return h.fail("primary-hands-off", err)
	}
	h.pass("primary-hands-off")

	// Expenses received the request and works it with its own team.
	if err := waitFor(120*time.Second, func() (bool, error) {
		msgs, err := h.messages(exp.SessionID)
		if err != nil {
			return false, err
		}
		return strings.Contains(msgs, "**From Assistant "+tok+"** File the Lisbon hotel receipt"), fmt.Errorf("expenses did not get the request")
	}); err != nil {
		return h.fail("target-receives", err)
	}
	h.pass("target-receives")

	// Its reply closes the item and the primary Bot delivers.
	v, err := h.waitTeam(primary.ID, 180*time.Second, func(v *teamView) bool { return v.Run.Status == "delivered" })
	if err != nil {
		return h.fail("reply-closes-item", err)
	}
	_ = v
	items, _, err := h.teamItems(primary.ID)
	if err != nil {
		return h.fail("reply-closes-item", err)
	}
	for _, it := range items {
		if it.ID == tracked.ID && (it.Status != "done" || !strings.Contains(it.Answer, "EX-7")) {
			return h.fail("reply-closes-item", fmt.Errorf("item %+v", it))
		}
	}
	msgs, _ := h.messages(primary.SessionID)
	if !strings.Contains(msgs, "Expenses "+tok+" replied** Filed: 182 EUR") || !strings.Contains(msgs, "Expenses filed the receipt.") {
		return h.fail("reply-closes-item", fmt.Errorf("primary transcript: %s", msgs))
	}
	h.pass("reply-closes-item")

	// The same request again within the window is refused.
	code, data, err := h.request(http.MethodPost, "/api/studio/bots/"+primary.ID+"/team/_handoff", map[string]string{"bot": "Expenses " + tok, "request": "File the Lisbon hotel receipt (182 EUR)."})
	if err != nil || code != http.StatusConflict || !strings.Contains(string(data), "same request") {
		return h.fail("repeat-refused", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	h.pass("repeat-refused")
	return nil
}

// --- code bridge ---------------------------------------------------------

func fakeGitHubURL() string { return strings.TrimRight(os.Getenv("ASTONISH_CC_FAKE_GITHUB"), "/") }

func fakeGitHubDo(method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, fakeGitHubURL()+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, nil
}

// githubConnect signs in through the GitHub plugin's OAuth app against the
// fake GitHub: seed the plugin's sign-in client (test route), start, follow
// the consent redirect, complete with the relayed code.
func (h *harness) githubConnect() error {
	code, data, err := h.request(http.MethodGet, "/api/code/github/status", nil)
	if err == nil && code == http.StatusOK && strings.Contains(string(data), `"connected":true`) {
		return nil
	}
	if code, data, err := h.request(http.MethodPost, "/api/code/github/_test/plugin", map[string]string{"clientId": "fake-client", "clientSecret": "fake-secret"}); err != nil || code != http.StatusOK {
		return fmt.Errorf("seed plugin: HTTP %d %s %v", code, data, err)
	}
	code, data, err = h.request(http.MethodPost, "/api/code/github/oauth/start", nil)
	if err != nil || code != http.StatusOK {
		return fmt.Errorf("oauth/start: HTTP %d %s %v", code, data, err)
	}
	var start struct {
		AuthorizeURL string `json:"authorizeUrl"`
		State        string `json:"state"`
	}
	if err := json.Unmarshal(data, &start); err != nil || start.AuthorizeURL == "" {
		return fmt.Errorf("oauth/start: %s", data)
	}
	nc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := nc.Get(start.AuthorizeURL)
	if err != nil {
		return fmt.Errorf("consent: %w", err)
	}
	_ = resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || err != nil || loc.Query().Get("state") != start.State {
		return fmt.Errorf("consent: HTTP %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	code, data, err = h.request(http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": start.State, "code": loc.Query().Get("code")})
	if err != nil || code != http.StatusOK || !strings.Contains(string(data), `"connected"`) {
		return fmt.Errorf("oauth/complete: HTTP %d %s %v", code, data, err)
	}
	return nil
}

// codeBridgeStage proves a Bot's code_request opens a Code Cloud session on
// a project, the Factory run delivers a pull request, and the PR link
// reaches the Bot conversation and its board.
func codeBridgeStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	if err := h.githubConnect(); err != nil {
		return h.fail("project", err)
	}
	name := "bb-" + randToken()
	if code, data, err := fakeGitHubDo(http.MethodPost, "/__fake/seed?owner=codecloud-tester&name="+name, map[string]string{"index.html": "<h1>shop</h1>\n"}); err != nil || code != http.StatusCreated {
		return h.fail("project", fmt.Errorf("seed: HTTP %d %s %v", code, data, err))
	}
	code, data, err := h.request(http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "codecloud-tester", "name": name})
	if err != nil || code != http.StatusCreated {
		return h.fail("project", fmt.Errorf("import: HTTP %d %s %v", code, data, err))
	}
	var p struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	_ = json.Unmarshal(data, &p)
	defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	h.pass("project")

	script := json.RawMessage(fmt.Sprintf(`[
  {"op":"reply","text":"I found the bug; I am asking Code Cloud to fix it."},
  {"op":"code_request","project":%q,"mode":"factory","text":"Add a coupon field to the checkout page"},
  {"op":"wait"},
  {"op":"deliver","text":"Code Cloud opened a pull request with the fix."}
]`, p.Name))
	b, err := h.createBot("Support "+randToken(), "Customers cannot enter coupons at checkout.", script)
	if err != nil {
		return h.fail("code-request", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("code-request", err)
	}
	var tracked teamItem
	if err := waitFor(120*time.Second, func() (bool, error) {
		items, _, err := h.teamItems(b.ID)
		if err != nil {
			return false, err
		}
		for _, it := range items {
			if it.External != nil && it.External.Type == "code" && it.External.SessionID != "" {
				tracked = it
				return true, nil
			}
		}
		return false, fmt.Errorf("no Code Cloud item yet: %+v", items)
	}); err != nil {
		return h.fail("code-request", err)
	}
	sid := tracked.External.SessionID
	defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/sessions/"+sid, nil) }()
	if tracked.External.ProjectID != p.ID {
		return h.fail("code-request", fmt.Errorf("item %+v", tracked))
	}
	h.pass("code-request-opens-session")

	// The Factory run starts in the Code Cloud session and delivers a PR.
	var prURL string
	if err := waitFor(480*time.Second, func() (bool, error) {
		code, data, err := h.request(http.MethodGet, "/api/code/sessions/"+sid+"/process", nil)
		if err != nil || code != http.StatusOK {
			return false, fmt.Errorf("process: HTTP %d %s %v", code, data, err)
		}
		var v struct {
			Run *struct {
				Status string `json:"status"`
				PRURL  string `json:"prUrl"`
				Error  string `json:"error"`
				Gates  []struct {
					ID     string `json:"id"`
					Status string `json:"status"`
				} `json:"gates"`
			} `json:"run"`
		}
		_ = json.Unmarshal(data, &v)
		if v.Run == nil {
			return false, fmt.Errorf("no run yet")
		}
		// The user approves in Code Cloud, as on the approval card.
		h.approvePending(sid, v.Run.Gates)
		if v.Run.Status == "failed" || v.Run.Status == "cancelled" {
			return false, fmt.Errorf("code run %s: %s", v.Run.Status, v.Run.Error)
		}
		prURL = v.Run.PRURL
		return v.Run.Status == "delivered" && prURL != "", fmt.Errorf("code run %s", v.Run.Status)
	}); err != nil {
		return h.fail("factory-run-delivers", err)
	}
	h.pass("factory-run-delivers")

	// The PR link reaches the Bot: its item closes with the URL and the
	// Bot delivers.
	if _, err := h.waitTeam(b.ID, 180*time.Second, func(v *teamView) bool { return v.Run.Status == "delivered" }); err != nil {
		return h.fail("pr-link-in-bot", err)
	}
	items, _, _ := h.teamItems(b.ID)
	for _, it := range items {
		if it.ID == tracked.ID && (it.Status != "done" || it.External == nil || it.External.URL != prURL) {
			return h.fail("pr-link-in-bot", fmt.Errorf("item %+v ext %+v want %s", it, it.External, prURL))
		}
	}
	msgs, _ := h.messages(b.SessionID)
	if !strings.Contains(msgs, "**Code Cloud** delivered · PR "+prURL) {
		return h.fail("pr-link-in-bot", fmt.Errorf("bot transcript: %s", msgs))
	}
	h.pass("pr-link-in-bot")
	return nil
}

// approvePending approves every pending gate of a Code Cloud run (the user's
// decision on the approval card).
func (h *harness) approvePending(sid string, gates []struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}) int {
	n := 0
	for _, g := range gates {
		if g.Status == "pending" {
			if code, _, _ := h.request(http.MethodPost, "/api/code/sessions/"+sid+"/process/gates/"+g.ID, map[string]string{"decision": "approve"}); code == http.StatusOK {
				n++
			}
		}
	}
	return n
}

// --- code bridge: new sessions --------------------------------------------

// codeItem waits for the Bot's Code Cloud item that satisfies ok.
func (h *harness) codeItem(botID string, timeout time.Duration, ok func(teamItem) bool) (teamItem, error) {
	var found teamItem
	err := waitFor(timeout, func() (bool, error) {
		items, _, err := h.teamItems(botID)
		if err != nil {
			return false, err
		}
		for _, it := range items {
			if it.External != nil && it.External.Type == "code" && it.External.SessionID != "" && ok(it) {
				found = it
				return true, nil
			}
		}
		return false, fmt.Errorf("no matching Code Cloud item: %s", itemsBrief(items))
	})
	return found, err
}

func itemsBrief(items []teamItem) string {
	var b strings.Builder
	for _, it := range items {
		fmt.Fprintf(&b, "[%s %s", it.ID, it.Status)
		if it.External != nil {
			fmt.Fprintf(&b, " %s/%s/%s %q", it.External.Mode, it.External.State, it.External.SessionID, it.External.Note)
		}
		b.WriteString("] ")
	}
	return b.String()
}

// waitMessage waits until the Bot conversation contains every want.
func (h *harness) waitMessage(sid string, timeout time.Duration, want ...string) (string, error) {
	var msgs string
	err := waitFor(timeout, func() (bool, error) {
		m, err := h.messages(sid)
		if err != nil {
			return false, err
		}
		msgs = m
		for _, w := range want {
			if !strings.Contains(m, w) {
				return false, fmt.Errorf("transcript lacks %q: %s", w, m)
			}
		}
		return true, nil
	})
	return msgs, err
}

// codeBridgeNewStage proves a Bot's code_request with target "new" opens a
// standalone Code Cloud session (no project): in Normal mode the coding
// turn's reply comes back as "finished" with a link; in Factory mode the
// Bot is told when approval is needed, and after the user approves in Code
// Cloud the delivery reaches it.
func codeBridgeNewStage(h *harness) error {
	tok := randToken()
	normal := json.RawMessage(`[
  {"op":"reply","text":"I am asking Code Cloud to build it."},
  {"op":"code_request","target":"new","text":"Build a hello page"},
  {"op":"wait"},
  {"op":"reply","text":"Code Cloud finished; I am asking it to adjust the page."},
  {"op":"code_request","target":"TK-1","text":"Make the heading blue"},
  {"op":"wait"},
  {"op":"deliver","text":"Code Cloud built and adjusted the page."}
]`)
	b, err := h.createBot("Builder "+tok, "Build me a hello page.", normal)
	if err != nil {
		return h.fail("normal-new-session", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("normal-new-session", err)
	}
	it, err := h.codeItem(b.ID, 300*time.Second, func(it teamItem) bool { return it.External.State == "done" })
	if err != nil {
		return h.fail("normal-new-session", err)
	}
	sid := it.External.SessionID
	firstID := it.ID
	tracked0 := func(teamItem, string) string { return firstID }
	defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/sessions/"+sid, nil) }()
	if it.External.ProjectID != "" || it.External.Mode != "normal" || it.Status != "done" {
		return h.fail("normal-new-session", fmt.Errorf("item %+v ext %+v", it, it.External))
	}
	h.pass("normal-new-session")
	if _, err := h.waitMessage(b.SessionID, 60*time.Second, "**Code Cloud** finished: Scripted Code Cloud reply: Build a hello page", "[Open in Code Cloud](#/code/s/"+sid+")"); err != nil {
		return h.fail("normal-finished-in-bot", err)
	}
	h.pass("normal-finished-in-bot")

	// The follow-up goes to the same session: a second item, same session,
	// no new session opened.
	follow, err := h.codeItem(b.ID, 300*time.Second, func(it teamItem) bool {
		return it.ID != tracked0(it, sid) && it.External.SessionID == sid && it.External.State == "done"
	})
	if err != nil {
		return h.fail("normal-follow-up-same-session", err)
	}
	if !strings.Contains(follow.Title, "follow-up") {
		return h.fail("normal-follow-up-same-session", fmt.Errorf("item %+v", follow))
	}
	if _, err := h.waitMessage(b.SessionID, 60*time.Second, "**Code Cloud** finished: Scripted Code Cloud reply: Make the heading blue · [Open in Code Cloud](#/code/s/"+sid+")"); err != nil {
		return h.fail("normal-follow-up-same-session", err)
	}
	items, _, _ := h.teamItems(b.ID)
	n := 0
	for _, x := range items {
		if x.External != nil && x.External.Type == "code" {
			n++
			if x.External.SessionID != sid {
				return h.fail("normal-follow-up-same-session", fmt.Errorf("a second session was opened: %s", itemsBrief(items)))
			}
		}
	}
	if n != 2 {
		return h.fail("normal-follow-up-same-session", fmt.Errorf("want 2 Code Cloud items: %s", itemsBrief(items)))
	}
	h.pass("normal-follow-up-same-session")

	factory := json.RawMessage(`[
  {"op":"reply","text":"I am filing this with the Code Cloud Factory."},
  {"op":"code_request","target":"new","mode":"factory","process":"software-dev","text":"Add a contact page"},
  {"op":"wait"},
  {"op":"reply","text":"Code Cloud needs your approval; open it with the link above."},
  {"op":"wait"},
  {"op":"deliver","text":"Code Cloud delivered the contact page."}
]`)
	fb, err := h.createBot("Planner "+tok, "We need a contact page.", factory)
	if err != nil {
		return h.fail("factory-needs-approval", err)
	}
	defer h.deleteBot(fb.ID)
	if err := h.waitBotRunning(fb.ID, 180*time.Second); err != nil {
		return h.fail("factory-needs-approval", err)
	}
	it, err = h.codeItem(fb.ID, 480*time.Second, func(it teamItem) bool { return it.External.State == "needs_approval" })
	if err != nil {
		return h.fail("factory-needs-approval", err)
	}
	fsid := it.External.SessionID
	defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/sessions/"+fsid, nil) }()
	if it.External.ProjectID != "" || it.External.Mode != "factory" || it.External.Process != "software-dev" {
		return h.fail("factory-needs-approval", fmt.Errorf("item ext %+v", it.External))
	}
	if _, err := h.waitMessage(fb.SessionID, 60*time.Second, "**Code Cloud** needs your approval", "[Open in Code Cloud](#/code/s/"+fsid+")"); err != nil {
		return h.fail("factory-needs-approval", err)
	}
	h.pass("factory-needs-approval")

	// The user approves in Code Cloud until the run delivers.
	if err := waitFor(480*time.Second, func() (bool, error) {
		code, data, err := h.request(http.MethodGet, "/api/code/sessions/"+fsid+"/process", nil)
		if err != nil || code != http.StatusOK {
			return false, fmt.Errorf("process: HTTP %d %s %v", code, data, err)
		}
		var v struct {
			Run *struct {
				Status string `json:"status"`
				Error  string `json:"error"`
				Gates  []struct {
					ID     string `json:"id"`
					Status string `json:"status"`
				} `json:"gates"`
			} `json:"run"`
		}
		_ = json.Unmarshal(data, &v)
		if v.Run == nil {
			return false, fmt.Errorf("no run")
		}
		h.approvePending(fsid, v.Run.Gates)
		if v.Run.Status == "failed" || v.Run.Status == "cancelled" {
			return false, fmt.Errorf("code run %s: %s", v.Run.Status, v.Run.Error)
		}
		return v.Run.Status == "delivered", fmt.Errorf("code run %s", v.Run.Status)
	}); err != nil {
		return h.fail("factory-delivered-in-bot", err)
	}
	if _, err := h.codeItemAny(fb.ID, fsid, 120*time.Second, func(it teamItem) bool { return it.External.State == "delivered" && it.Status == "done" }); err != nil {
		return h.fail("factory-delivered-in-bot", err)
	}
	if _, err := h.waitMessage(fb.SessionID, 60*time.Second, "**Code Cloud** delivered in the sandbox · [Open in Code Cloud](#/code/s/"+fsid+")"); err != nil {
		return h.fail("factory-delivered-in-bot", err)
	}
	h.pass("factory-delivered-in-bot")
	return nil
}

// codeItemAny waits for the item tracking sid (open or closed) to satisfy ok.
func (h *harness) codeItemAny(botID, sid string, timeout time.Duration, ok func(teamItem) bool) (teamItem, error) {
	return h.codeItem(botID, timeout, func(it teamItem) bool { return it.External.SessionID == sid && ok(it) })
}

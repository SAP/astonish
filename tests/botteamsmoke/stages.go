package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func init() {
	register("team", teamStage)
	register("restart", restartStage)
	register("routine", routineStage)
	register("idle", idleStage)
}

// teamScript: the Lead replies and proposes a Researcher; after the
// user approves, it hands the Researcher a task (4 s, so the user can write
// meanwhile) and delivers.
var teamScript = json.RawMessage(`[
  {"op":"reply","text":"Hi! I will look for flights. I suggest adding a Researcher to the team."},
  {"op":"propose_role","roleSpec":{"id":"researcher","name":"Researcher","description":"Researches the web.","instructions":"Research carefully and save what you find in outputs.","toolGroups":["browser","web","files"]}},
  {"op":"wait"},
  {"op":"create","label":"t","kind":"TASK","title":"Find flights to Lisbon","owner":"researcher"},
  {"op":"assign","role":"researcher","items":["t"],"text":"Find cheap flights to Lisbon.","delay":"6s","report":{"status":"done","summary":"Three options under 200 EUR.","artifacts":[{"name":"trip/Flights.md"}],"docs":["trip/flight-notes.md"],"unmet":["no prices for May 3"]}},
  {"op":"wait"},
  {"op":"deliver","text":"Here are three flights to Lisbon under 200 EUR."}
]`)

// teamStage proves a new Bot answers at once, proposes a specialist, the
// approved specialist gets work, the Lead answers a message while the
// specialist works, and delivery posts the final message.
func teamStage(h *harness) error {
	b, err := h.createBot("Travel "+randToken(), "Find me cheap flights to Lisbon in May", teamScript)
	if err != nil {
		return h.fail("create", err)
	}
	defer h.deleteBot(b.ID)
	if b.SessionID == "" || b.Session == nil {
		return h.fail("create", fmt.Errorf("no session: %+v", b))
	}
	h.pass("create-201")
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("computer-starts", err)
	}
	h.pass("computer-starts")
	v, err := h.waitTeam(b.ID, 60*time.Second, func(v *teamView) bool {
		for _, p := range v.Proposals {
			if p.Status == "pending" && p.Role.ID == "researcher" {
				return true
			}
		}
		return false
	})
	if err != nil {
		return h.fail("lead-proposes-role", err)
	}
	msgs, _ := h.messages(b.SessionID)
	if !strings.Contains(msgs, "I suggest adding a Researcher") {
		return h.fail("lead-replies", fmt.Errorf("main transcript: %s", msgs))
	}
	h.pass("lead-replies")
	h.pass("lead-proposes-role")
	if err := h.decide(b.ID, v.Proposals[len(v.Proposals)-1].ID, "approve"); err != nil {
		return h.fail("approve-role", err)
	}
	if err := h.input(b.ID, "Approve"); err != nil {
		return h.fail("approve-role", err)
	}
	v, err = h.waitTeam(b.ID, 60*time.Second, func(v *teamView) bool {
		return len(v.Run.Handoffs) > 0 && v.Run.Handoffs[0].Role == "researcher" && v.Run.Handoffs[0].Status == "running"
	})
	if err != nil {
		return h.fail("researcher-works", err)
	}
	hasRole := false
	for _, r := range v.Run.Pack.Roles {
		hasRole = hasRole || r.ID == "researcher"
	}
	if !hasRole {
		return h.fail("approve-role", fmt.Errorf("researcher not on the team: %+v", v.Run.Pack.Roles))
	}
	h.pass("approve-role")
	h.pass("researcher-works")
	// While the Researcher works, the user writes; the Lead answers.
	if err := h.input(b.ID, "How is it going?"); err != nil {
		return h.fail("chat-while-working", err)
	}
	if err := waitFor(30*time.Second, func() (bool, error) {
		msgs, err := h.messages(b.SessionID)
		if err != nil {
			return false, err
		}
		cur, err := h.team(b.ID)
		if err != nil {
			return false, err
		}
		answered := strings.Contains(msgs, "The team is still working")
		if answered && cur.Run.Handoffs[0].Status != "running" {
			return false, fmt.Errorf("answered only after the Researcher finished")
		}
		return answered, fmt.Errorf("no answer yet")
	}); err != nil {
		return h.fail("chat-while-working", err)
	}
	h.pass("chat-while-working")
	v, err = h.waitTeam(b.ID, 90*time.Second, func(v *teamView) bool { return v.Run.Status == "delivered" })
	if err != nil {
		return h.fail("delivers", err)
	}
	msgs, _ = h.messages(b.SessionID)
	if !strings.Contains(msgs, "Here are three flights to Lisbon") || !strings.Contains(msgs, "outputs/trip/Flights.md") || !strings.Contains(msgs, "unmet: no prices for May 3") {
		return h.fail("delivers", fmt.Errorf("final message missing: %s", msgs))
	}
	// The user receives the deliverable once; working docs are not linked.
	if strings.Count(msgs, "workspace:outputs/trip/Flights.md") != 1 || strings.Contains(msgs, "workspace:outputs/trip/flight-notes.md") {
		return h.fail("delivers", fmt.Errorf("delivery must link only the deliverable, once: %s", msgs))
	}
	rs := v.Run.Roles["researcher"]
	sid := rs.current()
	role, _ := h.messages(sid)
	if !strings.Contains(role, "Find cheap flights to Lisbon") || strings.Contains(role, "Find me cheap flights to Lisbon in May") {
		return h.fail("role-session-holds-handoff", fmt.Errorf("researcher transcript: %s", role))
	}
	h.pass("delivers")
	h.pass("role-session-holds-handoff")
	// A browser post into the role session is refused.
	code, data, _ := h.request(http.MethodPost, "/api/studio/chat", map[string]any{"sessionId": sid, "message": "hi", "appName": "astonish_bot"})
	if code != http.StatusForbidden || !strings.Contains(string(data), "talk to the Lead") {
		return h.fail("role-session-forbidden", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("role-session-forbidden")
	// The roster shows the Bot.
	code, data, _ = h.request(http.MethodGet, "/api/studio/bots", nil)
	if code != http.StatusOK || !strings.Contains(string(data), b.ID) {
		return h.fail("roster", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("roster")
	return nil
}

var restartScript = json.RawMessage(`[
  {"op":"create","label":"t","kind":"TASK","title":"Research the market","owner":"generalist"},
  {"op":"assign","role":"generalist","items":["t"],"text":"Research the market.","delay":"5s","report":{"status":"done","summary":"Market researched."}},
  {"op":"wait"},
  {"op":"deliver","text":"The market research is done."}
]`)

// restartStage proves a Bot's team run survives kill -9 mid-handoff: the
// recovery sweep continues it without any user request and the cut-off
// handoff re-runs once with the restart note.
func restartStage(h *harness) error {
	if os.Getenv("ASTONISH_CC_RESTART_DIR") == "" {
		h.skip("all", "ASTONISH_CC_RESTART_DIR not set")
		return nil
	}
	b, err := h.createBot("Analyst "+randToken(), "Research the market for e-bikes", restartScript)
	if err != nil {
		return h.fail("kill9-mid-handoff-recovers", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("kill9-mid-handoff-recovers", err)
	}
	if _, err := h.waitTeam(b.ID, 60*time.Second, func(v *teamView) bool {
		return len(v.Run.Handoffs) > 0 && v.Run.Handoffs[0].Status == "running"
	}); err != nil {
		return h.fail("kill9-mid-handoff-recovers", err)
	}
	if err := h.requestRestart("kill9", 120*time.Second); err != nil {
		return h.fail("kill9-mid-handoff-recovers", err)
	}
	v, err := h.waitTeam(b.ID, 180*time.Second, func(v *teamView) bool { return v.Run.Status == "delivered" })
	if err != nil {
		return h.fail("kill9-mid-handoff-recovers", err)
	}
	h1 := v.Run.Handoffs[0]
	if h1.Attempt < 2 || h1.Recoveries < 1 || h1.Status != "done" || v.Run.RecoveredAt == nil {
		return h.fail("kill9-mid-handoff-recovers", fmt.Errorf("H-1 %+v recoveredAt %v", h1, v.Run.RecoveredAt))
	}
	h.pass("kill9-mid-handoff-recovers")
	role, _ := h.messages(v.Run.Roles["generalist"].current())
	if !strings.Contains(role, "interrupted by a server restart") {
		return h.fail("restart-note", fmt.Errorf("generalist transcript: %s", role))
	}
	main, _ := h.messages(b.SessionID)
	if !strings.Contains(main, "The market research is done.") {
		return h.fail("restart-note", fmt.Errorf("no delivery after restart: %s", main))
	}
	h.pass("restart-note")
	return nil
}

var quickScript = json.RawMessage(`[
  {"op":"create","label":"t","kind":"TASK","title":"Do it","owner":"generalist"},
  {"op":"assign","role":"generalist","items":["t"],"text":"Do it.","report":{"status":"done","summary":"Done."}},
  {"op":"wait"},
  {"op":"deliver","text":"All done."}
]`)

// routineStage proves a routine's Test runs it once (the Lead is woken
// with the instruction) and its run history shows it succeeded.
func routineStage(h *harness) error {
	b, err := h.createBot("Scout "+randToken(), "Keep an eye on competitors", quickScript)
	if err != nil {
		return h.fail("routine-test", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("routine-test", err)
	}
	if _, err := h.waitTeam(b.ID, 90*time.Second, func(v *teamView) bool { return v.Run.Status == "delivered" }); err != nil {
		return h.fail("routine-test", err)
	}
	code, data, err := h.request(http.MethodPost, "/api/studio/bots/"+b.ID+"/routines/_create",
		map[string]string{"name": "Weekly scan", "cron": "0 9 * * 1", "instruction": "Scan competitors and report new features."})
	if err != nil || code != http.StatusCreated {
		return h.fail("routine-create", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var rt struct {
		ID       string `json:"id"`
		WhenText string `json:"whenText"`
	}
	_ = json.Unmarshal(data, &rt)
	if !strings.HasPrefix(rt.WhenText, "Every Monday at 09:00") {
		return h.fail("routine-create", fmt.Errorf("when %q", rt.WhenText))
	}
	h.pass("routine-create")
	code, data, err = h.request(http.MethodPost, "/api/studio/bots/"+b.ID+"/routines/"+rt.ID+"/test", nil)
	if err != nil || code != http.StatusOK {
		return h.fail("routine-test", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	if err := waitFor(60*time.Second, func() (bool, error) {
		msgs, err := h.messages(b.SessionID)
		return err == nil && strings.Contains(msgs, "**Routine** Weekly scan: Scan competitors"), fmt.Errorf("the Lead did not get the routine")
	}); err != nil {
		return h.fail("routine-test", err)
	}
	h.pass("routine-test")
	code, data, _ = h.request(http.MethodGet, "/api/studio/bots/"+b.ID+"/routines", nil)
	var list []struct {
		History []struct {
			Status string `json:"status"`
		} `json:"history"`
	}
	_ = json.Unmarshal(data, &list)
	if code != http.StatusOK || len(list) != 1 || len(list[0].History) == 0 || list[0].History[0].Status != "succeeded" {
		return h.fail("routine-history", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("routine-history")
	code, data, _ = h.request(http.MethodPost, "/api/studio/bots/"+b.ID+"/routines/"+rt.ID+"/pause", nil)
	if code != http.StatusOK || !strings.Contains(string(data), `"paused":true`) {
		return h.fail("routine-pause", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("routine-pause")
	code, data, _ = h.request(http.MethodDelete, "/api/studio/bots/"+b.ID+"/routines/"+rt.ID, nil)
	if code != http.StatusNoContent {
		return h.fail("routine-delete", fmt.Errorf("HTTP %d %s", code, data))
	}
	code, data, _ = h.request(http.MethodGet, "/api/studio/bots/"+b.ID+"/routines", nil)
	if code != http.StatusOK || strings.TrimSpace(string(data)) != "[]" {
		return h.fail("routine-delete", fmt.Errorf("after delete: HTTP %d %s", code, data))
	}
	if code, _, _ = h.request(http.MethodDelete, "/api/studio/bots/"+b.ID+"/routines/"+rt.ID, nil); code != http.StatusNotFound {
		return h.fail("routine-delete", fmt.Errorf("second delete HTTP %d", code))
	}
	h.pass("routine-delete")
	return nil
}

// idleStage proves an idle Bot's computer pauses (data kept) and the next
// message starts it again and the Lead answers.
func idleStage(h *harness) error {
	raw := os.Getenv("ASTONISH_CC_IDLE_PAUSE")
	if raw == "" {
		h.skip("all", "ASTONISH_CC_IDLE_PAUSE not set")
		return nil
	}
	limit, err := time.ParseDuration(raw)
	if err != nil {
		return h.fail("config", err)
	}
	b, err := h.createBot("Idler "+randToken(), "Help me plan my week", quickScript)
	if err != nil {
		return h.fail("idle-pauses", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("idle-pauses", err)
	}
	if _, err := h.waitTeam(b.ID, 90*time.Second, func(v *teamView) bool { return v.Run.Status == "delivered" }); err != nil {
		return h.fail("idle-pauses", err)
	}
	if err := waitFor(limit*3+60*time.Second, func() (bool, error) {
		cur, err := h.getBot(b.ID)
		if err != nil || cur.Session == nil {
			return false, err
		}
		return cur.Session.Status == "paused", fmt.Errorf("status %s", cur.Session.Status)
	}); err != nil {
		return h.fail("idle-pauses", err)
	}
	h.pass("idle-pauses")
	if err := h.input(b.ID, "Are you there?"); err != nil {
		return h.fail("message-resumes", err)
	}
	if err := h.waitBotRunning(b.ID, 120*time.Second); err != nil {
		return h.fail("message-resumes", err)
	}
	if err := waitFor(60*time.Second, func() (bool, error) {
		msgs, err := h.messages(b.SessionID)
		return err == nil && strings.Contains(msgs, "Are you there?"), fmt.Errorf("the Lead did not get the message")
	}); err != nil {
		return h.fail("message-resumes", err)
	}
	h.pass("message-resumes")
	return nil
}

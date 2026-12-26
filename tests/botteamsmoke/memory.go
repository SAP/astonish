package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func init() { register("memory", memoryStage) }

// memoryStage proves the server reviews each of the user's own turns with
// the Employee and keeps what lasts in MEMORY.md, without the model calling
// memory_save: a correction and a standing preference are remembered, a
// plain thank-you changes nothing. It needs a real model
// (ASTONISH_BOT_TEAM_LLM=1) and runs on its own throwaway Bot.
func memoryStage(h *harness) error {
	if os.Getenv("ASTONISH_BOT_TEAM_LLM") != "1" {
		h.skip("memory", "set ASTONISH_BOT_TEAM_LLM=1")
		return nil
	}
	// The throwaway daemon's database has no default model; use the one
	// named in the environment (a provider from the copied config.yaml).
	if p, m := os.Getenv("ASTONISH_BOT_TEAM_PROVIDER"), os.Getenv("ASTONISH_BOT_TEAM_MODEL"); p != "" && m != "" {
		if code, data, err := h.request(http.MethodPatch, "/api/user-settings/default-model", map[string]any{"defaultProvider": p, "defaultModel": m}); err != nil || code/100 != 2 {
			return h.fail("model", fmt.Errorf("set default model: HTTP %d %s %v", code, data, err))
		}
	}
	b, err := h.createModelBot("Memory "+randToken(), "You help me write short newsletters.")
	if err != nil {
		return h.fail("create", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 240*time.Second); err != nil {
		return h.fail("create", err)
	}
	if err := h.waitBotIdle(b, 240*time.Second); err != nil {
		return h.fail("create", err)
	}

	memory := func() string { m, _ := h.botFile(b.ID, "MEMORY.md"); return m }
	before := memory()
	if err := h.chatTurn(b.SessionID, "From now on, always write my newsletters in British English and keep them under 300 words. "+
		"And never ask me to proofread drafts: proofreading is the team's job, not mine."); err != nil {
		return h.fail("remembers-correction", err)
	}
	var got string
	if err := waitFor(120*time.Second, func() (bool, error) {
		got = memory()
		l := strings.ToLower(got)
		return got != before && strings.Contains(l, "british") && strings.Contains(l, "proofread"), nil
	}); err != nil {
		return h.fail("remembers-correction", fmt.Errorf("%w; MEMORY.md=%q", err, got))
	}
	h.pass("remembers-correction")

	if err := h.chatTurn(b.SessionID, "Thanks!"); err != nil {
		return h.fail("ignores-small-talk", err)
	}
	time.Sleep(20 * time.Second) // the review runs after the turn
	if now := memory(); now != got {
		return h.fail("ignores-small-talk", fmt.Errorf("MEMORY.md changed after a thank-you: %q", now))
	}
	h.pass("ignores-small-talk")
	return nil
}

// createModelBot creates a Bot that runs on the configured model.
func (h *harness) createModelBot(name, message string) (*botView, error) {
	code, data, err := h.request(http.MethodPost, "/api/studio/bots", map[string]any{"name": name, "message": message})
	if err != nil {
		return nil, err
	}
	if code != http.StatusCreated {
		return nil, fmt.Errorf("create bot: HTTP %d %s", code, data)
	}
	var out struct {
		Bot botView `json:"bot"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	h.created[out.Bot.ID] = true
	return &out.Bot, nil
}

// waitBotIdle waits until the Bot's main session has no running turn.
func (h *harness) waitBotIdle(b *botView, timeout time.Duration) error {
	return waitFor(timeout, func() (bool, error) {
		code, data, err := h.request(http.MethodGet, "/api/studio/sessions/"+b.SessionID+"/status", nil)
		if err != nil || code != http.StatusOK {
			return false, fmt.Errorf("status: HTTP %d %s %v", code, data, err)
		}
		return strings.Contains(string(data), `"running":false`), nil
	})
}

// chatTurn sends the user's message to the Employee and reads the stream to
// its end (the turn's done event).
func (h *harness) chatTurn(sessionID, message string) error {
	if err := h.ensureLogin(); err != nil {
		return err
	}
	raw := fmt.Sprintf(`{"sessionId":%q,"message":%q,"appName":"astonish_bot"}`, sessionID, message)
	req, err := http.NewRequest(http.MethodPost, h.base+"/api/studio/chat", strings.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	client := *h.client
	client.Timeout = 5 * time.Minute
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("chat: HTTP %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "event: done") {
			return nil
		}
		if strings.HasPrefix(sc.Text(), "event: error") && sc.Scan() {
			return fmt.Errorf("chat error: %s", sc.Text())
		}
	}
	return sc.Err()
}

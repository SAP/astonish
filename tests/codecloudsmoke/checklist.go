package main

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// checklistStage starts the environment step, drives setup_checklist through
// the test route and checks the session history restores it as one plan
// checklist with the right statuses.
func checklistStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	p, _, err := h.importRepo(map[string]string{"index.html": "checklist\n", "package.json": `{"scripts":{"dev":"vite"}}` + "\n"}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	start, err := h.startSetup(p.ID, "environment", &bodies)
	if err != nil {
		return h.fail("start", err)
	}
	sid := start.Session.ID
	items := map[string]any{"items": []map[string]string{
		{"id": "install-node", "title": "Install Node 24"},
		{"id": "install-deps", "title": "Run npm ci"},
		{"id": "start-dev", "title": "Start dev server on :5173"},
	}}
	code, data, err := h.request(http.MethodPost, "/api/code/sessions/"+sid+"/_checklist", items)
	if err != nil || code != http.StatusOK {
		return h.fail("items", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	code, data, err = h.request(http.MethodPost, "/api/code/sessions/"+sid+"/_checklist", map[string]any{"updates": []map[string]string{{"id": "install-node", "status": "done", "note": "v24"}}})
	if err != nil || code != http.StatusOK {
		return h.fail("update", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	h.pass("checklist-applied")

	code, data, err = h.request(http.MethodGet, "/api/studio/sessions/"+sid+"?app=astonish_cloud", nil)
	if err != nil || code != http.StatusOK {
		return h.fail("history", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var hist struct {
		Messages []struct {
			Type     string `json:"type"`
			Snapshot *struct {
				PlanID   string `json:"plan_id"`
				Sequence int    `json:"sequence"`
				Document struct {
					Lifecycle string `json:"lifecycle"`
				} `json:"document"`
				Steps []struct {
					Name   string `json:"name"`
					Status string `json:"status"`
				} `json:"steps"`
			} `json:"snapshot"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(data, &hist); err != nil {
		return h.fail("history", err)
	}
	var plans int
	for _, m := range hist.Messages {
		if m.Type != "plan" {
			continue
		}
		plans++
		s := m.Snapshot
		if s == nil || s.PlanID != "setup-checklist-"+sid || s.Sequence != 2 || s.Document.Lifecycle != "executing" || len(s.Steps) != 3 {
			return h.fail("history", fmt.Errorf("plan message %+v", s))
		}
		if s.Steps[0].Status != "complete" || s.Steps[1].Status != "pending" || s.Steps[2].Status != "pending" {
			return h.fail("history", fmt.Errorf("statuses %+v", s.Steps))
		}
	}
	if plans != 1 {
		return h.fail("history", fmt.Errorf("%d plan messages in %s", plans, data))
	}
	h.pass("checklist-restored-from-history")
	if code, err := h.deleteSession(sid); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("HTTP %d %v", code, err))
	}
	h.pass("cleanup")
	return nil
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func init() { register("studio", studioStage) }

// smokeLibraryDetail is GET /api/code/processes/{id}.
type smokeLibraryDetail struct {
	Pack map[string]any `json:"pack"`
	YAML string         `json:"yaml"`
	View struct {
		ID         string `json:"id"`
		Version    string `json:"version"`
		Digest     string `json:"digest"`
		Builtin    bool   `json:"builtin"`
		Editable   bool   `json:"editable"`
		ForkedFrom string `json:"forkedFrom"`
		CreatedBy  string `json:"createdBy"`
	} `json:"view"`
}

func (h *harness) libraryDetail(method, path string, body any) (int, smokeLibraryDetail, string) {
	code, data, _ := h.request(method, path, body)
	var d smokeLibraryDetail
	_ = json.Unmarshal(data, &d)
	return code, d, string(data)
}

// studioStage drives Process Studio over HTTP: list, fork, edit with the
// digest CAS, a project limited to the fork, a run on it, and delete.
func studioStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	const copyID = "software-dev-copy"
	// A leftover from an earlier failed run would make the fork a 409.
	if code, d, _ := h.libraryDetail(http.MethodGet, "/api/code/processes/"+copyID, nil); code == http.StatusOK {
		_, _, _ = h.request(http.MethodDelete, "/api/code/processes/"+copyID+"?digest="+d.View.Digest, nil)
	}

	step := "studio-list"
	code, body := h.request2(http.MethodGet, "/api/code/processes", nil)
	var list struct {
		Packs []struct {
			ID       string `json:"id"`
			Builtin  bool   `json:"builtin"`
			Editable bool   `json:"editable"`
			Version  string `json:"version"`
		} `json:"packs"`
	}
	_ = json.Unmarshal([]byte(body), &list)
	builtinVersion := ""
	for _, p := range list.Packs {
		if p.ID == "software-dev" && p.Builtin && !p.Editable {
			builtinVersion = p.Version
		}
	}
	if code != http.StatusOK || builtinVersion == "" {
		return h.fail(step, fmt.Errorf("HTTP %d %s", code, body))
	}
	h.pass(step)

	step = "studio-fork"
	code, d, raw := h.libraryDetail(http.MethodPost, "/api/code/processes", map[string]string{"from": "software-dev", "id": copyID})
	if code != http.StatusCreated || d.View.Version != "1.0.0" || d.View.ForkedFrom != "software-dev@"+builtinVersion || d.View.CreatedBy == "" || !d.View.Editable {
		return h.fail(step, fmt.Errorf("HTTP %d %s", code, raw))
	}
	defer func() {
		if code, cur, _ := h.libraryDetail(http.MethodGet, "/api/code/processes/"+copyID, nil); code == http.StatusOK {
			_, _, _ = h.request(http.MethodDelete, "/api/code/processes/"+copyID+"?digest="+cur.View.Digest, nil)
		}
	}()
	h.pass(step)

	step = "studio-edit"
	roles, _ := d.Pack["roles"].([]any)
	if len(roles) == 0 {
		return h.fail(step, fmt.Errorf("no roles in %s", raw))
	}
	roles[0].(map[string]any)["name"] = "Product Lead"
	oldDigest := d.View.Digest
	code, d2, raw := h.libraryDetail(http.MethodPut, "/api/code/processes/"+copyID, map[string]any{"pack": d.Pack, "digest": oldDigest})
	if code != http.StatusOK || d2.View.Version != "1.0.1" {
		return h.fail(step, fmt.Errorf("save: HTTP %d %s", code, raw))
	}
	if code, body := h.request2(http.MethodPut, "/api/code/processes/"+copyID, map[string]any{"pack": d.Pack, "digest": oldDigest}); code != http.StatusConflict {
		return h.fail(step, fmt.Errorf("stale digest: HTTP %d %s", code, body))
	}
	rules, _ := d2.Pack["rules"].([]any)
	if len(rules) == 0 {
		return h.fail(step, fmt.Errorf("no rules in %s", raw))
	}
	rules[0].(map[string]any)["needs"] = []string{"NOPE"}
	if code, body := h.request2(http.MethodPut, "/api/code/processes/"+copyID, map[string]any{"pack": d2.Pack, "digest": d2.View.Digest}); code != http.StatusBadRequest || !strings.Contains(body, "rules[") {
		return h.fail(step, fmt.Errorf("invalid pack: HTTP %d %s", code, body))
	}
	h.pass(step)

	step = "studio-assist"
	// "Describe a change" with a scripted proposal (test routes): the server
	// applies and validates it without saving; an invalid one is refused.
	_, cur2, _ := h.libraryDetail(http.MethodGet, "/api/code/processes/"+copyID, nil)
	proposal := map[string]any{"summary": "Add a security review after QA.", "changes": []map[string]any{
		{"op": "add_role", "role": map[string]any{"id": "security", "name": "Security Reviewer", "instructions": "Review for security."}},
		{"op": "add_kind", "kind": map[string]any{"id": "SEC", "label": "Security review", "prefix": "SEC", "owner": "security", "review": true, "produces": "security.md"}},
		{"op": "add_rule", "rule": map[string]any{"type": "requires", "kind": "SEC", "needs": []string{"REV"}}},
		{"op": "set_gate", "gate": map[string]any{"kind": "SEC", "riskAtLeast": "high", "blocks": []string{"BUG"}}},
	}}
	code, body = h.request2(http.MethodPost, "/api/code/processes/_assist", map[string]any{"pack": cur2.Pack, "request": "Add a security review after QA", "scripted": proposal})
	if code != http.StatusOK || !strings.Contains(body, `"ok":true`) || !strings.Contains(body, `"id":"SEC"`) || !strings.Contains(body, "Security review when the risk is at least high") {
		return h.fail(step, fmt.Errorf("proposal: HTTP %d %s", code, body))
	}
	bad := map[string]any{"changes": []map[string]any{{"op": "add_rule", "rule": map[string]any{"type": "requires", "kind": "CODE", "needs": []string{"NOPE"}}}}}
	if code, body := h.request2(http.MethodPost, "/api/code/processes/_assist", map[string]any{"pack": cur2.Pack, "request": "x", "scripted": bad}); code != http.StatusOK || !strings.Contains(body, `"ok":false`) || !strings.Contains(body, "unknown kind") {
		return h.fail(step, fmt.Errorf("invalid proposal: HTTP %d %s", code, body))
	}
	if _, after, _ := h.libraryDetail(http.MethodGet, "/api/code/processes/"+copyID, nil); after.View.Digest != cur2.View.Digest {
		return h.fail(step, fmt.Errorf("assist saved the process"))
	}
	h.pass(step)

	step = "studio-assist-llm"
	if os.Getenv("ASTONISH_CC_LLM") != "1" {
		h.skip(step, "ASTONISH_CC_LLM not set")
	} else {
		code, body := h.request2(http.MethodPost, "/api/code/processes/_assist", map[string]any{"pack": cur2.Pack, "request": "Add a security review after the QA review. It needs approval when the reported risk is high, and it must happen in every run."})
		var got struct {
			OK      bool           `json:"ok"`
			Error   string         `json:"error"`
			Changes []string       `json:"changes"`
			Pack    map[string]any `json:"pack"`
		}
		_ = json.Unmarshal([]byte(body), &got)
		if code != http.StatusOK || !got.OK {
			return h.fail(step, fmt.Errorf("HTTP %d %s", code, body))
		}
		raw, _ := json.Marshal(got.Pack)
		if !strings.Contains(string(raw), `"review":true`) || !strings.Contains(string(raw), `"riskAtLeast":"high"`) {
			return h.fail(step, fmt.Errorf("proposal lacks the review or the gate: %s", raw))
		}
		fmt.Printf("  model proposed: %s\n", strings.Join(got.Changes, " | "))
		h.pass(step)
	}

	step = "studio-project"
	var bodies []string
	p, _, err := h.importRepo(map[string]string{"index.html": "<h1>shop</h1>\n"}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail(step, err)
	}
	settings := "/api/code/projects/" + p.ID + "/process"
	if code, body := h.request2(http.MethodPut, settings, map[string]any{"packIds": []string{copyID}, "packId": copyID}); code != http.StatusOK || !strings.Contains(body, `"effectivePackId":"`+copyID+`"`) {
		return h.fail(step, fmt.Errorf("limit project: HTTP %d %s", code, body))
	}
	defer func() {
		_, _, _ = h.request(http.MethodPut, settings, map[string]any{"packIds": []string{}, "packId": ""})
	}()
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail(step, fmt.Errorf("session: HTTP %d %s %v", code, data, err))
	}
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail(step, err)
	}
	if code, body := h.startProcess(s.ID, map[string]any{"request": "Add a coupon field", "scripted": true, "gates": "off", "packId": "software-dev"}); code != http.StatusBadRequest || !strings.Contains(string(body), "not available") {
		return h.fail(step, fmt.Errorf("offered check: HTTP %d %s", code, body))
	}
	if code, body := h.startProcess(s.ID, map[string]any{"request": "Add a coupon field", "scripted": true, "gates": "off"}); code != http.StatusAccepted {
		return h.fail(step, fmt.Errorf("start: HTTP %d %s", code, body))
	}
	run, err := h.waitProcess(s.ID, 240*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail(step, fmt.Errorf("%w; run %+v", err, run))
	}
	named := false
	for _, r := range run.Pack.Roles {
		named = named || r.Name == "Product Lead"
	}
	if run.Pack.ID != copyID || !named {
		return h.fail(step, fmt.Errorf("frozen pack %+v", run.Pack))
	}
	h.pass(step)

	step = "studio-delete"
	_, cur, _ := h.libraryDetail(http.MethodGet, "/api/code/processes/"+copyID, nil)
	if code, body := h.request2(http.MethodDelete, "/api/code/processes/"+copyID+"?digest="+cur.View.Digest, nil); code != http.StatusConflict || !strings.Contains(body, "Used by") {
		return h.fail(step, fmt.Errorf("in use: HTTP %d %s", code, body))
	}
	if code, body := h.request2(http.MethodPut, settings, map[string]any{"packIds": []string{}, "packId": ""}); code != http.StatusOK {
		return h.fail(step, fmt.Errorf("reset project: HTTP %d %s", code, body))
	}
	if code, body := h.request2(http.MethodDelete, "/api/code/processes/"+copyID+"?digest="+cur.View.Digest, nil); code != http.StatusNoContent {
		return h.fail(step, fmt.Errorf("delete: HTTP %d %s", code, body))
	}
	// The delivered run keeps its frozen copy of the deleted process.
	if v, err := h.getProcess(s.ID); err != nil || v.Run == nil || v.Run.Pack.ID != copyID {
		return h.fail(step, fmt.Errorf("run after delete %+v %v", v, err))
	}
	h.pass(step)
	return nil
}

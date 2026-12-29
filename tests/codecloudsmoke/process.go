package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func init() { register("process", processStage) }

type smokeProcessItem struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Owner  string `json:"owner"`
	Status string `json:"status"`
	Parent string `json:"parent"`
	Answer string `json:"answer"`
	Docs   []struct {
		Path   string `json:"path"`
		Exists *bool  `json:"exists"`
	} `json:"docs"`
}

type smokeProcessHandoff struct {
	ID          string     `json:"id"`
	Role        string     `json:"role"`
	Items       []string   `json:"items"`
	Status      string     `json:"status"`
	StartedAt   *time.Time `json:"startedAt"`
	EndedAt     *time.Time `json:"endedAt"`
	Attempt     int        `json:"attempt"`
	Interrupted bool       `json:"interrupted"`
	Recoveries  int        `json:"recoveries"`
	// Interrupt fields (the Orchestrator's process_interrupt).
	ElapsedSeconds int    `json:"elapsedSeconds"`
	Redirects      int    `json:"redirects"`
	StopRequested  string `json:"stopRequested"`
	Error          string `json:"error"`
	Progress       *struct {
		Actions []string `json:"actions"`
		Changes string   `json:"changes"`
	} `json:"progress"`
}

type smokeProcessRun struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	Track      string `json:"track"`
	Feature    string `json:"feature"`
	FeatureDir string `json:"featureDir"`
	Branch     string `json:"branch"`
	Pack       struct {
		ID    string `json:"id"`
		Roles []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"roles"`
	} `json:"pack"`
	Items []smokeProcessItem `json:"items"`
	Roles map[string]struct {
		SessionID string `json:"sessionId"`
		Status    string `json:"status"`
		Turns     int    `json:"turns"`
	} `json:"roles"`
	Handoffs []smokeProcessHandoff `json:"handoffs"`
	Refusals []struct {
		Rule   string `json:"rule"`
		Reason string `json:"reason"`
	} `json:"refusals"`
	PRURL            string        `json:"prUrl"`
	Error            string        `json:"error"`
	Delivered        bool          `json:"delivered"`
	Standalone       bool          `json:"standalone"`
	RecoveredAt      *time.Time    `json:"recoveredAt"`
	Recoveries       int           `json:"recoveries"`
	InterruptReason  string        `json:"interruptReason"`
	Gates            []smokeGate   `json:"gates"`
	PendingGates     int           `json:"pendingGates"`
	Request          string        `json:"request"`
	FromConversation bool          `json:"fromConversation"`
	Dossier          *smokeDossier `json:"dossier"`
}

// smokeDossier is the delivery dossier of a run (P4c).
type smokeDossier struct {
	Delivery    int    `json:"delivery"`
	Outcome     string `json:"outcome"`
	PRURL       string `json:"prUrl"`
	LeadSeconds int64  `json:"leadSeconds"`
	Request     string `json:"request"`
	Usage       struct {
		InputTokens  int64 `json:"inputTokens"`
		OutputTokens int64 `json:"outputTokens"`
	} `json:"usage"`
	Items []struct {
		ID        string `json:"id"`
		Kind      string `json:"kind"`
		OwnerName string `json:"ownerName"`
		Verdict   string `json:"verdict"`
		Loops     int    `json:"loops"`
	} `json:"items"`
	Roles []struct {
		Role  string `json:"role"`
		Turns int    `json:"turns"`
	} `json:"roles"`
	Documents []string `json:"documents"`
	Gates     []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"gates"`
}

// seedMessage appends a chat message to a session (test routes only).
func (h *harness) seedMessage(sid, role, text string) (int, error) {
	code, _, err := h.request(http.MethodPost, "/api/code/sessions/"+sid+"/_message", map[string]string{"role": role, "text": text})
	return code, err
}

type smokeGate struct {
	ID        string `json:"id"`
	Spec      string `json:"spec"`
	Kind      string `json:"kind"`
	Item      string `json:"item"`
	Status    string `json:"status"`
	Feedback  string `json:"feedback"`
	Documents []struct {
		Path    string `json:"path"`
		Changed bool   `json:"changed"`
		New     bool   `json:"new"`
	} `json:"documents"`
}

type smokeGateDetail struct {
	Gate      smokeGate `json:"gate"`
	Documents []struct {
		Path         string `json:"path"`
		Text         string `json:"text"`
		ApprovedText string `json:"approvedText"`
	} `json:"documents"`
}

func (r *smokeProcessRun) gate(id string) *smokeGate {
	for i := range r.Gates {
		if r.Gates[i].ID == id {
			return &r.Gates[i]
		}
	}
	return nil
}

// decideGate posts the user's decision on a gate.
func (h *harness) decideGate(sid, gid, decision, feedback string) (int, string) {
	return h.request2(http.MethodPost, "/api/code/sessions/"+sid+"/process/gates/"+gid, map[string]string{"decision": decision, "feedback": feedback})
}

func (h *harness) getGate(sid, gid string) (int, smokeGateDetail) {
	var d smokeGateDetail
	code, data, _ := h.request(http.MethodGet, "/api/code/sessions/"+sid+"/process/gates/"+gid, nil)
	_ = json.Unmarshal(data, &d)
	return code, d
}

// autoApprove approves every pending gate of a session's run, like a user
// on the approval card, until ctx ends.
func (h *harness) autoApprove(ctx context.Context, sid string) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		v, err := h.getProcess(sid)
		if err != nil || v.Run == nil {
			continue
		}
		for _, g := range v.Run.Gates {
			if g.Status == "pending" {
				_, _ = h.decideGate(sid, g.ID, "approve", "")
			}
		}
	}
}

type smokeProcessView struct {
	Run     *smokeProcessRun `json:"run"`
	History []struct {
		ID      string        `json:"id"`
		Status  string        `json:"status"`
		Dossier *smokeDossier `json:"dossier"`
	} `json:"history"`
}

func (r *smokeProcessRun) item(id string) *smokeProcessItem {
	for i := range r.Items {
		if r.Items[i].ID == id {
			return &r.Items[i]
		}
	}
	return nil
}

func (h *harness) getProcess(sid string) (*smokeProcessView, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/sessions/"+sid+"/process", nil)
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("GET process: HTTP %d %s %v", code, data, err)
	}
	var v smokeProcessView
	return &v, json.Unmarshal(data, &v)
}

func (h *harness) waitProcess(sid string, timeout time.Duration, cond func(*smokeProcessRun) bool) (*smokeProcessRun, error) {
	var last *smokeProcessRun
	err := waitFor(timeout, func() (bool, error) {
		v, err := h.getProcess(sid)
		if err != nil || v.Run == nil {
			return false, err
		}
		last = v.Run
		if (v.Run.Status == "failed" || v.Run.Status == "cancelled") && !cond(v.Run) {
			return false, fmt.Errorf("run %s: %s", v.Run.Status, v.Run.Error)
		}
		return cond(v.Run), fmt.Errorf("status %s", v.Run.Status)
	})
	return last, err
}

func (h *harness) startProcess(sid string, body map[string]any) (int, []byte) {
	code, data, _ := h.request(http.MethodPost, "/api/code/sessions/"+sid+"/process", body)
	return code, data
}

// sessionMessages returns the persisted message texts of a chat session.
func (h *harness) sessionMessages(sid string) ([]string, error) {
	code, data, err := h.request(http.MethodGet, "/api/studio/sessions/"+sid+"?app=astonish_cloud", nil)
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("history %s: HTTP %d %s %v", sid, code, data, err)
	}
	var hist struct {
		Messages []struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(data, &hist); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range hist.Messages {
		out = append(out, m.Type+": "+m.Content)
	}
	return out, nil
}

func overlaps(a, b smokeProcessHandoff) bool {
	if a.StartedAt == nil || b.StartedAt == nil || a.EndedAt == nil || b.EndedAt == nil {
		return false
	}
	return a.StartedAt.Before(*b.EndedAt) && b.StartedAt.Before(*a.EndedAt)
}

func (r *smokeProcessRun) handoffsFor(role string) []smokeProcessHandoff {
	var out []smokeProcessHandoff
	for _, h := range r.Handoffs {
		if h.Role == role {
			out = append(out, h)
		}
	}
	return out
}

// processStage drives scripted Factory runs end to end: the Orchestrator
// with role sessions, rules, clarifications, QA findings, delivery, a
// follow-up, pause/resume, a standalone session and a custom pack.
func processStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	p, _, err := h.importRepo(map[string]string{"index.html": "<h1>shop</h1>\n"}, &bodies)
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

	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s.ID+"/process/input", map[string]string{"text": "x"}); code != http.StatusConflict {
		return h.fail("process-errors", fmt.Errorf("input without run: HTTP %d %s", code, data))
	}
	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s.ID+"/process", map[string]any{"request": "x", "scripted": true, "packId": "nope"}); code != http.StatusBadRequest {
		return h.fail("process-errors", fmt.Errorf("unknown pack: HTTP %d %s", code, data))
	}
	// Project setting: the documents folder runs write to.
	for _, bad := range []string{"../out", "/abs", ".git/x", "a b"} {
		if code, data := h.request2(http.MethodPut, "/api/code/projects/"+p.ID+"/process", map[string]string{"artifactsBase": bad}); code != http.StatusBadRequest {
			return h.fail("process-docs-folder-setting", fmt.Errorf("folder %q: HTTP %d %s", bad, code, data))
		}
	}
	if code, data := h.request2(http.MethodPut, "/api/code/projects/"+p.ID+"/process", map[string]string{"artifactsBase": "specs/features/"}); code != http.StatusOK || !strings.Contains(string(data), `"effectiveBase":"specs/features"`) {
		return h.fail("process-docs-folder-setting", fmt.Errorf("save folder: HTTP %d %s", code, data))
	}

	code, data = h.startProcess(s.ID, map[string]any{"request": "Add a coupon field to the checkout page", "scripted": true, "gates": "off", "flags": []string{"touches_ui"}})
	if code != http.StatusAccepted {
		return h.fail("process-start-202", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("process-start-202")
	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s.ID+"/process", map[string]any{"request": "again", "scripted": true}); code != http.StatusConflict {
		return h.fail("process-errors", fmt.Errorf("second start: HTTP %d %s", code, data))
	}

	run, err := h.waitProcess(s.ID, 240*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail("process-deliver-gate-then-pr", err)
	}

	// The three document roles worked in their own sessions: the
	// requirements first, then architecture and UX in parallel.
	po, arch, ux := run.handoffsFor("po"), run.handoffsFor("architect"), run.handoffsFor("ux")
	if len(po) == 0 || len(arch) == 0 || len(ux) == 0 || po[0].EndedAt == nil || arch[0].StartedAt == nil ||
		arch[0].StartedAt.Before(*po[0].EndedAt) || !overlaps(arch[0], ux[0]) {
		return h.fail("process-doc-roles-parallel", fmt.Errorf("handoffs %+v", run.Handoffs))
	}
	seen := map[string]bool{s.ID: true}
	for _, role := range []string{"po", "architect", "ux", "dev", "qa"} {
		sid := run.Roles[role].SessionID
		if sid == "" || seen[sid] {
			return h.fail("process-doc-roles-parallel", fmt.Errorf("role %s session %q", role, sid))
		}
		seen[sid] = true
	}
	code, data, _ = h.request(http.MethodGet, "/api/code/sessions", nil)
	for _, role := range []string{"po", "dev"} {
		if code != http.StatusOK || strings.Contains(string(data), run.Roles[role].SessionID) {
			return h.fail("process-doc-roles-parallel", fmt.Errorf("role session %s listed", role))
		}
	}
	check := "cd /root/workspace && for f in requirements architecture ux-design qa-report; do test -s " + run.FeatureDir + "/$f.md || echo MIS\"\"SING-$f; done; echo ARTIFACTS-\"\"DONE"
	if out, err := h.termExec(s.ID, check, "ARTIFACTS-DONE", 30*time.Second); err != nil || strings.Contains(out, "MISSING-") {
		return h.fail("process-doc-roles-parallel", fmt.Errorf("documents in the main container: %s %v", out, err))
	}
	h.pass("process-doc-roles-parallel")

	if len(run.Refusals) == 0 || !strings.Contains(run.Refusals[0].Reason, "No development work without a requirement") || run.Refusals[0].Rule != "rules[0].requires" {
		return h.fail("process-rule-refusal", fmt.Errorf("refusals %+v", run.Refusals))
	}
	h.pass("process-rule-refusal")
	if !strings.HasPrefix(run.FeatureDir, "specs/features/") {
		return h.fail("process-docs-folder-setting", fmt.Errorf("feature dir %q does not use the project folder", run.FeatureDir))
	}
	h.pass("process-docs-folder-setting")

	c1, c2 := run.item("CLAR-1"), run.item("CLAR-2")
	if c1 == nil || c2 == nil || c1.Owner != "po" || c2.Owner != "ux" || c1.Parent != "CODE-1" || c1.Answer == "" || c2.Answer == "" {
		return h.fail("process-clarification-fanout", fmt.Errorf("clarifications %+v %+v", c1, c2))
	}
	devMsgs, err := h.sessionMessages(run.Roles["dev"].SessionID)
	if err != nil || !strings.Contains(strings.Join(devMsgs, "\n"), "Answer: "+c1.Answer) {
		return h.fail("process-clarification-fanout", fmt.Errorf("answers not handed back: %v %v", devMsgs, err))
	}
	h.pass("process-clarification-fanout")

	bug := run.item("BUG-1")
	devHandoffs := run.handoffsFor("dev")
	if bug == nil || bug.Owner != "dev" || bug.Status != "done" || len(devHandoffs) != 3 || run.Roles["dev"].Turns != 3 {
		return h.fail("process-qa-bug-same-dev", fmt.Errorf("bug %+v dev handoffs %d", bug, len(devHandoffs)))
	}
	handoffMsgs := 0
	for _, m := range devMsgs {
		if strings.HasPrefix(m, "user: **Orchestrator → Developer**") {
			handoffMsgs++
		}
	}
	if handoffMsgs != 3 {
		return h.fail("process-qa-bug-same-dev", fmt.Errorf("one Developer session should hold 3 handoffs, got %d", handoffMsgs))
	}
	h.pass("process-qa-bug-same-dev")

	var gate bool
	for _, r := range run.Refusals {
		if strings.Contains(r.Reason, "no review after the last change") {
			gate = true
		}
	}
	if !gate || run.Branch != "astonish/"+run.Feature || run.PRURL == "" {
		return h.fail("process-deliver-gate-then-pr", fmt.Errorf("gate %v branch %q pr %q", gate, run.Branch, run.PRURL))
	}
	if n, err := fakeGitHubPulls(p.CloneURL); err != nil || n != 1 {
		return h.fail("process-deliver-gate-then-pr", fmt.Errorf("pulls=%d %v", n, err))
	}
	h.pass("process-deliver-gate-then-pr")

	mainMsgs, _ := h.sessionMessages(s.ID)
	for _, role := range []string{"po", "architect", "ux", "dev", "qa"} {
		msgs, err := h.sessionMessages(run.Roles[role].SessionID)
		if err != nil || len(msgs) == 0 {
			return h.fail("process-role-isolation", fmt.Errorf("%s history: %v", role, err))
		}
		for _, m := range msgs {
			if strings.Contains(m, "**New request**") || strings.Contains(m, "**Reports**") || strings.Contains(m, "process_assign") {
				return h.fail("process-role-isolation", fmt.Errorf("%s saw the Orchestrator conversation: %q", role, m))
			}
		}
	}
	if !strings.Contains(strings.Join(mainMsgs, "\n"), "**Reports**") {
		return h.fail("process-role-isolation", fmt.Errorf("main history lacks reports"))
	}
	h.pass("process-role-isolation")

	// A follow-up to the Orchestrator: a bug goes straight to the Developer.
	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s.ID+"/process/input", map[string]string{"text": "Spaces in coupon codes are rejected"}); code != http.StatusOK {
		return h.fail("process-followup-bug-direct", fmt.Errorf("input: HTTP %d %s", code, data))
	}
	run2, err := h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" && r.item("BUG-2") != nil })
	if err != nil {
		return h.fail("process-followup-bug-direct", err)
	}
	if b := run2.item("BUG-2"); b.Status != "done" || run2.Roles["dev"].SessionID != run.Roles["dev"].SessionID || run2.Roles["dev"].Turns != 4 {
		return h.fail("process-followup-bug-direct", fmt.Errorf("bug %+v dev %+v", b, run2.Roles["dev"]))
	}
	for _, r := range run2.Refusals[len(run.Refusals):] {
		if strings.Contains(r.Reason, "BUG-2") {
			return h.fail("process-followup-bug-direct", fmt.Errorf("follow-up bug refused: %s", r.Reason))
		}
	}
	h.pass("process-followup-bug-direct")

	// Pause while document roles work, then resume.
	code, data = h.startProcess(s.ID, map[string]any{"request": "Show the coupon total on the receipt page", "scripted": true, "gates": "off", "script": pauseScript})
	if code != http.StatusAccepted {
		return h.fail("process-pause-resume", fmt.Errorf("start: HTTP %d %s", code, data))
	}
	if _, err := h.waitProcess(s.ID, 60*time.Second, func(r *smokeProcessRun) bool { return len(r.Handoffs) > 0 }); err != nil {
		return h.fail("process-pause-resume", err)
	}
	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s.ID+"/pause", nil); code != http.StatusOK {
		return h.fail("process-pause-resume", fmt.Errorf("pause: HTTP %d %s", code, data))
	}
	v, err := h.getProcess(s.ID)
	if err != nil || v.Run == nil || v.Run.Status != "paused" {
		return h.fail("process-pause-resume", fmt.Errorf("after pause: %+v %v", v, err))
	}
	if code, data := h.request2(http.MethodPost, "/api/code/sessions/"+s.ID+"/resume", nil); code != http.StatusOK {
		return h.fail("process-pause-resume", fmt.Errorf("resume: HTTP %d %s", code, data))
	}
	run3, err := h.waitProcess(s.ID, 240*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail("process-pause-resume", err)
	}
	if run3.Feature != run.Feature || run3.Roles["dev"].SessionID != run.Roles["dev"].SessionID {
		return h.fail("process-pause-resume", fmt.Errorf("feature %q dev %+v", run3.Feature, run3.Roles["dev"]))
	}
	if v, _ := h.getProcess(s.ID); v == nil || len(v.History) != 1 {
		return h.fail("process-pause-resume", fmt.Errorf("history %+v", v))
	}
	h.pass("process-pause-resume")
	h.pass("process-errors")

	// A standalone session: delivered in the sandbox, no PR.
	alone, err := h.createSession("process standalone")
	if err != nil {
		return h.fail("process-standalone-in-sandbox", err)
	}
	defer func() { _, _ = h.deleteSession(alone.ID) }()
	if err := h.waitRunning(alone.ID, 180*time.Second); err != nil {
		return h.fail("process-standalone-in-sandbox", err)
	}
	code, data = h.startProcess(alone.ID, map[string]any{"request": "Add a settings page", "scripted": true, "gates": "off"})
	if code != http.StatusAccepted {
		return h.fail("process-standalone-in-sandbox", fmt.Errorf("HTTP %d %s", code, data))
	}
	run4, err := h.waitProcess(alone.ID, 240*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail("process-standalone-in-sandbox", err)
	}
	if run4.PRURL != "" || run4.Branch != "" || !run4.Standalone {
		return h.fail("process-standalone-in-sandbox", fmt.Errorf("%+v", run4))
	}
	if out, err := h.termExec(alone.ID, "cd /root/workspace && test -s "+run4.FeatureDir+"/requirements.md && echo STANDALONE-\"\"OK", "STANDALONE-OK", 30*time.Second); err != nil {
		return h.fail("process-standalone-in-sandbox", fmt.Errorf("%s %v", out, err))
	}
	h.pass("process-standalone-in-sandbox")

	if err := h.processCustomPack(); err != nil {
		return err
	}

	if os.Getenv("ASTONISH_CC_LLM") != "1" {
		h.skip("process-llm-feature", "ASTONISH_CC_LLM not set")
		return nil
	}
	return h.processLLM(p.ID)
}

// pauseScript is a short run for the pause/resume check. Requirements from
// the earlier delivery satisfy the rules, so code may follow the documents
// of this request directly.
var pauseScript = json.RawMessage(`[
  {"op":"create","label":"req","kind":"REQ","title":"Requirements update"},
  {"op":"create","label":"arch","kind":"ARCH","title":"Architecture update"},
  {"op":"assign","role":"po","items":["req"],"text":"Update the requirements.","report":{"status":"done","summary":"updated"}},
  {"op":"assign","role":"architect","items":["arch"],"text":"Update the design.","report":{"status":"done","summary":"updated"}},
  {"op":"wait"},
  {"op":"create","label":"code","kind":"CODE","title":"Show the total"},
  {"op":"assign","role":"dev","items":["code"],"text":"Implement it.","report":{"status":"done","summary":"done"}},
  {"op":"wait"},
  {"op":"create","label":"rev","kind":"REV","title":"Review","parent":"code"},
  {"op":"assign","role":"qa","items":["rev"],"text":"Review it.","report":{"status":"done","summary":"ok","verdict":"approved"}},
  {"op":"wait"},
  {"op":"deliver","text":"receipt total"}
]`)

// twoRoleScript drives the test-only two-role pack.
var twoRoleScript = json.RawMessage(`[
  {"op":"create","label":"d","kind":"DRAFT","title":"First draft"},
  {"op":"create","label":"c","kind":"CHECK","title":"Check the draft","parent":"d"},
  {"op":"expect_deliver_refused","expect":"nothing to deliver"},
  {"op":"expect_refusal","role":"reviewer","items":["c"],"expect":"Nothing to check without a draft"},
  {"op":"assign","role":"writer","items":["d"],"text":"Write it.","report":{"status":"done","summary":"drafted"}},
  {"op":"wait"},
  {"op":"assign","role":"reviewer","items":["c"],"text":"Check it.","report":{"status":"findings","summary":"too long","verdict":"changes_requested","findings":[{"title":"Too long"}]}},
  {"op":"wait"},
  {"op":"expect_deliver_refused","expect":"DRAFT-2 is open"},
  {"op":"assign","role":"writer","items":["DRAFT-2"],"text":"Shorten it.","report":{"status":"done","summary":"shortened"}},
  {"op":"wait"},
  {"op":"create","label":"c2","kind":"CHECK","title":"Check again","parent":"DRAFT-2"},
  {"op":"assign","role":"reviewer","items":["c2"],"text":"Check it.","report":{"status":"done","summary":"good","verdict":"approved"}},
  {"op":"wait"},
  {"op":"deliver","text":"done"}
]`)

// processCustomPack runs the test-only two-role pack (loaded through
// ASTONISH_CODE_PROCESS_EXTRA_PACKS): nothing about it is built in.
func (h *harness) processCustomPack() error {
	if os.Getenv("ASTONISH_CODE_PROCESS_EXTRA_PACKS") == "" {
		h.skip("process-custom-pack", "ASTONISH_CODE_PROCESS_EXTRA_PACKS not set")
		return nil
	}
	s, err := h.createSession("process custom pack")
	if err != nil {
		return h.fail("process-custom-pack", err)
	}
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("process-custom-pack", err)
	}
	code, data := h.startProcess(s.ID, map[string]any{"request": "Write a haiku about coupons", "scripted": true, "gates": "off", "packId": "two-role", "script": twoRoleScript})
	if code != http.StatusAccepted {
		return h.fail("process-custom-pack", fmt.Errorf("HTTP %d %s", code, data))
	}
	run, err := h.waitProcess(s.ID, 180*time.Second, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail("process-custom-pack", err)
	}
	var names []string
	for _, r := range run.Pack.Roles {
		names = append(names, r.Name)
	}
	if run.Pack.ID != "two-role" || strings.Join(names, ",") != "Writer,Reviewer" || len(run.Roles) != 2 ||
		run.Roles["writer"].Turns != 2 || run.item("DRAFT-2") == nil || len(run.Refusals) < 3 {
		return h.fail("process-custom-pack", fmt.Errorf("run %+v", run))
	}
	h.pass("process-custom-pack")
	return nil
}

// processLLM runs one unscripted feature request through the real
// Orchestrator and role agents.
func (h *harness) processLLM(projectID string) error {
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+projectID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail("process-llm-feature", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	defer func() { _, _ = h.deleteSession(s.ID) }()
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("process-llm-feature", err)
	}
	if code, data := h.startProcess(s.ID, map[string]any{"request": "Add a footer with the text 'Powered by Astonish' to index.html", "track": "feature"}); code != http.StatusAccepted {
		return h.fail("process-llm-feature", fmt.Errorf("HTTP %d %s", code, data))
	}
	// The real Orchestrator's run stops at the approval gates; approve them
	// like a user on the card.
	approveCtx, stopApprove := context.WithCancel(context.Background())
	defer stopApprove()
	go h.autoApprove(approveCtx, s.ID)
	run, err := h.waitProcess(s.ID, 60*time.Minute, func(r *smokeProcessRun) bool { return r.Status == "delivered" })
	if err != nil {
		return h.fail("process-llm-feature", err)
	}
	if run.PRURL == "" {
		return h.fail("process-llm-feature", fmt.Errorf("no PR: %+v", run))
	}
	h.pass("process-llm-feature")
	return nil
}

// request2 is request without the transport error.
func (h *harness) request2(method, path string, body any) (int, string) {
	code, data, _ := h.request(method, path, body)
	return code, string(data)
}

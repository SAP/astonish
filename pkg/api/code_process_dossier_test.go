package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

func dossierTestRun(t *testing.T) *process.Run {
	t.Helper()
	p, err := process.Builtin(process.DefaultPackID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	run := process.NewRun(p, "r1", "Add a coupon field", "feature", nil, "coupon", now)
	run.GatesOff = true
	run.FeatureDir = "docs/coupon"
	req, _ := run.CreateItem("REQ", "Requirements", "", "", "", now)
	h, err := run.Assign("po", []string{req.ID}, "write", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.StartHandoff(h.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := run.ApplyReport(h.ID, process.Report{Status: process.ReportDone, Summary: "Requirements written."}, now); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestCodeBuildTranscript(t *testing.T) {
	msgs := []StudioMessage{
		{Type: "user", Content: "[2026-03-20 14:30:05 UTC]\nAdd dark mode"},
		{Type: "tool_call", ToolName: "read_file"},
		{Type: "agent", Content: "I added a ThemeToggle."},
		{Type: "agent", Content: "  "},
		{Type: "user", Content: "Also the settings page"},
	}
	text, last, ok := codeBuildTranscript(msgs, nil)
	if !ok || last != "Also the settings page" {
		t.Fatalf("ok %v last %q", ok, last)
	}
	want := "**User:** Add dark mode\n\n**Assistant:** I added a ThemeToggle.\n\n**User:** Also the settings page"
	if text != want {
		t.Fatalf("transcript %q", text)
	}
	if strings.Contains(text, "read_file") || strings.Contains(text, "2026-03-20") {
		t.Fatal("tool or timestamp kept")
	}
	// A long history keeps the newest messages, each clipped.
	var long []StudioMessage
	for i := 0; i < 40; i++ {
		long = append(long, StudioMessage{Type: "user", Content: strings.Repeat("x", 5000)})
	}
	long = append(long, StudioMessage{Type: "user", Content: "newest"})
	text, last, ok = codeBuildTranscript(long, nil)
	if !ok || last != "newest" || !strings.HasPrefix(text, "(earlier messages omitted)") || !strings.HasSuffix(text, "**User:** newest") {
		t.Fatalf("long transcript ok=%v last=%q prefix=%q", ok, last, text[:40])
	}
	if len(text) > codeConversationMax+64 {
		t.Fatalf("transcript too long: %d", len(text))
	}
	if _, _, ok := codeBuildTranscript([]StudioMessage{{Type: "agent", Content: "hi"}}, nil); ok {
		t.Fatal("no user message is ok")
	}
}

func TestCodeOrchestratorMessageConversation(t *testing.T) {
	run := dossierTestRun(t)
	run.OrchPending = true
	if m := codeOrchestratorMessage(run); strings.Contains(m, "Conversation so far") {
		t.Fatalf("conversation section without a conversation: %s", m)
	}
	run.Conversation = "**User:** Add dark mode"
	m := codeOrchestratorMessage(run)
	if !strings.HasPrefix(m, "**New request**") || !strings.Contains(m, "**Conversation so far**") || !strings.Contains(m, "Add dark mode") {
		t.Fatalf("message %s", m)
	}
	run.OrchPending = false
	if strings.Contains(codeOrchestratorMessage(run), "Add dark mode") {
		t.Fatal("conversation repeated in a later turn")
	}
}

func TestCodeRunPRBodyIncludesDossier(t *testing.T) {
	run := dossierTestRun(t)
	body := codeRunPRBody(run)
	for _, want := range []string{"Add a coupon field", "Delivered by a", "Work items:", "## Delivery dossier", "Delivery 1", "### What was done"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body lacks %q:\n%s", want, body)
		}
	}
}

func TestCodeProcessViewCarriesDossier(t *testing.T) {
	run := dossierTestRun(t)
	run.Conversation = "SECRET-CONV transcript"
	run.DeliverRequested = true // delivery rules are covered in pkg/process
	if err := run.MarkDelivered("", time.Now()); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(run)
	rec := &store.CodeProcessRecord{History: []json.RawMessage{raw}}
	v := codeProcessViewOf(rec, run, true, nil)
	if v.Run.Dossier == nil || v.Run.Dossier.Delivery != 1 || !v.Run.FromConversation {
		t.Fatalf("run view %+v", v.Run)
	}
	if len(v.History) != 1 || v.History[0].Dossier == nil || v.History[0].Dossier.Delivery != 1 {
		t.Fatalf("history %+v", v.History)
	}
	out, _ := json.Marshal(v)
	if strings.Contains(string(out), "SECRET-CONV") {
		t.Fatal("the view leaks the transcript")
	}
}

func TestTeamHandoffMessageNeverIncludesConversation(t *testing.T) {
	run := dossierTestRun(t)
	run.Conversation = "SECRET-CONV"
	code, _ := run.CreateItem("CODE", "Implement", "", "", "", time.Now())
	h, err := run.Assign("dev", []string{code.ID}, "go", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	team := codeTeam{e: &codeProcessEnv{}}
	if strings.Contains(team.HandoffMessage(run, &h), "SECRET-CONV") {
		t.Fatal("handoff message carries the conversation")
	}
	if strings.Contains(team.RoleSystemContext(run, run.Pack.Role("dev")), "SECRET-CONV") {
		t.Fatal("role context carries the conversation")
	}
}

func TestCodeBuildTranscriptRedactsCredentials(t *testing.T) {
	red := credentials.NewRedactor()
	red.AddSecret("gh", "ghp_SECRETVALUE123456")
	msgs := []StudioMessage{
		{Type: "user", Content: "use token ghp_SECRETVALUE123456 for the API"},
		{Type: "agent", Content: "ok, ghp_SECRETVALUE123456 noted"},
	}
	text, last, ok := codeBuildTranscript(msgs, red)
	if !ok || strings.Contains(text, "ghp_SECRETVALUE123456") || strings.Contains(last, "ghp_SECRETVALUE123456") {
		t.Fatalf("secret kept: %q / %q", text, last)
	}
}

func TestCodeRunPRBodyFitsGitHubLimit(t *testing.T) {
	run := dossierTestRun(t)
	run.Request = strings.Repeat("é", 8000)
	long := strings.Repeat("ü", 400)
	for i := 0; i < 150; i++ {
		run.Items = append(run.Items, process.Item{ID: fmt.Sprintf("CODE-%d", i+10), Kind: "CODE", Title: long, Owner: "dev", Status: process.ItemDone, DoneSeq: i + 10})
		run.Handoffs = append(run.Handoffs, process.Handoff{ID: fmt.Sprintf("H-%d", i+10), Role: "dev", Items: []string{fmt.Sprintf("CODE-%d", i+10)}, Status: process.HandoffDone,
			Report: &process.Report{Status: process.ReportDone, Summary: long}})
	}
	body := codeRunPRBody(run)
	if len(body) >= codePRBodyMax || len(body) > codeRunPRBodyMax {
		t.Fatalf("body is %d bytes", len(body))
	}
	if !strings.Contains(body, "## Delivery dossier") || !strings.Contains(body, "Process tab") {
		t.Fatalf("shortened dossier missing:\n%s", body[len(body)-600:])
	}
}

// codeStartEnv is a running standalone session with a seeded conversation,
// for start-handler tests (scripted runs; the driver is not exercised).
func codeStartEnv(t *testing.T) (*codeTestEnv, string) {
	t.Helper()
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "1")
	env := newCodeTestEnv(t, true)
	ps := newMemCodeProjects()
	codeProjectStoreOverride = ps
	t.Cleanup(func() { codeProjectStoreOverride = nil })
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", map[string]string{"title": "x"}))
	waitCodeSessionReady(t, env, s.ID)
	return env, s.ID
}

func TestCodeProcessStartFromConversation(t *testing.T) {
	env, sid := codeStartEnv(t)
	start := func(body map[string]any) *httptest.ResponseRecorder {
		body["scripted"], body["gates"], body["script"] = true, "off", json.RawMessage(`[{"op":"wait"}]`)
		return env.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/process", body)
	}
	if rec := start(map[string]any{"fromConversation": true}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no conversation") {
		t.Fatalf("no messages = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/process", map[string]any{"scripted": true}); rec.Code != http.StatusBadRequest {
		t.Fatalf("no request without fromConversation = %d", rec.Code)
	}
	for _, m := range [][2]string{{"user", "Add dark mode"}, {"model", "Done: ThemeToggle."}, {"user", "Also the settings page"}} {
		if rec := env.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/_message", map[string]string{"role": m[0], "text": m[1]}); rec.Code != http.StatusNoContent {
			t.Fatalf("seed = %d %s", rec.Code, rec.Body.String())
		}
	}
	// Another user cannot take over this session's conversation.
	req := httptest.NewRequest(http.MethodPost, "/api/code/sessions/"+sid+"/process", strings.NewReader(`{"fromConversation":true}`))
	req = req.WithContext(WithPlatformUser(req.Context(), &PlatformUser{ID: "intruder", OrgSlug: "o", TeamSlug: "t"}))
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
		t.Fatalf("foreign start = %d %s", rec.Code, rec.Body.String())
	}
	if rec := start(map[string]any{"fromConversation": true}); rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	run, _, err := codeLoadRun(t.Context(), codeProjectStoreOverride, sid)
	if err != nil || run == nil {
		t.Fatal(err)
	}
	if run.Request != "Also the settings page" || !run.FromConversation || !strings.Contains(run.Conversation, "ThemeToggle") {
		t.Fatalf("request %q from %v conversation %q", run.Request, run.FromConversation, run.Conversation)
	}
}

func TestCodeProcessStartFromConversationNoteWins(t *testing.T) {
	env, sid := codeStartEnv(t)
	env.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/_message", map[string]string{"role": "user", "text": "Add dark mode"})
	rec := env.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/process", map[string]any{"fromConversation": true, "request": "Only the toggle",
		"scripted": true, "gates": "off", "script": json.RawMessage(`[{"op":"wait"}]`)})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	run, _, _ := codeLoadRun(t.Context(), codeProjectStoreOverride, sid)
	if run == nil || run.Request != "Only the toggle" || !strings.Contains(run.Conversation, "Add dark mode") {
		t.Fatalf("run %+v", run)
	}
}

// The Orchestrator sees blocking findings as findings and minor ones as "no
// fix needed", so it does not schedule fix work for a nit.
func TestCodeOrchestratorMessageFindingSeverity(t *testing.T) {
	run := dossierTestRun(t)
	run.Handoffs[len(run.Handoffs)-1].Report.Findings = []process.Finding{
		{Title: "crash on empty title"},
		{Title: "rename helper", Severity: process.SeverityMinor},
	}
	m := codeOrchestratorMessage(run)
	if !strings.Contains(m, "\n  finding: crash on empty title") {
		t.Fatalf("blocking finding missing: %s", m)
	}
	if !strings.Contains(m, "\n  minor finding (no fix needed): rename helper") || strings.Contains(m, "\n  finding: rename helper") {
		t.Fatalf("minor finding not marked: %s", m)
	}
}

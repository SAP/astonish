package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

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
	text, last, ok := codeBuildTranscript(msgs)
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
	text, last, ok = codeBuildTranscript(long)
	if !ok || last != "newest" || !strings.HasPrefix(text, "(earlier messages omitted)") || !strings.HasSuffix(text, "**User:** newest") {
		t.Fatalf("long transcript ok=%v last=%q prefix=%q", ok, last, text[:40])
	}
	if len(text) > codeConversationMax+64 {
		t.Fatalf("transcript too long: %d", len(text))
	}
	if _, _, ok := codeBuildTranscript([]StudioMessage{{Type: "agent", Content: "hi"}}); ok {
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

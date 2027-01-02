package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
)

const testTutorialScriptMD = `# Tutorial: Open Studio
## Scene: hook — Hook
Voiceover: "Welcome to Studio."
Visual: avatar — Presenter
## Scene: open_studio — Open
Voiceover: "Click the Studio link."
Visual: screen — Click Studio
Duration: 4s
Steps:
- Highlight the Studio nav link
- Click Studio
`

func TestTutorialApproveSavesScript(t *testing.T) {
	chatAgent := &agent.ChatAgent{}
	chatAgent.SetPendingTutorialBlueprint("sess-1", &agent.TutorialBlueprintPending{
		Markdown: testTutorialScriptMD,
		Title:    "Open Studio",
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/studio/chat", nil)
	var flusher http.Flusher // nil is fine for SendSSE

	handled, rewrite := handleTutorialBlueprintIntent(
		req, rec, flusher, chatAgent, nil, "user1", "sess-1", "__tutorial_blueprint_approve__",
	)
	if handled {
		t.Fatal("approve should fall through to ChatRunner (handled=false)")
	}
	if rewrite == "" {
		t.Fatal("expected rewriteMsg with the approved script")
	}
	for _, want := range []string{
		"Approve & generate",
		"RECORDING CHECKLIST",
		"save_tutorial_script",
		"tutorial-open-studio",
		"Dry-run",
		"browser_start_recording",
		"browser_highlight",
		"animate_cursor",
		"browser_stop_recording",
		"never film error or empty pages",
		"save_tutorial_manifest",
		"```markdown",
		"## Scene: open_studio",
	} {
		if !strings.Contains(rewrite, want) {
			t.Fatalf("rewriteMsg missing %q:\n%s", want, rewrite)
		}
	}
	for _, banned := range []string{"validate_drill", "save_drill", "run" + "_drill", "drill_yaml"} {
		if strings.Contains(rewrite, banned) {
			t.Fatalf("rewriteMsg must not mention %q:\n%s", banned, rewrite)
		}
	}
	if chatAgent.HasPendingTutorialBlueprint("sess-1") {
		t.Fatal("pending blueprint should be cleared after approve")
	}
	if !chatAgent.HasTutorialBlueprintApproved("sess-1") {
		t.Fatal("approve should mark session blueprint as approved")
	}
	if got, want := chatAgent.ApprovedTutorialScript("sess-1"), agent.CanonicalTutorialScript(testTutorialScriptMD); got != want {
		t.Fatalf("approved script = %q, want the canonical approved script %q", got, want)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "tutorial_blueprint_approved") {
		t.Fatalf("expected tutorial_blueprint_approved SSE, got:\n%s", body)
	}
	if !strings.Contains(body, "script_markdown") || !strings.Contains(body, "Recording screen scenes next") {
		t.Fatalf("approved payload should carry the markdown script, got:\n%s", body)
	}
	if strings.Contains(body, "drill_yaml") || strings.Contains(body, "blueprint_yaml") {
		t.Fatalf("approved payload must not carry drill/blueprint YAML, got:\n%s", body)
	}
	if strings.Contains(body, "event: done") {
		t.Fatal("approve must not emit done before ChatRunner")
	}
	if strings.Contains(body, "event: text") {
		t.Fatal("approve must not dump the script as model text")
	}
}

func TestHandleTutorialBlueprintIntent_ApproveNoPending(t *testing.T) {
	chatAgent := &agent.ChatAgent{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/studio/chat", nil)

	handled, rewrite := handleTutorialBlueprintIntent(
		req, rec, nil, chatAgent, nil, "user1", "sess-2", "__tutorial_blueprint_approve__",
	)
	if !handled {
		t.Fatal("expected handled=true when no pending blueprint")
	}
	if rewrite != "" {
		t.Fatalf("expected empty rewrite, got %q", rewrite)
	}
	if !strings.Contains(rec.Body.String(), "No pending tutorial blueprint") {
		t.Fatalf("expected error SSE, got:\n%s", rec.Body.String())
	}
}

func TestHandleTutorialBlueprintIntent_Cancel(t *testing.T) {
	chatAgent := &agent.ChatAgent{}
	chatAgent.SetPendingTutorialBlueprint("sess-3", &agent.TutorialBlueprintPending{
		Markdown: testTutorialScriptMD,
		Title:    "Open Studio",
	})
	chatAgent.MarkTutorialBlueprintApproved("sess-3", testTutorialScriptMD)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/studio/chat", nil)

	handled, rewrite := handleTutorialBlueprintIntent(
		req, rec, nil, chatAgent, nil, "user1", "sess-3", "__tutorial_blueprint_cancel__",
	)
	if !handled {
		t.Fatal("cancel should fully handle the request")
	}
	if rewrite != "" {
		t.Fatalf("expected empty rewrite, got %q", rewrite)
	}
	if chatAgent.HasPendingTutorialBlueprint("sess-3") {
		t.Fatal("pending should be cleared on cancel")
	}
	if chatAgent.HasTutorialBlueprintApproved("sess-3") {
		t.Fatal("cancel should clear approved blueprint flag")
	}
	body := rec.Body.String()
	if !strings.Contains(body, "cancelled") {
		t.Fatalf("expected cancel text, got:\n%s", body)
	}
	if !strings.Contains(body, "event: done") {
		t.Fatal("cancel should emit done")
	}
}

func TestHandleTutorialBlueprintIntent_ReviseFallsThrough(t *testing.T) {
	chatAgent := &agent.ChatAgent{}
	chatAgent.SetPendingTutorialBlueprint("sess-4", &agent.TutorialBlueprintPending{
		Markdown: testTutorialScriptMD, Title: "T",
	})
	handled, rewrite := handleTutorialBlueprintIntent(
		httptest.NewRequest(http.MethodPost, "/", nil),
		httptest.NewRecorder(), nil, chatAgent, nil, "u", "sess-4", "__tutorial_blueprint_revise__",
	)
	if handled || rewrite != "" {
		t.Fatalf("revise should fall through unchanged, got handled=%v rewrite=%q", handled, rewrite)
	}
	if !chatAgent.HasPendingTutorialBlueprint("sess-4") {
		t.Fatal("revise must keep pending blueprint")
	}
}

func TestHandleTutorialBlueprintIntent_ApproveInvalidScript(t *testing.T) {
	chatAgent := &agent.ChatAgent{}
	chatAgent.SetPendingTutorialBlueprint("sess-5", &agent.TutorialBlueprintPending{
		Markdown: "# Tutorial: Broken\n", Title: "Broken",
	})
	rec := httptest.NewRecorder()
	handled, rewrite := handleTutorialBlueprintIntent(
		httptest.NewRequest(http.MethodPost, "/", nil), rec, nil, chatAgent, nil, "u", "sess-5", "__tutorial_blueprint_approve__",
	)
	if !handled || rewrite != "" {
		t.Fatalf("invalid script should be handled with an error, got handled=%v rewrite=%q", handled, rewrite)
	}
	if chatAgent.HasTutorialBlueprintApproved("sess-5") || chatAgent.HasPendingTutorialBlueprint("sess-5") {
		t.Fatal("invalid script must not be approved and pending must be cleared")
	}
	if !strings.Contains(rec.Body.String(), "Failed to approve tutorial script") {
		t.Fatalf("expected error text, got:\n%s", rec.Body.String())
	}
}

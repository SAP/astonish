package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/SAP/astonish/pkg/tutorial"
	"google.golang.org/adk/session"
)

// handleTutorialBlueprintIntent processes Approve / Cancel / Request-changes for
// a pending tutorial blueprint.
//
// Returns handled=true when the HTTP/SSE request is fully finished (cancel,
// errors). On successful Approve it returns handled=false and a rewriteMsg so
// the chat handler can fall through into ChatRunner with the approved script
// and a recording checklist.
func handleTutorialBlueprintIntent(
	r *http.Request,
	w http.ResponseWriter,
	flusher http.Flusher,
	chatAgent *agent.ChatAgent,
	sessionService session.Service,
	userID, sessionID, msg string,
) (handled bool, rewriteMsg string) {
	trimmed := strings.TrimSpace(msg)

	switch {
	case trimmed == "__tutorial_blueprint_approve__":
		pending := chatAgent.GetPendingTutorialBlueprint(sessionID)
		if pending == nil {
			SendSSE(w, flusher, "error", map[string]interface{}{"error": "No pending tutorial blueprint"})
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return true, ""
		}
		script, verrs, err := tools.ParseTutorialScript(pending.Markdown)
		if err == nil && len(verrs) > 0 {
			err = fmt.Errorf("%s", strings.Join(verrs, "; "))
		}
		if err != nil {
			chatAgent.CancelPendingTutorialBlueprint(sessionID)
			errText := fmt.Sprintf("Failed to approve tutorial script: %v", err)
			SendSSE(w, flusher, "text", map[string]interface{}{"text": errText})
			persistSessionMessage(r.Context(), sessionService, userID, sessionID, "model", errText, "")
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return true, ""
		}
		scriptMD := tutorial.RenderScriptMarkdown(script)
		// Record the approved script before clearing pending so
		// save_tutorial_script (which must save exactly this script) and
		// save_tutorial_manifest can proceed.
		chatAgent.MarkTutorialBlueprintApproved(sessionID, scriptMD)
		chatAgent.CancelPendingTutorialBlueprint(sessionID)
		payload := map[string]any{
			"title":           script.Title,
			"script_markdown": scriptMD,
			"message":         "Approved. Recording screen scenes next.",
		}
		SendSSE(w, flusher, "tutorial_blueprint_approved", payload)
		persistTutorialBlueprintApproved(r.Context(), sessionService, userID, sessionID, payload)

		// Fall through into ChatRunner: one user turn carries the approved
		// script + recording checklist (no giant model dump, no early done).
		rewriteMsg = fmt.Sprintf(
			"Approve & generate\n\n"+
				"Tutorial script %q approved (%d screen scene(s) of %d).\n\n"+
				"RECORDING CHECKLIST (do in order):\n"+
				"1. save_tutorial_script with the approved script_markdown below, unchanged (default skill %q; "+
				"a numbered name is used if that one is taken). status \"unavailable\" is fine — continue.\n"+
				"2. Dry-run each screen scene WITHOUT recording: reach it via sidebar/nav clicks, "+
				"perform the reveal interaction, browser_snapshot + browser_take_screenshot, and confirm "+
				"key content is loaded — not \"Failed to load\" / empty / error banners.\n"+
				"3. Warm-up (unrecorded): browser_navigate to the app home, then browser_fullscreen(enabled:true).\n"+
				"4. Per screen scene, in script order: browser_snapshot first — if it shows an error or "+
				"empty page, STOP and report (never film error or empty pages); "+
				"browser_start_recording(filename=\"<scene id>.mp4\") → browser_highlight → "+
				"browser_click(animate_cursor:true) → browser_pause(hold_ms) → browser_stop_recording "+
				"(keep the returned path and duration).\n"+
				"5. save_tutorial_manifest(title, scenes) with ALL scenes (avatar/broll/screen) in script "+
				"order; screen scenes carry path + duration_seconds.\n\n"+
				"```markdown\n%s```",
			script.Title, script.ScreenCount(), len(script.Scenes), "tutorial-"+tutorial.Slug(script.Title), scriptMD,
		)
		return false, rewriteMsg

	case trimmed == "__tutorial_blueprint_cancel__":
		persistSessionMessage(r.Context(), sessionService, userID, sessionID, "user", "Cancel blueprint", "")
		chatAgent.ClearTutorialBlueprintApproved(sessionID)
		chatAgent.CancelPendingTutorialBlueprint(sessionID)
		responseText := "Tutorial blueprint review cancelled."
		SendSSE(w, flusher, "text", map[string]interface{}{"text": responseText})
		persistSessionMessage(r.Context(), sessionService, userID, sessionID, "model", responseText, "")
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return true, ""

	case trimmed == "__tutorial_blueprint_revise__":
		// Fall through to the agent with a clear revise prompt (keep pending).
		return false, ""

	default:
		// Natural language while a blueprint is pending: treat as revise feedback
		// unless it looks like an unrelated new request — keep pending and let agent run.
		return false, ""
	}
}

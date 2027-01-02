package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/provider/llmerror"
	"github.com/SAP/astonish/pkg/provider/usage"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tutorial"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

// SessionTitleSetter is a minimal interface for setting a session's title.
// Both *persistentsession.FileStore and store.SessionStore (pgSessionStore)
// satisfy this interface.
type SessionTitleSetter interface {
	SetSessionTitle(ctx context.Context, sessionID, title string) error
}

// SessionTitleChecker extends SessionTitleSetter with the ability to check
// whether a session already has a title. Used by the retry-on-subsequent-message
// logic to avoid redundant LLM calls.
type SessionTitleChecker interface {
	SessionTitleSetter
	GetSessionTitle(ctx context.Context, sessionID string) (string, error)
}

// titleThinkTagRe strips <think>/<thinking> blocks that some models emit in
// title-generation responses.
var titleThinkTagRe = regexp.MustCompile(`(?s)<(?:think|thinking)>.*?</(?:think|thinking)>`)

// userTimestampRe matches the timestamp prefix injected by NewTimestampedUserContent.
// Format: "[2026-03-20 14:30:05 UTC]\n"
var userTimestampRe = regexp.MustCompile(`^\[\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} \w+\]\n`)

// pendingDelegation holds buffered data from a delegate_tasks FunctionCall
// until the matching FunctionResponse arrives, so we can reconstruct a
// complete subtask_execution message.
type pendingDelegation struct {
	batchID      string
	messageIndex int
	tasks        []SubTaskInfoMsg // task plan from the call args
}

// SessionHistoryMessages returns the StudioMessage projection of a session's
// transcript, with the session plan overlaid. It is the same projection
// StudioSessionHandler serves for session detail, exported for local hosts
// (the desktop session child) that serve history without the Studio API.
func SessionHistoryMessages(s session.Session, redactor *credentials.Redactor) []StudioMessage {
	return overlaySessionPlan(eventsToMessages(s.Events(), redactor), s, redactor)
}

// approvalHistoryMessage returns the approval message of an event that
// carries an authorization prompt (awaiting_approval with its options).
func approvalHistoryMessage(event *session.Event, redactor *credentials.Redactor) (StudioMessage, bool) {
	delta := event.Actions.StateDelta
	if awaiting, _ := delta["awaiting_approval"].(bool); !awaiting {
		return StudioMessage{}, false
	}
	options := common.StringList(delta["approval_options"])
	if len(options) == 0 {
		return StudioMessage{}, false
	}
	msg := StudioMessage{Type: "approval", ApprovalOptions: options, ApprovalPaths: common.StringList(delta["approval_paths"])}
	if redactor != nil {
		for i, p := range msg.ApprovalPaths {
			msg.ApprovalPaths[i] = redactor.RedactNonUser(p, false)
		}
	}
	msg.ToolName, _ = delta["approval_tool"].(string)
	msg.ApprovalKind, _ = delta["approval_kind"].(string)
	if args, ok := delta["approval_args"].(map[string]any); ok && len(args) > 0 {
		if redactor != nil {
			args = redactor.RedactMap(args)
		}
		msg.ApprovalArgs = args
	}
	var text strings.Builder
	for _, part := range event.LLMResponse.Content.Parts {
		if part != nil && part.Text != "" && !part.Thought {
			text.WriteString(part.Text)
		}
	}
	msg.Content = text.String()
	if strings.Contains(msg.Content, "\x1b[") {
		// The terminal's pre-rendered ANSI approval box: not prose.
		msg.Content = ""
	}
	if redactor != nil {
		msg.Content = redactor.RedactNonUser(msg.Content, false)
	}
	return msg, true
}

// eventsToMessages transforms ADK session events into a flat message list for the frontend.
// An optional redactor is applied to all text parts and tool args/results to prevent
// credential exposure. This is the defense-in-depth layer: even if retroactive transcript
// redaction missed a secret, the UI will never display it in plaintext.
//
// delegate_tasks tool calls and their responses are reconstructed into
// subtask_execution messages that render as TaskPlanPanel in the frontend,
// preserving the task plan visualization for completed sessions.
func eventsToMessages(events session.Events, redactor *credentials.Redactor) []StudioMessage {
	return projectSessionMessages(events, redactor)
}

func projectSessionMessages(events session.Events, redactor *credentials.Redactor) []StudioMessage {
	type pendingPlanCall struct {
		name  string
		args  map[string]any
		index int
	}
	pendingPlans := make(map[string]pendingPlanCall)
	var messages []StudioMessage
	var lastInvocationID string // track invocation boundary for coalescing

	// Buffer delegate_tasks calls by their FunctionCall ID so we can match
	// them with the corresponding FunctionResponse. ADK function calls carry
	// a unique ID that the response echoes back.
	pendingDelegations := make(map[string]*pendingDelegation)

	// Buffer write_file/edit_file calls so we can emit inline artifact
	// messages when the corresponding FunctionResponse confirms success.
	type pendingWriteFile struct {
		path     string
		toolName string
	}
	pendingWriteFiles := make(map[string]pendingWriteFile)
	uiTools := newUIToolTracker()

	for i := range events.Len() {
		event := events.At(i)
		if snapshot, ok := decodePlanSnapshot(event.Actions.StateDelta[agent.PlanSnapshotStateKey]); ok {
			messages = overlayPlanSnapshot(messages, snapshot)
		}
		// Code Cloud setup checklist: its own state key and plan_id, so it
		// coexists with a real plan. Setup sessions never call announce_plan,
		// so it never replaces a snapshot-less plan message there.
		if snapshot, ok := decodeChecklistSnapshot(event.Actions.StateDelta[CodeSetupChecklistStateKey]); ok {
			messages = overlayPlanSnapshot(messages, redactPlanSnapshot(snapshot, redactor))
		}
		if agent.IsTurnContextEvent(event) || event.LLMResponse.Content == nil {
			continue
		}
		// A tool/folder authorization prompt: restore it as an approval
		// message (the card), not as the prompt's prose, so a reopened
		// session still offers the choice.
		if am, ok := approvalHistoryMessage(event, redactor); ok {
			am.InvocationID = event.InvocationID
			messages = append(messages, am)
			lastInvocationID = event.InvocationID
			continue
		}

		role := string(event.LLMResponse.Content.Role)
		eventInvID := event.InvocationID
		eventMessageStart := len(messages)

		for _, part := range event.LLMResponse.Content.Parts {
			if part.Text != "" {
				msgType := "agent"
				text := part.Text
				if isSyntheticRunError(event) {
					text = publicChatSyntheticErrorText(event)
				}
				if role == "user" {
					msgType = "user"
					// Strip the timestamp prefix injected by NewTimestampedUserContent.
					// Format: "[2026-03-20 14:30:05 UTC]\n<text>"
					text = agent.CleanUserText(text)
					if text == "" {
						continue
					}
				}

				// Check for structured distill messages (model only).
				// These are persisted with a special prefix marker and must
				// be reconstructed as their own message types, not coalesced.
				if role == "model" {
					// Report markers carry no on-screen chat bubble; their
					// effect is to flag matching artifacts as reports. Skip
					// the text entirely so it is neither rendered nor
					// coalesced into the surrounding agent prose.
					if tryParseReportMarkerMessage(text) {
						lastInvocationID = eventInvID
						continue
					}
					if dm := tryParseDistillMessage(text); dm != nil {
						messages = append(messages, *dm)
						lastInvocationID = eventInvID
						continue
					}
					if bm := tryParseTutorialBlueprintMessage(text); bm != nil {
						messages = append(messages, *bm)
						lastInvocationID = eventInvID
						continue
					}
					if sm := tryParseTutorialSceneSlideshowMessage(text); sm != nil {
						messages = append(messages, *sm)
						lastInvocationID = eventInvID
						continue
					}
					if am := tryParseAppPreviewMessage(text); am != nil {
						messages = append(messages, *am)
						lastInvocationID = eventInvID
						continue
					}
					if qm := tryParseChatQuestionMessage(text); qm != nil {
						messages = append(messages, *qm)
						lastInvocationID = eventInvID
						continue
					}
					if dm := tryParseDocsUpdateMessage(text); dm != nil {
						messages = append(messages, *dm)
						lastInvocationID = eventInvID
						continue
					}
					if fm := tryParseFlowOutputMessage(text); fm != nil {
						messages = append(messages, *fm)
						lastInvocationID = eventInvID
						continue
					}
				}

				// Defense-in-depth: redact any credential values from text
				// before sending to the frontend. This catches secrets in
				// agent responses that may have been persisted before the
				// credential was registered with the redactor. User-authored
				// text is exempt to avoid leaking credential names via
				// [REDACTED] markers when input coincidentally matches.
				if redactor != nil {
					text = redactor.RedactNonUser(text, role == "user")
				}
				// Coalesce with previous message of same type, but only within
				// the same invocation. Different invocations represent separate
				// user turns — merging across them produces garbled messages
				// (e.g. when multiple user messages have no model response between them).
				if len(messages) > 0 && eventInvID == lastInvocationID {
					last := &messages[len(messages)-1]
					if last.Type == msgType && last.ToolName == "" {
						last.Content += text
						continue
					}
				}
				messages = append(messages, StudioMessage{
					Type:    msgType,
					Content: text,
				})
				lastInvocationID = eventInvID
			}
			// Handle InlineData parts.
			// User: file attachments on the most recent user message.
			// Model: standalone image messages (e.g. Gemini image generation).
			if part.InlineData != nil {
				if role == "user" {
					att := AttachmentInfo{
						Filename: part.InlineData.DisplayName,
						MimeType: part.InlineData.MIMEType,
						Size:     len(part.InlineData.Data),
					}
					// Include base64 data for images (enables inline thumbnail display)
					if strings.HasPrefix(part.InlineData.MIMEType, "image/") {
						att.Data = base64.StdEncoding.EncodeToString(part.InlineData.Data)
					}
					// Attach to the most recent user message
					for i := len(messages) - 1; i >= 0; i-- {
						if messages[i].Type == "user" {
							messages[i].Attachments = append(messages[i].Attachments, att)
							break
						}
					}
				} else if strings.HasPrefix(part.InlineData.MIMEType, "image/") && len(part.InlineData.Data) > 0 {
					messages = append(messages, StudioMessage{
						Type:     "image",
						Data:     base64.StdEncoding.EncodeToString(part.InlineData.Data),
						MimeType: part.InlineData.MIMEType,
					})
				}
			}
			if part.FunctionCall != nil {
				identity := uiTools.call(part.FunctionCall)
				toolName := identity.name
				toolArgs := identity.args

				// Intercept delegate_tasks calls: buffer the task plan and
				// suppress the flat tool_call message. The matching
				// FunctionResponse below will produce a subtask_execution
				// message instead.
				if toolName == "delegate_tasks" {
					pd := extractDelegationPlan(toolArgs)
					pd.batchID = part.FunctionCall.ID
					pendingDelegations[part.FunctionCall.ID] = pd
					pd.messageIndex = len(messages)
					messages = append(messages, buildSubTaskExecutionMessage(pd, nil))
					continue
				}

				// Reserve the call position, but only accepted responses can
				// create a plan or mutate its execution state.
				if agent.IsPlanManagementTool(toolName) {
					pendingPlans[part.FunctionCall.ID] = pendingPlanCall{toolName, toolArgs, len(messages)}
					messages = append(messages, StudioMessage{Type: "plan_pending", ToolID: part.FunctionCall.ID})
					continue
				}

				// Buffer file mutations and load_file calls so the restored
				// chat emits the same Files-section artifact as live delivery.
				if toolName == "write_file" || toolName == "edit_file" || toolName == "load_file" {
					p := extractFilePath(toolName, toolArgs)
					if p != "" {
						pendingWriteFiles[part.FunctionCall.ID] = pendingWriteFile{
							path:     p,
							toolName: toolName,
						}
					}
				}

				if redactor != nil && toolArgs != nil {
					toolArgs = redactor.RedactMap(toolArgs)
				}
				messages = append(messages, StudioMessage{
					Type:     "tool_call",
					ToolName: toolName,
					ToolID:   part.FunctionCall.ID,
					ToolArgs: toolArgs,
				})
			}
			if part.FunctionResponse != nil {
				toolName := uiTools.response(part.FunctionResponse)

				// Intercept delegate_tasks responses: combine with the
				// buffered task plan to produce a subtask_execution message.
				if toolName == "delegate_tasks" {
					msg := buildSubTaskExecutionMessage(
						pendingDelegations[part.FunctionResponse.ID],
						part.FunctionResponse.Response,
					)
					if pd := pendingDelegations[part.FunctionResponse.ID]; pd != nil {
						messages[pd.messageIndex] = msg
					} else {
						messages = append(messages, msg)
					}
					delete(pendingDelegations, part.FunctionResponse.ID)
					continue
				}

				if agent.IsPlanManagementTool(toolName) {
					call, pending := pendingPlans[part.FunctionResponse.ID]
					resp := part.FunctionResponse.Response
					if s, ok := decodePlanSnapshot(resp["snapshot"]); ok {
						messages = overlayPlanSnapshot(messages, s)
					} else if resp["status"] == "ok" || resp["status"] == "announced" {
						if toolName == "announce_plan" && pending {
							messages[call.index] = buildPlanMessage(call.args)
						} else if toolName == "update_plan" {
							applyPlanStepUpdate(messages, map[string]any{"step": resp["step"], "status": resp["applied"]})
						}
					} else if pending {
						messages[call.index] = StudioMessage{Type: "tool_result", ToolName: toolName, ToolID: part.FunctionResponse.ID, ToolResult: resp}
					}
					status, _ := resp["status"].(string)
					accepted := status == "ok" || status == "announced" || status == "completed" || status == string(agent.PlanRevisionResultApplied) || status == string(agent.PlanRevisionResultProposed) || status == string(agent.PlanRevisionResultNoop)
					if !accepted {
						if pending && messages[call.index].Type != "plan" {
							messages[call.index] = StudioMessage{Type: "tool_result", ToolName: toolName, ToolID: part.FunctionResponse.ID, ToolResult: resp}
						} else {
							messages = append(messages, StudioMessage{Type: "tool_result", ToolName: toolName, ToolID: part.FunctionResponse.ID, ToolResult: resp})
						}
					} else if pending && messages[call.index].Type == "plan_pending" {
						messages[call.index].Type = "plan_hidden"
					}
					delete(pendingPlans, part.FunctionResponse.ID)
					continue
				}

				resp := part.FunctionResponse.Response
				if redactor != nil && resp != nil {
					resp = redactor.RedactMap(resp)
				}
				messages = append(messages, StudioMessage{
					Type:       "tool_result",
					ToolName:   toolName,
					ToolID:     part.FunctionResponse.ID,
					ToolResult: summarizeToolResult(resp),
				})

				// Emit an artifact message after a successful file mutation or
				// explicit load_file delivery to the Files section.
				if pw, ok := pendingWriteFiles[part.FunctionResponse.ID]; ok {
					delete(pendingWriteFiles, part.FunctionResponse.ID)
					if common.ToolResultSucceeded(part.FunctionResponse.Response, nil) {
						messages = append(messages, StudioMessage{
							Type:     "artifact",
							Content:  pw.path,
							ToolName: pw.toolName,
						})
					}
				}
			}
		}
		for i := eventMessageStart; i < len(messages); i++ {
			if messages[i].InvocationID == "" {
				messages[i].InvocationID = eventInvID
			}
		}
	}

	filtered := messages[:0]
	for _, msg := range messages {
		if redactor != nil {
			if msg.Snapshot != nil {
				clean := redactPlanSnapshot(*msg.Snapshot, redactor)
				msg.Snapshot = &clean
			}
			if msg.Type == "plan" {
				msg.Goal = redactor.RedactNonUser(msg.Goal, false)
				for i := range msg.Steps {
					msg.Steps[i].Description = redactor.RedactNonUser(msg.Steps[i].Description, false)
					msg.Steps[i].Name = redactor.RedactNonUser(msg.Steps[i].Name, false)
				}
			}
			if result, ok := msg.ToolResult.(map[string]any); ok {
				msg.ToolResult = redactor.RedactMap(result)
			}
		}
		if msg.Type != "plan_hidden" && msg.Type != "plan_pending" {
			filtered = append(filtered, msg)
		}
	}
	messages = filtered

	return injectTutorialSceneSlideshows(messages, events)
}

// extractDelegationPlan parses the task plan from a delegate_tasks FunctionCall args map.
func extractDelegationPlan(args map[string]any) *pendingDelegation {
	pd := &pendingDelegation{}
	if args == nil {
		return pd
	}

	tasksRaw, ok := args["tasks"]
	if !ok {
		return pd
	}

	tasksList, ok := tasksRaw.([]any)
	if !ok {
		return pd
	}

	for _, t := range tasksList {
		taskMap, ok := t.(map[string]any)
		if !ok {
			continue
		}
		name, _ := taskMap["name"].(string)
		// The description field is called "task" in the tool input schema
		desc, _ := taskMap["task"].(string)
		if name != "" {
			pd.tasks = append(pd.tasks, SubTaskInfoMsg{
				Name:        name,
				Description: desc,
			})
		}
	}
	return pd
}

// buildSubTaskExecutionMessage reconstructs a subtask_execution message from
// a buffered delegation plan and the delegate_tasks response.
func buildSubTaskExecutionMessage(pd *pendingDelegation, resp map[string]any) StudioMessage {
	msg := StudioMessage{Type: "subtask_execution", Status: "interrupted"}
	batchID := strVal(resp["batch_id"])
	if pd != nil {
		msg.Tasks = append([]SubTaskInfoMsg(nil), pd.tasks...)
		if batchID == "" {
			batchID = pd.batchID
		}
	}
	if status := strVal(resp["status"]); status != "" {
		msg.Status = status
	}
	if _, ok := resp["error"]; ok {
		msg.Status = "error"
	}
	for i := range msg.Tasks {
		msg.Tasks[i].BatchID = batchID
		if msg.Tasks[i].TaskID == "" {
			msg.Tasks[i].TaskID = fmt.Sprintf("%s/task-%d", batchID, i+1)
		}
	}
	events := []SubTaskEventMsg{{Type: "delegation_start"}}
	results, _ := resp["results"].([]any)
	for ri, raw := range results {
		r, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := strVal(r["name"])
		taskID := strVal(r["task_id"])
		if taskID == "" {
			taskID = fmt.Sprintf("%s/task-%d", batchID, ri+1)
		}
		info := SubTaskInfoMsg{BatchID: batchID, TaskID: taskID, Name: name, ChildSessionID: strVal(r["child_session_id"]), Attempt: toInt(r["attempts"])}
		if info.Attempt == 0 {
			info.Attempt = 1
		}
		found := false
		for i := range msg.Tasks {
			if msg.Tasks[i].TaskID == taskID || msg.Tasks[i].Name == name {
				info.Description = msg.Tasks[i].Description
				msg.Tasks[i] = info
				found = true
				break
			}
		}
		if !found {
			msg.Tasks = append(msg.Tasks, info)
		}
		history, _ := r["attempt_history"].([]any)
		if len(history) == 0 {
			history = []any{map[string]any{"attempt": info.Attempt, "child_session_id": info.ChildSessionID, "status": r["status"], "duration": r["duration"], "error": r["error"]}}
		}
		for ai, rawAttempt := range history {
			a, ok := rawAttempt.(map[string]any)
			if !ok {
				continue
			}
			attempt := toInt(a["attempt"])
			if attempt == 0 {
				attempt = ai + 1
			}
			evt := SubTaskEventMsg{TaskName: name, TaskID: taskID, ChildSessionID: strVal(a["child_session_id"]), Attempt: attempt, Type: "task_start"}
			events = append(events, evt)
			if ai == len(history)-1 && strVal(r["result"]) != "" {
				text := evt
				text.Type = "task_text"
				text.Text = strVal(r["result"])
				events = append(events, text)
			}
			evt.Status = strVal(a["status"])
			evt.Duration = strVal(a["duration"])
			evt.Error = strVal(a["error"])
			evt.Type = "task_failed"
			if evt.Status == "success" || evt.Status == "complete" {
				evt.Type = "task_complete"
			}
			events = append(events, evt)
		}
	}
	events = append(events, SubTaskEventMsg{Type: "delegation_complete", Status: msg.Status, Error: strVal(resp["error"])})
	for i := range events {
		events[i].BatchID = batchID
		events[i].Sequence = uint64(i + 1)
	}
	msg.Events = events
	return msg
}

// buildPlanMessage creates a plan message from an announce_plan FunctionCall args map.
func buildPlanMessage(args map[string]any) StudioMessage {
	msg := StudioMessage{
		Type: "plan",
	}

	if args == nil {
		return msg
	}

	msg.Goal, _ = args["goal"].(string)

	if stepsRaw, ok := args["steps"]; ok {
		if stepsList, ok := stepsRaw.([]any); ok {
			for _, s := range stepsList {
				sMap, ok := s.(map[string]any)
				if !ok {
					continue
				}
				name, _ := sMap["name"].(string)
				desc, _ := sMap["description"].(string)
				if name != "" {
					msg.Steps = append(msg.Steps, PlanStepMsg{
						Name:        name,
						Description: desc,
						Status:      "pending",
					})
				}
			}
		}
	}

	// Preserve the complete accepted legacy definition for runtime bootstrap.
	// Execution fields from the model call are intentionally discarded.
	raw, _ := json.Marshal(args)
	var legacy struct {
		Context      string               `json:"context"`
		WhatNotToDo  string               `json:"what_not_to_do"`
		Verification string               `json:"verification"`
		Steps        []agent.PlanStepInfo `json:"steps"`
	}
	if json.Unmarshal(raw, &legacy) == nil && len(legacy.Steps) > 0 {
		for i := range legacy.Steps {
			legacy.Steps[i].Status = "pending"
			legacy.Steps[i].Evidence = ""
		}
		msg.Snapshot = &agent.PlanSnapshot{Goal: msg.Goal, Document: agent.PlanDocumentInfo{Context: legacy.Context, WhatNotToDo: legacy.WhatNotToDo, Verification: legacy.Verification}, Steps: legacy.Steps}
	}
	return msg
}

// applyPlanStepUpdate updates the most recent plan message's step status
// based on an update_plan FunctionCall args map.
func applyPlanStepUpdate(messages []StudioMessage, args map[string]any) {
	if args == nil {
		return
	}

	stepName, _ := args["step"].(string)
	stepStatus, _ := args["status"].(string)
	if stepName == "" || stepStatus == "" {
		return
	}

	// Find the most recent plan message (search from end)
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Type == "plan" {
			for j := range messages[i].Steps {
				if messages[i].Steps[j].Name == stepName {
					messages[i].Steps[j].Status = stepStatus
					if s := messages[i].Snapshot; s != nil {
						for k := range s.Steps {
							if s.Steps[k].Name == stepName {
								s.Steps[k].Status = stepStatus
								s.Steps[k].Evidence, _ = args["evidence"].(string)
							}
						}
					}
				}
			}
			return
		}
	}
}

// collectUsage sums UsageMetadata from all LLM responses in the session
// transcript. Each non-partial event with a non-nil UsageMetadata represents
// one API call's token counts. Returns nil if no usage data is present.
func collectUsage(events session.Events) *UsageSummary {
	var input, output int64
	for i := range events.Len() {
		event := events.At(i)
		if event == nil || event.Partial || event.UsageMetadata == nil || agent.IsTurnContextEvent(event) {
			continue
		}
		callInput, callOutput := usage.ModelUsageTokens(event.UsageMetadata)
		input += callInput
		output += callOutput
	}
	if input+output == 0 {
		return nil
	}
	return &UsageSummary{
		InputTokens:  int32(input),
		OutputTokens: int32(output),
		TotalTokens:  int32(input + output),
	}
}

// collectArtifacts scans ADK session events for successful write_file/edit_file
// tool calls and returns a deduplicated list of file artifacts. This is used to
// populate the artifacts field in the session detail API response, enabling the
// file panel in the UI for completed sessions.
func collectArtifacts(events session.Events) []ArtifactInfo {
	// Track pending write_file/edit_file calls by FunctionCall ID
	type pendingWrite struct {
		path     string
		toolName string
	}
	pending := make(map[string]pendingWrite)

	// Deduplicate by path while keeping the most recent successful mutation for
	// each file. Reports often get revised through edit_file after their initial
	// write_file; the artifact metadata must point at that latest mutation.
	artifactIndex := make(map[string]int)
	var artifacts []ArtifactInfo
	uiTools := newUIToolTracker()

	addArtifact := func(path, toolName string) {
		if path == "" {
			return
		}
		info := ArtifactInfo{
			Path:     path,
			FileName: filepath.Base(path),
			FileType: fileTypeFromExt(filepath.Ext(path)),
			ToolName: toolName,
		}
		if idx, ok := artifactIndex[path]; ok {
			artifacts[idx] = info
			return
		}
		artifactIndex[path] = len(artifacts)
		artifacts = append(artifacts, info)
	}

	for i := range events.Len() {
		event := events.At(i)
		if event.LLMResponse.Content == nil {
			continue
		}

		for _, part := range event.LLMResponse.Content.Parts {
			if part.FunctionCall != nil {
				identity := uiTools.call(part.FunctionCall)
				name := identity.name
				if name == "write_file" || name == "edit_file" || name == "load_file" {
					path := extractFilePath(name, identity.args)
					if path != "" {
						pending[part.FunctionCall.ID] = pendingWrite{
							path:     path,
							toolName: name,
						}
					}
				}
				if name == "browser_stop_recording" {
					// Path(s) are only known after the tool responds; mark pending
					// and fill from FunctionResponse.
					pending[part.FunctionCall.ID] = pendingWrite{
						toolName: name,
					}
				}
			}
			if part.FunctionResponse != nil {
				uiTools.response(part.FunctionResponse)
				pw, ok := pending[part.FunctionResponse.ID]
				if !ok {
					continue
				}
				delete(pending, part.FunctionResponse.ID)

				// Artifact publication requires a completed successful response.
				resp := part.FunctionResponse.Response
				if !common.ToolResultSucceeded(resp, nil) {
					continue
				}

				switch pw.toolName {
				case "browser_stop_recording":
					if resp != nil {
						if path, ok := resp["path"].(string); ok && path != "" {
							pw.path = path
						}
					}
					addArtifact(pw.path, pw.toolName)
				default:
					addArtifact(pw.path, pw.toolName)
				}
			}
		}
	}

	return artifacts
}

// extractFilePath gets the file path from a write_file or edit_file tool call args.
func extractFilePath(toolName string, args map[string]any) string {
	if args == nil {
		return ""
	}
	var p string
	switch toolName {
	case "write_file", "read_file", "edit_file", "load_file":
		p = common.FileToolPath(args)
	}
	if p == "" {
		return ""
	}
	// Ensure path is absolute for consistent artifact resolution
	if !filepath.IsAbs(p) {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
	}
	return p
}

// fileTypeFromExt returns a human-readable file type from a file extension.
func fileTypeFromExt(ext string) string {
	ext = strings.ToLower(ext)
	switch ext {
	case ".md", ".markdown":
		return "Markdown"
	case ".go":
		return "Go"
	case ".py":
		return "Python"
	case ".js":
		return "JavaScript"
	case ".ts":
		return "TypeScript"
	case ".tsx":
		return "TypeScript JSX"
	case ".jsx":
		return "JSX"
	case ".json":
		return "JSON"
	case ".yaml", ".yml":
		return "YAML"
	case ".html", ".htm":
		return "HTML"
	case ".css":
		return "CSS"
	case ".sh", ".bash":
		return "Shell"
	case ".sql":
		return "SQL"
	case ".txt":
		return "Text"
	case ".csv":
		return "CSV"
	case ".xml":
		return "XML"
	case ".toml":
		return "TOML"
	case ".rs":
		return "Rust"
	case ".java":
		return "Java"
	case ".rb":
		return "Ruby"
	case ".php":
		return "PHP"
	case ".c", ".h":
		return "C"
	case ".cpp", ".hpp", ".cc":
		return "C++"
	case ".swift":
		return "Swift"
	case ".kt":
		return "Kotlin"
	case ".dockerfile":
		return "Dockerfile"
	case ".env":
		return "Environment"
	case ".mp4", ".webm", ".mov":
		return "Video"
	default:
		if ext == "" {
			return "File"
		}
		return strings.TrimPrefix(ext, ".")
	}
}

// summarizeToolResult converts a tool response map into a display-friendly value.
func summarizeToolResult(resp map[string]any) interface{} {
	if resp == nil {
		return nil
	}
	// Keep failure provenance for Studio and terminal consumers. Flattening an
	// error to text makes EOF look like a successful scalar result; partial output
	// must not mask a failure either.
	if failure, ok := resp["error"]; ok && failure != nil && failure != "" {
		return resp
	}
	if v, ok := resp["result"]; ok {
		if s, ok := v.(string); ok {
			return truncateResult(s)
		}
	}
	if v, ok := resp["output"]; ok {
		if s, ok := v.(string); ok {
			return truncateResult(s)
		}
	}
	if v, ok := resp["error"]; ok {
		return v
	}
	return resp
}

// truncateResult limits tool output to a reasonable length for display.
func truncateResult(s string) string {
	const maxLen = 2000
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "\n\n... (truncated)"
}

// titleRefineTimeout bounds the best-effort LLM title polish. Kept under the
// production SSE titleWaitTimeout (30s) so a successful refine can still flush
// before subscribers close. The provisional fallback title is already on screen.
const titleRefineTimeout = 25 * time.Second

// sessionNeedsTitle reports whether this turn should assign/refresh a title.
func sessionNeedsTitle(ctx context.Context, sessionID string, isNew bool, msg string, titleSetter SessionTitleSetter) bool {
	if msg == "" || titleSetter == nil {
		return false
	}
	if isNew {
		return true
	}
	checker, ok := titleSetter.(SessionTitleChecker)
	if !ok {
		return false
	}
	existing, err := checker.GetSessionTitle(ctx, sessionID)
	return err == nil && existing == ""
}

// setSessionTitleNow persists a title and invokes onTitle on success.
func setSessionTitleNow(store SessionTitleSetter, sessionID, title string, onTitle func(string)) {
	if store == nil || title == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.SetSessionTitle(ctx, sessionID, title); err != nil {
		slog.Warn("failed to set session title", "session_id", sessionID, "error", err)
		return
	}
	if onTitle != nil {
		onTitle(title)
	}
}

// cleanLLMTitle strips thinking tags/preambles and truncates to 80 chars.
// Returns empty string when the model output is unusable.
func cleanLLMTitle(raw string) string {
	title := titleThinkTagRe.ReplaceAllString(raw, "")
	// Also strip unclosed thinking tags (model hit token limit mid-tag)
	if idx := strings.Index(title, "<think"); idx >= 0 {
		title = title[:idx]
	}
	if idx := strings.Index(title, "<thinking"); idx >= 0 {
		title = title[:idx]
	}
	title = stripThinkingPreamble(title)
	title = strings.TrimSpace(title)
	if title == "" {
		return ""
	}
	if len(title) > 80 {
		title = title[:77] + "..."
	}
	return title
}

// titleMaxOutputTokens is the output budget for the title call. Reasoning
// models spend hidden thinking tokens from this same budget; the former limit
// of 100 let them exhaust it before writing any title (finish=MAX_TOKENS).
// cleanLLMTitle caps the visible result at 80 chars, so a generous budget has
// no visible cost.
const titleMaxOutputTokens = 2048

// titleFirstAttemptTimeout bounds the session-model attempt when a fallback
// model is available, leaving the rest of titleRefineTimeout for the fallback.
const titleFirstAttemptTimeout = 15 * time.Second

// titleLLMResolver lazily resolves the fallback model for title generation.
// It is only called after the session model failed to produce a usable title
// and may return nil when no fallback is available.
type titleLLMResolver func(ctx context.Context) model.LLM

// requestSessionTitle asks llm for a title and returns the cleaned result.
// Visible text is kept even when the provider ends with an error (e.g. an
// EmptyCompletionError for MAX_TOKENS), so partial output is not discarded.
func requestSessionTitle(ctx context.Context, llm model.LLM, sessionID, userMessage string) (string, error) {
	prompt := fmt.Sprintf(
		"Generate a concise title (5-7 words max) for a conversation that starts with this message. "+
			"Return ONLY the title text, nothing else. "+
			"Do not include any thinking, reasoning, analysis, or explanation. "+
			"No quotes, no markdown, no punctuation at the end.\n\nUser message: %s", userMessage)

	req := &model.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText(prompt, genai.RoleUser),
		},
		Config: &genai.GenerateContentConfig{
			Temperature:     genai.Ptr(float32(0.3)),
			MaxOutputTokens: titleMaxOutputTokens,
		},
	}

	var raw strings.Builder
	var genErr error
	for resp, err := range llm.GenerateContent(ctx, req, false) {
		if resp != nil && resp.Content != nil {
			for _, part := range resp.Content.Parts {
				if part.Text != "" && !part.Thought {
					raw.WriteString(part.Text)
				}
			}
		}
		if err != nil {
			genErr = err
			break
		}
	}
	title := cleanLLMTitle(raw.String())
	if genErr != nil {
		attrs := []any{"session_id", sessionID, "model", llm.Name(), "error", genErr, "kept_partial", title != ""}
		var empty *llmerror.EmptyCompletionError
		if errors.As(genErr, &empty) {
			attrs = append(attrs, "provider", empty.Provider, "finish_reason", string(empty.FinishReason))
		}
		slog.Warn("session title LLM error", attrs...)
	}
	return title, genErr
}

// generateStudioSessionTitle best-effort LLM polish of a session title.
// provisionalTitle is the title already shown/persisted from fallbackTitle; when
// set, LLM errors or empty output are a no-op (provisional stays). When empty,
// falls back to fallbackTitle on failure (defense in depth).
// fallbackLLM (optional) is tried once when the session model yields no usable
// title. onTitle is invoked only when a new title is successfully persisted.
func generateStudioSessionTitle(llm model.LLM, fallbackLLM titleLLMResolver, store SessionTitleSetter, sessionID, userMessage, provisionalTitle string, onTitle func(string)) {
	ctx, cancel := context.WithTimeout(context.Background(), titleRefineTimeout)
	defer cancel()

	attemptCtx, attemptCancel := ctx, context.CancelFunc(func() {})
	if fallbackLLM != nil {
		attemptCtx, attemptCancel = context.WithTimeout(ctx, titleFirstAttemptTimeout)
	}
	title, _ := requestSessionTitle(attemptCtx, llm, sessionID, userMessage)
	attemptCancel()

	if title == "" && fallbackLLM != nil && ctx.Err() == nil {
		if fb := fallbackLLM(ctx); fb != nil && fb != llm {
			slog.Info("retrying session title with fallback model", "session_id", sessionID, "model", fb.Name())
			title, _ = requestSessionTitle(ctx, fb, sessionID, userMessage)
		}
	}

	if title == "" {
		if provisionalTitle != "" {
			return
		}
		title = fallbackTitle(userMessage)
		if title == "" {
			slog.Debug("session title generation produced empty result", "session_id", sessionID)
			return
		}
	}
	if title == provisionalTitle {
		return
	}
	setSessionTitleNow(store, sessionID, title, onTitle)
}

// thinkingPreambleRe matches common plain-text thinking preambles that models
// like Qwen emit at the start of their response instead of using XML tags.
var thinkingPreambleRe = regexp.MustCompile(`(?i)^(thinking process|thinking|reasoning|let me think|analysis|thought process)\s*:?\s*\n`)

// stripThinkingPreamble removes plain-text thinking/reasoning content from
// a title string. If the text starts with a thinking header followed by
// multi-line reasoning, we extract only the last short line (the actual title).
// If no clean title line is found, returns empty string (caller uses fallback).
func stripThinkingPreamble(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}

	// Check if the text looks like thinking output:
	// - starts with a known thinking preamble, OR
	// - contains numbered lists / markdown bold patterns typical of reasoning
	looksLikeThinking := thinkingPreambleRe.MatchString(text) ||
		(strings.Contains(text, "\n") && (strings.Contains(text, "1.") || strings.Contains(text, "**")))

	if !looksLikeThinking {
		return text
	}

	// The actual title is typically the last short non-empty line after
	// the model finishes its thinking. Walk lines backwards.
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		// Skip empty lines, markdown formatting, numbered items, and long lines
		if line == "" {
			continue
		}
		if len(line) > 80 {
			continue
		}
		// Skip lines that look like reasoning (numbered, bold markers, bullets)
		if len(line) > 0 && (line[0] == '-' || line[0] == '*' || line[0] == '#') {
			continue
		}
		if len(line) > 1 && line[0] >= '0' && line[0] <= '9' && (line[1] == '.' || line[1] == ')') {
			continue
		}
		if len(line) > 2 && line[0] >= '0' && line[0] <= '9' && line[1] >= '0' && line[1] <= '9' && (line[2] == '.' || line[2] == ')') {
			continue
		}
		// Skip lines with thinking preamble pattern
		if thinkingPreambleRe.MatchString(line + "\n") {
			continue
		}
		// This looks like a clean title line — strip any surrounding quotes/markdown
		line = strings.Trim(line, "\"'`*_")
		if line != "" {
			return line
		}
	}

	return ""
}

// fallbackTitle derives a short title from the user message when LLM title
// generation fails or produces empty output.
func fallbackTitle(userMessage string) string {
	// Strip timestamp prefix if present (e.g., "[2026-03-20 14:30:05 UTC]\n")
	msg := userTimestampRe.ReplaceAllString(userMessage, "")
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	// Take up to 50 characters, breaking at word boundary
	if len(msg) <= 50 {
		return msg
	}
	// Find last space before 50 chars
	cut := strings.LastIndex(msg[:50], " ")
	if cut <= 10 {
		cut = 50
	}
	return msg[:cut] + "..."
}

// toInt converts an interface{} to int (handles float64 from JSON).
func toInt(v interface{}) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	case int64:
		return int(n)
	default:
		return 0
	}
}

// persistRunError saves a synthetic model event to the session when the runner
// returns an error. Without this, errors are only sent as transient SSE events
// and disappear on page reload — the user sees their message but no indication
// that the model failed.
func persistRunError(ctx context.Context, svc session.Service, userID, sessionID, appName string, runErr error) {
	if appName == "" {
		appName = getAppNameFromContext(ctx)
	}
	resp, err := svc.Get(ctx, &session.GetRequest{
		AppName:   appName,
		UserID:    userID,
		SessionID: sessionID,
	})
	if err != nil {
		slog.Error("failed to get session", "component", "persistRunError", "session_id", sessionID, "error", err)
		return
	}

	errorEvent := &session.Event{
		ID:        fmt.Sprintf("error-%d", time.Now().UnixMilli()),
		Author:    "model",
		Timestamp: time.Now(),
		LLMResponse: model.LLMResponse{
			Content: &genai.Content{
				Role:  "model",
				Parts: []*genai.Part{{Text: fmt.Sprintf("[Error: %s]", runErr.Error())}},
			},
		},
	}

	if err := svc.AppendEvent(ctx, resp.Session, errorEvent); err != nil {
		slog.Error("failed to append error event to session", "component", "persistRunError", "session_id", sessionID, "error", err)
	}
}

// persistSessionMessage appends a user or model text message to the session.
// This is used for interactions that bypass runner.Run() (like slash commands)
// so they appear in the persisted session history.
func persistSessionMessage(ctx context.Context, svc session.Service, userID, sessionID, role, text, appName string) {
	if svc == nil || sessionID == "" || text == "" {
		return
	}
	if appName == "" {
		appName = getAppNameFromContext(ctx)
	}
	resp, err := svc.Get(ctx, &session.GetRequest{
		AppName:   appName,
		UserID:    userID,
		SessionID: sessionID,
	})
	if err != nil {
		slog.Error("failed to get session for persist", "component", "persistSessionMessage", "session_id", sessionID, "error", err)
		return
	}

	author := role
	if role == "model" {
		author = "model"
	}

	event := &session.Event{
		ID:        fmt.Sprintf("%s-%d", role, time.Now().UnixMilli()),
		Author:    author,
		Timestamp: time.Now(),
		LLMResponse: model.LLMResponse{
			Content: &genai.Content{
				Role:  role,
				Parts: []*genai.Part{{Text: text}},
			},
		},
	}

	if err := svc.AppendEvent(ctx, resp.Session, event); err != nil {
		slog.Error("failed to append event to session", "component", "persistSessionMessage", "session_id", sessionID, "role", role, "error", err)
	}
}

// readArtifactContentFromSession scans a session's persisted events for the
// latest write_file/edit_file mutation whose path matches the requested path,
// and reconstructs the best-known content. This is used only as a fallback when
// the actual file cannot be read from the host or live sandbox.
func readArtifactContentFromSession(fs *persistentsession.FileStore, userID, sessionID, filePath string) (string, bool) {
	if fs == nil {
		return "", false
	}

	getResp, err := fs.Get(context.Background(), &session.GetRequest{
		AppName:   studioChatAppName,
		UserID:    userID,
		SessionID: sessionID,
	})
	if err != nil {
		return "", false
	}

	return readArtifactContentFromEvents(getResp.Session.Events(), filePath)
}

func readArtifactContentFromEvents(events session.Events, filePath string) (string, bool) {
	if events == nil {
		return "", false
	}
	items := make([]*session.Event, 0, events.Len())
	for i := range events.Len() {
		items = append(items, events.At(i))
	}
	return readArtifactContentFromEventSlice(items, filePath)
}

func readArtifactContentFromEventSlice(events []*session.Event, filePath string) (string, bool) {
	cleanTarget := filepath.Clean(filePath)
	var content string
	var known bool
	type pendingMutation struct {
		previousContent string
		previousKnown   bool
	}
	pending := make(map[string]pendingMutation)
	uiTools := newUIToolTracker()

	for _, event := range events {
		if event == nil || event.LLMResponse.Content == nil {
			continue
		}
		for _, part := range event.LLMResponse.Content.Parts {
			if part.FunctionCall != nil {
				identity := uiTools.call(part.FunctionCall)
				args := identity.args
				switch identity.name {
				case "write_file":
					p := common.FileToolPath(args)
					if p == "" || filepath.Clean(p) != cleanTarget {
						continue
					}
					previous := pendingMutation{previousContent: content, previousKnown: known}
					newContent, _ := args["content"].(string)
					content = normalizeWriteFileFallbackContent(newContent)
					known = true
					if part.FunctionCall.ID != "" {
						pending[part.FunctionCall.ID] = previous
					}
				case "edit_file":
					p := common.FileToolPath(args)
					if !known || p == "" || filepath.Clean(p) != cleanTarget {
						continue
					}
					updated, ok := applyEditFileFallback(content, args)
					if ok {
						previous := pendingMutation{previousContent: content, previousKnown: known}
						content = updated
						if part.FunctionCall.ID != "" {
							pending[part.FunctionCall.ID] = previous
						}
					}
				}
			}
			if part.FunctionResponse != nil {
				uiTools.response(part.FunctionResponse)
				previous, ok := pending[part.FunctionResponse.ID]
				if !ok {
					continue
				}
				delete(pending, part.FunctionResponse.ID)
				if part.FunctionResponse.Response != nil {
					if _, hasErr := part.FunctionResponse.Response["error"]; hasErr {
						content = previous.previousContent
						known = previous.previousKnown
					}
				}
			}
		}
	}
	return content, known
}

func normalizeWriteFileFallbackContent(content string) string {
	if extracted, ok := tryExtractStdoutFallback(content); ok {
		return extracted
	}
	return content
}

func tryExtractStdoutFallback(input string) (string, bool) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", false
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return "", false
	}
	stdout, ok := parsed["stdout"]
	if !ok {
		return "", false
	}
	switch v := stdout.(type) {
	case string:
		return v, true
	case []any:
		lines := make([]string, 0, len(v))
		for _, item := range v {
			lines = append(lines, fmt.Sprintf("%v", item))
		}
		return strings.Join(lines, "\n"), true
	default:
		return "", false
	}
}

func applyEditFileFallback(content string, args map[string]any) (string, bool) {
	oldString, _ := args["old_string"].(string)
	if oldString == "" {
		return content, false
	}
	newString, _ := args["new_string"].(string)
	regexMode, _ := args["regex"].(bool)
	replaceAll, _ := args["replace_all"].(bool)

	if regexMode {
		re, err := regexp.Compile(oldString)
		if err != nil {
			return content, false
		}
		matches := re.FindAllStringIndex(content, -1)
		if len(matches) == 0 || (len(matches) > 1 && !replaceAll) {
			return content, false
		}
		if replaceAll {
			return re.ReplaceAllString(content, newString), true
		}
		match := matches[0]
		matched := content[match[0]:match[1]]
		replaced := re.ReplaceAllString(matched, newString)
		return content[:match[0]] + replaced + content[match[1]:], true
	}

	count := strings.Count(content, oldString)
	if count == 0 || (count > 1 && !replaceAll) {
		return content, false
	}
	if replaceAll {
		return strings.ReplaceAll(content, oldString, newString), true
	}
	return strings.Replace(content, oldString, newString, 1), true
}

// --- Distill preview/saved persistence ---
//
// Distill preview and saved messages are persisted as model text events with a
// special prefix marker so eventsToMessages can reconstruct them as structured
// StudioMessage objects. The format is:
//   [distill_preview]<JSON payload>
//   [distill_saved]<JSON payload>

const distillPreviewPrefix = "[distill_preview]"
const distillSavedPrefix = "[distill_saved]"

// distillPreviewPayload is the JSON structure persisted inside the text event.
type distillPreviewPayload struct {
	YAML        string   `json:"yaml"`
	FlowName    string   `json:"flowName"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
	Explanation string   `json:"explanation,omitempty"`
}

// distillSavedPayload is the JSON structure persisted inside the text event.
type distillSavedPayload struct {
	FilePath   string `json:"filePath"`
	RunCommand string `json:"runCommand"`
}

// persistDistillPreview serializes a DistillReview as a structured text event.
func persistDistillPreview(ctx context.Context, svc session.Service, userID, sessionID string, review *agent.DistillReview) {
	if svc == nil || sessionID == "" || review == nil {
		return
	}
	payload := distillPreviewPayload{
		YAML:        review.YAML,
		FlowName:    review.FlowName,
		Description: review.Description,
		Tags:        review.Tags,
		Explanation: review.Explanation,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to marshal distill preview", "error", err)
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", distillPreviewPrefix+string(data), "")
}

// persistDistillSaved serializes a distill-saved result as a structured text event.
func persistDistillSaved(ctx context.Context, svc session.Service, userID, sessionID, filePath, runCmd string) {
	if svc == nil || sessionID == "" {
		return
	}
	payload := distillSavedPayload{
		FilePath:   filePath,
		RunCommand: runCmd,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to marshal distill saved", "error", err)
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", distillSavedPrefix+string(data), "")
}

// tryParseDistillMessage checks if a text starts with a distill marker prefix
// and returns a structured StudioMessage if so. Returns nil if not a distill message.
func tryParseDistillMessage(text string) *StudioMessage {
	if strings.HasPrefix(text, distillPreviewPrefix) {
		jsonStr := text[len(distillPreviewPrefix):]
		var payload distillPreviewPayload
		if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
			return nil
		}
		return &StudioMessage{
			Type:        "distill_preview",
			YAML:        payload.YAML,
			FlowName:    payload.FlowName,
			Description: payload.Description,
			Tags:        payload.Tags,
			Explanation: payload.Explanation,
		}
	}
	if strings.HasPrefix(text, distillSavedPrefix) {
		jsonStr := text[len(distillSavedPrefix):]
		var payload distillSavedPayload
		if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
			return nil
		}
		return &StudioMessage{
			Type:       "distill_saved",
			FilePath:   payload.FilePath,
			RunCommand: payload.RunCommand,
		}
	}
	return nil
}

// --- Chat question (generic inline questionnaire) persistence ---
//
// A chat_question is a GENERIC, reusable interactive card: the assistant asks the
// user a yes/no or single-select question (single-select options may carry an
// optional thumbnail) and the user answers by clicking, which sends their choice
// back as an ordinary user message. It is persisted using the same prefix-marker
// pattern as distill/app previews so eventsToMessages can reconstruct it on reload.
// Format: [chat_question]<JSON payload>.
//
// ANSWER ROUND-TRIP CONVENTION: there is NO dedicated endpoint. The ask_user tool
// returns a short result telling the model the user's next message is the answer;
// the frontend card, on click, sends the chosen option label (for select) or
// "Yes"/"No" (for yesno) as a normal user message via the existing connectChat
// path, so the model reads the answer naturally and history stays readable.
// Studio then unmounts the picker and keeps the prompt as the left-hand agent
// bubble; a following user message on reload means the question is already
// answered, so the selectable card must not remount.

const chatQuestionPrefix = "[chat_question]"

// chatQuestionThumbnailPayload mirrors ChatQuestionThumbnail on the wire.
//
// It DELIBERATELY does NOT carry the resolved asset map (asset-ref -> data URI):
// embedding image/font bytes here would bloat both the model's conversation
// history and the persisted message by megabytes per option (see the OpenAI
// "string too long" incident). Instead it carries the template NAME; the
// frontend resolves any asset-ref tokens in the markup at render time from the
// template's assets via the existing slides API — the same "resolve by
// slug/name at render time" plumbing the deck viewer uses. Never add an Assets
// field back here.
type chatQuestionThumbnailPayload struct {
	Kind     string            `json:"kind"`
	Markup   string            `json:"markup,omitempty"`
	AssetRef string            `json:"assetRef,omitempty"`
	Theme    map[string]string `json:"theme,omitempty"`
	Template string            `json:"template,omitempty"`
}

// chatQuestionOptionPayload mirrors ChatQuestionOption on the wire.
type chatQuestionOptionPayload struct {
	ID          string                        `json:"id"`
	Label       string                        `json:"label"`
	Description string                        `json:"description,omitempty"`
	Thumbnail   *chatQuestionThumbnailPayload `json:"thumbnail,omitempty"`
}

// chatQuestionPayload is the JSON structure persisted inside the text event.
type chatQuestionPayload struct {
	AllowCustomAnswer *bool                       `json:"allow_custom_answer,omitempty"`
	QuestionID        string                      `json:"questionId"`
	Kind              string                      `json:"kind"` // "yesno" | "select"
	Prompt            string                      `json:"prompt"`
	Options           []chatQuestionOptionPayload `json:"options,omitempty"`
}

// persistChatQuestion serializes a chat question as a structured text event so
// the frontend renders an inline YesNoCard / SingleSelectCard and the terminal
// TUI degrades it to a numbered text prompt.
func persistChatQuestion(ctx context.Context, svc session.Service, userID, sessionID string, payload chatQuestionPayload) {
	if svc == nil || sessionID == "" || payload.Prompt == "" {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to marshal chat question", "error", err)
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", chatQuestionPrefix+string(data), "")
}

// tryParseChatQuestionMessage checks if a text starts with the chat_question
// marker prefix and returns a structured StudioMessage if so. Returns nil if not
// a chat question message.
func tryParseChatQuestionMessage(text string) *StudioMessage {
	if !strings.HasPrefix(text, chatQuestionPrefix) {
		return nil
	}
	jsonStr := text[len(chatQuestionPrefix):]
	var payload chatQuestionPayload
	if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
		return nil
	}
	options := make([]ChatQuestionOption, 0, len(payload.Options))
	for _, o := range payload.Options {
		opt := ChatQuestionOption{ID: o.ID, Label: o.Label, Description: o.Description}
		if o.Thumbnail != nil {
			opt.Thumbnail = &ChatQuestionThumbnail{
				Kind:     o.Thumbnail.Kind,
				Markup:   o.Thumbnail.Markup,
				AssetRef: o.Thumbnail.AssetRef,
				Theme:    o.Thumbnail.Theme,
				Template: o.Thumbnail.Template,
			}
		}
		options = append(options, opt)
	}
	return &StudioMessage{
		Type:              "chat_question",
		QuestionID:        payload.QuestionID,
		AllowCustomAnswer: payload.AllowCustomAnswer,
		QuestionKind:      payload.Kind,
		Prompt:            payload.Prompt,
		Options:           options,
	}
}

// --- Tutorial blueprint preview persistence ---

const tutorialBlueprintPreviewPrefix = "[tutorial_blueprint_preview]"
const tutorialBlueprintApprovedPrefix = "[tutorial_blueprint_approved]"

func persistTutorialBlueprintPreview(ctx context.Context, svc session.Service, userID, sessionID string, payload map[string]any) {
	if svc == nil || sessionID == "" || payload == nil {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to marshal tutorial blueprint preview", "error", err)
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", tutorialBlueprintPreviewPrefix+string(data), "")
}

func persistTutorialBlueprintApproved(ctx context.Context, svc session.Service, userID, sessionID string, payload map[string]any) {
	if svc == nil || sessionID == "" || payload == nil {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to marshal tutorial blueprint approved", "error", err)
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", tutorialBlueprintApprovedPrefix+string(data), "")
}

func tryParseTutorialBlueprintMessage(text string) *StudioMessage {
	if strings.HasPrefix(text, tutorialBlueprintPreviewPrefix) {
		jsonStr := text[len(tutorialBlueprintPreviewPrefix):]
		var payload map[string]any
		if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
			return nil
		}
		return studioMessageFromBlueprintPayload("tutorial_blueprint_preview", payload)
	}
	if strings.HasPrefix(text, tutorialBlueprintApprovedPrefix) {
		jsonStr := text[len(tutorialBlueprintApprovedPrefix):]
		var payload map[string]any
		if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
			return nil
		}
		return studioMessageFromBlueprintPayload("tutorial_blueprint_approved", payload)
	}
	return nil
}

func studioMessageFromBlueprintPayload(msgType string, payload map[string]any) *StudioMessage {
	msg := &StudioMessage{Type: msgType}
	if v, ok := payload["title"].(string); ok {
		msg.BlueprintTitle = v
	}
	if v, ok := payload["script_markdown"].(string); ok && v != "" {
		msg.BlueprintYAML = v
	} else if v, ok := payload["blueprint_yaml"].(string); ok {
		// Legacy markers persisted before markdown scripts.
		msg.BlueprintYAML = v
	}
	if v, ok := payload["message"].(string); ok {
		msg.Content = v
	}
	if scenes, ok := payload["scenes"].([]any); ok {
		msg.BlueprintScenes = scenes
	}
	return msg
}

// --- Tutorial scene slideshow persistence ---

const tutorialSceneSlideshowPrefix = "[tutorial_scene_slideshow]"

// toolSaveTutorialManifest is the tool whose result drives the scene slideshow.
const toolSaveTutorialManifest = "save_tutorial_manifest"

func persistTutorialSceneSlideshow(ctx context.Context, svc session.Service, userID, sessionID string, payload map[string]any) {
	if svc == nil || sessionID == "" || payload == nil {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to marshal tutorial scene slideshow", "error", err)
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", tutorialSceneSlideshowPrefix+string(data), "")
}

func tryParseTutorialSceneSlideshowMessage(text string) *StudioMessage {
	if !strings.HasPrefix(text, tutorialSceneSlideshowPrefix) {
		return nil
	}
	jsonStr := text[len(tutorialSceneSlideshowPrefix):]
	var payload map[string]any
	if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
		return nil
	}
	return studioMessageFromSlideshowPayload(payload)
}

func studioMessageFromSlideshowPayload(payload map[string]any) *StudioMessage {
	if payload == nil {
		return nil
	}
	msg := &StudioMessage{Type: "tutorial_scene_slideshow"}
	if v, ok := payload["title"].(string); ok {
		msg.TutorialTitle = v
	}
	// Legacy markers persisted by the drill runner may carry only a drill name.
	if v, ok := payload["drill"].(string); ok && msg.TutorialTitle == "" {
		msg.TutorialTitle = v
	}
	if v, ok := payload["manifest_path"].(string); ok {
		msg.ManifestPath = v
	}
	if v, ok := payload["manifest_id"].(string); ok {
		msg.ManifestID = v
	}
	if scenes, ok := payload["scenes"].([]any); ok {
		msg.TutorialScenes = scenes
	}
	return msg
}

// tutorialSlideshowPayload builds the tutorial_scene_slideshow SSE / marker
// payload from a scene manifest. Legacy suite/drill keys are not emitted; old
// persisted markers that carry them still parse via studioMessageFromSlideshowPayload.
func tutorialSlideshowPayload(m tutorial.SceneManifest, manifestPath string, manifestID ...string) map[string]any {
	scenes := make([]map[string]any, 0, len(m.Scenes))
	for _, sc := range m.Scenes {
		voice := sc.Voiceover
		if voice == "" {
			voice = sc.Narration
		}
		row := map[string]any{
			"id":                 sc.ID,
			"voiceover":          voice,
			"narration":          sc.Narration,
			"visual_kind":        sc.VisualKind,
			"visual_description": sc.VisualDescription,
			"hold_ms":            sc.HoldMs,
		}
		if sc.Path != "" {
			row["path"] = sc.Path
		}
		if sc.DurationSeconds > 0 {
			row["duration_seconds"] = sc.DurationSeconds
		}
		scenes = append(scenes, row)
	}
	payload := map[string]any{
		"title":  m.DisplayTitle(),
		"scenes": scenes,
	}
	if manifestPath != "" {
		payload["manifest_path"] = manifestPath
	}
	if len(manifestID) > 0 && manifestID[0] != "" {
		payload["manifest_id"] = manifestID[0]
	}
	return payload
}

// slideshowKey identifies one saved manifest for de-duplication: the unique
// manifest id, else the manifest path, else (legacy markers only) the title.
func slideshowKey(id, path, title string) string {
	switch {
	case id != "":
		return "id:" + id
	case path != "":
		return "path:" + path
	default:
		return "title:" + title
	}
}

// tutorialSlideshowPayloadFromToolResponse decodes a save_tutorial_manifest
// tool response into a slideshow payload. Returns false for error results or
// responses without a manifest.
func tutorialSlideshowPayloadFromToolResponse(resp map[string]any) (map[string]any, bool) {
	if resp == nil {
		return nil, false
	}
	if status, _ := resp["status"].(string); status == "error" {
		return nil, false
	}
	raw, ok := resp["manifest"]
	if !ok || raw == nil {
		return nil, false
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, false
	}
	var m tutorial.SceneManifest
	if err := json.Unmarshal(data, &m); err != nil {
		slog.Warn("tutorial scene slideshow: invalid manifest in tool result", "error", err)
		return nil, false
	}
	manifestPath, _ := resp["manifest_path"].(string)
	manifestID, _ := resp["manifest_id"].(string)
	return tutorialSlideshowPayload(m, manifestPath, manifestID), true
}

type slideshowInsert struct {
	afterIdx int
	msg      StudioMessage
}

// injectTutorialSceneSlideshows synthesizes slideshow messages from
// save_tutorial_manifest tool responses that lack a persisted marker
// (page-refresh recovery).
func injectTutorialSceneSlideshows(messages []StudioMessage, events session.Events) []StudioMessage {
	covered := map[string]bool{}
	for _, m := range messages {
		if m.Type == "tutorial_scene_slideshow" {
			covered[slideshowKey(m.ManifestID, m.ManifestPath, m.TutorialTitle)] = true
		}
	}

	var pending []slideshowInsert
	resultIdx := 0
	uiTools := newUIToolTracker()
	for i := range events.Len() {
		ev := events.At(i)
		if ev == nil || ev.Content == nil {
			continue
		}
		for _, part := range ev.Content.Parts {
			if part.FunctionCall != nil {
				uiTools.call(part.FunctionCall)
			}
			if part.FunctionResponse == nil || uiTools.response(part.FunctionResponse) != toolSaveTutorialManifest {
				continue
			}
			n := resultIdx
			resultIdx++
			payload, ok := tutorialSlideshowPayloadFromToolResponse(part.FunctionResponse.Response)
			if !ok {
				continue
			}
			id, _ := payload["manifest_id"].(string)
			path, _ := payload["manifest_path"].(string)
			title, _ := payload["title"].(string)
			key := slideshowKey(id, path, title)
			if covered[key] {
				continue
			}
			msg := studioMessageFromSlideshowPayload(normalizeSlideshowPayload(payload))
			if msg == nil {
				continue
			}
			afterIdx := findToolResultIndex(messages, toolSaveTutorialManifest, n)
			if afterIdx >= 0 {
				pending = append(pending, slideshowInsert{afterIdx: afterIdx, msg: *msg})
				covered[key] = true
			}
		}
	}
	if len(pending) == 0 {
		return messages
	}
	// Insert from highest index downward so indices stay valid.
	for i := len(pending) - 1; i >= 0; i-- {
		ins := pending[i]
		idx := ins.afterIdx + 1
		messages = append(messages[:idx], append([]StudioMessage{ins.msg}, messages[idx:]...)...)
	}
	return messages
}

// normalizeSlideshowPayload round-trips the payload through JSON so scene rows
// become []any (the shape persisted markers decode into).
func normalizeSlideshowPayload(payload map[string]any) map[string]any {
	data, err := json.Marshal(payload)
	if err != nil {
		return payload
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return payload
	}
	return out
}

// findToolResultIndex returns the index of the nth tool_result for toolName.
func findToolResultIndex(messages []StudioMessage, toolName string, n int) int {
	count := 0
	for i, m := range messages {
		if m.Type == "tool_result" && m.ToolName == toolName {
			if count == n {
				return i
			}
			count++
		}
	}
	return -1
}

// --- App preview persistence ---
//
// App preview messages are persisted using the same prefix-marker pattern as distill.
// Format: [app_preview]<JSON payload>

const appPreviewPrefix = "[app_preview]"

// appPreviewPayload is the JSON structure persisted inside the text event.
type appPreviewPayload struct {
	Code        string `json:"code"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Version     int    `json:"version"`
	AppID       string `json:"appId,omitempty"`
}

// persistAppPreview serializes an app preview as a structured text event.
func persistAppPreview(ctx context.Context, svc session.Service, userID, sessionID, code, title string, version int, appID string) {
	if svc == nil || sessionID == "" || code == "" {
		return
	}
	payload := appPreviewPayload{
		Code:    code,
		Title:   title,
		Version: version,
		AppID:   appID,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to marshal app preview", "error", err)
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", appPreviewPrefix+string(data), "")
}

// tryParseAppPreviewMessage checks if a text starts with the app_preview marker prefix
// and returns a structured StudioMessage if so. Returns nil if not an app preview message.
func tryParseAppPreviewMessage(text string) *StudioMessage {
	if !strings.HasPrefix(text, appPreviewPrefix) {
		return nil
	}
	jsonStr := text[len(appPreviewPrefix):]
	var payload appPreviewPayload
	if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
		return nil
	}
	return &StudioMessage{
		Type:        "app_preview",
		AppCode:     payload.Code,
		AppTitle:    payload.Title,
		Description: payload.Description,
		AppVersion:  payload.Version,
		AppID:       payload.AppID,
	}
}

// reconstructActiveApp scans session events for app_preview prefix markers and
// rebuilds the ActiveApp state. Used when the server restarts and in-memory state
// is lost. Returns nil if no app previews are found in the session.
func reconstructActiveApp(events session.Events) *agent.ActiveApp {
	var latestApp *agent.ActiveApp

	for i := range events.Len() {
		event := events.At(i)
		if event.LLMResponse.Content == nil {
			continue
		}
		for _, part := range event.LLMResponse.Content.Parts {
			if part.Text == "" {
				continue
			}
			if !strings.HasPrefix(part.Text, appPreviewPrefix) {
				continue
			}
			jsonStr := part.Text[len(appPreviewPrefix):]
			var payload appPreviewPayload
			if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
				continue
			}

			if latestApp == nil || (payload.AppID != "" && payload.AppID != latestApp.AppID) {
				// New app (or first app found)
				latestApp = &agent.ActiveApp{
					AppID:    payload.AppID,
					Title:    payload.Title,
					Code:     payload.Code,
					Versions: []string{},
					Version:  payload.Version,
				}
			} else {
				// Same app, newer version — append previous code to history
				latestApp.Versions = append(latestApp.Versions, latestApp.Code)
				latestApp.Code = payload.Code
				latestApp.Version = payload.Version
				latestApp.Title = payload.Title
			}
		}
	}
	return latestApp
}

// --- Report marker persistence ---
//
// A report marker is the persisted record that an artifact created via
// write_file/edit_file in a given turn was signaled by the agent (via an
// ```astonish-report fence) to be a report. The marker carries the absolute
// path to the artifact and an optional title. It is the source of truth that
// flips ArtifactInfo.IsReport on subsequent session-detail loads.
//
// Why a structured persisted marker (not a flag on the artifact event):
//   - artifact events come from tool execution and predate the agent's text
//     output that contains the fence; we cannot retroactively edit them;
//   - the same marker pattern is already used for app_preview and distill,
//     so this fits the established prefix-marker convention;
//   - decoupling the marker from the artifact preserves the one-event-one-
//     concern rule and lets future report metadata (export formats, summary)
//     attach without touching the artifact schema.

const reportMarkerPrefix = "[report_marker]"

// reportMarkerPayload is the JSON record persisted inside the text event
// that follows a report-bearing tool call. Path is required; title is
// optional and may be empty.
type reportMarkerPayload struct {
	Path  string `json:"path"`
	Title string `json:"title,omitempty"`
}

// persistReportMarker serializes a report marker as a structured text event
// appended to the session log. Mirrors persistAppPreview in shape and
// failure handling — log-and-skip on errors so a persistence hiccup never
// breaks the live SSE stream.
func persistReportMarker(ctx context.Context, svc session.Service, userID, sessionID, path, title string) {
	if svc == nil || sessionID == "" || path == "" {
		return
	}
	payload := reportMarkerPayload{Path: path, Title: title}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to marshal report marker", "component", "persistReportMarker", "error", err)
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", reportMarkerPrefix+string(data), "")
}

// collectReportMarkers walks a session's events and returns a map of
// path -> title for every persisted report-marker record. Used at session-
// detail load time to project the IsReport / ReportTitle fields back onto
// reconstructed ArtifactInfo entries.
func collectReportMarkers(events session.Events) map[string]string {
	markers := make(map[string]string)
	for i := range events.Len() {
		event := events.At(i)
		if event.LLMResponse.Content == nil {
			continue
		}
		for _, part := range event.LLMResponse.Content.Parts {
			if part.Text == "" {
				continue
			}
			if !strings.HasPrefix(part.Text, reportMarkerPrefix) {
				continue
			}
			jsonStr := part.Text[len(reportMarkerPrefix):]
			var payload reportMarkerPayload
			if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
				continue
			}
			if payload.Path == "" {
				continue
			}
			// Last write wins for a given path — if the agent re-emits a
			// marker for the same file across turns, the most recent title
			// is kept.
			markers[payload.Path] = payload.Title
		}
	}
	return markers
}

// joinReportMarkers projects a map of report markers (as returned by
// collectReportMarkers) onto a slice of ArtifactInfo. Each artifact whose
// path is keyed in the markers map has IsReport flipped to true and
// ReportTitle filled with the marker's title (which may be empty). All
// other artifacts are returned unchanged.
func joinReportMarkers(artifacts []ArtifactInfo, markers map[string]string) []ArtifactInfo {
	if len(markers) == 0 || len(artifacts) == 0 {
		return artifacts
	}
	out := make([]ArtifactInfo, len(artifacts))
	copy(out, artifacts)
	for i := range out {
		if title, ok := markers[out[i].Path]; ok {
			out[i].IsReport = true
			out[i].ReportTitle = title
		}
	}
	return out
}

// tryParseReportMarkerMessage reports whether the given text is a persisted
// report-marker record. Unlike app_preview / distill markers, report markers
// do NOT surface as their own chat bubble — their effect is purely a flag
// projected onto the corresponding artifact's ArtifactInfo by joinReportMarkers.
// The playback loop calls this helper to detect and skip such records so they
// are neither rendered nor coalesced into the agent prose around them.
func tryParseReportMarkerMessage(text string) bool {
	return strings.HasPrefix(text, reportMarkerPrefix)
}

const docsUpdatePrefix = "[docs_update]"

func persistDocsUpdate(ctx context.Context, svc session.Service, userID, sessionID string, payload map[string]any) {
	if svc == nil || sessionID == "" || payload == nil {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to marshal docs update", "error", err)
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", docsUpdatePrefix+string(data), "")
}

func tryParseDocsUpdateMessage(text string) *StudioMessage {
	if !strings.HasPrefix(text, docsUpdatePrefix) {
		return nil
	}
	var payload DocsUpdatePayload
	if err := json.Unmarshal([]byte(text[len(docsUpdatePrefix):]), &payload); err != nil {
		return nil
	}
	if payload.Type != "slides" || payload.DeckSlug == "" || payload.Action == "" {
		return nil
	}
	return &StudioMessage{Type: "docs_update", DocsUpdate: &payload}
}

// --- Flow output persistence ---
//
// Flow output messages are persisted using the same prefix-marker pattern as
// distill and app_preview. When run_flow produces large output (>500 chars),
// the output is stripped from the tool result (to save LLM context) and
// delivered to the user via a transient SSE event. We persist it here so
// the output survives page refresh / session reload.
// Format: [flow_output]<raw output text>

const flowOutputPrefix = "[flow_output]"

// persistFlowOutput saves the flow output to the session transcript so it
// can be reconstructed on session reload.
func persistFlowOutput(ctx context.Context, svc session.Service, userID, sessionID, content string) {
	if svc == nil || sessionID == "" || content == "" {
		return
	}
	persistSessionMessage(ctx, svc, userID, sessionID, "model", flowOutputPrefix+content, "")
}

// tryParseFlowOutputMessage checks if a text starts with the flow_output marker
// prefix and returns a structured StudioMessage if so. Returns nil if not a
// flow output message.
func tryParseFlowOutputMessage(text string) *StudioMessage {
	if !strings.HasPrefix(text, flowOutputPrefix) {
		return nil
	}
	content := text[len(flowOutputPrefix):]
	return &StudioMessage{
		Type:    "flow_output",
		Content: content,
	}
}

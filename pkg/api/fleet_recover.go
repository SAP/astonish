package api

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/fleet"
	"github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

// RecoverFleetSession recovers an interrupted fleet session after a daemon
// restart. It reads the JSONL transcript from the previous session,
// reconstructs the channel with prior messages, and resumes the fleet Run()
// loop from where it left off.
//
// The recovered session uses the SAME session ID so that:
//   - The transcript file is appended to (not overwritten)
//   - The session index entry remains valid
//   - The Studio UI shows a single continuous session
func RecoverFleetSession(ctx context.Context, cfg fleet.RecoverFleetConfig, sessionStore store.SessionStore, fleetStores *FleetStores) error {
	plan := cfg.Plan
	if plan == nil {
		return fmt.Errorf("plan is required for recovery")
	}

	fleetCfg := &plan.FleetConfig

	// Resolve workspace directory. For recovery, the per-session workspace
	// should already exist on disk from the original session startup.
	// Read the WorkspaceDir from session metadata if available, otherwise
	// fall back to the legacy ResolveWorkspaceDir.
	var workspaceDir string
	if sessionStore != nil {
		if meta, metaErr := sessionStore.GetSessionMeta(ctx, cfg.SessionID); metaErr == nil && meta != nil && meta.WorkspaceDir != "" {
			workspaceDir = meta.WorkspaceDir
		}
	} else if fileStore := getFleetFileStore(); fileStore != nil {
		if meta, metaErr := fileStore.GetSessionMeta(cfg.SessionID); metaErr == nil && meta.WorkspaceDir != "" {
			workspaceDir = meta.WorkspaceDir
		}
	}
	if workspaceDir == "" {
		// Legacy fallback: derive from plan config (shared workspace)
		workspaceDir = plan.ResolveWorkspaceDir()
	}
	if workspaceDir != "" {
		workspaceDir = filepath.Clean(workspaceDir)
		if !filepath.IsAbs(workspaceDir) || strings.Contains(workspaceDir, "..") {
			slog.Warn("workspace dir is not absolute or contains traversal, ignoring", "component", "fleet-recover", "workspace", workspaceDir)
			workspaceDir = ""
		} else if mkErr := os.MkdirAll(workspaceDir, 0755); mkErr != nil {
			slog.Warn("could not create workspace", "component", "fleet-recover", "workspace", workspaceDir, "error", mkErr)
		}
	}

	// Get required dependencies (same as StartHeadlessFleetSession)
	subAgentMgr := tools.GetSubAgentManager()
	if subAgentMgr == nil {
		return fmt.Errorf("sub-agent system not initialized")
	}

	// Read the JSONL transcript to recover the message history.
	// In platform mode, read from PG store; in personal mode, from JSONL file.
	var events []*adksession.Event
	var transcriptPath string // only set in personal mode (for append later)

	if sessionStore != nil {
		// Platform mode: read events from PG store.
		// userID is not needed for PG reads (keyed by sessionID only).
		var readErr error
		events, readErr = sessionStore.ReadTranscriptEvents(ctx, studioChatAppName, "", cfg.SessionID)
		if readErr != nil {
			return fmt.Errorf("reading transcript from store: %w", readErr)
		}
	} else {
		// Personal mode: read from JSONL file.
		fileStore := getFleetFileStore()
		if fileStore == nil {
			return fmt.Errorf("file store not available for session recovery")
		}

		if strings.ContainsAny(cfg.SessionID, "/\\") || strings.Contains(cfg.SessionID, "..") {
			return fmt.Errorf("invalid session ID")
		}
		transcriptPath = filepath.Join(fileStore.BaseDir(), studioChatAppName, studioChatUserID, cfg.SessionID+".jsonl")
		transcript := session.NewTranscript(transcriptPath)

		if !transcript.Exists() {
			return fmt.Errorf("transcript not found for session %s", cfg.SessionID)
		}

		var readErr error
		events, readErr = transcript.ReadEvents()
		if readErr != nil {
			return fmt.Errorf("reading transcript: %w", readErr)
		}
	}

	if len(events) == 0 {
		return fmt.Errorf("transcript for session %s has no events, nothing to recover", cfg.SessionID)
	}

	// Convert transcript events back to fleet messages
	recoveredMessages := eventsToFleetMessages(events)
	if len(recoveredMessages) == 0 {
		return fmt.Errorf("no recoverable messages in transcript for session %s", cfg.SessionID)
	}

	slog.Info("recovered messages from transcript", "component", "fleet-recover", "session_id", cfg.SessionID, "count", len(recoveredMessages))

	// If recovery was triggered by a customer reply, append it to the
	// recovered messages so the session sees it in the thread context,
	// recovery summary, and milestone tracker. The customer's comment
	// exists on GitHub but was not in the JSONL transcript (the session
	// was stopped when the customer replied).
	// customerReplyMsg holds the customer message that triggered recovery (if any).
	// It is delivered to the durable mailbox after runCtx is wired (below).
	var customerReplyMsg *fleet.Message

	if cfg.CustomerMessage != "" {
		// Determine which agent should see this customer message.
		// If the last recovered message was from an agent, the customer
		// is replying to that agent. Otherwise use the entry point.
		var targetAgent string
		if len(recoveredMessages) > 0 {
			last := recoveredMessages[len(recoveredMessages)-1]
			if last.IsFromAgent() {
				targetAgent = last.Sender
			}
		}
		if targetAgent == "" {
			targetAgent = fleetCfg.GetEntryPoint()
		}

		msg := fleet.Message{
			ID:         uuid.New().String(),
			Sender:     "customer",
			Text:       cfg.CustomerMessage,
			MemoryKeys: []string{targetAgent},
			Timestamp:  time.Now(),
			Mentions:   fleet.ParseMentions(cfg.CustomerMessage),
		}
		customerReplyMsg = &msg
		recoveredMessages = append(recoveredMessages, msg)
		slog.Info("injected customer reply that triggered recovery", "component", "fleet-recover", "session_id", cfg.SessionID, "chars", len(cfg.CustomerMessage), "memory", targetAgent)
	}

	// Create a GitHubIssueChannel pre-loaded with recovered messages.
	// LoadMessages advances the read cursor past all recovered messages
	// so Run() does not re-process them.
	ghChannel := fleet.NewGitHubIssueChannel(cfg.Repo, cfg.IssueNumber, cfg.GHToken)
	ghChannel.LoadMessages(recoveredMessages)

	// Seed the comment cursor so the poller skips all existing comments
	// (both our fleet comments and human replies we already recovered).
	ghChannel.SeedLastCommentID()

	// Start polling for NEW human replies
	ghChannel.StartPoller(context.Background())

	// Create a new FleetSession but with the SAME session ID
	fleetSession := fleet.NewFleetSession(plan.Key, fleetCfg, ghChannel, subAgentMgr)
	fleetSession.ID = cfg.SessionID // override with original session ID
	fleetSession.Plan = plan
	fleetSession.Headless = true
	fleetSession.WorkspaceDir = workspaceDir
	fleetSession.TeamSlug = cfg.TeamSlug

	// Wire sandbox container for the recovered session (fails if sandbox is enabled but unavailable)
	var credStore store.CredentialStore
	if fleetStores != nil {
		credStore = fleetStores.Credentials
	}
	if err := wireFleetSandbox(fleetSession, plan, credStore, nil, ""); err != nil {
		return fmt.Errorf("cannot recover fleet session: %w", err)
	}

	// Derive task slug from the issue context (same as initial start).
	if cfg.IssueNumber > 0 && cfg.IssueTitle != "" {
		fleetSession.TaskSlug = fleet.TaskSlugFromIssue(cfg.IssueNumber, cfg.IssueTitle)
	}

	// Load project context (AGENTS.md) from the base workspace.
	// The base (~/astonish_projects/<repo-name>/) is where the wizard generated
	// AGENTS.md; it persists across sessions and daemon restarts.
	baseDir := plan.ResolveWorkspaceDir()
	if baseDir != "" && fleetCfg.ProjectContext != nil {
		fleetSession.ProjectContext = fleet.LoadProjectContextFile(baseDir, fleetCfg.ProjectContext)
	}

	// Reconstruct the progress tracker from recovered messages so agents
	// know about prior approvals, completions, and handoffs.
	for _, msg := range recoveredMessages {
		if msg.Sender == "customer" {
			for _, m := range fleet.AnalyzeCustomerMessageForMilestones(msg) {
				fleetSession.Progress.AddMilestone(m)
			}
		} else {
			for _, m := range fleet.AnalyzeMessageForMilestones(msg) {
				fleetSession.Progress.AddMilestone(m)
			}
		}
	}

	milestoneCount := len(fleetSession.Progress.GetMilestones())

	// When recovering after a customer reply (CustomerMessage is non-empty),
	// skip the "daemon restart" announcement and LLM summary. The customer's
	// reply is already in recoveredMessages and the agent has full thread
	// context — adding a system comment would just be noise on the GitHub issue.
	//
	// For actual daemon restarts (CustomerMessage is empty), generate an LLM
	// summary so the resume agent has accurate context about what happened.
	isCustomerReply := cfg.CustomerMessage != ""

	if !isCustomerReply {
		fleetSession.Progress.AddMilestone(fleet.Milestone{
			Type:    fleet.MilestoneResume,
			Agent:   "system",
			Summary: "Session resumed after daemon restart",
		})
		milestoneCount++

		resumeText := "Fleet session resumed after daemon restart. Continuing from where we left off."
		if subAgentMgr.LLM != nil {
			if summary := generateRecoverySummary(recoveredMessages, subAgentMgr.LLM); summary != "" {
				resumeText = summary
			}
		}

		restartMsg := fleet.Message{
			ID:        uuid.New().String(),
			Sender:    "system",
			Text:      resumeText,
			Timestamp: time.Now(),
		}
		if postErr := ghChannel.PostMessage(context.Background(), restartMsg); postErr != nil {
			slog.Warn("could not post restart message", "component", "fleet-recover", "error", postErr)
		}
		ghChannel.PostExternal(restartMsg)
	}

	slog.Info("reconstructed milestones from transcript", "component", "fleet-recover", "session_id", cfg.SessionID, "milestone_count", milestoneCount, "customer_reply", isCustomerReply)

	hasIncompleteTasks := false
	if fleetStores != nil && fleetStores.TaskBoard != nil {
		tasks, listErr := fleetStores.TaskBoard.List(context.Background(), cfg.SessionID, "open", "claimed", "in_progress")
		if listErr != nil {
			slog.Warn("failed to list incomplete tasks during recovery", "component", "fleet-recover", "session_id", cfg.SessionID, "error", listErr)
		} else {
			hasIncompleteTasks = len(tasks) > 0
		}
	}

	// Determine who should act next based on the last message.
	lastMsg := recoveredMessages[len(recoveredMessages)-1]
	resumeTarget := determineResumeTarget(lastMsg, fleetCfg, subAgentMgr, hasIncompleteTasks)
	fleetSession.ResumeTarget = resumeTarget

	slog.Info("resume target determined", "component", "fleet-recover", "session_id", cfg.SessionID, "resume_target", resumeTarget, "last_sender", lastMsg.Sender, "has_incomplete_tasks", hasIncompleteTasks)

	// No human reply and no incomplete work: stay quiet. Closing the GitHub
	// poller / sandbox avoids a 5-minute idle hang that would only exit.
	if resumeTarget == "" && cfg.CustomerMessage == "" && !hasIncompleteTasks {
		slog.Info("recovery staying quiet: ball with customer and no incomplete tasks", "component", "fleet-recover", "session_id", cfg.SessionID)
		if err := ghChannel.Close(); err != nil {
			slog.Warn("failed to close channel after quiet recovery", "component", "fleet-recover", "error", err)
		}
		fleetSession.Cleanup()
		return nil
	}

	// Wire completion callback for issue lifecycle tracking
	if cfg.CompletionFunc != nil {
		fleetSession.OnSessionDone = func(_ string, sessionErr error) {
			cfg.CompletionFunc(sessionErr)
		}
	}

	// Wire ball-change callback so the monitor state tracks who has the ball.
	if cfg.BallChangeFunc != nil {
		fleetSession.OnBallChange = func(ball string) {
			var commentID int64
			if ghChannel != nil {
				commentID = ghChannel.LastCommentID()
			}
			cfg.BallChangeFunc(ball, commentID)
		}
	}

	// Wire transcript in APPEND mode (do NOT write a new header).
	// In platform mode, use PG store; in personal mode, append to existing JSONL.
	if sessionStore != nil {
		wireFleetTranscriptPG(fleetSession, sessionStore)
	} else {
		wireFleetTranscriptAppend(fleetSession, transcriptPath, len(events))
	}

	// Register in the in-memory session registry
	registry := getFleetSessionRegistry()
	registry.Register(fleetSession)

	// Start the fleet message loop in a background goroutine.
	// Enrich the context with the session store so child sub-agent sessions
	// are persisted to PostgreSQL (making tool executions visible in traces).
	runCtx := context.Background()
	if sessionStore != nil {
		runCtx = store.WithSessionService(runCtx, sessionStore)
		// Propagate the plan creator's user ID so sub-agent child sessions
		// have a valid UUID for the pgstore user_id column.
		userID := cfg.UserID
		if userID == "" {
			userID = store.SystemUserID
		}
		runCtx = store.WithUserID(runCtx, userID)
	}
	// Inject tenant-scoped stores (FlowStore, DrillReportStore, CredentialStore,
	// SkillStores, etc.) so fleet sub-agents can access team drills, credentials,
	// and other platform-mode resources during execution.
	runCtx = fleetStores.InjectIntoContextForPlan(runCtx, plan)

	// Deliver the customer reply to the durable mailbox so the resume-target
	// agent sees it in BuildMailboxThreadContext. Without this, the agent only
	// sees old mailbox messages from before the session exited and misses the
	// customer's reply entirely (the channel fallback only triggers when the
	// mailbox is empty, which it is not after a session has been running).
	if customerReplyMsg != nil && resumeTarget != "" {
		fleetSession.DeliverToMailbox(runCtx, *customerReplyMsg, []string{resumeTarget})
	}

	go func() {
		defer func() {
			registry.Unregister(fleetSession.ID)
			slog.Info("session removed from registry", "component", "fleet-recover", "session_id", fleetSession.ID)
		}()

		if runErr := fleetSession.Run(runCtx); runErr != nil {
			slog.Error("session error", "component", "fleet-recover", "session_id", fleetSession.ID, "error", runErr)
		}
	}()

	slog.Info("session recovered and running", "component", "fleet-recover", "session_id", cfg.SessionID, "issue", cfg.IssueNumber, "target", resumeTarget)
	return nil
}

// eventsToFleetMessages converts ADK session events (from a JSONL transcript)
// back into fleet.Message objects for channel recovery.
//
// ThreadKey is recovered from the InvocationID field where fleetMessageToEvent
// encodes it as a "|thread:dev+po" suffix. Old JSONL without this suffix
// produces ThreadKey="" (backward compatible — treated as system/global).
func eventsToFleetMessages(events []*adksession.Event) []fleet.Message {
	var messages []fleet.Message
	for _, event := range events {
		if event.LLMResponse.Content == nil {
			continue
		}

		// Extract text from all parts
		var text string
		for _, part := range event.LLMResponse.Content.Parts {
			if part.Text != "" {
				text += part.Text
			}
		}
		if text == "" {
			continue
		}

		// Determine sender from Author field (set by fleetMessageToEvent)
		sender := event.Author
		if sender == "" {
			if event.LLMResponse.Content.Role == genai.RoleUser {
				sender = "customer"
			} else {
				sender = "agent"
			}
		}
		if sender == "user" {
			sender = "customer"
		}

		// Extract MemoryKeys or ThreadKey from InvocationID suffix.
		// New format: "fleet-turn-5|mem:architect,po" (per-agent memory)
		// Old format: "fleet-turn-5|thread:dev+po" (pairwise, backward compat)
		var memoryKeys []string
		var threadKey string
		if idx := strings.Index(event.InvocationID, "|mem:"); idx >= 0 {
			raw := event.InvocationID[idx+len("|mem:"):]
			memoryKeys = strings.Split(raw, ",")
		} else if idx := strings.Index(event.InvocationID, "|thread:"); idx >= 0 {
			threadKey = event.InvocationID[idx+len("|thread:"):]
			// Backward compat: derive MemoryKeys from old pairwise ThreadKey
			memoryKeys = strings.Split(threadKey, "+")
		}

		msg := fleet.Message{
			ID:         event.ID,
			Sender:     sender,
			Text:       text,
			ThreadKey:  threadKey,  // preserved for backward compat display
			MemoryKeys: memoryKeys, // authoritative memory ownership
			Mentions:   fleet.ParseMentions(text),
			Timestamp:  event.Timestamp,
		}

		messages = append(messages, msg)
	}
	return messages
}

// determineResumeTarget figures out which agent should act next after recovery.
// AI action is allowed only when a human message triggered recovery (last
// message from customer) or incomplete tasks remain. Waiting on the customer
// with an empty board stays quiet (empty resume target).
func determineResumeTarget(lastMsg fleet.Message, fleetCfg *fleet.FleetConfig, subAgentMgr *agent.SubAgentManager, hasIncompleteTasks bool) string {
	if lastMsg.Sender == "customer" {
		return fleet.RouteCustomerMessage(fleetCfg, "")
	}

	if lastMsg.Sender == "system" {
		if hasIncompleteTasks {
			return fleetCfg.GetEntryPoint()
		}
		return ""
	}

	var llm model.LLM
	if subAgentMgr != nil {
		llm = subAgentMgr.LLM
	}
	routeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	routing := fleet.RouteWithLLM(routeCtx, lastMsg, fleetCfg, llm)
	switch routing.Target {
	case "customer":
		// Human is the blocker — do not triage incomplete tasks until they reply.
		return ""
	case "none":
		if hasIncompleteTasks {
			return fleetCfg.GetEntryPoint()
		}
		return ""
	case "self":
		return lastMsg.Sender
	default:
		if routing.Target == "" {
			if hasIncompleteTasks {
				return fleetCfg.GetEntryPoint()
			}
			return ""
		}
		return routing.Target
	}
}

// wireFleetTranscriptAppend wires the OnMessagePosted callback to APPEND to
// an existing JSONL transcript file. Unlike wireFleetTranscript, this does NOT
// write a new header (the file already has one from the original session).
func wireFleetTranscriptAppend(fs *fleet.FleetSession, transcriptPath string, priorEventCount int) {
	transcript := session.NewTranscript(transcriptPath)

	// Start the invocation counter from where the prior transcript left off
	invocationCounter := priorEventCount

	fs.OnMessagePosted = func(msg fleet.Message) {
		invocationCounter++
		event := fleetMessageToEvent(msg, invocationCounter)
		if err := transcript.AppendEvent(event); err != nil {
			slog.Warn("could not persist fleet message", "component", "fleet-recover", "error", err)
		}
	}
}

// generateRecoverySummary uses the LLM to produce a structured summary of the
// conversation history for injection into the resumed session. The summary
// tells agents exactly what has happened, what was approved, and what remains.
//
// This solves the critical problem of agents re-doing work after recovery:
// the regular thread context truncates to ~40K chars, losing earlier approvals
// and completions. The summary preserves this information in a compact format
// that fits in the recent message window.
func generateRecoverySummary(messages []fleet.Message, llm model.LLM) string {
	if len(messages) == 0 {
		return ""
	}

	// Build a compact representation of ALL messages (no truncation).
	// Each message: "@sender: first 300 chars of text"
	// This is cheaper than the full text and fits in a single LLM call.
	var threadText strings.Builder
	for _, msg := range messages {
		text := msg.Text
		if len(text) > 300 {
			text = text[:300] + "..."
		}
		text = strings.ReplaceAll(text, "\n", " ")
		threadText.WriteString(fmt.Sprintf("@%s: %s\n", msg.Sender, text))
	}

	// Cap the total input to avoid exceeding context limits
	input := threadText.String()
	const maxInputChars = 80000
	if len(input) > maxInputChars {
		// Keep the first 20K and last 60K to preserve both beginning and end
		input = input[:20000] + "\n\n[... middle of conversation omitted ...]\n\n" + input[len(input)-60000:]
	}

	prompt := fmt.Sprintf(`You are summarizing a team conversation that was interrupted and is being resumed.
Produce a structured status report that tells agents EXACTLY where things stand.

The conversation has %d messages. Here is the full thread:

---
%s
---

Produce a summary with EXACTLY this structure (fill in the details):

## Session Recovery Summary

**Original Task:** [1-2 sentence description of what was requested]

**Decisions Made (DO NOT re-request these):**
- [List each approval/decision with who approved and what was approved]

**Work Completed (DO NOT redo this):**
- [List each completed deliverable, step, or milestone with specifics]

**Current State:**
- [What is the immediate next action needed]
- [Who should be doing it]
- [Any blockers or pending items]

**Key Artifacts:**
- [List important files, PRs, branches that exist]

Be specific with names, numbers, file paths, PR numbers, test counts, etc.
Do NOT be vague. The agents reading this have NO other context.`, len(messages), input)

	summaryCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	req := &genai.GenerateContentConfig{
		Temperature:     genai.Ptr(float32(0.0)),
		MaxOutputTokens: 1500,
	}

	llmReq := &model.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText(prompt, genai.RoleUser),
		},
		Config: req,
	}

	var responseText strings.Builder
	for resp, err := range llm.GenerateContent(summaryCtx, llmReq, false) {
		if err != nil {
			slog.Error("LLM summary failed", "component", "fleet-recover", "error", err)
			return ""
		}
		if resp != nil && resp.Content != nil {
			for _, part := range resp.Content.Parts {
				if part.Text != "" {
					responseText.WriteString(part.Text)
				}
			}
		}
	}

	summary := strings.TrimSpace(responseText.String())
	if summary == "" {
		return ""
	}

	slog.Info("generated recovery summary", "component", "fleet-recover", "chars", len(summary))
	return "Fleet session resumed after daemon restart.\n\n" + summary
}

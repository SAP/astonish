package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/apps"
	"github.com/SAP/astonish/pkg/channels"
	"github.com/SAP/astonish/pkg/chatruntime"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/openshell"
	"github.com/SAP/astonish/pkg/scheduler"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"
)

// ChatAttachment represents a file attached to a chat message.
type ChatAttachment struct {
	Filename string `json:"filename"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data"` // base64-encoded file content
}

// StudioChatRequest is the request body for POST /api/studio/chat.
type StudioChatRequest struct {
	PlanRevisionDecision  *agent.TrustedPlanRevisionDecision `json:"planRevisionDecision,omitempty"`
	ApprovedPlanExecution bool                               `json:"approvedPlanExecution,omitempty"`
	SessionID             string                             `json:"sessionId,omitempty"`
	Message               string                             `json:"message"`
	Attachments           []ChatAttachment                   `json:"attachments,omitempty"` // file attachments (base64)
	AutoApprove           bool                               `json:"autoApprove,omitempty"`
	Debug                 bool                               `json:"debug,omitempty"`            // platform superadmin-only diagnostics
	SystemContext         string                             `json:"systemContext,omitempty"`    // per-turn system instructions (not shown to user)
	PlanMode              bool                               `json:"planMode,omitempty"`         // per-turn plan-mode gate: refuse mutating tools + delegate_tasks
	GraphPlanMode         bool                               `json:"graphPlanMode,omitempty"`    // per-turn Graph-Optimized Plan mode (Code Cloud only; exclusive with planMode)
	PinnedToolGroups      []string                           `json:"pinnedToolGroups,omitempty"` // tool groups to always inject (wizard sessions)
	Provider              string                             `json:"provider,omitempty"`         // per-request provider override (pre-chat picker)
	Model                 string                             `json:"model,omitempty"`            // per-request model override (pre-chat picker)
	MemoryScope           string                             `json:"memoryScope,omitempty"`      // per-session memory scope: "team" (default) or "personal"
	AppName               string                             `json:"appName,omitempty"`          // optional app name for session categorization (e.g. "astonish-extension")
	ModelMode             string                             `json:"modelMode,omitempty"`        // per-session model pin mode: "normal" (default), "plan", "factory"
}

// studioRequestModelMode returns the model-pin mode of a chat request. An
// explicit modelMode wins; otherwise plan-mode turns use the Plan pin.
func studioRequestModelMode(req StudioChatRequest) store.ModelMode {
	if strings.TrimSpace(req.ModelMode) == "" && (req.GraphPlanMode || req.PlanMode) {
		return store.ModelModePlan
	}
	return store.ParseModelMode(strings.TrimSpace(req.ModelMode))
}

// StudioSessionResponse is a single session in list responses.
type StudioSessionResponse struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
	MessageCount int    `json:"messageCount"`
	FleetKey     string `json:"fleetKey,omitempty"`
	FleetName    string `json:"fleetName,omitempty"`
	IssueNumber  int    `json:"issueNumber,omitempty"`
	Repo         string `json:"repo,omitempty"`
}

// StudioSessionDetailResponse is the response for GET /api/studio/sessions/{id}.
type StudioSessionDetailResponse struct {
	StudioSessionResponse
	PresentationEvents *[]ChatEvent          `json:"presentationEvents,omitempty"` // canonical Bot-linked restore; nil for ordinary Chat
	Messages           []StudioMessage       `json:"messages"`
	FleetMessages      []FleetMessageSummary `json:"fleetMessages,omitempty"`
	Artifacts          []ArtifactInfo        `json:"artifacts,omitempty"`  // files generated during the session
	TotalUsage         *UsageSummary         `json:"totalUsage,omitempty"` // cumulative token usage across all LLM calls
}

// UsageSummary holds cumulative token usage for a session, derived from
// the UsageMetadata attached to each LLM response in the session transcript.
type UsageSummary struct {
	InputTokens  int32 `json:"inputTokens"`
	OutputTokens int32 `json:"outputTokens"`
	TotalTokens  int32 `json:"totalTokens"`
}

// ArtifactInfo describes a file artifact produced during a session.
type ArtifactInfo struct {
	Path     string `json:"path"`     // absolute file path on disk
	FileName string `json:"fileName"` // basename (e.g., "report.md")
	FileType string `json:"fileType"` // human-readable type (e.g., "Markdown", "Python")
	ToolName string `json:"toolName"` // "write_file" or "edit_file"

	// IsReport flags artifacts the agent explicitly signaled as reports via
	// an ```astonish-report fence in the same turn. Only artifacts with
	// IsReport=true AND fileType="Markdown" AND emitted in the last turn
	// are eligible for inline EmbeddedFileViewer rendering on the frontend;
	// everything else falls back to the compact ArtifactCard.
	IsReport bool `json:"isReport,omitempty"`

	// ReportTitle is the optional title carried in the astonish-report
	// fence's frontmatter (e.g., "Q4 Revenue Analysis"). May be empty even
	// when IsReport is true; the frontend falls back to the file basename.
	ReportTitle string `json:"reportTitle,omitempty"`
}

// FleetMessageSummary is a fleet message returned when loading fleet session history.
type FleetMessageSummary struct {
	ID        string         `json:"id,omitempty"`
	Sender    string         `json:"sender"`
	Text      string         `json:"text"`
	Mentions  []string       `json:"mentions,omitempty"`
	Timestamp string         `json:"timestamp,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// StudioMessage is a simplified message for the frontend.
type StudioMessage struct {
	InvocationID string      `json:"invocationId,omitempty"`
	Type         string      `json:"type"`                 // user, agent, tool_call, tool_result, image, subtask_execution, plan, distill_preview, distill_saved, app_preview, system
	Content      string      `json:"content,omitempty"`    // text content
	ToolName     string      `json:"toolName,omitempty"`   // for tool_call/tool_result
	ToolID       string      `json:"toolId,omitempty"`     // for tool_call/tool_result (FunctionCall.ID / FunctionResponse.ID)
	ToolArgs     interface{} `json:"toolArgs,omitempty"`   // for tool_call
	ToolResult   interface{} `json:"toolResult,omitempty"` // for tool_result

	// image fields — model-returned or reconstructed InlineData images
	Data     string `json:"data,omitempty"`     // base64-encoded image bytes
	MimeType string `json:"mimeType,omitempty"` // e.g. image/png

	// subtask_execution fields — populated for delegate_tasks history reconstruction
	Events []SubTaskEventMsg `json:"events,omitempty"` // lifecycle + activity events
	Tasks  []SubTaskInfoMsg  `json:"tasks,omitempty"`  // task plan (names + descriptions)
	Status string            `json:"status,omitempty"` // complete, partial, error

	// plan fields — populated for announce_plan history reconstruction
	Snapshot *agent.PlanSnapshot `json:"snapshot,omitempty"`
	Goal     string              `json:"goal,omitempty"`  // plan title
	Steps    []PlanStepMsg       `json:"steps,omitempty"` // plan steps with status

	// distill_preview fields — populated for flow distillation review
	YAML        string   `json:"yaml,omitempty"`        // generated flow YAML
	FlowName    string   `json:"flowName,omitempty"`    // suggested flow name
	Description string   `json:"description,omitempty"` // flow description
	Tags        []string `json:"tags,omitempty"`        // flow tags
	Explanation string   `json:"explanation,omitempty"` // human-readable explanation

	// distill_saved fields
	FilePath   string `json:"filePath,omitempty"`   // saved file path
	RunCommand string `json:"runCommand,omitempty"` // suggested run command

	// tutorial_blueprint_preview / approved fields
	BlueprintTitle  string `json:"blueprintTitle,omitempty"`
	BlueprintSuite  string `json:"blueprintSuite,omitempty"`
	BlueprintYAML   string `json:"blueprintYaml,omitempty"`
	BlueprintScenes any    `json:"blueprintScenes,omitempty"`
	DrillYAML       string `json:"drillYaml,omitempty"`
	DrillName       string `json:"drillName,omitempty"`

	// tutorial_scene_slideshow fields — post-run scene navigator
	TutorialTitle  string `json:"tutorialTitle,omitempty"`
	TutorialSuite  string `json:"tutorialSuite,omitempty"`
	TutorialDrill  string `json:"tutorialDrill,omitempty"`
	ManifestPath   string `json:"manifestPath,omitempty"`
	TutorialScenes any    `json:"tutorialScenes,omitempty"`

	// app_preview fields — populated for generative UI app previews
	AppCode    string `json:"code,omitempty"`    // JSX source code
	AppTitle   string `json:"title,omitempty"`   // app title (extracted from component name)
	AppVersion int    `json:"version,omitempty"` // version number (increments on refinement)
	AppID      string `json:"appId,omitempty"`   // stable UUID for cross-turn matching

	// file attachments on user messages — populated when session history is loaded
	Attachments []AttachmentInfo `json:"attachments,omitempty"`

	// docs_update fields — persisted slide-card metadata.
	DocsUpdate *DocsUpdatePayload `json:"docsUpdate,omitempty"`

	// chat_question fields — populated for a generic inline questionnaire card
	// (yes/no or single-select, with optional per-option thumbnails). After the
	// user answers, Studio unmounts the picker and keeps the prompt as an agent
	// bubble; the chosen label re-enters the agent loop as an ordinary user
	// message (no dedicated endpoint). Reload infers answered from that following
	// user message so the selectable card is not remounted.
	QuestionID        string               `json:"questionId,omitempty"`
	AllowCustomAnswer *bool                `json:"allow_custom_answer,omitempty"`
	QuestionKind      string               `json:"questionKind,omitempty"` // "yesno" | "select" | "text"
	Prompt            string               `json:"prompt,omitempty"`
	Options           []ChatQuestionOption `json:"options,omitempty"`
}

// ChatQuestionOption is one selectable answer in a chat_question card. For a
// yes/no question Options is empty (the card renders fixed Yes/No buttons).
type ChatQuestionOption struct {
	ID          string                 `json:"id"`
	Label       string                 `json:"label"`
	Description string                 `json:"description,omitempty"`
	Thumbnail   *ChatQuestionThumbnail `json:"thumbnail,omitempty"`
}

// ChatQuestionThumbnail describes an optional visual preview for a select option.
// For slides it carries the archetype ast-slide MARKUP (rendered live in a scaled
// sandboxed iframe by the frontend); for a plain image it carries an assetRef the
// existing asset plumbing resolves at render time. Never carries data: bytes.
type ChatQuestionThumbnail struct {
	Kind     string            `json:"kind"` // "slides-archetype" | "image"
	Markup   string            `json:"markup,omitempty"`
	AssetRef string            `json:"assetRef,omitempty"`
	Theme    map[string]string `json:"theme,omitempty"`
	Template string            `json:"template,omitempty"` // template name; frontend resolves asset-refs from it at render time (never data: bytes)
}

type DocsUpdatePayload struct {
	Type           string                    `json:"type"`
	DeckSlug       string                    `json:"deckSlug"`
	Action         string                    `json:"action"`
	SlideIndex     *int                      `json:"slideIndex,omitempty"`
	TotalSlides    int                       `json:"totalSlides,omitempty"`
	Title          string                    `json:"title,omitempty"`
	DeckTitle      string                    `json:"deckTitle,omitempty"`
	Description    string                    `json:"description,omitempty"`
	SchemaVersion  int                       `json:"schemaVersion,omitempty"`
	Validation     DocsValidationSummary     `json:"validation,omitempty"`
	PPTXCapability DocsPPTXCapabilitySummary `json:"pptxCapability,omitempty"`
}

type DocsValidationSummary struct {
	Errors   int `json:"errors"`
	Warnings int `json:"warnings"`
}

type DocsPPTXCapabilitySummary struct {
	Native      int `json:"native"`
	Vector      int `json:"vector"`
	Raster      int `json:"raster"`
	Unsupported int `json:"unsupported"`
}

// AttachmentInfo describes a file attachment in session history display.
type AttachmentInfo struct {
	Filename string `json:"filename"`
	MimeType string `json:"mimeType"`
	Size     int    `json:"size"`           // byte count of the decoded file
	Data     string `json:"data,omitempty"` // base64 data (included for images to render thumbnails)
}

// SubTaskInfoMsg describes a single task in a delegation plan (for history reconstruction).
type SubTaskInfoMsg struct {
	BatchID        string `json:"batch_id,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	ChildSessionID string `json:"child_session_id,omitempty"`
	Attempt        int    `json:"attempt,omitempty"`
	Name           string `json:"name"`
	Description    string `json:"description"`
}

// SubTaskEventMsg is a synthetic event reconstructed from persisted delegate_tasks data.
type SubTaskEventMsg struct {
	BatchID        string `json:"batch_id,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	ChildSessionID string `json:"child_session_id,omitempty"`
	Attempt        int    `json:"attempt,omitempty"`
	CallID         string `json:"call_id,omitempty"`
	Sequence       uint64 `json:"sequence,omitempty"`
	Type           string `json:"type"`                // delegation_start, delegation_complete, task_start, task_complete, task_failed, task_text
	TaskName       string `json:"task_name,omitempty"` // which task this event belongs to
	Status         string `json:"status,omitempty"`    // for delegation_complete
	Duration       string `json:"duration,omitempty"`  // for task_complete/task_failed
	Error          string `json:"error,omitempty"`     // for task_failed
	Text           string `json:"text,omitempty"`      // for task_text (sub-agent result output)
}

// PlanStepMsg describes a step in the execution plan (for history reconstruction).
type PlanStepMsg struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"` // pending, running, complete, failed
}

// toAgentAttachments converts API ChatAttachments to agent.Attachment values.
func toAgentAttachments(apiAtts []ChatAttachment) []agent.Attachment {
	out := make([]agent.Attachment, len(apiAtts))
	for i, a := range apiAtts {
		out[i] = agent.Attachment{
			Filename: a.Filename,
			MimeType: a.MimeType,
			Data:     a.Data,
		}
	}
	return out
}

// studioUserContent builds the ADK user turn for a Studio chat request.
// Attachments alone (empty caption) still produce a user message so the
// conversation does not end on an assistant turn.
func studioUserContent(msg string, atts []ChatAttachment) *genai.Content {
	msg = strings.TrimSpace(msg)
	if len(atts) > 0 {
		return agent.NewTimestampedUserContentWithAttachments(msg, toAgentAttachments(atts))
	}
	if msg == "" {
		return nil
	}
	return agent.NewTimestampedUserContent(msg)
}

func chatFilesFromAttachments(apiAtts []ChatAttachment) []store.ChatFile {
	if len(apiAtts) == 0 {
		return nil
	}
	out := make([]store.ChatFile, 0, len(apiAtts))
	for _, a := range apiAtts {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(a.Data))
		if err != nil || len(raw) == 0 {
			continue
		}
		out = append(out, store.ChatFile{
			Filename: strings.TrimSpace(a.Filename),
			MimeType: strings.TrimSpace(a.MimeType),
			Data:     raw,
		})
	}
	return out
}

// StudioChatPlanInitializer retains transport-owned persistence and control while
// accepting only the shared constructor's guarded verifier. It is trusted wiring,
// never model-supplied state or permission to replace a context binding.
type StudioChatPlanInitializer func(verify func(string) (int, string, error)) (*agent.PlanRuntime, error)

// StudioChatRuntimeRequest contains already resolved request-local dependencies.
// The API owns admission and the launcher supplies construction, avoiding an import cycle.
type StudioChatRuntimeRequest struct {
	// PlanInitializer must be called by successful factories before returning an
	// agent, with their guarded verifier. The API rejects an omitted handshake;
	// it never falls back to a separate verifier for scoped execution.
	PlanInitializer            StudioChatPlanInitializer
	Inputs                     *chatruntime.Inputs
	AppConfig                  *config.AppConfig
	LLM                        model.LLM
	SessionService             session.Service
	SessionID, UserID, AppName string
	ProviderName, ModelName    string
	Debug, AutoApprove         bool
	// NativeTools are daemon-side tools composed into the runtime (Code
	// Cloud git_push/git_pull). They run in-process, not in the sandbox.
	NativeTools []tool.Tool
	// Secrets are Code Cloud project secret values pushed into the session
	// (label -> value), registered on the chat redactor.
	Secrets map[string]string
	// ToolGroups restricts an agent-team role turn to these tool groups
	// (process.ToolGroup names); nil means no restriction.
	ToolGroups []string
	// OwnerSessionID is the session that owns the sandbox container when this
	// is an agent-team role turn running in its own session (empty otherwise).
	OwnerSessionID string
}

type StudioChatRuntime struct {
	ChatAgent *agent.ChatAgent
	Cleanup   func()
	// Notices are non-fatal, user-visible preparation messages (e.g. the
	// Code Cloud codegraph index could not be built). The handler emits each
	// as a "system" event before the turn runs.
	Notices []string
}

type StudioChatRuntimeFactory func(context.Context, StudioChatRuntimeRequest) (*StudioChatRuntime, error)

// StudioChatComponents holds the wired components needed by Studio chat handlers.
// Set via SetStudioChatInitFunc from the launcher package to avoid import cycles.
type StudioChatComponents struct {
	RuntimeFactory    StudioChatRuntimeFactory
	ChatAgent         *agent.ChatAgent
	LLM               model.LLM
	SwappableLLM      *provider.SwappableLLM // for hot-swap on model change (nil = hot-swap disabled)
	SessionService    session.Service
	ProviderName      string
	ModelName         string
	Compactor         *persistentsession.Compactor
	InternalToolCount int
	MemoryActive      bool
	SandboxEnabled    bool
	StartupNotices    []string
	ShutdownSandbox   func() // stops containers without destroying (for daemon shutdown)
	Cleanup           func()
	SandboxPool       sandbox.ToolNodePool // for adaptive InvalidateSandboxClient
	// FilesystemSkills is a copy of the exact filesystem skill slice used to
	// initialize this runtime. Platform DB scopes overlay it at request time.
	FilesystemSkills []skills.Skill
}

// ChatManager manages a singleton chat agent for Studio chat.
type ChatManager struct {
	mu         sync.Mutex
	components *StudioChatComponents
	initFn     func(ctx context.Context) (*StudioChatComponents, error)

	// preWarmCtxFn builds a context suitable for PreWarm. Set by the daemon
	// at startup so that Reset() can automatically trigger background re-init.
	preWarmCtxFn func() context.Context

	// llmPool caches LLM instances keyed by provider+model. Used in platform
	// mode to resolve per-request LLMs based on team/org/platform hierarchy
	// without creating a new HTTP client for every message.
	llmPool *provider.Pool

	// active holds cancel functions for in-flight SSE streams keyed by session ID.
	active map[string]context.CancelFunc
	amu    sync.Mutex

	continuationMu sync.Mutex
	continuations  map[chatContinuationKey]*chatContinuationEntry
}

// StudioChatContinuation contains only paused conversation data, never a model,
// tool, runner, context or authorization callback. Launcher implements the payload.
type StudioChatContinuation interface{ Discard() }
type chatContinuationKey struct{ org, team, owner, app, session string }
type chatContinuationEntry struct {
	data StudioChatContinuation
	busy bool
}

// BeginContinuation exclusively checks out this authenticated session's data.
// The returned publisher is generation-fenced: delete/reset invalidates it.
func (cm *ChatManager) BeginContinuation(ctx context.Context, app, sessionID string) (StudioChatContinuation, func(StudioChatContinuation), error) {
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Validate() != nil || p.Subject == "" || app == "" || sessionID == "" {
		return nil, nil, fmt.Errorf("authenticated continuation owner required")
	}
	key := chatContinuationKey{p.OrgSlug, p.TeamSlug, p.Subject, app, sessionID}
	cm.continuationMu.Lock()
	if cm.continuations == nil {
		cm.continuations = make(map[chatContinuationKey]*chatContinuationEntry)
	}
	entry := cm.continuations[key]
	if entry != nil && entry.busy {
		// Ordinary Chat replacement remains non-blocking. The old attempt
		// loses publication rights; it cannot overwrite the replacement.
		entry = nil
	}
	if entry == nil {
		entry = &chatContinuationEntry{}
		cm.continuations[key] = entry
	}
	data := entry.data
	entry.data, entry.busy = nil, true
	cm.continuationMu.Unlock()
	var once sync.Once
	return data, func(next StudioChatContinuation) {
		once.Do(func() {
			cm.continuationMu.Lock()
			current := cm.continuations[key] == entry
			if current {
				entry.data, entry.busy = next, false
				if next == nil {
					delete(cm.continuations, key)
				}
			}
			cm.continuationMu.Unlock()
			if !current && next != nil {
				next.Discard()
			}
		})
	}, nil
}

// ForgetContinuation must follow session-owner authorization at the HTTP boundary.
// In-flight publishers cannot resurrect an entry removed here.
func (cm *ChatManager) ForgetContinuation(ctx context.Context, app, sessionID string) {
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Subject == "" {
		return
	}
	key := chatContinuationKey{p.OrgSlug, p.TeamSlug, p.Subject, app, sessionID}
	cm.continuationMu.Lock()
	entry := cm.continuations[key]
	delete(cm.continuations, key)
	cm.continuationMu.Unlock()
	if entry != nil && entry.data != nil {
		entry.data.Discard()
	}
}

// forgetConversationState is called only after the handler authorizes deletion.
func (cm *ChatManager) forgetConversationState(sessionID string) {
	cm.mu.Lock()
	comp := cm.components
	cm.mu.Unlock()
	if comp != nil {
		comp.ChatAgent.ForgetConversationState(sessionID)
	}
}

const (
	studioChatAppName = "astonish"
	studioChatUserID  = "studio_user"
)

// contextKeyAppName is used to store the effective app name in the request context,
// so that helper functions (like persistDistillPreview) can retrieve it without
// requiring an explicit parameter.
type contextKeyAppName struct{}

var appNameContextKey contextKeyAppName

// getAppNameFromContext retrieves the effective app name from the context.
// If not set, defaults to studioChatAppName.
func getAppNameFromContext(ctx context.Context) string {
	appName, ok := ctx.Value(appNameContextKey).(string)
	if !ok {
		appName = studioChatAppName
	}
	return appName
}

// globalChatManager is the singleton for Studio chat.
var globalChatManager *ChatManager
var chatManagerOnce sync.Once

// GetChatManager returns the singleton ChatManager.
func GetChatManager() *ChatManager {
	chatManagerOnce.Do(func() {
		globalChatManager = &ChatManager{
			active: make(map[string]context.CancelFunc),
		}
	})
	return globalChatManager
}

// SetStudioChatInitFunc sets the factory function used to initialize the chat agent.
// Called from the launcher package to avoid import cycles.
func SetStudioChatInitFunc(fn func(ctx context.Context) (*StudioChatComponents, error)) {
	GetChatManager().initFn = fn
}

// SetPreWarmContextFunc sets a function that builds a context suitable for
// background PreWarm calls. This enables Reset() to automatically start
// re-initialization in the background so the next request doesn't pay the
// full initialization cost.
func SetPreWarmContextFunc(fn func() context.Context) {
	GetChatManager().preWarmCtxFn = fn
}

// SetLLMPool sets the shared LLM pool on the ChatManager. In platform mode,
// the pool is used for per-request LLM resolution (team/org/platform hierarchy)
// instead of using the singleton SwappableLLM for all requests.
func SetLLMPool(pool *provider.Pool) {
	GetChatManager().llmPool = pool
}

// InvalidateLLMPool drops all cached LLM instances so the next request creates
// fresh ones. Call this when provider configurations change (API keys, etc.).
func (cm *ChatManager) InvalidateLLMPool() {
	if cm.llmPool != nil {
		cm.llmPool.Invalidate()
	}
}

// Reset tears down the current chat agent so the next request re-initializes
// with fresh config from disk. This is called when settings change (provider,
// model, MCP, etc.) to ensure new chats pick up the updated configuration.
func (cm *ChatManager) Reset() {
	// Cancel all in-flight SSE streams first.
	cm.amu.Lock()
	for sid, cancel := range cm.active {
		cancel()
		delete(cm.active, sid)
	}
	cm.amu.Unlock()

	// Stop all background runners
	getChatRunnerRegistry().StopAll()
	cm.continuationMu.Lock()
	oldContinuations := cm.continuations
	cm.continuations = nil
	cm.continuationMu.Unlock()
	for _, entry := range oldContinuations {
		if entry.data != nil {
			entry.data.Discard()
		}
	}

	cm.mu.Lock()
	if cm.components != nil {
		cm.components.ChatAgent.CloseConversationState()
		if cm.components.Cleanup != nil {
			cm.components.Cleanup()
		}
		cm.components = nil
	}
	cm.mu.Unlock()

	// Trigger background re-initialization so the next request is fast.
	// This avoids the user having to wait for full init on their first message
	// after a settings change.
	if cm.preWarmCtxFn != nil {
		go func() {
			ctx := cm.preWarmCtxFn()
			if err := cm.PreWarm(ctx); err != nil {
				slog.Warn("background pre-warm after reset failed (will retry on next request)", "error", err)
			} else {
				slog.Info("chat agent re-initialized after settings change")
			}
		}()
	}
}

// ShutdownContainers stops sandbox containers without destroying them.
// Used during graceful daemon shutdown — containers are preserved so sessions
// can reconnect after restart. Unlike Reset(), this does not tear down the
// chat agent or destroy containers.
func (cm *ChatManager) ShutdownContainers() {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	if cm.components != nil && cm.components.ShutdownSandbox != nil {
		cm.components.ShutdownSandbox()
	}
}

// HotSwapLLM replaces the LLM provider/model without destroying the rest of
// the chat infrastructure (tools, MCP servers, sandbox, ToolIndex, etc.).
// This is called when only the model/provider has changed, avoiding the full
// teardown-and-rebuild cycle that causes the first-message delay.
//
// Returns nil on successful swap. Returns an error if the swap cannot be
// performed — the error message will contain "credential" when the target
// provider has no credentials configured, so callers (e.g. PATCH /model)
// can surface a 409 + credentialsAvailable=false banner.
func (cm *ChatManager) HotSwapLLM(ctx context.Context, providerName, modelName string) error {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	if cm.components == nil {
		slog.Warn("[hot-swap] FAILED: components is nil (chat agent not initialized yet)")
		return fmt.Errorf("hot-swap unavailable: chat agent not initialized")
	}
	if cm.components.SwappableLLM == nil {
		slog.Warn("[hot-swap] FAILED: SwappableLLM is nil (factory didn't create it)")
		return fmt.Errorf("hot-swap unavailable: SwappableLLM not initialized")
	}

	// Load the effective app config for provider resolution.
	// Detect platform mode from the request context (store.Services presence).
	isPlatform := store.FromContext(ctx) != nil
	appCfg := EffectiveAppConfigFromContext(ctx, isPlatform)

	slog.Info("[hot-swap] creating new LLM provider",
		"provider", providerName, "model", modelName, "isPlatform", isPlatform)

	// Create the new LLM. GetProvider fails when the resolved provider has no
	// credential configured — surface that as an error containing "credential"
	// so PATCH /model can respond with credentialsAvailable=false.
	newLLM, err := provider.GetProvider(ctx, providerName, modelName, appCfg)
	if err != nil {
		slog.Warn("[hot-swap] FAILED: GetProvider error",
			"provider", providerName, "model", modelName, "error", err)
		return fmt.Errorf("credential lookup failed for provider %q: %w", providerName, err)
	}

	// Swap the underlying LLM — all closures (compactor, reflector, etc.)
	// that reference the SwappableLLM will automatically use the new one.
	cm.components.SwappableLLM.Swap(newLLM)

	// Update metadata
	cm.components.ProviderName = providerName
	cm.components.ModelName = modelName

	// Update compactor with new context window size
	if cm.components.Compactor != nil {
		contextWindow := provider.ResolveContextWindowCached(ctx, providerName, modelName, appCfg)
		cm.components.Compactor.SetContextWindow(contextWindow)
		if cm.components.ChatAgent != nil && cm.components.ChatAgent.SubAgentManager != nil && cm.components.ChatAgent.SubAgentManager.Compactor != nil {
			cm.components.ChatAgent.SubAgentManager.Compactor.SetContextWindow(contextWindow)
		}
	}

	slog.Info("[hot-swap] SUCCESS — LLM swapped without Reset()",
		"provider", providerName, "model", modelName)
	return nil
}

// PreWarm initializes the chat agent in the background so the first request is fast.
// In platform mode, the provided context must carry store.Services for config resolution.
// Safe to call concurrently with incoming requests — ensureReady is mutex-protected.
func (cm *ChatManager) PreWarm(ctx context.Context) error {
	return cm.ensureReady(ctx)
}

// NewEndpointDispatcher returns a dispatcher backed by the initialized Studio
// runtime. It does not register or start external channel adapters.
func (cm *ChatManager) NewEndpointDispatcher(ctx context.Context) (func(context.Context, channels.InboundMessage, func(context.Context, channels.OutboundMessage) error) error, error) {
	if err := cm.ensureReady(ctx); err != nil {
		return nil, err
	}

	cm.mu.Lock()
	components := cm.components
	cm.mu.Unlock()
	if components == nil || components.ChatAgent == nil || components.SessionService == nil {
		return nil, fmt.Errorf("studio chat components unavailable")
	}

	manager := channels.NewChannelManager(components.ChatAgent, components.SessionService, nil, &channels.ChannelManagerConfig{
		ProviderName:     components.ProviderName,
		ModelName:        components.ModelName,
		ToolCount:        components.InternalToolCount,
		FilesystemSkills: components.FilesystemSkills,
	})
	manager.SetRuntimeContextEnricher(func(dispatchCtx context.Context) context.Context {
		return WithChannelRuntimeContext(dispatchCtx, components.SandboxPool)
	})
	return manager.Dispatch, nil
}

// ensureReady lazily initializes the ChatAgent on first use.
func (cm *ChatManager) ensureReady(ctx context.Context) error {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	if cm.components != nil {
		return nil
	}
	if cm.initFn == nil {
		return fmt.Errorf("studio chat not initialized: no init function set")
	}

	started := time.Now()
	components, err := cm.initFn(ctx)
	if err != nil {
		slog.Warn("studio chat initialization failed", "component", "studio-chat", "elapsed", time.Since(started).Round(time.Millisecond), "error", err)
		return err
	}

	cm.components = components
	slog.Info("studio chat initialized", "component", "studio-chat", "elapsed", time.Since(started).Round(time.Millisecond))
	return nil
}

// registerStream stores a cancel function for an active SSE stream.
func (cm *ChatManager) registerStream(sessionID string, cancel context.CancelFunc) {
	cm.amu.Lock()
	defer cm.amu.Unlock()
	if prev, ok := cm.active[sessionID]; ok {
		prev()
	}
	cm.active[sessionID] = cancel
}

// unregisterStream removes the cancel function for a session.
func (cm *ChatManager) unregisterStream(sessionID string) {
	cm.amu.Lock()
	defer cm.amu.Unlock()
	delete(cm.active, sessionID)
}

// cancelStream cancels an active stream for a session.
func (cm *ChatManager) cancelStream(sessionID string) {
	cm.amu.Lock()
	defer cm.amu.Unlock()
	if cancel, ok := cm.active[sessionID]; ok {
		cancel()
		delete(cm.active, sessionID)
	}
}

// fileStore returns the FileStore from the components, or nil.
func (cm *ChatManager) fileStore() *persistentsession.FileStore {
	if cm.components == nil {
		return nil
	}
	fs, _ := cm.components.SessionService.(*persistentsession.FileStore)
	return fs
}

func resolveStudioRequestLLM(r *http.Request, req StudioChatRequest, sessionID string, isNew bool, pool *provider.Pool) (model.LLM, error) {
	svc := store.FromRequest(r)
	if svc == nil || pool == nil {
		return nil, nil
	}

	appCfg := resolveStudioRequestConfig(r, req, sessionID, isNew)
	if appCfg.General.DefaultProvider == "" {
		return nil, fmt.Errorf("no AI model configured — run /model to choose a provider and model")
	}
	resolvedLLM, err := pool.Get(r.Context(), appCfg.General.DefaultProvider, appCfg.General.DefaultModel, appCfg)
	if err != nil {
		return nil, fmt.Errorf("resolve configured model %s/%s: %w", appCfg.General.DefaultProvider, appCfg.General.DefaultModel, err)
	}
	return resolvedLLM, nil
}

func resolveStudioRequestConfig(r *http.Request, req StudioChatRequest, sessionID string, isNew bool) *config.AppConfig {
	svc := store.FromRequest(r)
	if svc == nil {
		return effectiveAppConfig(r)
	}
	appCfg := provider.ResolveEffectiveConfig(r.Context(), svc.PlatformSettings, svc.OrgSettings, svc.Settings)
	var userDefault provider.UserDefaultSettings
	if svc.PersonalSettings != nil {
		if ps, err := svc.PersonalSettings.Get(r.Context()); err == nil {
			userDefault = ps
		}
	}
	appCfg = provider.ApplyUserDefault(appCfg, userDefault)

	mode := studioRequestModelMode(req)
	pinProvider, pinModel := strings.TrimSpace(req.Provider), strings.TrimSpace(req.Model)
	explicit := pinProvider != "" || pinModel != ""
	switch {
	case isNew && explicit:
		if err := persistSessionModePin(r, sessionID, mode, pinProvider, pinModel); err != nil {
			slog.Warn("failed to persist pre-chat session pin",
				"session", sessionID, "mode", mode, "provider", pinProvider, "model", pinModel, "error", err)
		}
		if mode != store.ModelModeNormal {
			// The explicit pick belongs to this mode; Normal still starts
			// on the current default.
			snapshotSessionDefaultModel(r, sessionID)
		}
	case isNew:
		// Sticky start: snapshot the current cascade default as the session's
		// Normal model so later default changes never move this session.
		snapshotSessionDefaultModel(r, sessionID)
	case !explicit:
		pinSession := sessionID
		if mode == store.ModelModeFactory {
			// Process role turns run in hidden role sessions; the Factory
			// pin lives on the main session.
			if tr, ok := codeTurnRoleFrom(r.Context()); ok && tr.Main != "" {
				pinSession = tr.Main
			}
		}
		pinProvider, pinModel = readSessionModePin(r, pinSession, mode)
		if pinProvider != "" {
			if _, ok := appCfg.Providers[pinProvider]; !ok {
				// The pinned provider was removed or renamed: run on the
				// current default instead of failing every turn. The pin
				// stays, so restoring the provider restores the model.
				slog.Warn("session model pin names an unknown provider; using the default",
					"session", pinSession, "mode", mode, "provider", pinProvider, "model", pinModel)
				pinProvider, pinModel = "", ""
			}
		}
	}
	return provider.ApplyProviderOverride(appCfg, pinProvider, pinModel)
}

// snapshotSessionDefaultModel stores the caller's current cascade default
// (platform → org → team → user default) as the session's Normal pin, so the
// session keeps the model it started with. Best-effort: failures are logged.
func snapshotSessionDefaultModel(r *http.Request, sessionID string) {
	svc := store.FromRequest(r)
	if svc == nil {
		return
	}
	appCfg := provider.ResolveEffectiveConfig(r.Context(), svc.PlatformSettings, svc.OrgSettings, svc.Settings)
	var userDefault provider.UserDefaultSettings
	if svc.PersonalSettings != nil {
		if ps, err := svc.PersonalSettings.Get(r.Context()); err == nil {
			userDefault = ps
		}
	}
	appCfg = provider.ApplyUserDefault(appCfg, userDefault)
	p, m := appCfg.General.DefaultProvider, appCfg.General.DefaultModel
	if p == "" && m == "" {
		return
	}
	if err := persistSessionModePin(r, sessionID, store.ModelModeNormal, p, m); err != nil {
		slog.Warn("failed to snapshot default model for new session",
			"session", sessionID, "provider", p, "model", m, "error", err)
	}
}

// StudioChatHandler handles POST /api/studio/chat with SSE streaming.
// The agent runs in a background goroutine (decoupled from the HTTP request
// lifecycle) so navigating away or closing the browser tab does NOT kill the
// running task. The SSE connection acts as a viewer/subscriber — disconnecting
// just removes the subscriber while the agent keeps working. Reconnecting
// (via StudioChatStreamHandler) replays missed events and resumes live streaming.
func StudioChatHandler(w http.ResponseWriter, r *http.Request) {
	var req StudioChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := validatePlanChatRequest(req); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, ok := store.LookupModelMode(strings.TrimSpace(req.ModelMode)); !ok {
		respondError(w, http.StatusBadRequest, "invalid modelMode: use normal, plan or factory")
		return
	}

	// Resolve the effective app name: use the caller-provided app name if present,
	// otherwise default to the Studio chat app name. This allows the Chrome extension
	// to categorize its sessions separately from Studio sessions.
	effectiveApp := studioChatAppName
	if req.AppName != "" {
		effectiveApp = req.AppName
	}
	if !validAppName.MatchString(effectiveApp) {
		respondError(w, http.StatusBadRequest, "invalid app name")
		return
	}
	if err := validateGraphPlanChatRequest(req, effectiveApp); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	if req.Debug && !IsPlatformAdmin(GetPlatformUser(r)) {
		respondError(w, http.StatusForbidden, "platform superadmin access required for debug mode")
		return
	}

	principal, ok := execution.PrincipalFromContext(r.Context())
	if !ok {
		respondError(w, http.StatusUnauthorized, "authenticated execution principal is required")
		return
	}
	executionCtx, err := execution.NewService(nil).Authorize(r.Context(), principal, execution.CapabilityChat)
	if err != nil {
		respondError(w, http.StatusForbidden, err.Error())
		return
	}
	r = r.WithContext(executionCtx)
	requestedMemoryScope := req.MemoryScope
	if requestedMemoryScope == "" {
		requestedMemoryScope = r.Header.Get("X-Astonish-Memory-Mode")
	}
	if requestedMemoryScope == "personal" && principal.Kind == execution.PrincipalKindService {
		respondError(w, http.StatusForbidden, "service principals cannot access personal memory")
		return
	}
	userID := principal.Subject

	if req.SessionID != "" && !requireSessionIDOwner(w, r, req.SessionID) {
		return
	}
	// A Bot turn (Lead or specialist) from an OAuth client needs the bots
	// scope, and a Code Cloud turn the code scope, as well as chat.
	// Server-started role turns reuse the caller's principal, so they are
	// gated the same way.
	if scope := missingTurnScope(r, effectiveApp, req.SessionID); scope != "" {
		respondScopeRequired(w, scope)
		return
	}
	// Process role sessions accept only server-started turns, whatever app
	// namespace the client names (the binding, not the request, decides).
	if req.SessionID != "" {
		if _, isRole := codeRoleMain(r, req.SessionID); isRole {
			if tr, ok := codeTurnRoleFrom(r.Context()); !ok || tr.Role == "" {
				respondError(w, http.StatusForbidden, errCodeRoleSessionForbidden)
				return
			}
		}
	}
	// Bot role sessions likewise accept only server-started role turns.
	if req.SessionID != "" {
		if _, isRole := botRoleMain(r, req.SessionID); isRole {
			if tr, ok := codeTurnRoleFrom(r.Context()); !ok || tr.Role == "" {
				respondError(w, http.StatusForbidden, errBotRoleSessionForbidden)
				return
			}
		}
	}
	if req.SessionID != "" && IsBotApp(effectiveApp) {
		botBeforeUserTurn(r, req.SessionID)
	}
	// A follow-up to a delivered run reopens it for the Orchestrator; if the
	// turn is then rejected before it starts, the reopen is undone.
	codeTurnAdmitted := false
	if req.SessionID != "" && IsCodeCloudApp(effectiveApp) {
		if revert := codeProcessBeforeUserTurn(r, req.SessionID); revert != nil {
			defer func() {
				if !codeTurnAdmitted {
					revert()
				}
			}()
		}
	}

	cm := GetChatManager()
	if err := cm.ensureReady(r.Context()); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Set up SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		respondError(w, http.StatusInternalServerError, "Streaming unsupported")
		return
	}

	comp := cm.components
	chatAgent := comp.ChatAgent

	// Serialize only admission, not the lifetime of the SSE viewer. Ordinary
	// non-plan sessions retain the existing replacement/stop behavior.
	unlockAdmission := func() {}
	if req.SessionID != "" {
		unlockAdmission = lockPlanSession(principal, effectiveApp, req.SessionID)
	}
	defer func() { unlockAdmission() }()

	// Resolve session service per-request:
	// Platform mode: regular chat uses personal sessions (private-first);
	// fleet sub-sessions use team sessions (shared).
	// Personal mode falls back to the singleton file-based session service.
	var sessionService session.Service
	var titleSetter SessionTitleSetter
	if svc := store.FromRequest(r); svc != nil && svc.PersonalSessions != nil {
		sessionService = svc.PersonalSessions
		titleSetter = svc.PersonalSessions
	} else if svc := store.FromRequest(r); svc != nil && svc.Sessions != nil {
		// Fallback: if personal sessions not wired (shouldn't happen), use team
		sessionService = svc.Sessions
		titleSetter = svc.Sessions
	} else {
		sessionService = comp.SessionService
		titleSetter = cm.fileStore() // may be nil in edge cases
	}

	if req.SessionID != "" {
		if active := getChatRunnerRegistry().Get(req.SessionID); active != nil && !active.IsDone() {
			hasPlan := false
			if runtime, bound := agent.PlanRuntimeFromContext(active.ctx); bound && runtime != nil {
				hasPlan = len(runtime.Snapshot().Steps) > 0
			}
			if hasPlan || req.PlanMode || req.GraphPlanMode || req.PlanRevisionDecision != nil || req.ApprovedPlanExecution {
				respondError(w, http.StatusConflict, "session is running")
				return
			}
		}
	}

	// Handle slash commands server-side (these are lightweight, no background runner needed)
	msg := strings.TrimSpace(req.Message)
	if (msg == "__distill_save__" || msg == "__distill_cancel__" || msg == "__distill_test_run__") && !chatAgent.HasPendingDistillReview(req.SessionID) {
		SendErrorSSE(w, flusher, "Distill review has expired or was cancelled")
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}

	// /fleet [task]: open fleet dialog, optionally pre-populated with the task
	if msg == "/fleet" || strings.HasPrefix(msg, "/fleet ") {
		task := strings.TrimSpace(strings.TrimPrefix(msg, "/fleet"))
		SendSSE(w, flusher, "fleet_redirect", map[string]interface{}{
			"task": task,
		})
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}

	// /drill: start a drill suite creation conversation
	if msg == "/drill" || strings.HasPrefix(msg, "/drill ") {
		hint := strings.TrimSpace(strings.TrimPrefix(msg, "/drill"))
		eventData := map[string]interface{}{
			"hint":                 hint,
			"wizard_system_prompt": tools.GetDrillWizardPrompt(),
			"pinned_tool_groups":   []string{"drill"},
		}
		SendSSE(w, flusher, "drill_redirect", eventData)
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}

	// /tutorial-drill-add <suite> (alias: /tutorial-add): add to an existing tutorial suite only.
	// Match longer prefixes before /tutorial-drill and /tutorial.
	if suiteName, ok := tutorialDrillAddSuite(msg); ok {
		suiteName, suiteContext, err := resolveTutorialAddContext(r.Context(), flowStoreFromRequest(r), suiteName)
		if err != nil {
			SendSSE(w, flusher, "error", map[string]interface{}{"error": err.Error()})
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return
		}
		eventData := map[string]interface{}{
			"suite_name":           suiteName,
			"wizard_kind":          "tutorial",
			"wizard_system_prompt": tools.GetTutorialAddPrompt(suiteName, suiteContext),
			"pinned_tool_groups":   []string{"drill"},
		}
		SendSSE(w, flusher, "drill_add_redirect", eventData)
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}

	// /tutorial-drill [hint] (alias: /tutorial): start tutorial drill creation.
	if hint, ok := tutorialDrillHint(msg); ok {
		eventData := map[string]interface{}{
			"hint":                 hint,
			"wizard_kind":          "tutorial",
			"wizard_system_prompt": tools.GetTutorialWizardPrompt(),
			"pinned_tool_groups":   []string{"drill"},
		}
		SendSSE(w, flusher, "drill_redirect", eventData)
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}

	// /drill-add <suite>: add new drills to an existing suite
	if strings.HasPrefix(msg, "/drill-add ") {
		suiteName := strings.TrimSpace(strings.TrimPrefix(msg, "/drill-add"))
		_, wizardPrompt, err := resolveDrillAddWizard(r.Context(), flowStoreFromRequest(r), suiteName)
		if err != nil {
			SendSSE(w, flusher, "error", map[string]interface{}{"error": err.Error()})
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return
		}
		eventData := map[string]interface{}{
			"suite_name":           suiteName,
			"wizard_system_prompt": wizardPrompt,
			"pinned_tool_groups":   []string{"drill"},
		}
		SendSSE(w, flusher, "drill_add_redirect", eventData)
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}

	// /fleet-plan: start a fleet plan creation conversation
	if msg == "/fleet-plan" || strings.HasPrefix(msg, "/fleet-plan ") {
		rawHint := strings.TrimSpace(strings.TrimPrefix(msg, "/fleet-plan"))
		draftID := ""
		hint := rawHint
		if idx := strings.Index(rawHint, " --draft="); idx >= 0 {
			hint = strings.TrimSpace(rawHint[:idx])
			draftID = strings.TrimSpace(rawHint[idx+len(" --draft="):])
		}
		if draftID == "" {
			draftID = strings.TrimSpace(r.URL.Query().Get("draft_id"))
		}
		eventData := map[string]interface{}{
			"hint": hint,
		}
		if hint != "" && draftID == "" {
			if newDraftID, err := ensureSetupDraft(r, hint, ""); err == nil {
				draftID = newDraftID
			}
		}
		if draftID != "" {
			eventData["setup_draft_id"] = draftID
		}
		if hint != "" {
			profileKey, desc, prompt, pinned, currentStepID, currentStepTitle, err := ResolveSetupWizardContext(r, hint, draftID)
			if err == nil && prompt != "" {
				if desc != "" {
					eventData["wizard_description"] = desc
				}
				eventData["wizard_system_prompt"] = prompt
				if profileKey != "" {
					eventData["setup_profile_key"] = profileKey
				}
				if len(pinned) > 0 {
					eventData["pinned_tool_groups"] = pinned
				}
				if currentStepID != "" {
					eventData["current_setup_step"] = currentStepID
					eventData["current_setup_step_title"] = currentStepTitle
				}
			}
		}
		SendSSE(w, flusher, "fleet_plan_redirect", eventData)
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}

	if strings.HasPrefix(msg, "/") && (msg != "/distill" || req.SessionID == "") {
		// Use ctx for slash commands so they inherit the app name context
		handleSlashCommand(r, w, flusher, cm, sessionService, msg, userID, req.SessionID, effectiveApp)
		return
	}

	// Intercept tutorial blueprint approval / cancel / revise intents.
	// Approve emits the approved card then rewrites msg so ChatRunner continues
	// refine → validate_drill → save_drill in the same SSE stream.
	if req.PlanRevisionDecision == nil && !req.ApprovedPlanExecution && req.SessionID != "" && chatAgent.HasPendingTutorialBlueprint(req.SessionID) {
		handled, rewrite := handleTutorialBlueprintIntent(r, w, flusher, chatAgent, sessionService, userID, req.SessionID, msg)
		if handled {
			return
		}
		if rewrite != "" {
			msg = rewrite
		}
	}

	// Lazy reconstruction of active app state from session history.
	// Handles the case where the server restarted and in-memory state was lost.
	if req.SessionID != "" && !chatAgent.HasActiveApp(req.SessionID) {
		getResp, err := sessionService.Get(r.Context(), &session.GetRequest{
			AppName:   effectiveApp,
			UserID:    userID,
			SessionID: req.SessionID,
		})
		if err == nil && getResp != nil && getResp.Session != nil {
			if app := reconstructActiveApp(getResp.Session.Events()); app != nil {
				chatAgent.SetActiveApp(req.SessionID, app)
			}
		}
	}

	// Intercept messages for active app refinement (iterative visual app loop).
	// Unlike distill (which fully intercepts), "refine" falls through to normal
	// agent flow with context injection; only "save" is handled as early-return.
	if msg != "/distill" && !chatAgent.HasPendingDistillReview(req.SessionID) && req.PlanRevisionDecision == nil && !req.ApprovedPlanExecution && req.SessionID != "" && chatAgent.HasActiveApp(req.SessionID) {
		llmFunc := makeLLMFuncFromModel(comp.LLM)
		appIntent := chatAgent.ClassifyAppIntent(r.Context(), msg, llmFunc)

		switch appIntent.Intent {
		case agent.AppIntentSave, agent.AppIntentDone:
			// User wants to save the app — persist to disk, clear state, acknowledge
			activeApp := chatAgent.GetActiveApp(req.SessionID)
			userText := msg
			if msg == "__app_save__" || msg == "__app_done__" || strings.HasPrefix(msg, "__app_save__:") {
				userText = "Save"
			}
			persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "user", userText, "")

			// Save the app to disk
			var savedPath, savedName string
			if activeApp != nil {
				// Use custom name from LLM classification if provided, otherwise fall back to auto-title
				appName := activeApp.Title
				if appIntent.SaveName != "" {
					appName = appIntent.SaveName
				}
				savedApp := &apps.VisualApp{
					Name:        appName,
					Description: appName,
					Code:        activeApp.Code,
					Version:     activeApp.Version,
					SessionID:   req.SessionID,
				}
				var saveErr error
				// Save to personal store first, team store as fallback.
				if svc := store.FromRequest(r); svc != nil && svc.PersonalApps != nil {
					savedPath, saveErr = svc.PersonalApps.Save(r.Context(), savedApp)
				} else if svc := store.FromRequest(r); svc != nil && svc.Apps != nil {
					savedPath, saveErr = svc.Apps.Save(r.Context(), savedApp)
				} else {
					saveErr = fmt.Errorf("app store not available")
				}
				if saveErr != nil {
					slog.Error("failed to save app", "error", saveErr)
				}
				savedName = apps.Slugify(appName)
			}

			chatAgent.ClearActiveApp(req.SessionID)

			responseText := "App saved! You can find it in the Apps tab, or continue chatting."
			if savedPath == "" {
				responseText = "App refinement complete. You can continue chatting or start a new app."
			}
			SendSSE(w, flusher, "text", map[string]interface{}{"text": responseText})
			SendSSE(w, flusher, "app_saved", map[string]interface{}{
				"name": savedName,
				"path": savedPath,
			})
			persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "model", responseText, "")
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return

		case agent.AppIntentRefine:
			// Inject current app source into system context so the LLM
			// knows it's refining an existing component, then fall through
			// to the normal agent flow.
			activeApp := chatAgent.GetActiveApp(req.SessionID)
			if activeApp != nil {
				refinementCtx := agent.BuildAppRefinementContext(activeApp)
				if req.SystemContext != "" {
					req.SystemContext = req.SystemContext + "\n\n" + refinementCtx
				} else {
					req.SystemContext = refinementCtx
				}
				// Record the modification request in the active app history
				chatAgent.RecordAppModification(req.SessionID, msg)
			}
			// Fall through to normal agent flow

		case agent.AppIntentUnrelated:
			// Clear active app context and proceed normally
			chatAgent.ClearActiveApp(req.SessionID)
			// Fall through to normal agent flow
		}
	}

	// Create or resume session
	sessionID := req.SessionID
	isNew := false
	if sessionID == "" {
		resp, err := sessionService.Create(r.Context(), &session.CreateRequest{
			AppName: effectiveApp,
			UserID:  userID,
		})
		if err != nil {
			SendErrorSSE(w, flusher, fmt.Sprintf("Failed to create session: %v", err))
			return
		}
		sessionID = resp.Session.ID()
		isNew = true
	}

	// Prepare user message. Image-only sends (paste, no caption) must still
	// be a user turn — Bedrock rejects a request whose last message is
	// assistant ("does not support assistant message prefill").
	userMsg := studioUserContent(msg, req.Attachments)

	// Seed ActiveApp from system context when opening a saved app for refinement.
	// This avoids making the LLM re-emit the component on the first turn.
	var seededAppPreview map[string]any
	if isNew && req.SystemContext != "" {
		if code, title := extractAppFromSystemContext(req.SystemContext); code != "" {
			appID := uuid.New().String()
			activeApp := &agent.ActiveApp{
				AppID:    appID,
				Title:    title,
				Code:     code,
				Versions: []string{},
				Version:  1,
			}
			chatAgent.SetActiveApp(sessionID, activeApp)
			persistAppPreview(r.Context(), sessionService, userID, sessionID, code, title, 1, appID)
			seededAppPreview = map[string]any{
				"code":    code,
				"title":   title,
				"version": 1,
				"appId":   appID,
			}
		}
	}

	// Launch background runner — the agent runs independently of this HTTP request.
	runner := newChatRunner(sessionID, userID, effectiveApp, isNew)
	if codeServerTurnFrom(r.Context()) {
		runner.MarkUnattended()
	}
	principalCtx, principalErr := execution.WithPrincipal(runner.ctx, principal)
	if principalErr != nil {
		SendErrorSSE(w, flusher, "Failed to establish execution identity")
		return
	}
	runner.ctx = principalCtx
	runner.ctx = store.WithDebugEnabled(runner.ctx, req.Debug)
	if req.Debug {
		if diagnosticsStore, ok := sessionService.(store.SessionStore); ok {
			runner.ctx = store.WithCacheDiagnosticRecorder(runner.ctx, func(ctx context.Context, diagnostic store.CacheDiagnostic) error {
				return diagnosticsStore.AppendCacheDiagnostic(ctx, sessionID, diagnostic)
			})
		}
	}
	runner.titleWaitTimeout = 30 * time.Second // wait for title refine before closing SSE
	if files := chatFilesFromAttachments(req.Attachments); len(files) > 0 {
		runner.InjectChatFiles(files)
	}

	// Resolve the model before capturing scoped inputs so nested calls see the
	// same request-local model rather than the bootstrap placeholder.
	requestLLM := comp.LLM
	if requestLLM == nil {
		requestLLM = chatAgent.LLM
	}
	requestConfig := effectiveAppConfig(r)
	if store.FromRequest(r) != nil && cm.llmPool != nil {
		requestConfig = resolveStudioRequestConfig(r, req, sessionID, isNew)
		if requestConfig.General.DefaultProvider == "" {
			SendErrorSSE(w, flusher, "no AI model configured — run /model to choose a provider and model")
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return
		}
		resolvedLLM, llmErr := cm.llmPool.Get(r.Context(), requestConfig.General.DefaultProvider, requestConfig.General.DefaultModel, requestConfig)
		if llmErr != nil {
			SendErrorSSE(w, flusher, llmErr.Error())
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return
		}
		requestLLM = resolvedLLM
		runner.InjectLLM(resolvedLLM)
	}

	// Resolve the same scoped inputs used by non-HTTP Chat consumers. Identity,
	// session admission, streaming, and scheduler transport stay in the API.
	var runtimeServices *store.Services
	if svc := store.FromRequest(r); svc != nil {
		copy := *svc
		copy.FleetSetupProfiles = getSetupProfileStore(svc)
		copy.FleetSetupDrafts = getSetupDraftStore(svc)
		runtimeServices = &copy
	}
	pu := GetPlatformUser(r)
	canDeleteTeamMemory := pu != nil && CanManageTeam(r, pu)
	canDeleteOrgMemory := pu != nil && CanManageOrg(pu)
	runtimeOptions := chatruntime.BuildOptions{
		Principal: principal, Services: runtimeServices,
		ResourceScope: chatruntime.ResourceScopePersonal,
		MemoryScope:   store.MemoryScope(requestedMemoryScope),
		AppConfig:     requestConfig, MCPConfig: loadMCPConfigForRequest(r),
		Pool: comp.SandboxPool, FilesystemSkills: comp.FilesystemSkills,
		CredentialResolver: credentialResolverForRequest(r), Redactor: chatAgent.Redactor,
		FallbackPolicy: chatruntime.FallbackAllowed, Debug: chatAgent.DebugMode,
		Templates: chatruntime.SandboxSelectors{TemplateLayerChain: resolveTemplateLayerChain, TemplateImage: resolveTemplateImage, BaseLayerChain: resolveBaseLayerChain, BaseImage: resolveBaseImage},
		MemoryDeleteAuthorizer: func(_ context.Context, entry *store.MemorySearchResult, scope string) error {
			allowed := scope == string(store.MemoryScopePersonal)
			if scope == string(store.MemoryScopeTeam) {
				allowed = entry.CreatedBy == principal.Subject || canDeleteTeamMemory
			}
			if scope == string(store.MemoryScopeOrg) {
				allowed = entry.CreatedBy == principal.Subject || canDeleteOrgMemory
			}
			if allowed {
				return nil
			}
			return fmt.Errorf("permission denied: you can only delete memories you created or that you have admin access to")
		},
	}
	if chatAgent.PlatformReflector != nil {
		runtimeOptions.MemorySaveOrMerge = chatAgent.PlatformReflector.MemorySaveOrMergeFunc()
	}
	codeCloud := IsCodeCloudApp(effectiveApp)
	botSession := IsBotApp(effectiveApp)
	if botSession && (comp.RuntimeFactory == nil || comp.SandboxPool == nil) {
		runner.Stop()
		SendErrorSSE(w, flusher, "Bots require the sandbox to be enabled")
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}
	if codeCloud && (comp.RuntimeFactory == nil || comp.SandboxPool == nil) {
		runner.Stop()
		SendErrorSSE(w, flusher, codeCloudSandboxRequiredMessage)
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}
	// Code Cloud turns always use the scoped factory (even in personal mode)
	// so the code agent executes inside the session container.
	useScopedRuntime := (requestIsPlatformMode(r) || codeCloud || botSession) && comp.RuntimeFactory != nil
	if useScopedRuntime {
		runtimeOptions.FallbackPolicy = chatruntime.FallbackForbidden
		if !requestIsPlatformMode(r) && (codeCloud || botSession) {
			// Personal-mode Code Cloud: the operator's host config, MCP
			// servers (incl. codegraph) and credentials remain authoritative,
			// exactly as for ordinary personal Chat. Execution still moves
			// into the session container via the scoped factory.
			runtimeOptions.FallbackPolicy = chatruntime.FallbackAllowed
		}
		runtimeOptions.Redactor = credentials.NewRedactor()
		runtimeOptions.Debug = req.Debug
		runtimeOptions.LLM = requestLLM
		runtimeOptions.SessionService, _ = sessionService.(store.SessionStore)
		runtimeOptions.MemorySaveOrMerge = (&agent.PlatformReflector{LLM: requestLLM, DebugMode: req.Debug}).MemorySaveOrMergeFunc()
		runtimeOptions.ProviderFactory = provider.GetProvider
	}
	// Callbacks carry the admitted session identity explicitly: strict Bind masks
	// inherited store keys, including SessionID. Never take it from an SSE viewer.
	if merge := runtimeOptions.MemorySaveOrMerge; merge != nil {
		runtimeOptions.MemorySaveOrMerge = func(ctx context.Context, target store.MemoryStore, entry store.MemoryEntry) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			caller, ok := execution.PrincipalFromContext(ctx)
			if !ok || !reflect.DeepEqual(caller, principal) {
				return fmt.Errorf("scoped Chat memory owner mismatch")
			}
			entry.SessionID = sessionID
			return merge(store.WithSessionID(ctx, sessionID), target, entry)
		}
	}
	// Capture scheduler authority before Build: strict factory/tool re-binds must
	// restore this callback rather than inherit one from the viewer context.
	// Keep cron's job-scoped credential routing for test_first execution.
	if reqSvc := runtimeServices; reqSvc != nil && (reqSvc.Scheduler != nil || reqSvc.PersonalScheduler != nil) {
		runtimeOptions.RunJob = func(ctx context.Context, jobID string) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			caller, ok := execution.PrincipalFromContext(ctx)
			if !ok || !reflect.DeepEqual(caller, principal) {
				return "", fmt.Errorf("scoped Chat scheduler owner mismatch")
			}
			ctx = store.WithSessionID(ctx, sessionID)
			storeJob, _, jobScope := findSchedulerJob(ctx, reqSvc, jobID)
			if storeJob == nil || (jobScope == store.JobScopePersonal && storeJob.OwnerID != "" && storeJob.OwnerID != principal.Subject) {
				return "", fmt.Errorf("job %q not found", jobID)
			}
			if storeJob.Mode == string(scheduler.ModeBotRoutine) {
				return "", fmt.Errorf("Bot routines are managed from the Bot")
			}
			storeJob.Scope = jobScope
			job := storeJobToSchedulerJob(storeJob)
			execCtx := buildSchedulerExecContext(ctx, reqSvc, jobScope, storeJob)

			if exec := GetExecutor(); exec != nil {
				return exec.Execute(execCtx, job)
			}

			cm := GetChatManager()
			if cm.components == nil || cm.components.ChatAgent == nil {
				return "", fmt.Errorf("chat agent not initialized — cannot test-execute job")
			}
			// SECURITY (ART containment): the scheduler executor's
			// ReadSessionFile reads a model-supplied astonish-report path, so a
			// job prompt or prompt injection could name a host path (e.g.
			// /proc/self/environ). Decide platform mode from the REQUEST's
			// resolved store, not config.yaml on disk: older installs run a
			// SQLite multi-user store in memory while the config file still
			// records an empty/file backend, so a config check would fail open.
			// requestIsPlatformMode is fail-closed (platform store OR platform
			// user); trusted single-tenant (file backend / local Code) retains
			// the host fallback.
			reportPlatformMode := requestIsPlatformMode(r)
			localExec := &scheduler.Executor{
				ChatAgent:       cm.components.ChatAgent,
				SessionService:  cm.components.SessionService,
				ProviderName:    cm.components.ProviderName,
				ModelName:       cm.components.ModelName,
				RunHeadless:     GetRunHeadlessFunc(),
				ReadSessionFile: guardedHostReadSessionFile(reportPlatformMode),
			}
			// Match daemon SetGatewayConfig so SessionBridge can PreSeed/AutoApprove.
			if appCfg := effectiveAppConfig(r); appCfg != nil && appCfg.Sandbox.OpenShell.GatewayAddr != "" {
				cfg := openshell.GRPCClientConfig{
					Addr: appCfg.Sandbox.OpenShell.GatewayAddr,
					TLS:  appCfg.Sandbox.OpenShell.OpenShellGatewayTLS(),
				}
				localExec.GatewayConfig = &cfg
			}
			if appCfg := effectiveAppConfig(r); appCfg != nil {
				cfg := appCfg
				localExec.DestroySandbox = func(ctx context.Context, sessionID string) error {
					return sandbox.DestroySessionEverywhere(ctx, cfg, sessionID, nil)
				}
			}
			if cm.components != nil && cm.components.SandboxPool != nil {
				pool := cm.components.SandboxPool
				localExec.InvalidateSandboxClient = func(sessionID string) {
					pool.Remove(sessionID)
				}
			}
			return localExec.Execute(execCtx, job)
		}
	}

	if err := chatruntime.PreflightAuthority(r.Context(), runtimeOptions); err != nil {
		slog.Error("scoped chat authority preflight failed", "error", err)
		runner.Stop()
		SendErrorSSE(w, flusher, "Failed to resolve scoped Chat runtime")
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}
	// Storage stores consume the admitted scope keys, not ambient viewer values.
	r = r.WithContext(store.WithTeamSlug(store.WithOrgSlug(r.Context(), principal.OrgSlug), principal.TeamSlug))
	// Admit immutable storage and mount its public subtree before runtime preparation.
	// Preflight above preserves authority-first errors without preparing tools/compute.
	// No failed read may select another adapter.
	// Code Cloud sessions keep their workspace in the session container's own
	// overlay (paused/resumed with it); shared session file storage is not
	// mounted over it. The pool client was prepared by /api/code/sessions.
	if ss, ok := sessionService.(store.SessionStore); ok && !codeCloud && !botSession {
		if err := admitSessionFiles(r, ss, sessionID, isNew); err != nil {
			slog.Error("session file storage admission failed", "session_id", sessionID, "error", err)
			SendErrorSSE(w, flusher, "Session file storage admission failed")
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			runner.Stop()
			return
		}
	}
	if fs, ok := sessionService.(*persistentsession.FileStore); ok && !isNew {
		if err := admitLegacyLocalSessionFiles(r, fs, sessionID); err != nil {
			SendErrorSSE(w, flusher, "Legacy local storage admission failed")
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			runner.Stop()
			return
		}
	}
	if ss, ok := sessionService.(store.SessionFileBindingStore); ok && !codeCloud && !botSession {
		binding, err := ss.GetSessionFileBinding(r.Context(), sessionID)
		if err != nil {
			SendErrorSSE(w, flusher, "Session workspace resolution failed")
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			runner.Stop()
			return
		}
		runtimeOptions.SessionWorkspaceBinding = binding.Clone()
		if binding != nil && binding.Adapter == store.SharedFilesV1 {
			binder, ok := comp.SandboxPool.(sandbox.SessionWorkspaceBinder)
			if !ok {
				SendErrorSSE(w, flusher, "Session workspace mounting unavailable")
				SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
				runner.Stop()
				return
			}
			if err := binder.BindSessionWorkspace(sessionID, *binding); err != nil {
				SendErrorSSE(w, flusher, "Session workspace mounting failed")
				SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
				runner.Stop()
				return
			}
		}
	}

	runtimeInputs, runtimeErr := chatruntime.Build(r.Context(), runtimeOptions)
	if runtimeErr != nil {
		slog.Error("scoped chat runtime build failed", "error", runtimeErr)
		runner.Stop()
		SendErrorSSE(w, flusher, "Failed to resolve scoped Chat runtime")
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	} // Admission owns attempt resources until the runner goroutine takes over.
	var runtimeCleanup func()
	var cleanupOnce sync.Once
	cleanupAttempt := func() {
		cleanupOnce.Do(func() {
			if runtimeCleanup != nil {
				runtimeCleanup()
			}
			_ = runtimeInputs.Close()
		})
	}
	transferred := false
	defer func() {
		if !transferred {
			cleanupAttempt()
			runner.Stop()
		}
	}()
	runner.ctx, runtimeErr = runtimeInputs.Bind(runner.ctx)
	// Session storage may use a transport-specific local user ID rather than
	// the authenticated principal subject. Preserve that existing child-session key.
	if runtimeErr == nil {
		runner.InjectUserID(userID)
	}
	if runtimeErr != nil {
		SendErrorSSE(w, flusher, "Failed to bind scoped Chat runtime")
		SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
		return
	}

	if appCfg := runtimeOptions.AppConfig; appCfg != nil && appCfg.Sandbox.OpenShell.GatewayAddr != "" {
		runner.InjectGatewayConfig(openshell.GRPCClientConfig{Addr: appCfg.Sandbox.OpenShell.GatewayAddr, TLS: appCfg.Sandbox.OpenShell.OpenShellGatewayTLS()})
	}

	var planRuntime *agent.PlanRuntime
	var planErr error
	initializePlan := StudioChatPlanInitializer(func(verify func(string) (int, string, error)) (*agent.PlanRuntime, error) {
		if _, bound := agent.PlanRuntimeFromContext(runner.ctx); bound {
			return nil, fmt.Errorf("plan runtime already bound")
		}
		planRuntime, planErr = newSessionPlanRuntime(runner.ctx, sessionService, userID, effectiveApp, sessionID, verify, runner.emitEvent)
		return planRuntime, planErr
	})
	if !useScopedRuntime {
		if _, err := initializePlan(scopedPlanVerifier(runner.ctx, comp.SandboxPool, sessionID)); err != nil {
			SendErrorSSE(w, flusher, err.Error())
			return
		}
	}

	// If we seeded an app preview, emit it through the runner so the frontend
	// shows the AppPreviewCard immediately (before the LLM responds).
	if seededAppPreview != nil {
		runner.emitEvent("app_preview", seededAppPreview)
	}

	if useScopedRuntime {
		attempt, err := comp.RuntimeFactory(runner.ctx, StudioChatRuntimeRequest{
			PlanInitializer: initializePlan,
			Inputs:          runtimeInputs, AppConfig: runtimeOptions.AppConfig, LLM: requestLLM,
			SessionService: sessionService, SessionID: sessionID, UserID: userID, AppName: effectiveApp,
			ProviderName: requestConfig.General.DefaultProvider, ModelName: requestConfig.General.DefaultModel,
			Debug: req.Debug, AutoApprove: req.AutoApprove,
			NativeTools: append(codeCloudNativeTools(r, codeCloud, comp.SandboxPool, codeToolSessionID(r, sessionID), &codeChecklistSink{svc: sessionService, app: effectiveApp, user: userID, sessionID: sessionID, emit: runner.emitEvent}),
				botNativeTools(r, botSession, sessionID)...),
			Secrets:        codeCloudSessionSecrets(r, codeCloud, comp.SandboxPool, codeToolSessionID(r, sessionID)),
			ToolGroups:     agentTurnToolGroups(r, botSession),
			OwnerSessionID: codeTurnOwnerSessionID(r.Context(), sessionID),
		})
		if attempt != nil {
			runtimeCleanup = attempt.Cleanup
		}
		if err != nil || attempt == nil || attempt.ChatAgent == nil {
			slog.Error("scoped chat runtime construction failed", "session_id", sessionID, "error", err)
			msg := "Failed to construct scoped Chat runtime"
			var imgErr *sandbox.SandboxImageError
			if errors.As(err, &imgErr) {
				// Operator-actionable and secret-free: say which image and how to fix it.
				msg = "Sandbox unavailable: " + imgErr.Error()
			} else if errors.Is(err, sandbox.ErrPriorSessionContainerRunning) {
				msg = "This session's previous sandbox is still running. Stop it or try again shortly."
			}
			SendErrorSSE(w, flusher, msg)
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return
		}
		// Preserve the existing manager-owned distillation/tutorial lifecycle.
		// Only data and its mutex are shared; execution callbacks remain fresh.
		attempt.ChatAgent.ShareConversationState(chatAgent)
		// Active app previews are presentation state reconstructed above, not
		// authority. Transfer only this session's state to the isolated agent.
		if activeApp := chatAgent.GetActiveApp(sessionID); activeApp != nil {
			attempt.ChatAgent.SetActiveApp(sessionID, activeApp)
		}
		chatAgent = attempt.ChatAgent
		for _, n := range attempt.Notices {
			if n != "" {
				runner.emitEvent("system", map[string]any{"content": n})
			}
		}
	}
	if codeCloud {
		// A turn is activity: the idle sweep never pauses a working session.
		codeTurnActivity(r, sessionID, runner.IsDone)
		runner.InjectGraphPlanMode(req.GraphPlanMode)
		kind := sandbox.BackendKind("")
		if requestConfig != nil {
			kind = sandbox.BackendKind(requestConfig.Sandbox.BackendKind())
		}
		ws := CodeCloudWorkspaceFor(kind)
		sessionCtx := CodeCloudSystemContext(ws)
		if hint := codeSessionDataHint(comp.SandboxPool); hint != "" {
			sessionCtx += "\n" + hint
		}
		if setup := codeCloudSetupSessionContext(r, sessionID, ws, codeDockerCapable(comp.SandboxPool)); setup != "" {
			sessionCtx += "\n\n" + setup
		}
		if orch := codeProcessTurnContext(r, sessionID); orch != "" {
			sessionCtx += "\n\n" + orch
		}
		runner.InjectSessionContext(sessionCtx)
	}
	if botSession {
		codeTurnActivity(r, sessionID, runner.IsDone)
		// Lead and roles share the Bot's computer (the main session's).
		runner.InjectBotWorkspace(newBotContainerWorkspace(comp.SandboxPool, codeToolSessionID(r, sessionID)))
		ws := CodeCloudWorkspaceFor("")
		if requestConfig != nil {
			ws = CodeCloudWorkspaceFor(sandbox.BackendKind(requestConfig.Sandbox.BackendKind()))
		}
		sessionCtx := BotSystemContext(ws, botSearchToolName(requestConfig))
		if lead := botTurnContext(r, sessionID, comp.SandboxPool); lead != "" {
			sessionCtx += "\n\n" + lead
		}
		runner.InjectSessionContext(sessionCtx)
	}

	// Construction must supply verification before the runtime becomes authority.
	if planRuntime == nil {
		SendErrorSSE(w, flusher, "Scoped Chat plan runtime unavailable")
		SendSSE(w, flusher, "done", map[string]any{"done": true})
		return
	}
	if req.PlanMode || req.GraphPlanMode {
		// Plan mode permits replacement, but never grants execution consent.
		_ = planRuntime.AllowInitialPlanReplacement()
	}
	runner.ctx = agent.WithPlanRuntime(runner.ctx, planRuntime)
	if d := req.PlanRevisionDecision; d != nil {
		if _, err := planRuntime.ResolveRevision(d.PlanID, d.ProposalID, d.BaseRevision, d.Decision); err != nil {
			SendSSE(w, flusher, "error", map[string]any{"error": err.Error(), "code": agent.PlanRuntimeErrorCode(err)})
			SendSSE(w, flusher, "done", map[string]any{"done": true})
			return
		}
	}
	if req.ApprovedPlanExecution {
		if planErr = approveInitialSessionPlan(planRuntime); planErr != nil {
			SendSSE(w, flusher, "error", map[string]any{"error": planErr.Error(), "code": agent.PlanRuntimeErrorCode(planErr)})
			SendSSE(w, flusher, "done", map[string]any{"done": true})
			return
		}
	}

	// Distillation is an execution attempt too: use the newly constructed agent
	// and its bound authority, never the manager's bootstrap model or callbacks.
	if msg == "/distill" || (req.SessionID != "" && chatAgent.HasPendingDistillReview(req.SessionID)) {
		boundCtx, err := runtimeInputs.Bind(r.Context())
		if err != nil {
			SendErrorSSE(w, flusher, "Failed to bind scoped distillation runtime")
			return
		}
		r = r.WithContext(context.WithValue(store.WithSessionID(boundCtx, sessionID), appNameContextKey, effectiveApp))
	}
	if msg == "/distill" {
		handleSlashCommand(r, w, flusher, cm, sessionService, msg, userID, sessionID, effectiveApp, chatAgent)
		return
	}

	// Intercept messages for pending distill review (interactive modification loop).
	if req.PlanRevisionDecision == nil && !req.ApprovedPlanExecution && req.SessionID != "" && chatAgent.HasPendingDistillReview(req.SessionID) {
		intent := chatAgent.ClassifyDistillReviewIntent(r.Context(), msg)

		switch intent {
		case agent.DistillIntentSave:
			// Save the flow — persist a clean user message
			userText := msg
			if msg == "__distill_save__" {
				userText = "Save Flow"
			}
			persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "user", userText, "")

			// Enrich context with composite FlowStore (personal-first) so
			// SaveDistillReview persists to the user's personal store.
			saveCtx := r.Context()
			if svc := store.FromRequest(r); svc != nil && (svc.PersonalFlows != nil || svc.Flows != nil) {
				saveCtx = store.WithFlowStore(saveCtx, store.NewCompositeFlowStore(svc.PersonalFlows, svc.Flows))
			}

			filePath, runCmd, err := chatAgent.SaveDistillReview(saveCtx, req.SessionID)
			if err != nil {
				errText := fmt.Sprintf("Failed to save flow: %v", err)
				SendSSE(w, flusher, "text", map[string]interface{}{"text": errText})
				persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "model", errText, "")
			} else {
				SendSSE(w, flusher, "distill_saved", map[string]interface{}{
					"filePath":   filePath,
					"runCommand": runCmd,
				})
				persistDistillSaved(r.Context(), sessionService, userID, req.SessionID, filePath, runCmd)
			}
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return

		case agent.DistillIntentCancel:
			persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "user", msg, "")
			chatAgent.CancelDistillReview(req.SessionID)
			responseText := "Distill review cancelled."
			SendSSE(w, flusher, "text", map[string]interface{}{"text": responseText})
			persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "model", responseText, "")
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return

		case agent.DistillIntentTestRun:
			persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "user", msg, "")

			if chatAgent.FlowRunner == nil {
				errText := "Test run is not available — the flow runner is not configured in this environment."
				SendSSE(w, flusher, "text", map[string]interface{}{"text": errText})
				persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "model", errText, "")
				SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
				return
			}

			SendSSE(w, flusher, "text", map[string]interface{}{"text": "Running test execution with the original parameters...\n\n"})

			// Inject PG credential store into dry-run context so that
			// BeforeToolCallback in the flow agent can resolve {{CREDENTIAL:...}}
			// placeholders in tool arguments (e.g., shell_command).
			dryCtx := r.Context()
			if svc := store.FromRequest(r); svc != nil && (svc.PersonalCredentials != nil || svc.Credentials != nil) {
				dryCtx = store.WithCredentialStore(dryCtx, store.NewMergedCredentialStore(svc.PersonalCredentials, svc.Credentials))
			}
			dryResult, dryErr := chatAgent.DryRunDistilledFlow(dryCtx, req.SessionID)

			var analysisText string
			if dryErr != nil {
				analysisText = fmt.Sprintf("**Test run failed to start:** %v\n\nThe flow could not be executed. This may indicate a configuration issue. You can say \"fix it\" and I'll attempt to correct the flow, or describe specific changes you'd like.", dryErr)
			} else {
				// Use LLM to intelligently evaluate the result
				assessment := chatAgent.EvaluateDryRunResult(r.Context(), req.SessionID, dryResult)

				if dryResult.Success {
					output := strings.TrimSpace(dryResult.Output)
					if output != "" && len(output) > 3000 {
						output = output[:3000] + "\n... (truncated)"
					}
					if output != "" {
						analysisText = fmt.Sprintf("**Test run completed.**\n\n**Output:**\n```\n%s\n```\n\n%s", output, assessment)
					} else {
						analysisText = fmt.Sprintf("**Test run completed.**\n\n%s", assessment)
					}
				} else {
					output := strings.TrimSpace(dryResult.Output)
					if len(output) > 2000 {
						output = output[:2000] + "\n... (truncated)"
					}
					analysisText = fmt.Sprintf("**Test run failed.**\n\n%s", assessment)
					if output != "" {
						analysisText += fmt.Sprintf("\n\n**Partial output:**\n```\n%s\n```", output)
					}
				}
			}

			SendSSE(w, flusher, "text", map[string]interface{}{"text": analysisText})
			persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "model", analysisText, "")
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return

		default: // DistillIntentModify
			persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "user", msg, "")
			SendSSE(w, flusher, "text", map[string]interface{}{"text": "Modifying flow...\n"})
			review, err := chatAgent.ModifyDistillReview(r.Context(), req.SessionID, msg)
			if err != nil {
				errText := fmt.Sprintf("Failed to modify flow: %v\nYou can try another change, type `save` to save as-is, or `cancel` to abort.", err)
				SendSSE(w, flusher, "text", map[string]interface{}{"text": errText})
				persistSessionMessage(r.Context(), sessionService, userID, req.SessionID, "model", errText, "")
			} else {
				SendSSE(w, flusher, "distill_preview", map[string]interface{}{
					"yaml":        review.YAML,
					"flowName":    review.FlowName,
					"description": review.Description,
					"tags":        review.Tags,
					"explanation": review.Explanation,
				})
				persistDistillPreview(r.Context(), sessionService, userID, req.SessionID, review)
			}
			SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
			return
		}
	}

	registry := getChatRunnerRegistry()
	registry.Register(sessionID, runner)
	codeTurnAdmitted = true
	if observe, ok := r.Context().Value(codeTurnObserverKey{}).(func(*ChatRunner)); ok && observe != nil {
		observe(runner) // server-started Code Cloud turn (code_process_turn.go)
	}
	if codeCloud {
		// A user's own turn in a session with an open process run: the
		// driver continues with this request's context once it ends.
		codeProcessAfterUserTurn(r, sessionID, runner)
	}
	if botSession {
		botAfterUserTurn(r, sessionID, runner, msg)
	}
	unlockAdmission()
	unlockAdmission = func() {}

	// Also register the runner's cancel in the ChatManager so the stop endpoint
	// (POST /api/studio/sessions/{id}/stop) can cancel the background runner.
	cm.registerStream(sessionID, runner.Stop)

	transferred = true
	go func() {
		defer cleanupAttempt()
		defer registry.Unregister(sessionID)
		defer cm.unregisterStream(sessionID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("chat runner panic recovered",
					"session", sessionID,
					"panic", fmt.Sprintf("%v", r))
				runner.EmitPanicError(fmt.Sprintf("Internal error: %v", r))
			}
		}()
		runner.Run(chatAgent, sessionService, comp.LLM, titleSetter, userMsg, msg, req.AutoApprove, req.SystemContext, req.PinnedToolGroups, req.PlanMode)
	}()

	// Become an SSE viewer: subscribe to the runner and forward events to the browser.
	streamRunnerEvents(w, flusher, r.Context(), runner)
}

// StudioChatStreamHandler handles GET /api/studio/sessions/{id}/stream.
// It reconnects to an active background chat runner, replaying missed events
// and then streaming live events. If no runner is active, it returns 404.
func StudioChatStreamHandler(w http.ResponseWriter, r *http.Request) {
	sessionID := mux.Vars(r)["id"]
	if sessionID == "" {
		respondError(w, http.StatusBadRequest, "session ID required")
		return
	}
	if !requireSessionIDOwner(w, r, sessionID) {
		return
	}

	registry := getChatRunnerRegistry()
	runner := registry.Get(sessionID)
	if runner == nil {
		respondError(w, http.StatusNotFound, "no active runner for session")
		return
	}

	// Set up SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		respondError(w, http.StatusInternalServerError, "Streaming unsupported")
		return
	}

	streamRunnerEvents(w, flusher, r.Context(), runner)
}

// StudioChatStatusHandler handles GET /api/studio/sessions/{id}/status.
// Returns the current state of a session's background runner.
func StudioChatStatusHandler(w http.ResponseWriter, r *http.Request) {
	sessionID := mux.Vars(r)["id"]
	if sessionID == "" {
		respondError(w, http.StatusBadRequest, "session ID required")
		return
	}
	if !requireSessionIDOwner(w, r, sessionID) {
		return
	}

	registry := getChatRunnerRegistry()
	runner := registry.Get(sessionID)

	resp := map[string]interface{}{
		"sessionId": sessionID,
		"running":   runner != nil && !runner.IsDone(),
	}
	if runner != nil {
		resp["eventCount"] = runner.EventCount()
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// streamRunnerEvents subscribes before replaying history so notifications cannot
// be missed between catch-up and live delivery. History, not the bounded channel,
// is the ordered source of truth: a slow reader may lose wakeups, never events.
func streamRunnerEvents(w http.ResponseWriter, flusher http.Flusher, httpCtx context.Context, runner *ChatRunner) {
	subscriberID := fmt.Sprintf("sse-%d", time.Now().UnixNano())
	eventCh := runner.Subscribe(subscriberID)
	defer runner.Unsubscribe(subscriberID)

	// ResponseController propagates FlushError when the writer supports it (and
	// unwraps middleware). Keep the explicit flusher fallback for legacy callers.
	controller := http.NewResponseController(w)
	flush := func() error {
		err := controller.Flush()
		if errors.Is(err, http.ErrNotSupported) && flusher != nil {
			flusher.Flush()
			return nil
		}
		return err
	}
	writeEvent := func(event ChatEvent) error {
		payload, err := json.Marshal(event.Data)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, payload); err != nil {
			return err
		}
		return flush()
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	cursor := 0
	closed := false
	for {
		if httpCtx.Err() != nil {
			return // Disconnecting this reader must not cancel the runner.
		}
		history := runner.GetHistoryFrom(cursor)
		for _, event := range history {
			if httpCtx.Err() != nil || writeEvent(event) != nil {
				return
			}
			cursor++
		}
		if len(history) > 0 {
			continue // Catch events appended while the previous batch was written.
		}
		if closed {
			return // Closure was observed BEFORE this final empty history read.
		}
		select {
		case <-httpCtx.Done():
			return
		case _, ok := <-eventCh:
			// Even a closed channel requires one last drain. IsDone is not an
			// EOF signal: a refined session_title may still follow done.
			closed = !ok
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			if flush() != nil {
				return
			}
		}
	}
}

// handleSlashCommand processes slash commands and sends results as SSE events.
// The *http.Request is required so /status can resolve the per-session model
// (personal pin → user default → team/org/platform cascade) instead of the
// process-global ChatManager.ProviderName/ModelName.
// The effectiveApp parameter ensures session creation commands use the correct app namespace.
func handleSlashCommand(r *http.Request, w io.Writer, flusher http.Flusher, cm *ChatManager, sessionService session.Service, cmd, userID, sessionID, effectiveApp string, attempt ...*agent.ChatAgent) {
	// Inject effectiveApp into context so persistSessionMessage and
	// persistDistillPreview resolve the correct namespace without needing
	// an explicit appName argument at every call site.
	ctx := context.WithValue(r.Context(), appNameContextKey, effectiveApp)
	comp := cm.components
	chatAgent := comp.ChatAgent
	if len(attempt) != 0 && attempt[0] != nil {
		chatAgent = attempt[0]
	}

	switch {
	case cmd == "/help":
		SendSSE(w, flusher, "system", map[string]interface{}{
			"content": "**Available commands:**\n" +
				"- `/status` — Show current provider, model, tools, and memory status\n" +
				"- `/new` — Start a fresh conversation\n" +
				"- `/compact` — Show context window usage and compaction status\n" +
				"- `/distill` — Distill the last task into a reusable flow\n" +
				"- `/fleet [task]` — Start a fleet session with an autonomous agent team\n" +
				"- `/fleet-plan [hint]` — Create a reusable fleet plan through guided conversation\n" +
				"- `/drill [hint]` — Create a drill suite with guided wizard\n" +
				"- `/drill-add <suite>` — Add new drills to an existing suite\n" +
				"- `/tutorial-drill [hint]` — Create a tutorial (narrated) drill with guided wizard\n" +
				"- `/tutorial-drill-add <suite>` — Add tutorial drills to an existing *tutorial* suite\n" +
				"- `/help` — Show this help message",
		})

	case cmd == "/status":
		// Per-session effective model (same cascade as GET .../model-status).
		// Never read cm.components.ProviderName/ModelName — those are process-global
		// and can reflect another user's last HotSwapLLM.
		effProvider, effModel, pinnedProvider, _, _ := resolveSessionEffectiveModel(r, sessionID, store.ModelModeNormal)
		if effProvider == "" {
			effProvider = comp.ProviderName
		}
		if effModel == "" {
			effModel = comp.ModelName
		}
		status := fmt.Sprintf("**Status**\n- Provider: `%s`\n- Model: `%s`\n", effProvider, effModel)
		if pinnedProvider != "" {
			status += "- Session pin: active\n"
		}
		if comp.Compactor != nil {
			est, win := comp.Compactor.TokenUsage()
			pct := float64(0)
			if win > 0 {
				pct = float64(est) / float64(win) * 100
			}
			status += fmt.Sprintf("- Context: %d / %d tokens (%.0f%%)\n", est, win, pct)
		}
		status += fmt.Sprintf("- Tools: %d internal\n", comp.InternalToolCount)
		if comp.SandboxEnabled {
			status += "- Sandbox: enabled\n"
		} else {
			status += "- Sandbox: disabled\n"
		}
		if comp.MemoryActive {
			status += "- Memory: active\n"
		} else {
			status += "- Memory: disabled\n"
		}
		if chatAgent.FlowRegistry != nil {
			entries := chatAgent.FlowRegistry.Entries()
			status += fmt.Sprintf("- Flows: %d saved\n", len(entries))
		}
		if sessionID != "" {
			shortID := persistentsession.SafeShortID(sessionID, 16)
			status += fmt.Sprintf("- Session: `%s`", shortID)
		}
		SendSSE(w, flusher, "system", map[string]interface{}{"content": status})

	case cmd == "/compact":
		if comp.Compactor == nil {
			SendSSE(w, flusher, "system", map[string]interface{}{"content": "Compaction is disabled."})
		} else {
			// Studio still uses the shared BeforeModelCallback path (no
			// child-session rewrite). Force the next model call to compact
			// and report current window usage. Code-mode /compact runs
			// immediately via CompactionBackend.Compact.
			comp.Compactor.ForceNextCompaction()
			est, win := comp.Compactor.TokenUsage()
			pct := float64(0)
			if win > 0 {
				pct = float64(est) / float64(win) * 100
			}
			msg := fmt.Sprintf("**Context Window**\n- Tokens: %d / %d (%.0f%%)\n- Threshold: %.0f%%\n- Compactions: %d\n\nCompaction armed for the next model call in this chat.",
				est, win, pct, comp.Compactor.Threshold*100, comp.Compactor.CompactionCount())
			SendSSE(w, flusher, "system", map[string]interface{}{"content": msg})
		}

	case cmd == "/new":
		resp, err := sessionService.Create(ctx, &session.CreateRequest{
			AppName: effectiveApp,
			UserID:  userID,
		})
		if err != nil {
			SendErrorSSE(w, flusher, fmt.Sprintf("Failed to create session: %v", err))
		} else {
			SendSSE(w, flusher, "new_session", map[string]interface{}{
				"sessionId": resp.Session.ID(),
			})
		}

	case cmd == "/distill":
		// Persist the user's /distill command to the session
		persistSessionMessage(ctx, sessionService, userID, sessionID, "user", "/distill", "")

		if sessionID == "" {
			responseText := "No active session to distill."
			SendSSE(w, flusher, "text", map[string]interface{}{"text": responseText})
			persistSessionMessage(ctx, sessionService, userID, sessionID, "model", responseText, "")
		} else {
			// Enrich context with SessionService and FlowStore so that
			// PreviewDistill can reconstruct traces from PG (platform mode)
			// and DistillToReview/SaveDistillReview can save to PG FlowStore.
			distillCtx := ctx
			if svc := store.FromContext(ctx); svc != nil {
				if svc.PersonalSessions != nil {
					distillCtx = store.WithSessionService(distillCtx, svc.PersonalSessions)
				}
				if svc.PersonalFlows != nil || svc.Flows != nil {
					distillCtx = store.WithFlowStore(distillCtx, store.NewCompositeFlowStore(svc.PersonalFlows, svc.Flows))
				}
			}

			ds := agent.DistillSession{
				SessionID: sessionID,
				AppName:   effectiveApp,
				UserID:    userID,
			}
			// Identify traces and immediately run distillation (no confirmation step)
			_, err := chatAgent.PreviewDistill(distillCtx, ds)
			if err != nil {
				responseText := fmt.Sprintf("Cannot distill: %v", err)
				SendSSE(w, flusher, "text", map[string]interface{}{"text": responseText})
				persistSessionMessage(ctx, sessionService, userID, sessionID, "model", responseText, "")
			} else {
				// Run distillation and send preview directly
				review, distillErr := chatAgent.DistillToReview(distillCtx, ds, func(text string) {
					SendSSE(w, flusher, "text", map[string]interface{}{"text": text})
				})
				if distillErr != nil {
					errText := fmt.Sprintf("Distillation failed: %v", distillErr)
					SendSSE(w, flusher, "text", map[string]interface{}{"text": errText})
					persistSessionMessage(ctx, sessionService, userID, sessionID, "model", errText, "")
				} else {
					SendSSE(w, flusher, "distill_preview", map[string]interface{}{
						"yaml":        review.YAML,
						"flowName":    review.FlowName,
						"description": review.Description,
						"tags":        review.Tags,
						"explanation": review.Explanation,
					})
					persistDistillPreview(ctx, sessionService, userID, sessionID, review)

					// Offer to test-run the flow (conversational — like the scheduler workflow)
					if chatAgent.FlowRunner != nil {
						offerText := "\n**Should we run a test before saving?**"
						SendSSE(w, flusher, "text", map[string]interface{}{"text": offerText})
						persistSessionMessage(ctx, sessionService, userID, sessionID, "model", offerText, "")
					}
				}
			}
		}

	default:
		SendSSE(w, flusher, "system", map[string]interface{}{
			"content": fmt.Sprintf("Unknown command: `%s`. Type `/help` for available commands.", cmd),
		})
	}
	SendSSE(w, flusher, "done", map[string]interface{}{"done": true})
}

// makeLLMFuncFromModel wraps an ADK model.LLM into a simple prompt→response function
// suitable for lightweight classification calls (e.g. app refinement intent).
func makeLLMFuncFromModel(llm model.LLM) func(ctx context.Context, prompt string) (string, error) {
	if llm == nil {
		return nil
	}
	return func(ctx context.Context, prompt string) (string, error) {
		req := &model.LLMRequest{
			Contents: []*genai.Content{
				{
					Parts: []*genai.Part{{Text: prompt}},
					Role:  "user",
				},
			},
		}
		var text string
		for resp, err := range llm.GenerateContent(ctx, req, false) {
			if err != nil {
				return text, err
			}
			if resp.Content != nil {
				for _, p := range resp.Content.Parts {
					if p.Text != "" {
						text += p.Text
					}
				}
			}
		}
		return text, nil
	}
}

// refinementCodeBlockRe matches the fenced code block after "### Current Source Code"
// in the system context injected by the "Improve with AI" flow.
var refinementCodeBlockRe = regexp.MustCompile("(?s)### Current Source Code\\s*```jsx\\s*\\n(.+?)\\n```")

// extractAppFromSystemContext detects the "## Active App Refinement" marker
// in the system context and extracts the app's current code and title.
// Returns ("", "") if the system context does not contain a refinement payload.
func extractAppFromSystemContext(systemContext string) (code, title string) {
	if !strings.Contains(systemContext, "## Active App Refinement") {
		return "", ""
	}
	matches := refinementCodeBlockRe.FindStringSubmatch(systemContext)
	if len(matches) < 2 {
		return "", ""
	}
	code = strings.TrimSpace(matches[1])
	if code == "" {
		return "", ""
	}
	title = extractComponentTitle(code)
	return code, title
}

// buildMergedSkillIndex overlays platform, org, and team DB skills on the
// filesystem base. Names are matched case-insensitively and later scopes win.
func buildMergedSkillIndex(ctx context.Context, filesystem, pluginSkills []skills.Skill, platformStore, orgStore, teamStore store.SkillStore) string {
	return chatruntime.BuildMergedSkillIndex(ctx, filesystem, pluginSkills, platformStore, orgStore, teamStore)
}

// readSessionPin returns the persisted provider/model pin for a session, or
// empty strings when unpinned/unavailable. Personal-first, team fallback —
// mirrors readAppPin. Studio chat sessions live in the personal store; fleet
// sub-sessions live in the team store.
func readSessionPin(r *http.Request, sessionID string) (pinnedProvider, pinnedModel string) {
	svc := store.FromRequest(r)
	if svc == nil || svc.TenantRouter == nil {
		return "", ""
	}
	pu := GetPlatformUser(r)
	if pu == nil || pu.OrgSlug == "" {
		return "", ""
	}
	orgStore, err := svc.TenantRouter.ForOrg(pu.OrgSlug)
	if err != nil || orgStore == nil {
		return "", ""
	}
	if pu.ID != "" {
		if personalStore := orgStore.ForUser(pu.ID); personalStore != nil {
			if pin, perr := personalStore.SessionPin(r.Context(), sessionID); perr == nil && pin != nil {
				return pin.Provider, pin.Model
			}
		}
	}
	if pu.TeamSlug != "" {
		if teamStore := orgStore.ForTeam(pu.TeamSlug); teamStore != nil {
			if pin, terr := teamStore.SessionPin(r.Context(), sessionID); terr == nil && pin != nil {
				return pin.Provider, pin.Model
			}
		}
	}
	return "", ""
}

// readSessionModePin returns the pin for mode, falling back to the Normal pin
// when the mode has none. Same scope order as readSessionPin.
func readSessionModePin(r *http.Request, sessionID string, mode store.ModelMode) (pinnedProvider, pinnedModel string) {
	mode = store.ParseModelMode(string(mode))
	if mode == store.ModelModeNormal {
		return readSessionPin(r, sessionID)
	}
	if pins := readSessionModePins(r, sessionID); pins != nil {
		if pin, ok := pins[mode]; ok && (pin.Provider != "" || pin.Model != "") {
			return pin.Provider, pin.Model
		}
	}
	return readSessionPin(r, sessionID)
}

// readSessionModePins returns every per-mode pin of the session from the
// owning store (personal-first, team fallback), or nil when unavailable.
func readSessionModePins(r *http.Request, sessionID string) map[store.ModelMode]store.SessionPin {
	svc := store.FromRequest(r)
	if svc == nil || svc.TenantRouter == nil {
		return nil
	}
	pu := GetPlatformUser(r)
	if pu == nil || pu.OrgSlug == "" {
		return nil
	}
	orgStore, err := svc.TenantRouter.ForOrg(pu.OrgSlug)
	if err != nil || orgStore == nil {
		return nil
	}
	if pu.ID != "" {
		if personalStore := orgStore.ForUser(pu.ID); personalStore != nil {
			if pins, perr := personalStore.SessionModePins(r.Context(), sessionID); perr == nil && pins != nil {
				return pins
			}
		}
	}
	if pu.TeamSlug != "" {
		if teamStore := orgStore.ForTeam(pu.TeamSlug); teamStore != nil {
			if pins, terr := teamStore.SessionModePins(r.Context(), sessionID); terr == nil && pins != nil {
				return pins
			}
		}
	}
	return nil
}

// persistSessionModePin writes a provider/model pin for one mode to the store
// that owns the session (personal-first via PersonalSessions meta, then team
// Sessions, then probe SessionPin). Returns nil when persistence is skipped (no
// tenant context). Returns an error when the session cannot be found or the
// write fails.
func persistSessionModePin(r *http.Request, sessionID string, mode store.ModelMode, provider, model string) error {
	mode = store.ParseModelMode(string(mode))
	svc := store.FromRequest(r)
	if svc == nil || svc.TenantRouter == nil {
		return nil
	}
	pu := GetPlatformUser(r)
	if pu == nil || pu.OrgSlug == "" {
		return nil
	}
	orgStore, err := svc.TenantRouter.ForOrg(pu.OrgSlug)
	if err != nil || orgStore == nil {
		return fmt.Errorf("tenant not accessible")
	}

	scope := ""
	if svc.PersonalSessions != nil {
		if meta, mErr := svc.PersonalSessions.GetSessionMeta(r.Context(), sessionID); mErr == nil && meta != nil {
			scope = "personal"
		}
	}
	if scope == "" && svc.Sessions != nil {
		if meta, mErr := svc.Sessions.GetSessionMeta(r.Context(), sessionID); mErr == nil && meta != nil {
			scope = "team"
		}
	}
	// Probe pin stores when session meta isn't wired (unit tests / edge cases).
	if scope == "" && pu.ID != "" {
		if personalStore := orgStore.ForUser(pu.ID); personalStore != nil {
			if _, pErr := personalStore.SessionPin(r.Context(), sessionID); pErr == nil {
				scope = "personal"
			}
		}
	}
	if scope == "" && pu.TeamSlug != "" {
		if teamStore := orgStore.ForTeam(pu.TeamSlug); teamStore != nil {
			if _, tErr := teamStore.SessionPin(r.Context(), sessionID); tErr == nil {
				scope = "team"
			}
		}
	}
	// Brand-new studio chat sessions: PersonalSessions owns them even before
	// meta probes succeed in some race windows — prefer personal when the
	// user context is present and PersonalSessions is wired.
	if scope == "" && svc.PersonalSessions != nil && pu.ID != "" && orgStore.ForUser(pu.ID) != nil {
		scope = "personal"
	}
	if scope == "" && pu.TeamSlug != "" && orgStore.ForTeam(pu.TeamSlug) != nil {
		scope = "team"
	}

	var setErr error
	switch scope {
	case "personal":
		setErr = orgStore.ForUser(pu.ID).SetSessionModePin(r.Context(), sessionID, mode, provider, model)
	case "team":
		setErr = orgStore.ForTeam(pu.TeamSlug).SetSessionModePin(r.Context(), sessionID, mode, provider, model)
	default:
		return fmt.Errorf("session %q not found", sessionID)
	}
	return setErr
}

// sessionProviderHasCredential reports whether a provider can be selected in
// the model picker. Checks team credentials, personal credentials, and
// embedded secrets in the resolved provider config (api_key etc.).
func sessionProviderHasCredential(ctx context.Context, svc *store.Services, name string, pCfg config.ProviderConfig) bool {
	if svc == nil {
		return true
	}
	hasCredStore := svc.Credentials != nil || svc.PersonalCredentials != nil
	if !hasCredStore {
		return true
	}
	if svc.Credentials != nil && svc.Credentials.GetSecret(ctx, name) != "" {
		return true
	}
	if svc.PersonalCredentials != nil && svc.PersonalCredentials.GetSecret(ctx, name) != "" {
		return true
	}
	for _, key := range []string{"api_key", "apiKey", "token", "access_token"} {
		if v := pCfg[key]; v != "" {
			return true
		}
	}
	return false
}

// resolveSessionEffectiveModel returns the effective provider/model for a
// studio chat session after the full cascade (platform → org → team →
// user-default → session-pin). Empty sessionID skips the pin lookup.
// Shared by GET .../model-status and the /status slash command so both
// surfaces agree with the per-request InjectLLM path. The pin is the one of
// mode, falling back to the Normal pin.
func resolveSessionEffectiveModel(r *http.Request, sessionID string, mode store.ModelMode) (effectiveProvider, effectiveModel, pinnedProvider, pinnedModel string, providers map[string]config.ProviderConfig) {
	svc := store.FromRequest(r)
	ctx := r.Context()
	if sessionID != "" {
		pinnedProvider, pinnedModel = readSessionModePin(r, sessionID, mode)
	}
	var resolved = &config.AppConfig{}
	if svc != nil {
		resolved = provider.ResolveEffectiveConfig(ctx, svc.PlatformSettings, svc.OrgSettings, svc.Settings)
	}
	var userDefault provider.UserDefaultSettings
	if svc != nil && svc.PersonalSettings != nil {
		if ps, psErr := svc.PersonalSettings.Get(ctx); psErr == nil {
			userDefault = ps
		}
	}
	resolved = provider.ApplyUserDefault(resolved, userDefault)
	resolved = provider.ApplyProviderOverride(resolved, pinnedProvider, pinnedModel)
	return resolved.General.DefaultProvider, resolved.General.DefaultModel, pinnedProvider, pinnedModel, resolved.Providers
}

// SessionModelStatusResponse is the payload for GET /api/studio/sessions/{id}/model-status.
//
// It reports the current per-session pin (if any), the effective provider/model
// after the full cascade (platform → org → team → user-default → app-pin →
// session-pin) is applied, whether a credential exists for the pinned provider
// (soft-fallback signal — see DECISION-3 in the per-chat-app-model-pin notepad),
// and the list of providers that have credentials on the current team.
type SessionModelStatusResponse struct {
	PinnedProvider       string   `json:"pinnedProvider"`
	PinnedModel          string   `json:"pinnedModel"`
	EffectiveProvider    string   `json:"effectiveProvider"`
	EffectiveModel       string   `json:"effectiveModel"`
	CredentialsAvailable bool     `json:"credentialsAvailable"`
	AvailableProviders   []string `json:"availableProviders"`
	// Modes lists the session's explicit per-mode pins (keys "normal",
	// "plan", "factory"); a missing mode inherits the Normal pin.
	Modes map[string]SessionModePinView `json:"modes,omitempty"`
}

// SessionModePinView is one per-mode pin in SessionModelStatusResponse.Modes.
type SessionModePinView struct {
	PinnedProvider string `json:"pinnedProvider"`
	PinnedModel    string `json:"pinnedModel"`
}

// GetSessionModelStatusHandler handles GET /api/studio/sessions/{id}/model-status.
//
// Returns the current session's pin state, the effective provider/model after the
// overlay chain runs (see provider.ApplyProviderOverride), whether credentials
// exist for the pinned provider (soft-fallback signal — no error when the pin
// references a provider without a credential), and the list of provider names
// visible to the current team (the resolved cfg.Providers map).
//
// Credential handling never exposes values — only the boolean
// `credentialsAvailable` is returned. In personal mode (no TenantRouter, no
// authenticated platform user) the pin fields are empty and the effective values
// come from the resolved cascade only.
func GetSessionModelStatusHandler(w http.ResponseWriter, r *http.Request) {
	sessionID := mux.Vars(r)["id"]
	if sessionID == "" {
		respondError(w, http.StatusBadRequest, "session ID required")
		return
	}
	if !requireSessionIDOwner(w, r, sessionID) {
		return
	}

	svc := store.FromRequest(r)

	mode, ok := store.LookupModelMode(strings.TrimSpace(r.URL.Query().Get("mode")))
	if !ok {
		respondError(w, http.StatusBadRequest, "invalid mode: use normal, plan or factory")
		return
	}
	effectiveProvider, effectiveModel, pinnedProvider, pinnedModel, resolvedProviders := resolveSessionEffectiveModel(r, sessionID, mode)
	var modes map[string]SessionModePinView
	if pins := readSessionModePins(r, sessionID); len(pins) > 0 {
		modes = make(map[string]SessionModePinView, len(pins))
		for m, pin := range pins {
			modes[string(m)] = SessionModePinView{PinnedProvider: pin.Provider, PinnedModel: pin.Model}
		}
	}

	// Credential check: soft fallback. Unpinned = healthy (true). Pinned = true
	// only when a credential (team, personal, or embedded) exists for the pin.
	credentialsAvailable := true
	if pinnedProvider != "" {
		pCfg := resolvedProviders[pinnedProvider]
		credentialsAvailable = sessionProviderHasCredential(r.Context(), svc, pinnedProvider, pCfg)
	}

	// Available providers = all resolved cfg.Providers names (same set as
	// GET /api/settings/providers/effective). Credential presence is reported
	// separately via credentialsAvailable so the picker stays in sync with the
	// pre-chat list. Sorted lexicographically for stable JSON.
	names := make([]string, 0, len(resolvedProviders))
	for name := range resolvedProviders {
		names = append(names, name)
	}
	sort.Strings(names)
	respondJSON(w, http.StatusOK, SessionModelStatusResponse{
		PinnedProvider:       pinnedProvider,
		PinnedModel:          pinnedModel,
		EffectiveProvider:    effectiveProvider,
		EffectiveModel:       effectiveModel,
		CredentialsAvailable: credentialsAvailable,
		AvailableProviders:   names,
		Modes:                modes,
	})
}

// PatchSessionModelRequest is the payload for PATCH /api/studio/sessions/{id}/model.
//
// Empty strings clear the pin for that field (both empty ⇒ full clear, cascade
// falls back to user-default → team → org → platform).
type PatchSessionModelRequest struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Mode selects the per-mode pin ("normal", "plan", "factory"); empty
	// means normal.
	Mode string `json:"mode,omitempty"`
}

// PatchSessionModelResponse mirrors SessionModelStatusResponse minus the
// availableProviders list (the SPA already has that from GET).
type PatchSessionModelResponse struct {
	PinnedProvider       string `json:"pinnedProvider"`
	PinnedModel          string `json:"pinnedModel"`
	EffectiveProvider    string `json:"effectiveProvider"`
	EffectiveModel       string `json:"effectiveModel"`
	CredentialsAvailable bool   `json:"credentialsAvailable"`
}

// chatManagerHotSwap swaps the shared ChatManager LLM (a test seam).
var chatManagerHotSwap = func(cm *ChatManager, ctx context.Context, providerName, modelName string) error {
	return cm.HotSwapLLM(ctx, providerName, modelName)
}

// PatchSessionModelHandler handles PATCH /api/studio/sessions/{id}/model.
//
// Persists the per-session model pin (via TenantRouter → team store) and, in
// Studio mode, hot-swaps the live LLM on the singleton ChatManager. When a
// runner is currently streaming for this session, a `model_changed` SSE event
// is emitted so the SPA can refresh its status badge without polling.
//
// Missing-credential handling (DECISION-3): if the target provider has no
// credential, the pin still persists and HTTP 200 is returned with
// `credentialsAvailable:false`. The hot-swap is skipped so the current LLM
// keeps serving requests. Callers surface a soft banner rather than an error.
//
// Personal mode: when no TenantRouter/platform user is present, pin
// persistence is skipped silently (personal SQLite has no team-scoped pin
// store wired here); the hot-swap still runs so `astonish chat` can flip
// models mid-session.
//
// Contract references:
//   - .omo/notepads/per-chat-app-model-pin/decisions.md DECISION-3, DECISION-4
//   - docs/architecture/chat-rendering-pipeline.md — `model_changed` event
//   - pkg/api/AGENTS.md — tenant isolation, SSE event registration
func PatchSessionModelHandler(w http.ResponseWriter, r *http.Request) {
	sessionID := mux.Vars(r)["id"]
	if sessionID == "" || !validSessionID.MatchString(sessionID) {
		respondError(w, http.StatusBadRequest, "invalid session ID")
		return
	}
	if !requireSessionIDOwner(w, r, sessionID) {
		return
	}

	var req PatchSessionModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// Normalize (defense-in-depth against accidental whitespace).
	req.Provider = strings.TrimSpace(req.Provider)
	req.Model = strings.TrimSpace(req.Model)
	mode, ok := store.LookupModelMode(strings.TrimSpace(req.Mode))
	if !ok {
		respondError(w, http.StatusBadRequest, "invalid mode: use normal, plan or factory")
		return
	}
	if (req.Provider == "") != (req.Model == "") {
		respondError(w, http.StatusBadRequest, "provider and model must both be set, or both be empty to clear")
		return
	}

	svc := store.FromRequest(r)
	ctx := r.Context()

	// Persist the pin on the store that owns the session (personal-first for
	// studio chat, team for fleet). Personal mode (no tenant context) skips
	// silently — the hot-swap below still runs.
	if err := persistSessionModePin(r, sessionID, mode, req.Provider, req.Model); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			respondError(w, http.StatusNotFound, "session not found")
			return
		}
		if strings.Contains(strings.ToLower(err.Error()), "tenant not accessible") {
			respondError(w, http.StatusForbidden, "tenant not accessible")
			return
		}
		slog.Warn("[patch-model] SetSessionPin failed",
			"session", sessionID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to persist pin")
		return
	}

	// Attempt live hot-swap. DECISION-4 says Studio does true swap; a missing
	// credential is a soft error (pin persisted, swap skipped, HTTP 200).
	// With an LLM pool every turn resolves its model per request, so a swap
	// of the shared LLM would only move other sessions; skip it. Non-normal
	// modes never swap the shared LLM either.
	credentialsAvailable := true
	cm := GetChatManager()
	if (req.Provider != "" || req.Model != "") && mode == store.ModelModeNormal && cm.llmPool == nil {
		if err := chatManagerHotSwap(cm, ctx, req.Provider, req.Model); err != nil {
			if strings.Contains(err.Error(), "credential") {
				credentialsAvailable = false
				slog.Info("[patch-model] pin persisted, swap skipped (no credential)",
					"session", sessionID, "provider", req.Provider, "model", req.Model)
			} else {
				slog.Warn("[patch-model] hot-swap failed (non-fatal; next request re-inits)",
					"session", sessionID, "error", err)
			}
		}
	}

	// Recompute the effective cascade to return the post-pin resolution.
	var resolved = &config.AppConfig{}
	if svc != nil {
		resolved = provider.ResolveEffectiveConfig(ctx, svc.PlatformSettings, svc.OrgSettings, svc.Settings)
	}
	var patchUserDefault provider.UserDefaultSettings
	if svc != nil && svc.PersonalSettings != nil {
		if ps, psErr := svc.PersonalSettings.Get(ctx); psErr == nil {
			patchUserDefault = ps
		}
	}
	resolved = provider.ApplyUserDefault(resolved, patchUserDefault)
	effPinProvider, effPinModel := req.Provider, req.Model
	if effPinProvider == "" && effPinModel == "" && mode != store.ModelModeNormal {
		// A cleared Plan/Factory pin inherits the session's Normal pin.
		effPinProvider, effPinModel = readSessionPin(r, sessionID)
	}
	resolved = provider.ApplyProviderOverride(resolved, effPinProvider, effPinModel)
	effectiveProvider := resolved.General.DefaultProvider
	effectiveModel := resolved.General.DefaultModel

	// Soft-fallback credential signal for the response (HotSwap may already
	// have set credentialsAvailable=false; also check stores/config).
	if credentialsAvailable && req.Provider != "" {
		pCfg := resolved.Providers[req.Provider]
		if !sessionProviderHasCredential(ctx, svc, req.Provider, pCfg) {
			credentialsAvailable = false
		}
	}

	// Emit SSE `model_changed` to the live runner (if any). Guarded: no
	// runner ⇒ silently skip (not every session has an active stream).
	if runner := getChatRunnerRegistry().Get(sessionID); runner != nil {
		runner.emitEvent("model_changed", map[string]any{
			"sessionId":            sessionID,
			"mode":                 string(mode),
			"pinnedProvider":       req.Provider,
			"pinnedModel":          req.Model,
			"effectiveProvider":    effectiveProvider,
			"effectiveModel":       effectiveModel,
			"credentialsAvailable": credentialsAvailable,
		})
	}

	respondJSON(w, http.StatusOK, PatchSessionModelResponse{
		PinnedProvider:       req.Provider,
		PinnedModel:          req.Model,
		EffectiveProvider:    effectiveProvider,
		EffectiveModel:       effectiveModel,
		CredentialsAvailable: credentialsAvailable,
	})
}

// codeCloudNativeTools builds the daemon-side git tools for a Code Cloud
// turn. Failures only drop the tools (the agent then has no push path).
func codeCloudNativeTools(r *http.Request, codeCloud bool, pool sandbox.ToolNodePool, sessionID string, checklist *codeChecklistSink) []tool.Tool {
	if !codeCloud || pool == nil {
		return nil
	}
	ts, err := CodeGitTools(NewCodeGitAgentSync(r, pool, sessionID))
	if err != nil {
		slog.Warn("code git tools", "session", sessionID, "error", err)
		return nil
	}
	setup := codeSetupTools(r, pool, sessionID)
	if len(setup) > 0 {
		// Setup sessions never push themselves: Save as environment commits,
		// pushes the session's branch and opens the pull request.
		kept := ts[:0]
		for _, t := range ts {
			if t.Name() != "git_push" && t.Name() != "git_create_pr" {
				kept = append(kept, t)
			}
		}
		ts = kept
	}
	ts = append(ts, setup...)
	ts = append(ts, codeChecklistTools(r, sessionID, checklist)...)
	ts = append(ts, codeDockerTools(r, pool, sessionID)...)
	ts = append(ts, codeServiceTools(r, pool, sessionID)...)
	// Process tools are chosen from the binding and the run record: the
	// Orchestrator tools for a main session with an open run, role_report
	// for a server-started role turn.
	return append(ts, codeProcessTools(r, sessionID)...)
}

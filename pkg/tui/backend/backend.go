// Package backend defines the chat backend interface used by the TUI.
// Chat is always platform-backed (authenticated Studio REST/SSE), including
// local platform installs. There is no in-process personal chat path.
package backend

import (
	"context"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/tui/events"
)

// CodeThemePreferencesBackend is an optional local-only UI preference capability.
// It does not extend Backend or add a remote transport contract.
type CodeThemePreferencesBackend interface {
	LoadCodeThemePreference(context.Context) (string, error)
	SaveCodeThemePreference(context.Context, string) error
}

// CodePermissionScope identifies only revocable local Code grants.
type CodePermissionScope string

const (
	CodePermissionPlanFullAccess    CodePermissionScope = "plan_full_access"
	CodePermissionSessionAllFolders CodePermissionScope = "session_all_folders"
)

type CodePermissionSource string

const (
	CodePermissionSourceCurrent CodePermissionSource = "current_approvals"
	CodePermissionSourcePlan    CodePermissionSource = "plan_full_access"
	CodePermissionSourceSession CodePermissionSource = "session_all_folders"
	CodePermissionSourceCLI     CodePermissionSource = "cli_override"
)

type CodePermissionsSnapshot struct {
	SessionID         string
	PlanID            string
	Generation        uint64
	CLIOverride       bool
	PlanFullAccess    bool
	SessionAllFolders bool
	AllToolsSession   bool
	Source            CodePermissionSource
}

// CodePermissionsBackend is optional and never implemented by remote chat.
type CodePermissionsBackend interface {
	CodePermissions(context.Context) (CodePermissionsSnapshot, error)
	RevokeCodePermission(context.Context, CodePermissionScope) error
}

// ModelContextWindow is a resolved picker capacity and its fallback provenance.
type ModelContextWindow struct {
	Size       int
	IsFallback bool
}

// ModelContextBackend optionally enriches already-discovered model IDs. The TUI
// invokes it in its load command, never during rendering.
type ModelContextBackend interface {
	ModelContextWindows(ctx context.Context, provider string, models []string) map[string]ModelContextWindow
}

// Info is static session metadata shown in the TUI header / footer.
type Info struct {
	ProjectRoot       string
	WorkspaceID       string
	WorkspacePath     string
	WorkspaceMode     WorkspaceMode
	WorkspaceActive   bool
	WorkspaceRetained bool
	WorkspacePrompt   bool
	SessionID         string
	Provider          string
	Model             string
	Mode              string // "platform" or "code"
	ServerURL         string
	Org               string
	Team              string
	User              string
	// WorkingDir is the host directory tools operate against. Only set in
	// code mode (the local, unsandboxed coding tool); empty in platform mode.
	WorkingDir string
	// GitBranch is the active git branch when WorkingDir is inside a git
	// repository. Empty when not in a git repo or in platform mode.
	GitBranch string
	// Usage is cumulative token usage known when opening/resuming a session.
	Usage *events.Usage
	// ContextTokens is the current context-window occupancy known when
	// opening/resuming a session (0 if unknown). Unlike Usage (which is
	// cumulative across the whole session), this is "how full is the context
	// right now" and drives the header's Context figure immediately on resume,
	// before the first new turn reports usage.
	ContextTokens int64
	IsResumed     bool
	// AutoApprove reflects the session tool-approval mode for footer chrome.
	AutoApprove bool
	// Notices are shown once at startup (startup warnings, etc.).
	Notices []string
	// Title is the human session title when known.
	Title string
	// ContextWindow is the resolved context-window size in tokens for the
	// current model. Populated by the backend via the provider resolver. When
	// zero the TUI falls back to model-name heuristics.
	ContextWindow int
	// ContextWindowFallback is true when ContextWindow is the universal
	// default (200k) because no provider API or static map matched the model.
	ContextWindowFallback bool
}

// SessionSummary is one row in the sessions picker.
type SessionSummary struct {
	ProjectRoot       string
	WorkspaceID       string
	WorkspacePath     string
	WorkspaceMode     WorkspaceMode
	WorkspaceActive   bool
	WorkspaceRetained bool
	ID                string
	Title             string
	UpdatedAt         string
	MessageCount      int
}

// HistoryEntry is one message loaded when resuming a session.
type HistoryEntry struct {
	Delegation *events.Event
	// Kind: user | agent | tool_call | tool_result | system | thinking | artifact
	Kind     string
	Text     string
	ToolName string
	ToolID   string
	Args     map[string]any
	Result   any
	Artifact *events.Artifact
	// Plan fields are present when Kind is "plan".
	PlanStatus       events.PlanStatus
	Options          []string
	PlanContext      string
	PlanWhatNotToDo  string
	PlanVerification string
	// Routing fields are present for agent and tool_call entries from sessions
	// with Auto routing. They are read from the StateDelta persisted with each
	// response event and passed to LoadHistory so reloaded badges match live.
	RoutingTier     string // "strong", "medium", or "weak"
	RoutingModel    string // display name of the model used
	RoutingIsStrong bool   // true when RoutingTier == "strong"
}

type DelegationDetailBackend interface {
	LoadDelegationDetail(context.Context, events.DelegationTaskState) ([]events.DelegationActivity, error)
}

// Attachment is a file/image payload to send with a chat turn.
type Attachment struct {
	Filename string
	MimeType string
	// Data is raw file bytes (not base64).
	Data []byte
}

// ArtifactContent is file content loaded for the terminal artifact viewer.
type ArtifactContent struct {
	Path    string
	Content string
}

// TurnOptions configures per-turn behavior for the platform request.
type TurnOptions struct {
	// ExtraAllowedDirs grants folder access for this turn only (local Code
	// /reintegrate stash-pop resolution). It is never persisted and platform
	// backends ignore it.
	ExtraAllowedDirs     []string `json:"-"`
	PlanRevisionDecision *agent.TrustedPlanRevisionDecision
	// SystemContext is a per-turn hidden instruction sent to Studio chat. It is
	// not persisted as a visible user message.
	SystemContext string
	// PlanMode, when true, requests the runtime plan-mode gate for this turn:
	// mutating tools and delegate_tasks are refused server-side. Callers should
	// also set SystemContext to the plan-mode prompt so the model produces a plan.
	PlanMode bool
	// GraphPlanMode, when true, requests the phased Graph-Optimized Plan gate
	// for this turn (code mode only): a per-session phase state machine
	// determines the tool allow-list, driven by the gplan_* transition tools.
	// Mutually exclusive with PlanMode. Callers should also set SystemContext to
	// the graph-plan prompt.
	GraphPlanMode bool
	// AskMode, when true, requests the runtime ask-mode gate for this turn:
	// mutating tools, delegate_tasks, and announce_plan are refused server-side,
	// and the model is instructed to answer questions without planning or
	// executing. Mutually exclusive with PlanMode and GraphPlanMode.
	AskMode bool
	// ApprovedPlanExecution marks the implementation turn launched from an
	// approved plan. The runtime allows normal tools and update_plan, but rejects
	// announce_plan so execution cannot replace the approved plan.
	ApprovedPlanExecution bool
	// CodePlanExecutionMode is trusted initial-approval intent, never inferred
	// from user text. Empty on remote chat and ordinary continuation turns.
	CodePlanExecutionMode agent.CodePlanExecutionMode
	// Local trusted approval only; never serialized to remote transports.
	CodePlanPermissionMode   agent.CodePlanPermissionMode `json:"-"`
	CodePlanApprovalID       string                       `json:"-"`
	CodePlanApprovalRevision int64                        `json:"-"`
	// Attachments are optional multimodal file/image payloads for this turn.
	Attachments []Attachment
	// ModelMode names the composer mode whose session model runs this turn.
	// Empty means: plan for PlanMode/GraphPlanMode, normal for an approved
	// plan execution, otherwise the backend's active mode (approval replies
	// and retries continue on the mode of the turn they resume).
	ModelMode ModelMode `json:"-"`
}

// NetworkGrantBackend is implemented by platform backends that can resolve
// sandbox network-denial prompts without sending a normal chat approval message.
type NetworkGrantBackend interface {
	ApproveNetworkGrant(ctx context.Context, sessionID string, denial events.NetworkDenial, broader bool, sandboxName string) error
	DenyNetworkGrant(ctx context.Context, sessionID string, denial events.NetworkDenial, sandboxName string) error
}

// SkillSummary describes one skill available to the local runtime.
type SkillSummary struct {
	Name        string
	Description string
	Source      string
	Eligible    bool
	Missing     []string
}

// LocalSkillsBackend is an optional capability implemented by local code-mode
// backends. Platform backends intentionally do not expose this capability.
type LocalSkillsBackend interface {
	ListLocalSkills(ctx context.Context) ([]SkillSummary, error)
}

// ProviderInstance is one configured provider entry shown in the /provider
// manager overlay.
type ProviderInstance struct {
	Name string // instance name (config key)
	Type string // provider type id (e.g. "openai")
}

// ProviderField describes one input a provider type requires when being added
// through the /provider overlay.
type ProviderField struct {
	Key      string // config key (e.g. "api_key", "base_url")
	Label    string // human label shown in the form
	Secret   bool   // render the input masked
	Default  string // pre-filled default value
	Optional bool   // may be left blank
}

// ProviderTypeInfo is one selectable provider type in the /provider overlay.
type ProviderTypeInfo struct {
	ID          string
	DisplayName string
	Fields      []ProviderField
}

// ProviderAdminBackend is an optional capability implemented by backends that
// can manage provider configuration locally (code mode). It is intentionally
// separate from Backend so the platform backend — which manages providers in
// its database — is not required to implement it. The /provider overlay is
// only offered when the active backend implements this interface.
//
// Implementations persist to the local config file only; they must not touch
// any platform database.
type ProviderAdminBackend interface {
	// ListProviderInstances returns the currently configured provider instances.
	ListProviderInstances(ctx context.Context) ([]ProviderInstance, error)
	// ProviderTypes returns the catalog of provider types that can be added,
	// each with the input fields it requires.
	ProviderTypes() []ProviderTypeInfo
	// AddProvider adds (or updates) a provider instance from the given fields
	// and persists it to the config file. On success the provider is usable
	// immediately in the running process.
	AddProvider(ctx context.Context, name, typeID string, fields map[string]string) error
	// RemoveProvider deletes a provider instance and persists the change.
	RemoveProvider(ctx context.Context, name string) error
}

// XAIOAuthPending is the in-flight RFC 8628 device-code authorization state
// returned by XAIOAuthBackend.StartXAIOAuth. The TUI displays UserCode and
// VerificationURL, then calls WaitXAIOAuth to block until the user approves.
type XAIOAuthPending struct {
	ClientID        string
	DeviceCode      string
	UserCode        string
	VerificationURL string
	Interval        int
}

// XAIOAuthBackend is an optional capability for backends that can run the xAI
// device-code OAuth flow in two phases so the TUI can show the user code
// before polling. localAgentBackend implements it; platform backends do not.
type XAIOAuthBackend interface {
	// StartXAIOAuth requests a device code, opens the verification URL in the
	// user's browser, and returns the pending authorization details. It must
	// not write the user code to stderr — the TUI displays it in the overlay.
	StartXAIOAuth(ctx context.Context, clientID string) (*XAIOAuthPending, error)
	// WaitXAIOAuth polls until the user approves (or the code expires) and
	// returns token fields (access_token, refresh_token, expires_at, client_id)
	// suitable for passing to AddProvider.
	WaitXAIOAuth(ctx context.Context, pending XAIOAuthPending) (map[string]string, error)
}

// ProviderReloader is an optional capability for backends that can rebuild the
// live provider client from the persisted config after credentials change out
// from under a running session (e.g. after xAI OAuth re-authentication). Without
// it, AddProvider only writes new tokens to disk while the running agent keeps
// its old in-memory transport — which, for a re-auth, means the next turn uses
// the dead token and fails again. localAgentBackend implements it; platform
// backends do not.
type ProviderReloader interface {
	// ReloadActiveProvider rebuilds the active provider client from the current
	// persisted config/credential store so freshly written tokens take effect
	// immediately in the running session. Returns an error if the rebuild fails.
	ReloadActiveProvider(ctx context.Context) error
}

// CopilotOAuthPending is the in-flight device-code authorization state for
// GitHub Copilot. The TUI displays UserCode and VerificationURL, then calls
// WaitCopilotOAuth to block until the user approves in the browser.
type CopilotOAuthPending struct {
	ClientID        string
	DeviceCode      string
	UserCode        string
	VerificationURL string
	Interval        int
}

// CopilotOAuthBackend is an optional capability for backends that can run the
// GitHub Copilot device-code OAuth flow in two phases so the TUI can show the
// user code before polling. localAgentBackend implements it; platform backends
// do not.
type CopilotOAuthBackend interface {
	// StartCopilotOAuth requests a device code, opens the verification URL in
	// the user's browser, and returns the pending authorization details.
	StartCopilotOAuth(ctx context.Context, clientID string) (*CopilotOAuthPending, error)
	// WaitCopilotOAuth polls until the user approves (or the code expires)
	// and returns token fields (github_token, client_id) suitable for passing
	// to AddProvider.
	WaitCopilotOAuth(ctx context.Context, pending CopilotOAuthPending) (map[string]string, error)
}

// WebSearchProvider describes one available web search provider in the /websearch picker.
type WebSearchProvider struct {
	ID          string // standard server ID (e.g. "tavily", "brave-search", "perplexity")
	DisplayName string // human-friendly name
	Description string // short explanation
	Kind        string // "mcp" (needs API key) or "model" (uses existing provider)
	Installed   bool   // credentials present / configured
	Active      bool   // currently selected as general.web_search_tool
	RequiresKey bool   // true if the provider needs an API key
}

// PerplexityOption is one provider instance that exposes Perplexity/Sonar models.
type PerplexityOption struct {
	Provider string   // provider instance name (e.g. "sap_ai_core")
	Models   []string // filtered Sonar/Perplexity model IDs
}

// WebSearchAdminBackend is an optional capability implemented by backends that
// can manage web search configuration locally (code mode). It is intentionally
// separate from Backend so the platform backend — which manages web search in
// its database — is not required to implement it. The /websearch overlay is
// only offered when the active backend implements this interface.
//
// Implementations persist to the local config file only; they must not touch
// any platform database.
type WebSearchAdminBackend interface {
	// ListWebSearchProviders returns the available standard web search servers
	// with their install and active status.
	ListWebSearchProviders(ctx context.Context) ([]WebSearchProvider, error)
	// GetActiveWebSearch returns the currently configured web search tool ref
	// (e.g. "tavily:tavily_search") or empty string if none.
	GetActiveWebSearch(ctx context.Context) (string, error)
	// InstallWebSearch installs a key-based web search server (stores the key
	// and sets general.web_search_tool). Requires /new for the tool to be live.
	InstallWebSearch(ctx context.Context, serverID, apiKey string) error
	// ConfigurePerplexityWebSearch sets up model-backed Perplexity/Sonar web
	// search using an existing provider instance and model.
	ConfigurePerplexityWebSearch(ctx context.Context, providerName, modelName string) error
	// ListPerplexityOptions returns configured provider instances that expose
	// Perplexity/Sonar models suitable for web search.
	ListPerplexityOptions(ctx context.Context) ([]PerplexityOption, error)
	// ClearWebSearch removes the active web search configuration.
	ClearWebSearch(ctx context.Context) error
}

// RollbackPoint is one selectable "revert to here" target in the /rollback
// picker. Each point corresponds to a user message (turn) in the session.
type RollbackPoint struct {
	// ID uniquely identifies the point to RollbackTo (opaque to the TUI).
	ID string
	// Label is a short, single-line preview of the user message at this turn.
	Label string
	// MessageText is the full, untruncated text of the user message at this
	// turn. Rolling back to a point discards that message from the transcript;
	// the TUI prefills it into the input composer so the user can edit and
	// resend without retyping. Unlike Label (a derived, truncated title), this
	// is the verbatim message.
	MessageText string
	// Timestamp is a human-readable time the message was sent (may be empty).
	Timestamp string
	// FileCount is how many files would be restored if rolling back to here.
	FileCount int
	// TurnNumber is the 1-based ordinal of the user message for display.
	TurnNumber int
}

// RollbackBackend is an optional capability implemented by backends that can
// revert both the conversation and the working-directory file changes to an
// earlier user message. It is intentionally separate from Backend so the
// platform/Studio backend — which has no host filesystem to snapshot — is not
// required to implement it. The /rollback command is only offered when the
// active backend implements this interface (code mode).
type RollbackBackend interface {
	// ListRollbackPoints returns the selectable revert targets for the active
	// session, oldest first. Empty when there is nothing to roll back to.
	ListRollbackPoints(ctx context.Context) ([]RollbackPoint, error)
	// RollbackTo reverts the conversation and file changes to the given point,
	// returning the rebuilt history for the truncated session.
	RollbackTo(ctx context.Context, pointID string) ([]HistoryEntry, error)
}

// CompactionBackend is an optional capability: a backend that can compact the
// active session's context on demand (the `/compact` command). It is only
// offered when the active backend implements this interface (code mode).
type CompactionBackend interface {
	// Compact runs context compaction for the active session immediately and
	// returns a human-readable status line (before/after tokens, or why nothing
	// was compacted). It must not defer work to the next user message.
	Compact(ctx context.Context) (status string, err error)
}

// PlanBackend is an optional capability implemented by backends that persist an
// announced plan to a PLAN.md sidecar (code mode only). It is intentionally
// separate from Backend so the platform backend is not required to implement it.
type PlanBackend interface {
	// ActivePlanFilePath returns the absolute path of the active session's
	// PLAN.md sidecar, or "" if plan persistence is not configured or no
	// session is active yet.
	ActivePlanFilePath() string
}

// PlanLifecycleBackend persists the user's decision for the latest announced
// plan so a resumed code session restores pending and settled cards exactly.
type PlanLifecycleBackend interface {
	RecordPlanDecision(ctx context.Context, status events.PlanStatus) error
}

// AutoRoutingConfig carries the user's 3-tier routing choices into SetAutoRouting.
type AutoRoutingConfig struct {
	StrongProvider string
	StrongModel    string
	MediumProvider string
	MediumModel    string
	WeakProvider   string
	WeakModel      string
	HighThreshold  float64
	LowThreshold   float64
}

// HasMedium returns true if a medium model is configured.
func (c *AutoRoutingConfig) HasMedium() bool {
	return c != nil && c.MediumProvider != "" && c.MediumModel != ""
}

// ModelMode is the composer mode a session model belongs to. Each session
// keeps one model per mode; a mode without its own model uses Normal's.
type ModelMode string

const (
	ModelModeNormal  ModelMode = "normal"
	ModelModePlan    ModelMode = "plan"
	ModelModeFactory ModelMode = "factory"
)

// ModeModelBackend is optionally implemented by backends whose sessions keep
// a model per mode. SetModelMode makes mode active: Info reports that mode's
// model and later SetModelPin calls change that mode only. It returns the
// mode's effective provider/model.
type ModeModelBackend interface {
	SetModelMode(ctx context.Context, mode ModelMode) (provider, model string, err error)
}

// AutoRoutingBackend is an optional capability for backends that support
// automatic model routing between a strong and weak model.
type AutoRoutingBackend interface {
	SetAutoRouting(ctx context.Context, cfg AutoRoutingConfig) (effectiveProvider, effectiveModel string, err error)
	GetAutoRoutingConfig() *AutoRoutingConfig
}

// Backend drives one interactive chat session against the platform.
//
// Implementations must be safe for:
//   - RunTurn from the TUI's async command goroutine
//   - Cancel via context
//
// Approval: when a turn emits KindApproval and ends (or pauses), the TUI
// collects a Yes/No (or option) response and calls RunTurn again with that
// text as the message — same protocol as Studio chat.
type Backend interface {
	// Info returns header metadata (may be called after Open / Resume).
	Info() Info

	// Open prepares the connection. If a session was configured for resume,
	// LoadHistory should still be called by the TUI to populate the transcript.
	Open(ctx context.Context) error

	// RunTurn sends a user message (or approval response) and returns a
	// channel of events. The channel is closed when the turn is finished
	// (after KindDone or a terminal error event). The caller must drain it.
	RunTurn(ctx context.Context, message string, opts TurnOptions) (<-chan events.Event, error)

	// ListSessions returns recent chat sessions for the picker.
	ListSessions(ctx context.Context) ([]SessionSummary, error)

	// LoadHistory returns prior messages for the current session ID (if any).
	// Empty slice if new session / no history.
	LoadHistory(ctx context.Context) ([]HistoryEntry, error)

	// ResumeSession switches the backend to sessionID and returns its history.
	ResumeSession(ctx context.Context, sessionID string) ([]HistoryEntry, error)

	// DeleteSession deletes a saved session by ID.
	DeleteSession(ctx context.Context, sessionID string) error

	// NewSession clears the active session so the next RunTurn creates a new one.
	NewSession()

	// ListProviders returns configured provider instance names for model selection.
	ListProviders(ctx context.Context) ([]string, error)

	// ListModels returns model IDs available for a provider instance.
	ListModels(ctx context.Context, provider string) ([]string, error)

	// SetModelPin pins provider/model on the active session (or stores a pending
	// pin for the next new session). Empty provider and model clear the pin.
	// Returns the effective provider/model after the change.
	SetModelPin(ctx context.Context, provider, model string) (effectiveProvider, effectiveModel string, err error)

	// ReadArtifactContent loads generated file content for the artifact viewer.
	ReadArtifactContent(ctx context.Context, sessionID, path string) (ArtifactContent, error)

	// RespondSubAgentAuth sends the user's authorization decision back to a
	// blocked sub-agent. Returns true if the current approval overlay was for
	// a sub-agent (and the response was delivered). When true, the caller
	// should NOT call RunTurn — the sub-agent resumes automatically.
	// Backends that don't support sub-agent auth always return false.
	RespondSubAgentAuth(choice string) bool

	// Close releases resources (sandbox cleanup, HTTP clients, etc.).
	Close() error
}

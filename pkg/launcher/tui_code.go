package launcher

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/client"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/desktop/engine"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/gitutil"
	"github.com/SAP/astonish/pkg/memory"
	"github.com/SAP/astonish/pkg/provider"
	copilot_oauth "github.com/SAP/astonish/pkg/provider/copilot_oauth"
	"github.com/SAP/astonish/pkg/provider/routing"
	"github.com/SAP/astonish/pkg/provider/usage"
	xai_oauth "github.com/SAP/astonish/pkg/provider/xai_oauth"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/SAP/astonish/pkg/tools/ripgrep"
	"github.com/SAP/astonish/pkg/tui"
	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
	adkagent "google.golang.org/adk/agent"
	adkmodel "google.golang.org/adk/model"
	"google.golang.org/adk/runner"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

// codeAppName is the ADK app name used for local code-mode sessions. It is
// distinct from the Studio chat app name so the two never share session state.
const (
	codeAppName             = "astonish_code"
	planLifecycleStateKey   = "astonish_plan_lifecycle"
	planApprovalUserMessage = "I approve this plan. Please start implementing it now, phase by phase."
	// routingInfoStateKey is the StateDelta key used to persist the routing
	// decision (tier + model name) alongside each agent response event. This
	// reuses the same proven, already-read-back side-channel that
	// RecordPlanDecision uses (planLifecycleStateKey / awaiting_approval).
	// Reading it back in loadHistory lets reloaded badges match live badges.
	routingInfoStateKey = "routing_info"
)

// codeUserID is the base local user for code mode (single-user, no auth).
// Code-mode sessions are scoped per working directory by deriving a
// directory-specific user ID from this base (see codeUserIDForDir), so
// `/sessions` in one project never lists sessions from another.
const codeUserID = "local_user"

// codeUserIDForDir returns a session "user ID" that is unique per working
// directory. Code mode persists sessions to a single on-disk FileStore, but
// scopes them per directory by encoding a stable hash of the absolute working
// directory into the user ID. FileStore.List filters by (appName, userID), so
// this naturally isolates each project's session history. The plain base user
// ID is returned as a fallback if the directory is empty.
func codeUserIDForDir(workingDir string) string {
	dir := strings.TrimSpace(workingDir)
	if dir == "" {
		return codeUserID
	}
	sum := sha256.Sum256([]byte(dir))
	return codeUserID + "_" + hex.EncodeToString(sum[:8])
}

// localExecutionContext marks code mode as an authenticated local-OS execution
// without assigning a platform tenant or changing interactive approvals.
func localExecutionContext(ctx context.Context, userID string) (context.Context, error) {
	return execution.WithPrincipal(ctx, execution.Principal{
		Kind:           execution.PrincipalKindLocal,
		Authentication: execution.AuthMethodLocalOS,
		Surface:        execution.SurfaceCode,
		Subject:        userID,
		Authenticated:  true,
	})
}

// CodeConfig configures the local, in-process code-mode TUI.
//
// Code mode is Astonish running as a local coding CLI (like Claude Code /
// opencode / grok): the single binary runs the agent loop in-process and calls
// the tools compiled into the binary directly against the host filesystem in
// the user's working directory. It never contacts a platform — there is no
// daemon, no HTTP, and no login.
type CodeConfig struct {
	// ThemeID is a launch override (CLI > saved /themes preference > blue-gray).
	// The override itself is never persisted; /themes explicitly saves local UI state.
	ThemeID tui.CodeThemeID
	// Provider/Model optionally pin the LLM for the session (e.g. "openai" /
	// "gpt-4o"). Empty values fall back to the configured cascade default.
	Provider string
	Model    string
	// WorkingDir is the directory tools operate against. Empty = os.Getwd().
	WorkingDir string
	// AutoApprove bypasses the per-tool approval prompt (Claude Code's --yolo).
	AutoApprove bool
	// DebugMode surfaces extra diagnostics in the TUI.
	DebugMode bool
	// SessionID resumes an existing in-process session (within a run).
	SessionID     string
	Workspace     backend.WorkspaceMode
	WorkspaceBase string
	WorkspaceCopy backend.WorkspaceCopyMode
}

// RunCodeTUI launches the fullscreen terminal coding app fully in-process.
//
// Unlike RunChatTUI (which streams Studio SSE over an authenticated platform
// client), this builds the entire agent locally via NewWiredChatAgent and
// drives it with the ADK runner in the same process. The sandbox is forced off
// so the compiled-in tools execute directly on the host filesystem in the
// user's current working directory.
func RunCodeTUI(ctx context.Context, cfg *CodeConfig) error {
	if cfg == nil {
		cfg = &CodeConfig{}
	}
	if _, err := tui.ResolveCodeTheme(cfg.ThemeID); err != nil {
		return err
	}
	restoreLogs := redirectLogsForTUI(cfg.DebugMode)
	defer restoreLogs()
	b, err := buildCodeBackend(ctx, cfg)
	if err != nil {
		return err
	}
	defer b.Close() // also covers errors before tui.Run opens the backend
	var alt backend.Backend
	if pb := newPlatformBackend(); pb != nil {
		alt = pb
	}
	return tui.Run(ctx, tui.Config{Backend: b, AltBackend: alt, ThemeID: cfg.ThemeID})
}

// codeSessionsDir returns the on-disk directory for code-mode session storage.
// It is a "code" subdirectory of the configured sessions directory so code-mode
// sessions never mix with Studio/chat sessions (which use the parent directory).
func codeSessionsDir(appConfig *config.AppConfig) (string, error) {
	var sessCfg *config.SessionConfig
	if appConfig != nil {
		sessCfg = &appConfig.Sessions
	}
	base, err := config.GetSessionsDir(sessCfg)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "code"), nil
}

// buildCodeBackend constructs a fully-wired localAgentBackend for code mode.
// This is the core setup shared between RunCodeTUI (primary launch) and the
// lazyCodeBackend (alt backend from chat mode via Ctrl+\).
func buildCodeBackend(ctx context.Context, cfg *CodeConfig) (_ backend.Backend, startupErr error) {
	if cfg == nil {
		cfg = &CodeConfig{}
	}
	workspace, resolveErr := resolveCodeWorkspace(ctx, cfg)
	if resolveErr != nil {
		return nil, resolveErr
	}
	ready := false
	defer func() {
		if !ready {
			if workspace != nil && workspace.record != nil {
				lastError := "Code startup did not finish"
				if startupErr != nil {
					lastError = startupErr.Error()
					startupErr = fmt.Errorf("workspace retained at %s; recover with astonish code --dir %q: %w", cfg.WorkingDir, cfg.WorkingDir, startupErr)
				}
				_ = workspace.manager.SetState(context.Background(), workspace.project, workspace.record.ID, gitutil.WorkspaceRetained, lastError)
			}
			workspace.close()
		}
	}()
	if err := os.Chdir(cfg.WorkingDir); err != nil {
		return nil, err
	}

	appConfig, err := config.LoadAppConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}
	go func() { _, _ = ripgrep.ResolvePath() }()
	originalSandboxEnabled := appConfig.Sandbox.Enabled
	forceHostExecution(appConfig)

	// Resolve provider/model.
	providerName := strings.TrimSpace(cfg.Provider)
	if providerName == "" {
		providerName = appConfig.General.DefaultProvider
	}
	modelName := strings.TrimSpace(cfg.Model)
	if modelName == "" {
		modelName = appConfig.General.DefaultModel
	}

	// When the persisted model is "auto", bootstrap the factory with the strong
	// model so GetProvider succeeds. The RoutingLLM will be swapped in after
	// construction via the restore block below.
	isAutoRestore := config.IsAutoModel(modelName) && appConfig.ModelRouting.IsConfigured()
	if isAutoRestore {
		appConfig.ModelRouting.Migrate()
		providerName = appConfig.ModelRouting.StrongProvider
		modelName = appConfig.ModelRouting.StrongModel
	}

	workingDir := strings.TrimSpace(cfg.WorkingDir)
	if workingDir == "" {
		wd, wdErr := os.Getwd()
		if wdErr != nil {
			return nil, fmt.Errorf("failed to resolve working directory: %w", wdErr)
		}
		workingDir = wd
	} else {
		abs, absErr := filepath.Abs(workingDir)
		if absErr != nil {
			return nil, fmt.Errorf("invalid working directory %q: %w", workingDir, absErr)
		}
		workingDir = abs
	}

	// Detect the active git branch for footer display (best-effort; empty if not a repo).
	gitBranch := gitutil.DetectBranch(workingDir)

	sessionsDir, err := codeSessionsDir(appConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve code sessions directory: %w", err)
	}
	fileStore, err := persistentsession.NewFileStore(sessionsDir)
	if err != nil {
		return nil, fmt.Errorf("failed to create code session store: %w", err)
	}

	checkpointStore, err := persistentsession.NewCheckpointStore(sessionsDir)
	if err != nil {
		return nil, fmt.Errorf("failed to create code checkpoint store: %w", err)
	}

	scopedUserID := codeUserIDForDir(workingDir)
	if workspace != nil {
		scopedUserID = workspace.owner
	}
	ctx, err = localExecutionContext(ctx, scopedUserID)
	if err != nil {
		return nil, err
	}

	result, err := NewWiredChatAgent(ctx, &ChatFactoryConfig{
		AppConfig:            appConfig,
		ProviderName:         providerName,
		ModelName:            modelName,
		DebugMode:            cfg.DebugMode,
		AutoApprove:          cfg.AutoApprove,
		WorkspaceDir:         workingDir,
		PlatformMode:         false,
		CodeMode:             true,
		AllowMissingProvider: true,
		LoadProjectContext:   true,
		SessionService:       fileStore,
	})
	if err != nil {
		return nil, err
	}

	b := &localAgentBackend{
		workspacePrompt: cfg.Workspace == backend.WorkspaceAsk,
		workspace:       workspace, sessionID: cfg.SessionID, resumed: cfg.SessionID != "",
		result:                 result,
		sessionSvc:             common.NewAutoInitService(result.SessionService),
		fileStore:              fileStore,
		checkpoints:            checkpointStore,
		userID:                 scopedUserID,
		appConfig:              appConfig,
		originalSandboxEnabled: originalSandboxEnabled,
		autoApprove:            cfg.AutoApprove,
		debug:                  cfg.DebugMode,
		workingDir:             workingDir,
		gitBranch:              gitBranch,
		provider:               result.ProviderName,
		model:                  result.ModelName,
		configured:             result.ProviderConfigured,
		notices:                result.StartupNotices,
		filesystemSkills:       append([]skills.Skill(nil), result.FilesystemSkills...),
		sessionNotes:           persistentsession.NewSessionNotes(),
		subAgentAuthReqCh:      make(chan agent.SubAgentAuthRequest, 1),
		subAgentAuthRespCh:     make(chan agent.SubAgentAuthResponse, 1),
	}
	// An explicit --provider/--model is this run's default for new sessions.
	if strings.TrimSpace(cfg.Provider) != "" || strings.TrimSpace(cfg.Model) != "" {
		b.launchProvider, b.launchModel = result.ProviderName, result.ModelName
	}

	// Restore Auto routing from config if previously configured.
	if isAutoRestore {
		b.restoreAutoRouting(ctx, appConfig, result.SwappableLLM)
	}

	if cfg.SessionID != "" {
		if _, err := b.ResumeSession(ctx, cfg.SessionID); err != nil {
			_ = b.Close()
			return nil, err
		}
	}
	ready = true
	return b, nil
}

// forceHostExecution disables the sandbox on the given config so code mode's
// compiled-in tools execute directly on the host filesystem in the working
// directory. Extracted as a helper so the invariant ("code mode never
// sandboxes") is unit-testable.
func forceHostExecution(appConfig *config.AppConfig) {
	if appConfig == nil {
		return
	}
	disabled := false
	appConfig.Sandbox.Enabled = &disabled
}

// saveAppConfig persists the in-memory AppConfig to disk while preserving the
// user's original sandbox.enabled preference. Code mode sets sandbox.enabled=false
// in-memory (via forceHostExecution) so tools run on the host, but this override
// must NOT leak to the config file — other processes (the platform daemon) share
// the same config.yaml and would incorrectly see sandbox as disabled.
func (b *localAgentBackend) saveAppConfig() error {
	// Temporarily restore the original sandbox.enabled value for serialization.
	b.appConfig.Sandbox.Enabled = b.originalSandboxEnabled
	err := config.SaveAppConfig(b.appConfig)
	// Re-apply the code-mode override so the in-memory config stays correct.
	disabled := false
	b.appConfig.Sandbox.Enabled = &disabled
	return err
}

// formatCodeTokens renders a token count compactly (e.g. 1523 → "1.5k") for
// user-facing compaction notices.
func formatCodeTokens(n int) string {
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	return fmt.Sprintf("%.1fk", float64(n)/1000)
}

// redirectLogsForTUI points the standard logger and slog's default handler away
// from the terminal so background log lines (e.g. ADK's "unknown agent"
// warnings) cannot corrupt the bubbletea alt-screen. It returns a function that
// restores the previous logging configuration.
//
// When debug is true, logs are written to <configDir>/code-debug.log so they
// remain available for troubleshooting; otherwise they are discarded.
func redirectLogsForTUI(debug bool) func() {
	prevLogOut := log.Writer()
	prevLogFlags := log.Flags()
	prevSlog := slog.Default()

	var sink io.Writer = io.Discard
	var file *os.File
	if debug {
		if dir, err := config.GetConfigDir(); err == nil {
			if f, ferr := os.OpenFile(filepath.Join(dir, "code-debug.log"),
				os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); ferr == nil {
				file = f
				sink = f
			}
		}
	}

	log.SetOutput(sink)
	// When debugging, emit at Debug level so slog.Debug diagnostics reach the
	// log file. Otherwise the default (Info) level drops them.
	var handlerOpts *slog.HandlerOptions
	if debug {
		handlerOpts = &slog.HandlerOptions{Level: slog.LevelDebug}
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(sink, handlerOpts)))

	return func() {
		log.SetOutput(prevLogOut)
		log.SetFlags(prevLogFlags)
		slog.SetDefault(prevSlog)
		if file != nil {
			_ = file.Close()
		}
	}
}

// localAgentBackend implements backend.Backend by driving the wired ChatAgent
// in-process with the ADK runner. It reuses the exact (type, data) event
// payloads produced by Studio's ChatRunner and feeds them through the shared
// mapSSEToEvents translator, so the TUI renders identically to platform mode
// with no new mapping code.
type localAgentBackend struct {
	runtimeMu                sync.Mutex // serializes turns and runtime replacement
	workspace                *codeWorkspaceContext
	workspacePrompt          bool
	folderPermissionMu       sync.Mutex
	folderPermissionPolicies map[string]*agent.SessionAuthPolicy
	// Sessions whose FileStore state cache predates a local rollback. Guarded by mu.
	planHistoryTruncated map[string]bool
	result               *ChatFactoryResult
	sessionSvc           session.Service
	// fileStore is the persistent, on-disk session store backing sessionSvc.
	// Held separately so ListSessions can enumerate session metadata (titles,
	// counts, timestamps) via ListSessionMetas, which is not part of the ADK
	// session.Service interface.
	fileStore *persistentsession.FileStore
	// checkpoints snapshots files before each turn modifies them, enabling
	// /rollback to restore the working directory. Nil disables file rollback
	// (chat-only), e.g. in tests that construct the backend directly.
	checkpoints *persistentsession.CheckpointStore
	// userID scopes sessions to the current working directory. All session
	// service calls use this instead of the bare codeUserID so `/sessions`
	// only lists sessions created in this directory.
	userID    string
	appConfig *config.AppConfig
	// originalSandboxEnabled preserves the user's sandbox.enabled preference
	// from config.yaml before forceHostExecution() overrides it to &false for
	// code mode. When saving config to disk, we restore this value so the
	// persisted file does not leak the code-mode override to other processes
	// (e.g., the platform daemon) that share the same config file.
	originalSandboxEnabled *bool

	debug      bool
	workingDir string
	gitBranch  string
	notices    []string
	// filesystemSkills is the exact initialization-time slice wired into the
	// runtime skill lookup. It is not reloaded when /skills is invoked.
	filesystemSkills []skills.Skill

	// sessionNotes tracks structured session state (files modified, tasks,
	// decisions) incrementally. Used by CodeStrategy at compaction time as a
	// pre-built summary to avoid expensive LLM re-summarization.
	sessionNotes *persistentsession.SessionNotes

	mu              sync.Mutex
	sessionID       string
	autoApprove     bool
	provider        string
	model           string
	routingLLM      *routing.RoutingLLM          // non-nil when Auto mode active
	autoRoutingCfg  *backend.AutoRoutingConfig   // persisted config for GetAutoRoutingConfig
	classifier      routing.ComplexityClassifier // MLP classifier (shared by both tiers)
	closeClassifier func()                       // releases Hugot embedder resources
	pricingCache    *routing.PricingCache        // lazily initialized when Auto routing is active
	pricingCtx      context.Context              // context for background injectPricing goroutine
	pricingCancel   context.CancelFunc           // cancels pricingCtx on Close
	configured      bool
	usage           *events.Usage
	// contextTokens is the current context-window occupancy (estimated from the
	// session contents when the provider reports no usage). Set on resume so the
	// header shows real utilization immediately, updated after each turn.
	contextTokens int64
	// lastCtxEstimate throttles the mid-turn context re-estimation so a turn
	// with many tool calls does not reload+re-scan the whole session on every
	// step. See maybeEmitEstimatedContext.
	lastCtxEstimate   time.Time
	resumed           bool
	closed            bool
	closeDone         chan struct{}
	closeErr          error
	ownedWork         map[chan struct{}]context.CancelFunc
	sessionGeneration uint64
	// sessionLock is the advisory cross-process lock on the active root
	// session (shared with Astonish Desktop); sessionLockID is its key.
	// Both are guarded by mu. Nil when fileStore is nil.
	sessionLock   *persistentsession.CodeSessionLock
	sessionLockID string
	title         string
	// manualTitle is set when the user renamed the active session; the
	// automatic (provisional and LLM-refined) titles then never replace it.
	// Guarded by mu.
	manualTitle bool
	// titleMu serializes every title write (manual and automatic) with its
	// check, so a rename can never be overwritten by an automatic title that
	// checked the flag just before it.
	titleMu sync.Mutex
	// rawEventTap, when non-nil, receives every raw Studio-shaped (type, data)
	// payload RunTurn emits, before translation into TUI events. Used by the
	// desktop session child; always nil in the TUI. Guarded by mu.
	rawEventTap func(string, map[string]any)
	// needsRebuild is set when web search configuration changes. The next
	// NewSession() call will rebuild the agent so new tools are loaded.
	needsRebuild bool

	// Sub-agent authorization gate channels. When a sub-agent needs user
	// authorization, it sends a request on subAgentAuthReqCh and blocks
	// waiting for a response on subAgentAuthRespCh. The TUI surfaces the
	// request as an approval overlay. These are created once at backend init
	// and reused across turns (buffered channels, size 1).
	subAgentAuthReqCh  chan agent.SubAgentAuthRequest
	subAgentAuthRespCh chan agent.SubAgentAuthResponse
	// Sub-agent authorization is serialized end-to-end. Only one child may own
	// the approval overlay and response channel at a time.
	subAgentAuthMu      sync.Mutex
	subAgentAuthPending bool
	subAgentAuthRequest *agent.PendingAuthorization

	// routingApprovalContinuation is set when the previous turn ended with a
	// pending tool approval (the done event was preceded by an approval event).
	// When true, the next RunTurn is a continuation of the same user-visible
	// task, so routing stats should NOT be reset — they accumulate across all
	// approval cycles and the final summary reflects the full task's routing.
	routingApprovalContinuation bool

	// activeMode is the composer mode whose session model is in use;
	// pendingPins holds model picks made before the session exists. Both
	// guarded by mu.
	activeMode  backend.ModelMode
	pendingPins map[string]persistentsession.ModelPin
	// launchProvider/launchModel are an explicit --provider/--model given at
	// launch: they replace the configured default for this process.
	launchProvider, launchModel string
}

// defaultModel is the model a new session starts on: the launch override,
// else the configured default.
func (b *localAgentBackend) defaultModel() (string, string) {
	b.mu.Lock()
	lp, lm := b.launchProvider, b.launchModel
	b.mu.Unlock()
	if lp != "" && lm != "" {
		return lp, lm
	}
	if b.appConfig != nil {
		return b.appConfig.General.DefaultProvider, b.appConfig.General.DefaultModel
	}
	return "", ""
}

func (b *localAgentBackend) ListLocalSkills(ctx context.Context) ([]backend.SkillSummary, error) {
	_ = ctx
	// Re-scan the filesystem on every call so skills added or removed since
	// startup are immediately visible without restarting the process.
	var liveSkills []skills.Skill
	if b.appConfig != nil && b.appConfig.Skills.IsSkillsEnabled() {
		loaded, err := skills.LoadSkills(
			b.appConfig.Skills.GetUserSkillsDir(),
			b.appConfig.Skills.ExtraDirs,
			b.appConfig.Skills.Allowlist,
		)
		if err == nil {
			liveSkills = loaded
		} else {
			// Fall back to the startup snapshot rather than surfacing an error.
			liveSkills = b.filesystemSkills
		}
	} else {
		liveSkills = b.filesystemSkills
	}

	merged := make(map[string]skills.Skill)
	for _, skill := range skills.BuiltinSkillsForCode() {
		merged[strings.ToLower(skill.Name)] = skill
	}
	for _, skill := range liveSkills {
		merged[strings.ToLower(skill.Name)] = skill
	}

	summaries := make([]backend.SkillSummary, 0, len(merged))
	for _, skill := range merged {
		missing := skill.MissingRequirements()
		summaries = append(summaries, backend.SkillSummary{
			Name:        skill.Name,
			Description: skill.Description,
			Source:      skill.Source,
			Eligible:    len(missing) == 0,
			Missing:     append([]string(nil), missing...),
		})
	}
	sort.Slice(summaries, func(i, j int) bool {
		left, right := strings.ToLower(summaries[i].Name), strings.ToLower(summaries[j].Name)
		if left == right {
			return summaries[i].Name < summaries[j].Name
		}
		return left < right
	})
	return summaries, nil
}

var _ backend.LocalSkillsBackend = (*localAgentBackend)(nil)
var _ backend.AutoRoutingBackend = (*localAgentBackend)(nil)

// contextEstimateInterval is the minimum wall-clock gap between mid-turn
// context-occupancy estimates. It keeps the header's "Context" figure moving
// within a long turn without re-scanning the session on every tool step.
const contextEstimateInterval = 750 * time.Millisecond

func (b *localAgentBackend) Info() backend.Info {
	b.mu.Lock()
	defer b.mu.Unlock()
	notices := append([]string(nil), b.notices...)
	if !b.configured {
		notices = append(notices, "No AI model configured yet. Type /model to choose a provider and model.")
	}

	// Resolve context window for the current model.
	cwResult := provider.ResolveContextWindowCachedFull(context.Background(), b.provider, b.model, b.appConfig)

	info := backend.Info{
		WorkspacePrompt:       b.workspacePrompt,
		SessionID:             b.sessionID,
		Provider:              b.provider,
		Model:                 b.model,
		Mode:                  "code",
		WorkingDir:            b.workingDir,
		GitBranch:             b.gitBranch,
		Usage:                 cloneUsage(b.usage),
		ContextTokens:         b.contextTokens,
		IsResumed:             b.resumed,
		AutoApprove:           b.autoApprove,
		Notices:               notices,
		Title:                 b.title,
		ContextWindow:         cwResult.Size,
		ContextWindowFallback: cwResult.IsFallback,
	}
	if b.provider == "auto" && b.autoRoutingCfg != nil {
		info.Provider = "Auto"
		desc := shortModelName(b.autoRoutingCfg.StrongModel) + "|" + shortModelName(b.autoRoutingCfg.WeakModel)
		if b.autoRoutingCfg.HasMedium() {
			desc = shortModelName(b.autoRoutingCfg.StrongModel) + "|" + shortModelName(b.autoRoutingCfg.MediumModel) + "|" + shortModelName(b.autoRoutingCfg.WeakModel)
		}
		info.Model = desc
	}
	if w := b.workspace; w != nil {
		info.ProjectRoot = w.project.OriginalRoot
		info.WorkspaceMode = backend.WorkspaceCurrent
		if w.record != nil {
			info.WorkspaceID = w.record.ID
			info.WorkspacePath = w.record.InvocationDir
			info.WorkspaceMode = backend.WorkspaceIndependent
			info.WorkspaceActive = w.lease != nil
			info.WorkspaceRetained = w.record.State == gitutil.WorkspaceRetained
		}
	}
	return info
}

const codeFolderPermissionKey = "astonish_code_folder_permissions_v1"
const codeFolderPermissionAuthor = "code-permissions"

type codeFolderPermissionRecord struct {
	Version   int    `json:"version"`
	AppName   string `json:"app_name"`
	UserID    string `json:"user_id"`
	SessionID string `json:"session_id"`
	agent.CodeSessionFolderSettings
}

func (b *localAgentBackend) persistCodeFolders(ctx context.Context, userID, id string, settings agent.CodeSessionFolderSettings) error {
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: userID, SessionID: id})
	if err != nil {
		return err
	}
	if resp == nil || resp.Session == nil {
		return fmt.Errorf("saved Code session not found")
	}
	record := codeFolderPermissionRecord{Version: 1, AppName: codeAppName, UserID: userID, SessionID: id, CodeSessionFolderSettings: settings}
	ev := &session.Event{
		ID: fmt.Sprintf("code-permissions-%d", time.Now().UnixNano()), Author: codeFolderPermissionAuthor, Timestamp: time.Now(),
		Actions: session.EventActions{StateDelta: map[string]any{codeFolderPermissionKey: record}},
	}
	if err := b.sessionSvc.AppendEvent(ctx, resp.Session, ev); err != nil {
		// FileStore publishes the event pointer to its cache before disk append.
		// Neutralize that failed record so later compaction cannot persist consent
		// that the user was told failed. Hydration also reads the durable transcript.
		delete(ev.Actions.StateDelta, codeFolderPermissionKey)
		return err
	}
	return nil
}

// hydrateCodeFolders reads only trusted state-only events, never tool arguments,
// model content or inherited archive state. Policy identity detects model rebuilds.
func (b *localAgentBackend) hydrateCodeFolders(ctx context.Context, id string) error {
	if id == "" || b.result == nil || b.result.ChatAgent == nil {
		return nil
	}
	b.folderPermissionMu.Lock()
	defer b.folderPermissionMu.Unlock()
	p := b.result.ChatAgent.GetOrCreateAuthPolicy(id)
	userID := b.effectiveUserID()
	ownerKey := userID + "\x00" + id
	if b.folderPermissionPolicies[ownerKey] == p {
		return nil
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: userID, SessionID: id})
	if err != nil {
		return fmt.Errorf("restore Code folder permissions: %w", err)
	}
	if resp == nil || resp.Session == nil {
		return fmt.Errorf("saved Code session not found")
	}
	var permissionEvents []*session.Event
	if b.fileStore != nil {
		permissionEvents, err = b.fileStore.ReadTranscriptEvents(codeAppName, userID, id)
		if err != nil {
			return fmt.Errorf("read saved folder permissions: %w", err)
		}
	} else {
		for ev := range resp.Session.Events().All() {
			permissionEvents = append(permissionEvents, ev)
		}
	}
	var current agent.CodeSessionFolderSettings
	malformed := false
	for _, ev := range permissionEvents {
		if ev == nil {
			continue
		}
		raw, ok := ev.Actions.StateDelta[codeFolderPermissionKey]
		if !ok {
			continue
		}
		var record codeFolderPermissionRecord
		data, marshalErr := json.Marshal(raw)
		if marshalErr != nil || json.Unmarshal(data, &record) != nil || ev.Author != codeFolderPermissionAuthor || ev.LLMResponse.Content != nil || record.Version != 1 || record.AppName != codeAppName || record.UserID != userID || record.SessionID != id || record.Generation < current.Generation || (record.AllFolders && record.Generation == 0) || (record.Generation == current.Generation && record.AllFolders != current.AllFolders) {
			malformed = true
			current.AllFolders = false
			continue
		}
		current = record.CodeSessionFolderSettings
		malformed = false // a later trusted explicit setting supersedes corrupt history
	}
	if malformed {
		current.AllFolders = false
		b.mu.Lock()
		b.notices = append(b.notices, "Saved folder permission was invalid; external folders require approval.")
		b.mu.Unlock()
	}
	p.ConfigureCodeSessionFolders(current, func(next agent.CodeSessionFolderSettings) error {
		return b.persistCodeFolders(context.Background(), userID, id, next)
	})
	if b.folderPermissionPolicies == nil {
		b.folderPermissionPolicies = make(map[string]*agent.SessionAuthPolicy)
	}
	b.folderPermissionPolicies[ownerKey] = p
	return nil
}

func (b *localAgentBackend) CodePermissions(ctx context.Context) (backend.CodePermissionsSnapshot, error) {
	b.mu.Lock()
	id, override := b.sessionID, b.autoApprove
	b.mu.Unlock()
	out := backend.CodePermissionsSnapshot{SessionID: id, CLIOverride: override, Source: backend.CodePermissionSourceCurrent}
	if override {
		out.Source = backend.CodePermissionSourceCLI
	}
	if id == "" || b.result == nil || b.result.ChatAgent == nil {
		return out, nil
	}
	if err := b.hydrateCodeFolders(ctx, id); err != nil {
		return out, err
	}
	p := b.result.ChatAgent.GetOrCreateAuthPolicy(id)
	folders := p.CodeSessionFolders()
	out.SessionAllFolders, out.Generation = folders.AllFolders, folders.Generation
	out.AllToolsSession = p.AllToolsAllowedForSession()
	r, err := b.localPlanRuntime(ctx, id, nil)
	if err != nil {
		return out, err
	}
	snapshot := r.Snapshot()
	out.PlanFullAccess = p.CodePlanFullAccessGranted(id, snapshot)
	if out.PlanFullAccess {
		out.PlanID = snapshot.PlanID
	}
	if !override {
		if out.SessionAllFolders {
			out.Source = backend.CodePermissionSourceSession
		}
		if out.PlanFullAccess {
			out.Source = backend.CodePermissionSourcePlan
		}
	}
	return out, nil
}

func (b *localAgentBackend) RevokeCodePermission(ctx context.Context, scope backend.CodePermissionScope) error {
	if scope != backend.CodePermissionPlanFullAccess && scope != backend.CodePermissionSessionAllFolders {
		return fmt.Errorf("unknown Code permission scope %q", scope)
	}
	b.mu.Lock()
	id := b.sessionID
	b.mu.Unlock()
	if id == "" || b.result == nil || b.result.ChatAgent == nil {
		return nil
	}
	if err := b.hydrateCodeFolders(ctx, id); err != nil {
		return err
	}
	p := b.result.ChatAgent.GetOrCreateAuthPolicy(id)
	if scope == backend.CodePermissionPlanFullAccess {
		p.RevokeCodePlanFullAccess()
		return nil
	}
	return p.SetAllFoldersForSession(false)
}

func (b *localAgentBackend) ReenableCodePlanFullAccess(ctx context.Context, sessionID, planID string, revision int64) error {
	b.mu.Lock()
	id := b.sessionID
	b.mu.Unlock()
	if id == "" || id != sessionID || b.result == nil || b.result.ChatAgent == nil {
		return fmt.Errorf("Code session changed")
	}
	r, err := b.localPlanRuntime(ctx, id, nil)
	if err != nil {
		return err
	}
	return b.result.ChatAgent.GetOrCreateAuthPolicy(id).ReenableCodePlanFullAccess(id, r, planID, revision)
}

// Keep lazy Code structurally compatible without exposing this API to remote chat.
func (b *lazyCodeBackend) ReenableCodePlanFullAccess(ctx context.Context, sessionID, planID string, revision int64) error {
	if inner, ok := b.inner.(interface {
		ReenableCodePlanFullAccess(context.Context, string, string, int64) error
	}); ok {
		return inner.ReenableCodePlanFullAccess(ctx, sessionID, planID, revision)
	}
	return fmt.Errorf("Code backend not opened")
}

// PrepareCodeFolderApproval durably commits broad folder consent while the exact
// prompt still owns the response route. Failure leaves both UI and runtime pending.
func (b *localAgentBackend) PrepareCodeFolderApproval(ctx context.Context, sessionID, toolName string, paths []string, choice string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if sessionID == "" || b.sessionID != sessionID || b.result == nil || b.result.ChatAgent == nil {
		return fmt.Errorf("Code session changed")
	}
	p := b.result.ChatAgent.GetOrCreateAuthPolicy(sessionID)
	req := p.Pending()
	if b.subAgentAuthPending {
		req = b.subAgentAuthRequest
	}
	if req == nil || req.Kind != "folder" || req.Tool != toolName || strings.Join(req.Paths, "\x00") != strings.Join(paths, "\x00") || agent.DecodeAuthorizationChoice(req, choice) != agent.AuthorizationAllFolders {
		return fmt.Errorf("folder request changed; retry the current prompt")
	}
	return p.SetAllFoldersForSession(true)
}

func (b *lazyCodeBackend) PrepareCodeFolderApproval(ctx context.Context, sessionID, toolName string, paths []string, choice string) error {
	if inner, ok := b.inner.(interface {
		PrepareCodeFolderApproval(context.Context, string, string, []string, string) error
	}); ok {
		return inner.PrepareCodeFolderApproval(ctx, sessionID, toolName, paths, choice)
	}
	return fmt.Errorf("Code backend not opened")
}

var _ backend.CodePermissionsBackend = (*localAgentBackend)(nil)

func (b *localAgentBackend) Open(ctx context.Context) error {
	b.mu.Lock()
	id := b.sessionID
	b.mu.Unlock()
	return b.hydrateCodeFolders(ctx, id)
}

const codeShutdownTimeout = 5 * time.Second

// ownCodeWork admits work atomically with Close, including synchronous turn setup.
func (b *localAgentBackend) ownCodeWork(ctx context.Context) (context.Context, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, nil, fmt.Errorf("backend closed")
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	if b.ownedWork == nil {
		b.ownedWork = make(map[chan struct{}]context.CancelFunc)
	}
	b.ownedWork[done] = cancel
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			cancel()
			b.mu.Lock()
			delete(b.ownedWork, done)
			close(done)
			b.mu.Unlock()
		})
	}, nil
}

func (b *localAgentBackend) Close() error {
	b.mu.Lock()
	if b.closed {
		done := b.closeDone
		b.mu.Unlock()
		if done != nil {
			<-done
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.closeErr
	}
	b.closed = true
	b.closeDone = make(chan struct{})
	work := make([]chan struct{}, 0, len(b.ownedWork))
	for done, cancel := range b.ownedWork {
		cancel()
		work = append(work, done)
	}
	b.mu.Unlock()
	finish := func(err error) error {
		b.mu.Lock()
		b.closeErr = err
		close(b.closeDone)
		b.mu.Unlock()
		return err
	}
	timer := time.NewTimer(codeShutdownTimeout)
	defer timer.Stop()
	for _, done := range work {
		select {
		case <-done:
		case <-timer.C:
			return finish(fmt.Errorf("Code shutdown did not quiesce; workspace writer lease retained"))
		}
	}
	b.mu.Lock()
	closeClassifier, pricingCancel, result := b.closeClassifier, b.pricingCancel, b.result
	b.closeClassifier, b.pricingCancel = nil, nil
	b.mu.Unlock()
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		if pricingCancel != nil {
			pricingCancel()
		}
		if result != nil && result.Cleanup != nil {
			result.Cleanup()
		}
		if closeClassifier != nil {
			closeClassifier()
		}
	}()
	select {
	case <-cleanupDone:
	case <-timer.C:
		return finish(fmt.Errorf("Code resource cleanup timed out; workspace writer lease retained"))
	}
	if b.workspace != nil && b.workspace.record != nil {
		_ = b.workspace.manager.SetState(context.Background(), b.workspace.project, b.workspace.record.ID, gitutil.WorkspaceRetained, "")
	}
	b.workspace.close()
	b.releaseSessionLock()
	return finish(nil)
}

// unansweredAuthorization returns the authorization request the session's
// events end with (an awaiting_approval prompt with no user message after
// it), or nil.
func unansweredAuthorization(evs []*session.Event) *agent.PendingAuthorization {
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		if ev == nil {
			continue
		}
		// A user message after the prompt answered it. Tool results (role
		// user, function responses only) are not answers.
		if eventHasUserRole(ev) && !agent.IsTurnContextEvent(ev) && eventHasText(ev) {
			return nil
		}
		delta := ev.Actions.StateDelta
		if awaiting, _ := delta["awaiting_approval"].(bool); !awaiting {
			continue
		}
		req := &agent.PendingAuthorization{}
		req.Tool, _ = delta["approval_tool"].(string)
		req.Kind, _ = delta["approval_kind"].(string)
		req.Options = common.StringList(delta["approval_options"])
		req.Paths = common.StringList(delta["approval_paths"])
		if req.Tool == "" || len(req.Options) == 0 {
			return nil
		}
		if req.Kind == "" {
			req.Kind = "tool"
		}
		return req
	}
	return nil
}

// acquireSessionLock takes the cross-process lock for root session id without
// installing it. It returns (nil, nil) when locking is disabled (no fileStore)
// or id is already the held key.
func (b *localAgentBackend) acquireSessionLock(id string) (*persistentsession.CodeSessionLock, error) {
	if b.fileStore == nil || id == "" {
		return nil, nil
	}
	b.mu.Lock()
	same := b.sessionLock != nil && b.sessionLockID == id
	b.mu.Unlock()
	if same {
		return nil, nil
	}
	l, err := persistentsession.LockCodeSession(b.fileStore.BaseDir(), id)
	// The desktop engine probes locks by taking them for a moment
	// (CodeSessionLocked); retry briefly so a probe is not mistaken for a
	// holder.
	for i := 0; i < sessionLockRetries && errors.Is(err, persistentsession.ErrCodeSessionLocked); i++ {
		time.Sleep(sessionLockRetryDelay)
		l, err = persistentsession.LockCodeSession(b.fileStore.BaseDir(), id)
	}
	if err != nil {
		return nil, fmt.Errorf("%w — close it there first", err)
	}
	return l, nil
}

const (
	sessionLockRetries    = 3
	sessionLockRetryDelay = 50 * time.Millisecond
)

// commitSessionLock installs a lock from acquireSessionLock and releases the
// previously held one. A nil lock (unchanged id / locking disabled) is a no-op.
func (b *localAgentBackend) commitSessionLock(id string, l *persistentsession.CodeSessionLock) {
	if l == nil {
		return
	}
	b.mu.Lock()
	old := b.sessionLock
	b.sessionLock, b.sessionLockID = l, id
	b.mu.Unlock()
	_ = old.Close()
}

// bindSessionLock makes root session id the held session lock: it acquires the
// new lock, then releases the old one. No-op when fileStore is nil or id is
// unchanged. The error wraps persistentsession.ErrCodeSessionLocked.
func (b *localAgentBackend) bindSessionLock(id string) error {
	l, err := b.acquireSessionLock(id)
	if err != nil {
		return err
	}
	b.commitSessionLock(id, l)
	return nil
}

// releaseSessionLock drops the held session lock, if any.
func (b *localAgentBackend) releaseSessionLock() {
	b.mu.Lock()
	l := b.sessionLock
	b.sessionLock, b.sessionLockID = nil, ""
	b.mu.Unlock()
	_ = l.Close()
}

// releaseDeletedSessionLock drops the held lock and removes its file when the
// locked session id was just deleted.
func (b *localAgentBackend) releaseDeletedSessionLock(id string) {
	b.mu.Lock()
	l := b.sessionLock
	if l == nil || b.sessionLockID != id {
		b.mu.Unlock()
		return
	}
	b.sessionLock, b.sessionLockID = nil, ""
	b.mu.Unlock()
	_ = l.CloseAndRemove()
}

// ensureClassifier lazily initialises the MLP classifier (Hugot embedder +
// pre-trained weights). It is called the first time Auto routing is activated.
// Returns a hard error if weights or the embedder cannot be loaded — there is
// no heuristic fallback.
func (b *localAgentBackend) ensureClassifier(ctx context.Context) (routing.ComplexityClassifier, error) {
	b.mu.Lock()
	if b.classifier != nil {
		c := b.classifier
		b.mu.Unlock()
		return c, nil
	}
	b.mu.Unlock()

	modelsDir, err := config.GetModelsDir()
	if err != nil {
		return nil, fmt.Errorf("models dir: %w", err)
	}
	weightsPath, err := routing.EnsureRouterWeights(modelsDir)
	if err != nil {
		return nil, fmt.Errorf("router weights: %w", err)
	}
	embedder, err := memory.NewHugotEmbedder(modelsDir, false)
	if err != nil {
		return nil, fmt.Errorf("hugot embedder: %w", err)
	}
	embedFn := routing.EmbedFunc(embedder.EmbeddingFunc())
	c, err := routing.LoadMLPClassifier(weightsPath, embedFn)
	if err != nil {
		_ = embedder.Close()
		return nil, fmt.Errorf("MLP classifier: %w", err)
	}

	b.mu.Lock()
	if b.classifier != nil {
		// Another goroutine won the race — use its result and close ours.
		winner := b.classifier
		b.mu.Unlock()
		_ = embedder.Close()
		return winner, nil
	}
	if b.closed {
		// Backend was closed while we were initializing — clean up.
		b.mu.Unlock()
		_ = embedder.Close()
		return nil, fmt.Errorf("backend closed during classifier initialization")
	}
	b.classifier = c
	b.closeClassifier = func() { _ = embedder.Close() }
	b.mu.Unlock()
	return c, nil
}

// restoreAutoRouting restores a previously configured Auto routing setup from
// persisted config. It creates the RoutingLLM, wires it into the SwappableLLM
// and SubAgentManager, and kicks off background pricing injection. Called from
// both RunCodeTUI and buildCodeBackend to avoid duplicating this logic.
func (b *localAgentBackend) restoreAutoRouting(ctx context.Context, appConfig *config.AppConfig, swappable *provider.SwappableLLM) {
	mr := appConfig.ModelRouting
	mr.Migrate()
	var mediumLLM adkmodel.LLM
	strongLLM, sErr := provider.GetProvider(ctx, mr.StrongProvider, mr.StrongModel, appConfig)
	weakLLM, wErr := provider.GetProvider(ctx, mr.WeakProvider, mr.WeakModel, appConfig)
	if sErr == nil && wErr == nil {
		classifier, cErr := b.ensureClassifier(ctx)
		if cErr != nil {
			slog.Error("auto routing restore failed: MLP classifier unavailable", "error", cErr)
		} else {
			if mr.HasMedium() {
				if mLLM, mErr := provider.GetProvider(ctx, mr.MediumProvider, mr.MediumModel, appConfig); mErr == nil {
					mediumLLM = mLLM
				} else {
					slog.Warn("medium model restore failed, using 2-tier", "error", mErr)
				}
			}
			rLLM := routing.NewRoutingLLM(strongLLM, mediumLLM, weakLLM, classifier, mr.EffectiveHighThreshold(), mr.EffectiveLowThreshold())
			rLLM.StrongName = shortModelName(mr.StrongModel)
			rLLM.WeakName = shortModelName(mr.WeakModel)
			if mr.HasMedium() {
				rLLM.MediumName = shortModelName(mr.MediumModel)
			}
			swappable.Swap(rLLM)
			b.mu.Lock()
			b.routingLLM = rLLM
			b.provider = "auto"
			b.model = "auto"
			b.configured = true
			b.autoRoutingCfg = &backend.AutoRoutingConfig{
				StrongProvider: mr.StrongProvider,
				StrongModel:    mr.StrongModel,
				MediumProvider: mr.MediumProvider,
				MediumModel:    mr.MediumModel,
				WeakProvider:   mr.WeakProvider,
				WeakModel:      mr.WeakModel,
				HighThreshold:  mr.EffectiveHighThreshold(),
				LowThreshold:   mr.EffectiveLowThreshold(),
			}
			// Create a cancellable context for the pricing goroutine so
			// Close() can shut it down — matches SetAutoRouting's pattern.
			pricingCtx, pricingCancel := context.WithCancel(context.Background())
			b.pricingCtx = pricingCtx
			b.pricingCancel = pricingCancel
			b.mu.Unlock()
			// Wire the same RoutingLLM for sub-agents.
			if b.result.ChatAgent != nil && b.result.ChatAgent.SubAgentManager != nil {
				b.result.ChatAgent.SubAgentManager.SetTaskLLM(rLLM)
			}
			// Inject pricing data in the background.
			restoreCfg := *b.autoRoutingCfg
			go b.injectPricing(pricingCtx, rLLM, &restoreCfg)
		}
	} else {
		slog.Warn("auto routing restore failed; falling back to normal model",
			"strong_err", sErr, "weak_err", wErr)
	}
}

func (b *localAgentBackend) SetAutoRouting(ctx context.Context, cfg backend.AutoRoutingConfig) (string, string, error) {
	strongLLM, err := provider.GetProvider(ctx, cfg.StrongProvider, cfg.StrongModel, b.appConfig)
	if err != nil {
		return "", "", fmt.Errorf("strong model: %w", err)
	}
	weakLLM, err := provider.GetProvider(ctx, cfg.WeakProvider, cfg.WeakModel, b.appConfig)
	if err != nil {
		return "", "", fmt.Errorf("weak model: %w", err)
	}
	classifier, cErr := b.ensureClassifier(ctx)
	if cErr != nil {
		return "", "", fmt.Errorf("MLP classifier unavailable: %w", cErr)
	}

	var mediumLLM adkmodel.LLM
	if cfg.HasMedium() {
		if mLLM, mErr := provider.GetProvider(ctx, cfg.MediumProvider, cfg.MediumModel, b.appConfig); mErr == nil {
			mediumLLM = mLLM
		} else {
			slog.Warn("medium model setup failed, using 2-tier", "error", mErr)
		}
	}

	rLLM := routing.NewRoutingLLM(strongLLM, mediumLLM, weakLLM, classifier, cfg.HighThreshold, cfg.LowThreshold)
	rLLM.StrongName = shortModelName(cfg.StrongModel)
	rLLM.WeakName = shortModelName(cfg.WeakModel)
	if cfg.HasMedium() {
		rLLM.MediumName = shortModelName(cfg.MediumModel)
	}
	b.result.SwappableLLM.Swap(rLLM)

	b.mu.Lock()
	b.routingLLM = rLLM
	cfgCopy := cfg
	b.autoRoutingCfg = &cfgCopy
	b.provider = "auto"
	b.model = "auto"
	b.configured = true
	// Wire the same RoutingLLM to SubAgentManager for sub-agents.
	if b.result.ChatAgent != nil && b.result.ChatAgent.SubAgentManager != nil {
		b.result.ChatAgent.SubAgentManager.SetTaskLLM(rLLM)
	}
	b.appConfig.ModelRouting = config.ModelRoutingConfig{
		StrongProvider: cfg.StrongProvider,
		StrongModel:    cfg.StrongModel,
		MediumProvider: cfg.MediumProvider,
		MediumModel:    cfg.MediumModel,
		WeakProvider:   cfg.WeakProvider,
		WeakModel:      cfg.WeakModel,
		HighThreshold:  cfg.HighThreshold,
		LowThreshold:   cfg.LowThreshold,
	}
	b.appConfig.General.DefaultModel = "auto"

	// Create a cancellable context for the pricing goroutine and store the cancel func
	// so Close() can shut it down gracefully.
	pricingCtx, pricingCancel := context.WithCancel(context.Background())
	b.pricingCtx = pricingCtx
	b.pricingCancel = pricingCancel

	b.mu.Unlock()

	// Inject pricing data in the background — never blocks model selection.
	// The context can be cancelled if the backend closes before pricing completes.
	cfgForPricing := cfgCopy
	go b.injectPricing(pricingCtx, rLLM, &cfgForPricing)

	if err := b.saveAppConfig(); err != nil {
		slog.Warn("failed to persist auto routing config", "error", err)
	}
	return "auto", "auto", nil
}

func (b *localAgentBackend) GetAutoRoutingConfig() *backend.AutoRoutingConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.autoRoutingCfg
}

func shortModelName(model string) string {
	if i := strings.LastIndex(model, "/"); i >= 0 {
		return model[i+1:]
	}
	return model
}

// ensurePricingCache lazily creates the PricingCache on first use.
func (b *localAgentBackend) ensurePricingCache() *routing.PricingCache {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pricingCache == nil {
		modelsDir, err := config.GetModelsDir()
		if err != nil {
			slog.Debug("pricing cache: cannot resolve models dir", "error", err)
			return nil
		}
		b.pricingCache = routing.NewPricingCache(modelsDir)
	}
	return b.pricingCache
}

// injectPricing looks up per-tier costs and calls SetPricing on rLLM.
// Designed to be called in a background goroutine so pricing fetch never
// blocks startup or model selection; also called synchronously at turn-end
// if the background inject has not yet produced a strong-model cost.
func (b *localAgentBackend) injectPricing(ctx context.Context, rLLM *routing.RoutingLLM, cfg *backend.AutoRoutingConfig) {
	if rLLM == nil || cfg == nil {
		return
	}
	pc := b.ensurePricingCache()
	if pc == nil {
		return
	}
	strongCost, strongOK := pc.LookupCost(ctx, cfg.StrongProvider, cfg.StrongModel)
	var mediumCost routing.ModelCost
	mediumOK := false
	if cfg.HasMedium() {
		mediumCost, mediumOK = pc.LookupCost(ctx, cfg.MediumProvider, cfg.MediumModel)
	}
	weakCost, weakOK := pc.LookupCost(ctx, cfg.WeakProvider, cfg.WeakModel)
	if !strongOK {
		slog.Debug("pricing: strong model cost not found",
			"provider", cfg.StrongProvider, "model", cfg.StrongModel)
	}
	rLLM.SetPricing(strongCost, mediumCost, weakCost)
	slog.Debug("pricing: injected",
		"has_pricing", rLLM.HasPricing(),
		"strong_ok", strongOK, "medium_ok", mediumOK, "weak_ok", weakOK,
		"strong_model", cfg.StrongModel, "weak_model", cfg.WeakModel)
}

// RespondSubAgentAuth sends the user's authorization decision back to a blocked
// sub-agent. Returns true only when a sub-agent goroutine is currently blocked
// waiting for a decision (i.e., the approval overlay was raised by a sub-agent,
// not the main thread). When it returns true the caller must NOT call RunTurn —
// the sub-agent resumes on its own. When it returns false the approval belongs
// to the main thread and the caller drives the decision via RunTurn(choice).
//
// The pending flag (set under mu by SubAgentAuthGate before it blocks) is the
// only reliable discriminator: the response channel is buffered, so a bare
// non-blocking send would spuriously succeed for a main-thread approval and
// freeze the turn (the main thread waits on RunTurn that never comes). Grant
// bookkeeping for "Always Allow" is applied by the sub-agent gate in
// sub_agent.go once the response is received.
func (b *localAgentBackend) RespondSubAgentAuth(choice string) bool {
	b.mu.Lock()
	if !b.subAgentAuthPending {
		b.mu.Unlock()
		return false
	}
	// Claim this request before sending so repeated key events cannot deliver a
	// second decision or be mistaken for another queued child.
	b.subAgentAuthPending = false
	respCh := b.subAgentAuthRespCh
	b.mu.Unlock()

	respCh <- agent.SubAgentAuthResponse{
		Granted: isGrantChoice(choice),
		Choice:  choice,
	}
	return true
}

// isGrantChoice returns true if the user's choice text represents a grant
// (Allow / Always Allow / yes / 1 / 2) rather than a denial.
func isGrantChoice(choice string) bool {
	norm := agent.NormalizeAuthChoice(choice)
	return norm != "deny"
}

// SetRawEventTap installs (or clears, with nil) a hook that receives every raw
// Studio-shaped (type, data) payload RunTurn emits, before it is translated
// into TUI events. The desktop session child uses it to forward the exact
// Studio event JSON; the TUI never sets it.
func (b *localAgentBackend) SetRawEventTap(tap func(string, map[string]any)) {
	b.mu.Lock()
	b.rawEventTap = tap
	b.mu.Unlock()
}

// callRawEventTap reads the tap under mu and calls it outside the lock.
func (b *localAgentBackend) callRawEventTap(eventType string, data map[string]any) {
	b.mu.Lock()
	tap := b.rawEventTap
	b.mu.Unlock()
	if tap != nil {
		tap(eventType, data)
	}
}

// effectiveUserID returns the per-directory session user ID, falling back to
// the base codeUserID when unset (e.g. tests that construct the backend
// directly). All session service calls route through this.
func (b *localAgentBackend) effectiveUserID() string {
	if b.userID != "" {
		return b.userID
	}
	return codeUserID
}

// planFilePath returns the per-session PLAN.md sidecar path, alongside the
// session transcript (<sessionID>.jsonl). Returns "" when the file store or
// session ID is unavailable (e.g. chat-only test backends), which disables
// plan-file persistence.
func (b *localAgentBackend) planFilePath(sessionID string) string {
	if b.fileStore == nil || sessionID == "" {
		return ""
	}
	return filepath.Join(b.fileStore.BaseDir(), codeAppName, b.effectiveUserID(), sessionID+".PLAN.md")
}

// removePlanFile deletes the per-session PLAN.md sidecar for sessionID, if one
// exists. Best-effort: a missing file (or disabled persistence) is not an error.
func (b *localAgentBackend) copyPlanFile(fromID, toID string) {
	src := b.planFilePath(fromID)
	dst := b.planFilePath(toID)
	if src == "" || dst == "" || src == dst {
		return
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		slog.Debug("failed to copy PLAN.md sidecar", "component", "localAgentBackend", "from", src, "to", dst, "error", err)
	}
}

// ActivePlanFilePath implements backend.PlanBackend. It returns the absolute
// path of the active session's PLAN.md sidecar, or "" if no session is active
// or plan-file persistence is not configured.
func (b *localAgentBackend) ActivePlanFilePath() string {
	b.mu.Lock()
	sid := b.sessionID
	b.mu.Unlock()
	return b.planFilePath(sid)
}

// shouldContinueApprovedPlan reports whether a Normal turn should keep executing
// an already-approved PLAN.md (research ceilings, inlined plan, no replacement).
func (b *localAgentBackend) shouldContinueApprovedPlan(ctx context.Context, sessionID, planPath string, chatAgent *agent.ChatAgent) bool {
	// This predicate must not bootstrap or mirror a plan: callers also use it
	// while deciding whether a legacy document has just become approved.
	if b.sessionSvc != nil {
		if resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: sessionID}); err == nil && resp != nil && resp.Session != nil {
			if value, err := resp.Session.State().Get(agent.PlanSnapshotStateKey); err == nil && value != nil {
				if raw, err := json.Marshal(value); err == nil {
					var snapshot agent.PlanSnapshot
					if json.Unmarshal(raw, &snapshot) == nil && snapshot.IsFullyAccepted() {
						return false
					}
				}
			}
		}
	}
	if planPath == "" {
		return false
	}
	if _, err := os.Stat(planPath); err != nil {
		return false
	}
	// A restarted process has no in-memory seal. Check completed legacy
	// documents before either the in-memory or session-state lifecycle fallback.
	if data, err := os.ReadFile(planPath); err == nil {
		if doc, goal, steps, perr := agent.ParsePlanDocument(string(data)); perr == nil {
			if (agent.PlanSnapshot{Goal: goal, Document: doc, Steps: steps}).IsFullyAccepted() {
				return false
			}
			if agent.NormalizePlanLifecycle(doc.Lifecycle) != "" {
				return true
			}
		}
	}
	if chatAgent != nil && chatAgent.IsActivePlanApproved() {
		return true
	}
	return b.sessionPlanLifecycle(ctx, sessionID) == events.PlanApproved
}

func (b *localAgentBackend) sessionPlanLifecycle(ctx context.Context, sessionID string) events.PlanStatus {
	if sessionID == "" || b.sessionSvc == nil {
		return ""
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: sessionID})
	if err != nil || resp == nil || resp.Session == nil {
		return ""
	}
	val, err := resp.Session.State().Get(planLifecycleStateKey)
	if err != nil {
		return ""
	}
	s, _ := val.(string)
	return events.PlanStatus(s)
}

// ensureSession creates a new in-process session if none is active and returns
// its ID. Safe to call under no lock; it locks internally.
func (b *localAgentBackend) ensureSession(ctx context.Context) (string, bool, error) {
	b.mu.Lock()
	id := b.sessionID
	b.mu.Unlock()
	if id != "" {
		return id, false, nil
	}
	resp, err := b.sessionSvc.Create(ctx, &session.CreateRequest{
		AppName: codeAppName,
		UserID:  b.effectiveUserID(),
	})
	if err != nil {
		return "", false, fmt.Errorf("failed to create session: %w", err)
	}
	newID := resp.Session.ID()
	if err := b.bindSessionLock(newID); err != nil {
		_ = b.sessionSvc.Delete(ctx, &session.DeleteRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: newID})
		return "", false, err
	}
	if err := b.bindCodeWorkspaceSession(ctx, newID); err != nil {
		return "", false, err
	}
	b.mu.Lock()
	b.sessionID = newID
	b.mu.Unlock()
	b.snapshotSessionPins(newID)
	return newID, true, nil
}

// localPlanSystemContext renders the accepted session definition without reading
// the best-effort sidecar. Mirror failures must not change what the model sees.
func localPlanSystemContext(s agent.PlanSnapshot, planPath string, completed bool) string {
	if planPath == "" {
		planPath = "PLAN.md"
	}
	template := agent.PlanExecutionSystemContext
	if completed {
		return agent.CompletedCodePlanReference(s, planPath)
	}
	return strings.NewReplacer("__PLAN_PATH__", planPath, "__PLAN_BODY__",
		agent.RenderPlanFromInfoWithDoc(s.Goal, s.Document, s.Steps)).Replace(template)
}

func isLocalPlanSystemContext(text string) bool {
	// Completed plans carry only a historical reference, not the old execution
	// template. Recognize that native context so a fresh accepted plan can replace it.
	if strings.HasPrefix(text, "Completed Code plan (historical reference only): ") {
		return true
	}
	for _, template := range []string{agent.PlanExecutionSystemContext, agent.PlanCompletedSystemContext} {
		prefix, _, _ := strings.Cut(template, "__PLAN_BODY__")
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// RunTurn drives one agent turn in-process and streams TUI events.
//
// The heart of code mode: mirror the ChatRunner driver loop from
// pkg/api/chat_runner.go, but instead of buffering SSE for HTTP subscribers,
// translate each (type, data) payload into events.Event via mapSSEToEvents and
// push it onto the returned channel. Approvals use the same state-delta +
// turn-suspension protocol the TUI already implements: when the agent yields
// awaiting_approval it emits an approval event and ends the turn; the TUI
// calls RunTurn again with the user's Yes/No as the next message.
func (b *localAgentBackend) RunTurn(ctx context.Context, message string, opts backend.TurnOptions) (<-chan events.Event, error) {
	var err error
	ctx, finishWork, err := b.ownCodeWork(ctx)
	if err != nil {
		return nil, err
	}
	if !b.runtimeMu.TryLock() {
		finishWork()
		return nil, fmt.Errorf("Code runtime busy")
	}
	ownedFinish := finishWork
	finishWork = func() { b.runtimeMu.Unlock(); ownedFinish() }
	transferred := false
	defer func() {
		if !transferred {
			finishWork()
		}
	}()
	b.mu.Lock()
	autoApprove := b.autoApprove
	configured := b.configured
	generation := b.sessionGeneration
	b.mu.Unlock()

	// No provider yet: don't attempt a turn (the placeholder LLM would only
	// error). Guide the user to the /model picker via a one-shot system notice.
	if !configured {
		out := make(chan events.Event, 1)
		out <- events.NewSystem("No AI model is configured. Type /model to choose a provider and model, then try again.")
		close(out)
		return out, nil
	}

	// Each turn runs on this session's model for the turn's mode.
	// Continuations (approval replies, retries) carry no mode and keep the
	// active one, so a Plan turn resumed after an approval stays on Plan.
	b.mu.Lock()
	turnMode := turnModelMode(opts, b.activeModeLocked())
	b.activeMode = turnMode
	prevProvider, prevModel := b.provider, b.model
	b.mu.Unlock()
	modelNotice, err := b.applyModePin(ctx, turnMode)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	swapped := b.provider != prevProvider || b.model != prevModel
	curProvider, curModel := b.provider, b.model
	b.mu.Unlock()

	sessionID, isNew, err := b.ensureSession(ctx)
	if err != nil {
		return nil, err
	}

	out := make(chan events.Event, 64)
	var outClosed atomic.Bool
	if swapped {
		// The header follows the model this turn runs on.
		out <- events.Event{Kind: events.KindModelChanged, Provider: curProvider, Model: curModel}
	}
	if modelNotice != "" {
		out <- events.NewSystem(modelNotice)
	}

	// emit converts one (type, data) payload — exactly the shape ChatRunner
	// produces — into TUI events and pushes them onto out. This is the Option B
	// bridge: one shared translator (mapSSEToEvents), zero duplicated mapping.
	//
	// Safe to call from any goroutine, including after the turn goroutine has
	// closed `out`. Late callers (sub-agent progress callbacks firing after
	// context cancellation) are silently discarded.
	emit := func(eventType string, data map[string]any) {
		if outClosed.Load() {
			return
		}
		b.callRawEventTap(eventType, data)
		raw, mErr := json.Marshal(data)
		if mErr != nil {
			return
		}
		sev := &client.SSEEvent{Type: eventType, Data: string(raw)}
		for _, ev := range mapSSEToEvents(sev, b.debug) {
			if ev.Kind == events.KindUsage && ev.Usage != nil && !ev.Usage.Estimated {
				b.mu.Lock()
				b.usage = addUsage(b.usage, ev.Usage)
				b.mu.Unlock()
			}
			if ev.Kind == events.KindModelChanged {
				b.setModel(ev.Provider, ev.Model)
			}
			// Safe send: recover from the narrow TOCTOU race where
			// outClosed is read as false but close(out) fires before
			// the send executes. This can happen when a sub-agent's
			// deferred progress emission races with context cancellation.
			func() {
				defer func() { recover() }() //nolint:errcheck // intentional panic suppression
				select {
				case out <- ev:
				case <-ctx.Done():
				}
			}()
			if outClosed.Load() {
				return
			}
		}
	}

	agentInst, err := adkagent.New(adkagent.Config{
		Name:        codeAppName,
		Description: "Astonish local coding agent",
		Run:         b.result.ChatAgent.Run,
	})
	if err != nil {
		close(out)
		return nil, fmt.Errorf("failed to create agent: %w", err)
	}
	rnr, err := runner.New(runner.Config{
		AppName:        codeAppName,
		Agent:          agentInst,
		SessionService: b.sessionSvc,
	})
	if err != nil {
		close(out)
		return nil, fmt.Errorf("failed to create runner: %w", err)
	}

	chatAgent := b.result.ChatAgent
	if err := b.hydrateCodeFolders(ctx, sessionID); err != nil {
		close(out)
		return nil, err
	}
	chatAgent.AutoApprove = autoApprove
	// Wire the RoutingLLM to SubAgentManager so sub-agents use the same routing.
	b.mu.Lock()
	subRoutingLLM := b.routingLLM
	b.mu.Unlock()
	if subRoutingLLM != nil && chatAgent.SubAgentManager != nil {
		chatAgent.SubAgentManager.SetTaskLLM(subRoutingLLM)
	}
	// Persist any announced plan to a per-session PLAN.md sidecar so the plan
	// survives context compaction (the model can re-read it after a summary).
	planPath := b.planFilePath(sessionID)
	chatAgent.SetPlanFilePath(planPath)
	if chatAgent.Compactor != nil {
		chatAgent.Compactor.SetPlanFilePath(planPath)
		// Surface compaction to the user: a transcript notice plus an estimated
		// usage reading so the context figure in the header drops to the new
		// (post-compaction) size. Without this, compaction is invisible and the
		// header keeps showing the pre-compaction peak.
		chatAgent.Compactor.SetOnCompaction(func(beforeTokens, afterTokens int) {
			emit("system", map[string]any{
				"content": fmt.Sprintf("Compacted context: %s → %s tokens.", formatCodeTokens(beforeTokens), formatCodeTokens(afterTokens)),
			})
			emit("usage", map[string]any{
				"input_tokens": afterTokens,
				"estimated":    true,
			})
			b.mu.Lock()
			b.contextTokens = int64(afterTokens)
			b.mu.Unlock()
		})
		// Persist mid-turn (and any) BeforeModelCallback compaction into the
		// session store so the next model step rebuilds from the summary — not
		// the full pre-compaction transcript (session ecff74b2: 8k→190k loop).
		if b.fileStore != nil {
			userID := b.effectiveUserID()
			chatAgent.Compactor.SetPersistCompacted(func(pctx context.Context, sid string, compacted []*genai.Content) error {
				evs := contentsToSessionEvents(compacted)
				if len(evs) == 0 {
					return nil
				}
				_, err := b.fileStore.ArchiveAndReplaceEvents(codeAppName, userID, sid, evs)
				if err == nil && b.checkpoints != nil {
					// Clear checkpoint turn files from the pre-compaction epoch
					// so they don't collide with new captures after event-index reset.
					b.checkpoints.ResetSession(sid)
				}
				return err
			})
		}
	}
	// Wire structured sub-task progress so delegation events flow to the TUI.
	// This enables the delegation panel that shows task timers and completion status.
	chatAgent.SubTaskProgressCallback = func(evt agent.SubTaskProgressEvent) {
		if evt.Type == "plan_step_update" && evt.Error != "" {
			emit("error", map[string]any{"error": evt.Error, "code": evt.Reason})
		}
		if evt.Type == "plan_announced" {
			return
		}
		raw, err := json.Marshal(evt)
		if err != nil {
			return
		}
		var payload map[string]any
		if json.Unmarshal(raw, &payload) == nil {
			emit("subtask_progress", payload)
		}
	}
	// Wire sub-agent authorization gate for code-mode HITL. When a sub-agent
	// needs tool/folder authorization, it sends a request on the channel; this
	// gate blocks the sub-agent goroutine until the TUI user responds.
	if chatAgent.EnforceAuthorization && !autoApprove {
		chatAgent.SubAgentAuthGate = func(req agent.SubAgentAuthRequest) agent.SubAgentAuthResponse {
			// Serialize the complete prompt/response lifecycle. Without this lock,
			// parallel children overwrite the single overlay and all wait on the
			// same uncorrelated response channel.
			b.subAgentAuthMu.Lock()
			defer b.subAgentAuthMu.Unlock()

			policy := chatAgent.GetOrCreateAuthPolicy(req.ParentSessionID)
			if policy.CodePlanFullAccessAllowed(req.Context, req.ParentSessionID) {
				return agent.SubAgentAuthResponse{Granted: true, PlanBypass: true}
			}
			if policy != nil {
				if req.Kind == "folder" && len(policy.OutOfScopePaths(req.Args)) == 0 {
					return agent.SubAgentAuthResponse{Granted: true, Choice: agent.OptAllowPathOnce}
				}
				if req.Kind == "tool" && policy.AllToolsAllowedForSession() {
					return agent.SubAgentAuthResponse{Granted: true, Choice: agent.OptAllowPathOnce}
				}
			}

			// Determine options based on kind (same as main-thread gates).
			var options []any
			if req.Kind == "folder" {
				for _, o := range agent.FolderApprovalOptions() {
					options = append(options, o)
				}
			} else {
				for _, o := range agent.ToolApprovalOptions() {
					options = append(options, o)
				}
			}
			// Mark a sub-agent as blocked BEFORE surfacing the overlay so
			// RespondSubAgentAuth routes the user's decision here (and not to a
			// main-thread RunTurn). Setting it before emit closes the window
			// where a very fast approval could arrive before the flag is set.
			// Cleared as soon as we wake, so a subsequent main-thread approval
			// in the same turn is not misrouted.
			b.mu.Lock()
			b.subAgentAuthPending = true
			b.subAgentAuthRequest = &agent.PendingAuthorization{Kind: req.Kind, Tool: req.ToolName, Paths: append([]string(nil), req.OutOfScopePaths...), Options: agent.FolderApprovalOptions()}
			b.mu.Unlock()
			// Emit approval event so the TUI shows the overlay.
			payload := map[string]any{
				"tool":      req.ToolName,
				"options":   options,
				"kind":      req.Kind,
				"sub_agent": true,
				"task_name": req.TaskName,
			}
			if len(req.Args) > 0 {
				payload["args"] = req.Args
			}
			if len(req.OutOfScopePaths) > 0 {
				payload["paths"] = req.OutOfScopePaths
			}
			emit("approval", payload)
			// Block until the TUI user responds — or the turn is cancelled
			// (Esc / Ctrl+C). On cancellation we deny and clear the pending
			// flag so no sub-agent goroutine leaks and the next turn starts
			// clean.
			var resp agent.SubAgentAuthResponse
			select {
			case resp = <-b.subAgentAuthRespCh:
				choices := agent.ToolApprovalOptions()
				if req.Kind == "folder" {
					choices = agent.FolderApprovalOptions()
				}
				pending := &agent.PendingAuthorization{Kind: req.Kind, Options: choices}
				resp.Granted = agent.DecodeAuthorizationChoice(pending, resp.Choice) != agent.AuthorizationDeny
			case <-ctx.Done():
				resp = agent.SubAgentAuthResponse{Granted: false, Choice: "Deny"}
				b.mu.Lock()
				b.subAgentAuthPending = false
				b.mu.Unlock()
			}
			return resp
		}
	}
	// Graph-Optimized Plan mode setup.
	planMode := opts.PlanMode
	graphPlan := opts.GraphPlanMode
	askMode := opts.AskMode
	approvedPlanExecution := opts.ApprovedPlanExecution
	approvedPlanCompleted := false
	// Capture the explicit intent BEFORE the inferred branch below can flip
	// approvedPlanExecution. This is true only when the turn was launched
	// directly from approving the plan; it arms the bounded research clamp.
	// Inferred continuations (an approved PLAN.md still on disk) leave this
	// false so discovery behaves as regular Normal mode.
	approvedPlanExecutionExplicit := opts.ApprovedPlanExecution
	systemContext := opts.SystemContext
	// Restore the session snapshot (and repair its best-effort mirror) before
	// inferring execution or composing any model context. PLAN.md may be stale,
	// absent, or unwritable after a successful durable revision commit.
	planRuntime, err := b.localPlanRuntime(ctx, sessionID, emit)
	if err != nil {
		close(out)
		return nil, fmt.Errorf("restore session plan: %w", err)
	}
	planSnapshot := planRuntime.Snapshot()
	if planSnapshot.IsFullyAccepted() {
		// Durable completion wins over stale UI approval options and lifecycle.
		approvedPlanExecution, approvedPlanExecutionExplicit = false, false
		approvedPlanCompleted = true
		if !planMode && !graphPlan && !askMode && (strings.TrimSpace(systemContext) == "" || isLocalPlanSystemContext(systemContext)) {
			systemContext = localPlanSystemContext(planSnapshot, planPath, true)
		}
	} else if err := prepareCodePlanExecution(planRuntime, opts); err != nil {
		close(out)
		return nil, err
	}
	policy := chatAgent.GetOrCreateAuthPolicy(sessionID)
	policy.ObserveCodePlanSnapshot(planRuntime.Snapshot())
	// Turn-scoped folder grants (e.g. /reintegrate stash-pop resolution in the
	// original checkout). Process-local, never persisted, revoked at turn end.
	var turnGrants []string
	for _, dir := range opts.ExtraAllowedDirs {
		if dir = strings.TrimSpace(dir); dir != "" && filepath.IsAbs(dir) && !policy.PathAllowed(filepath.Join(dir, ".astonish-turn-grant-probe")) {
			policy.GrantPathForSession(filepath.Join(dir, ".astonish-turn-grant-probe"))
			turnGrants = append(turnGrants, dir)
		}
	}
	if len(turnGrants) > 0 {
		ownedFinishWork := finishWork
		finishWork = func() {
			for _, dir := range turnGrants {
				policy.RevokePathForSession(filepath.Join(dir, ".astonish-turn-grant-probe"))
			}
			ownedFinishWork()
		}
	}
	if !approvedPlanCompleted && opts.CodePlanPermissionMode != "" {
		policy.RevokeCodePlanFullAccess()
		if opts.CodePlanPermissionMode == agent.CodePlanFullAccess {
			if err := policy.GrantCodePlanFullAccess(sessionID, planRuntime); err != nil {
				close(out)
				return nil, err
			}
		}
	}
	if !planMode && !graphPlan && !askMode && !approvedPlanCompleted {
		if !approvedPlanExecution && len(planSnapshot.Steps) > 0 &&
			(agent.NormalizePlanLifecycle(planSnapshot.Document.Lifecycle) != "" || b.sessionPlanLifecycle(ctx, sessionID) == events.PlanApproved) {
			approvedPlanExecution = true
		}
		if approvedPlanExecution {
			if planRuntime.PlanState() == nil {
				close(out)
				return nil, fmt.Errorf("restore approved plan: no session plan")
			}
			if strings.TrimSpace(systemContext) == "" || isLocalPlanSystemContext(systemContext) {
				systemContext = localPlanSystemContext(planRuntime.Snapshot(), planPath, false)
			}
		}
	}
	if graphPlan {
		gp := chatAgent.GetOrCreateGraphPlanState(sessionID)
		gp.Reset()
		chatAgent.SetActiveGraphPlan(gp)
	} else {
		chatAgent.SetActiveGraphPlan(nil)
	}

	if systemContext != "" || planMode || graphPlan || askMode || approvedPlanExecution || opts.PlanRevisionDecision != nil {
		ctx = agent.WithPromptOverrides(ctx, &agent.PromptOverrides{
			PlanRevisionDecision:          opts.PlanRevisionDecision,
			SessionContext:                agent.EscapeCurlyPlaceholders(systemContext),
			PlanMode:                      planMode,
			GraphPlanMode:                 graphPlan,
			AskMode:                       askMode,
			ApprovedPlanExecution:         approvedPlanExecution,
			ApprovedPlanCompleted:         approvedPlanCompleted,
			ApprovedPlanExecutionExplicit: approvedPlanExecutionExplicit,
		})
	}

	// Build the user message. Pasted images / file attachments arrive as raw
	// bytes on opts.Attachments; forward them as InlineData parts so multimodal
	// models can see them (mirrors the platform backend, which routes through
	// agent.NewTimestampedUserContentWithAttachments). Without this, code-mode
	// paste would insert the composer placeholder but silently drop the image.
	var userMsg *genai.Content
	if atts := agentAttachmentsFromBackend(opts.Attachments); len(atts) > 0 {
		userMsg = agent.NewTimestampedUserContentWithAttachments(message, atts)
	} else {
		userMsg = &genai.Content{
			Role:  "user",
			Parts: []*genai.Part{{Text: message}},
		}
	}

	transferred = true
	go func() {
		defer func() {
			outClosed.Store(true)
			close(out)
		}()
		defer finishWork()

		emit("session", map[string]any{"sessionId": sessionID, "isNew": isNew})

		// Snapshot routing state under the lock so the turn goroutine has a
		// stable view — SetAutoRouting/SetModelPin can run concurrently on the
		// main TUI goroutine.
		b.mu.Lock()
		routingLLM := b.routingLLM
		b.mu.Unlock()

		// Track whether this turn emits a tool approval prompt. When it does, the
		// next RunTurn call is a continuation of the same user-visible task, so we
		// should not reset routing stats between them.
		var approvalEmittedThisTurn bool
		origEmit := emit
		emit = func(eventType string, data map[string]any) {
			if eventType == "approval" {
				approvalEmittedThisTurn = true
			}
			origEmit(eventType, data)
		}

		// Reset per-turn routing stats and inject the classifier context early —
		// before the title goroutine starts — so the title call's routing decision
		// is included in the turn's count and summary. ResetTurn() clears both
		// turnTiers and Stats; everything that follows (title + agent calls)
		// accumulates fresh for this turn.
		// Exception: approval continuations are part of the same user-visible task,
		// so stats accumulate across approval cycles for an accurate final summary.
		if routingLLM != nil {
			ctx = routing.WithClassifierContext(ctx, routing.ClassifierContext{
				HasPlanMode: planMode || graphPlan,
			})
			b.mu.Lock()
			isContinuation := b.routingApprovalContinuation
			b.routingApprovalContinuation = false
			b.mu.Unlock()
			if !isContinuation {
				routingLLM.ResetTurn()
			}
		}

		// On a brand-new session, seed the index with a provisional title from
		// the first user message, then kick off a best-effort LLM title refine
		// in the background. The provisional title appears immediately in
		// `/sessions`; the LLM-refined title replaces it asynchronously.
		if isNew && b.fileStore != nil {
			provisional := deriveSessionTitle(message)
			if provisional != "" {
				b.writeAutoTitle(ctx, sessionID, generation, provisional)
			}
			// Best-effort LLM title refinement (non-blocking).
			if b.result != nil && b.result.LLM != nil {
				titleCtx, titleDone, titleErr := b.ownCodeWork(context.WithoutCancel(ctx))
				if titleErr == nil {
					llm := b.result.LLM
					go func() {
						defer titleDone()
						generateCodeSessionTitleGuarded(titleCtx, llm, b.fileStore, sessionID, message, provisional, func(wctx context.Context, title string) bool {
							return b.writeAutoTitle(wctx, sessionID, generation, title)
						}, func(title string) {
							if !b.acceptCodeTitle(sessionID, generation, title) {
								return
							}
							emit("session_title", map[string]any{"title": title, "sessionId": sessionID})
						})
					}()
				}
			}
		}

		// Ensure the .codegraph/ index exists so the codegraph MCP server can
		// answer codegraph_explore queries. This runs on every turn but is a
		// fast no-op when the index already exists (single os.Stat). On first
		// run it indexes the project and shows progress in the status line.
		if notice := EnsureCodegraph(ctx, b.workingDir, func(msg string) {
			select {
			case out <- events.NewStatus(msg):
			case <-ctx.Done():
			}
		}); notice != "" {
			emit("system", map[string]any{"content": notice})
		}

		// Turn-boundary compaction: if the active session is over threshold,
		// start a child session whose first events are the summary + recent
		// turns, then drive the turn against that child. The parent transcript
		// is never rewritten, so /rollback can still reach pre-compaction turns.
		effectiveID := b.maybeCompactToChild(ctx, sessionID, emit)
		// Label only this session's known mirror, including a compacted child;
		// never infer a PLAN.md from the working directory.
		ctx = agent.WithDelegationPlanSource(ctx, b.planFilePath(effectiveID))

		// File-snapshot boundary for this turn is derived from the *effective*
		// (possibly post-compaction) session so capture/rollback stay aligned.
		turnIndex := b.sessionEventCount(ctx, effectiveID)
		if b.checkpoints != nil {
			b.checkpoints.BeginTurn(effectiveID, turnIndex)
		}

		select {
		case out <- events.NewStatus("Thinking…"):
		case <-ctx.Done():
			return
		}

		doneEmitted := b.driveTurn(ctx, rnr, chatAgent, effectiveID, turnIndex, userMsg, emit, routingLLM)

		if !doneEmitted {
			// Persist routing decisions so loadHistory can reconstruct badges on
			// reload. One system event per LLM call, each carrying its tier in
			// StateDelta[routingInfoStateKey]. This is the same proven side-channel
			// pattern as RecordPlanDecision / planLifecycleStateKey.
			if routingLLM != nil {
				tiers := routingLLM.TurnTiers()
				for _, tier := range tiers {
					modelName := routingLLM.ModelNameForTier(tier)
					b.recordRoutingDecision(ctx, effectiveID, tier, modelName, routingLLM)
				}
			}

			// Emit final routing info when Auto mode is active.
			b.emitRoutingInfo(emit, "", "", routingLLM)

			// Build the done event payload, including the routing summary when
			// Auto mode is active. The summary is carried on the done event itself
			// instead of being emitted as a separate visible system message, so the
			// TUI can choose when to display it (only on final task completion, not
			// after intermediate approval stops).
			donePayload := map[string]any{"done": true}
			if routingLLM != nil && routingLLM.Stats.Total() >= 1 {
				// Pricing is injected in a background goroutine at Auto-mode setup.
				// If that fetch has not finished (or failed to match model names)
				// retry synchronously here so the turn summary can include savings.
				if !routingLLM.HasPricing() {
					b.mu.Lock()
					var cfgCopy *backend.AutoRoutingConfig
					if b.autoRoutingCfg != nil {
						c := *b.autoRoutingCfg
						cfgCopy = &c
					}
					b.mu.Unlock()
					if cfgCopy != nil {
						b.injectPricing(ctx, routingLLM, cfgCopy)
					}
				}
				if summary := routingLLM.SummaryLine(); summary != "" {
					donePayload["routing_summary"] = summary
				}
			}

			// If this turn emitted an approval prompt, the next RunTurn will be a
			// continuation of the same user-visible task. Flag the backend so routing
			// stats are not reset between approval cycles.
			if approvalEmittedThisTurn && routingLLM != nil {
				b.mu.Lock()
				b.routingApprovalContinuation = true
				b.mu.Unlock()
			}

			emit("done", donePayload)
		}
	}()

	return out, nil
}

// agentAttachmentsFromBackend converts TUI backend attachments (raw bytes) into
// agent.Attachment values (base64 data) for NewTimestampedUserContentWithAttachments.
// Empty payloads are skipped so a stray placeholder never produces a broken part.
func agentAttachmentsFromBackend(atts []backend.Attachment) []agent.Attachment {
	if len(atts) == 0 {
		return nil
	}
	out := make([]agent.Attachment, 0, len(atts))
	for _, a := range atts {
		if len(a.Data) == 0 {
			continue
		}
		out = append(out, agent.Attachment{
			Filename: a.Filename,
			MimeType: a.MimeType,
			Data:     base64.StdEncoding.EncodeToString(a.Data),
		})
	}
	return out
}

// sessionEventCount returns how many events are currently persisted for the
// session (0 if it cannot be loaded). Used to derive the per-turn checkpoint
// boundary.
func (b *localAgentBackend) sessionEventCount(ctx context.Context, sessionID string) int {
	n, err := b.sessionEventCountErr(ctx, sessionID)
	if err != nil {
		return 0
	}
	return n
}

// sessionEventCountErr is sessionEventCount that reports a failed read
// instead of treating it as "no events". Callers that delete on zero must use
// it.
func (b *localAgentBackend) sessionEventCountErr(ctx context.Context, sessionID string) (int, error) {
	if sessionID == "" {
		return 0, errors.New("session id required")
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{
		AppName:   codeAppName,
		UserID:    b.effectiveUserID(),
		SessionID: sessionID,
	})
	if err != nil {
		return 0, err
	}
	if resp == nil || resp.Session == nil {
		return 0, errors.New("session not found")
	}
	return resp.Session.Events().Len(), nil
}

// compactToChildResult is the outcome of compactToChild.
type compactToChildResult struct {
	SessionID string // active session after the call (parent if no-op)
	Before    int
	After     int
	Did       bool // true when a child was created and switched to
}

// contentsToSessionEvents converts compacted genai contents into ADK events
// suitable for seeding or rewriting a session.
func contentsToSessionEvents(contents []*genai.Content) []*session.Event {
	out := make([]*session.Event, 0, len(contents))
	for i, c := range contents {
		if c == nil {
			continue
		}
		author := "model"
		if c.Role == "user" {
			author = "user"
		}
		event := &session.Event{
			ID:          fmt.Sprintf("compact-%d", i),
			Author:      author,
			Timestamp:   time.Now(),
			LLMResponse: adkmodel.LLMResponse{Content: persistentsession.WithoutInlineMedia(c)},
		}
		if agent.IsTurnContextContent(c) {
			agent.MarkTurnContextEvent(event)
		}
		out = append(out, event)
	}
	return out
}

// compactToChild persistently compacts the active session so subsequent model
// calls (including mid-turn) no longer rebuild the full history.
//
// Preferred path (FileStore): ArchiveAndReplaceEvents — archives the full
// history under a new parent session id, rewrites the *same* active session id
// to the summary+recent events, and updates every live ADK session pointer.
// That way rnr.Run(sessionID) keeps working and ContentsRequestProcessor sees
// the compact history on the next model step (no 8k→190k thrash).
//
// Fallback (in-memory tests without FileStore): create a child session and
// switch b.sessionID to it (original design).
//
// force=true (from /compact) always attempts compaction when there is enough
// history; force=false only runs when the session exceeds the threshold.
func (b *localAgentBackend) compactToChild(ctx context.Context, sessionID string, force bool) compactToChildResult {
	out := compactToChildResult{SessionID: sessionID}
	if sessionID == "" || b.result == nil || b.result.ChatAgent == nil || b.result.ChatAgent.Compactor == nil {
		return out
	}
	comp := b.result.ChatAgent.Compactor

	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{
		AppName:   codeAppName,
		UserID:    b.effectiveUserID(),
		SessionID: sessionID,
	})
	if err != nil || resp == nil || resp.Session == nil {
		return out
	}

	var contents []*genai.Content
	for ev := range resp.Session.Events().All() {
		if ev != nil && ev.LLMResponse.Content != nil {
			contents = append(contents, ev.LLMResponse.Content)
		}
	}
	if len(contents) == 0 {
		return out
	}
	before := persistentsession.EstimateTokens(contents)
	out.Before = before
	out.After = before

	if !force && !comp.ShouldCompact(contents) {
		return out
	}
	if force && len(contents) <= comp.PreserveRecent {
		return out
	}

	// Suppress the in-callback OnCompaction hook for this explicit compaction
	// so we emit a single user-facing notice from the caller.
	comp.SetOnCompaction(nil)

	compacted, cErr := comp.CompactContents(ctx, contents)
	if cErr != nil || len(compacted) >= len(contents) {
		return out
	}
	after := persistentsession.EstimateTokens(compacted)
	out.After = after
	newEvents := contentsToSessionEvents(compacted)
	if len(newEvents) == 0 {
		return out
	}

	// Preferred: archive full history + rewrite active session in place.
	if b.fileStore != nil {
		archiveID, aErr := b.fileStore.ArchiveAndReplaceEvents(codeAppName, b.effectiveUserID(), sessionID, newEvents)
		if aErr == nil {
			aErr = b.bindCodeWorkspaceSession(ctx, archiveID)
		}
		if aErr != nil {
			slog.Warn("persistent compaction archive failed", "session_id", sessionID, "error", aErr)
			return out
		}
		// Clear checkpoint turn files from the pre-compaction epoch so they
		// don't collide with new captures after event-index reset.
		if b.checkpoints != nil {
			b.checkpoints.ResetSession(sessionID)
		}
		b.mu.Lock()
		b.sessionID = sessionID // unchanged — ADK Run keeps this id
		b.contextTokens = int64(after)
		b.mu.Unlock()
		out.SessionID = sessionID
		out.Did = true
		return out
	}

	// Fallback for pure in-memory session services (unit tests).
	childResp, cErr := b.sessionSvc.Create(ctx, &session.CreateRequest{
		AppName: codeAppName,
		UserID:  b.effectiveUserID(),
		State:   map[string]any{persistentsession.StateKeyParentID: sessionID},
	})
	if cErr != nil || childResp == nil || childResp.Session == nil {
		return out
	}
	childID := childResp.Session.ID()
	childSess := childResp.Session
	for _, ev := range newEvents {
		if aErr := b.sessionSvc.AppendEvent(ctx, childSess, ev); aErr != nil {
			slog.Debug("compaction child seeding failed; staying on parent", "error", aErr)
			return out
		}
	}
	if b.result != nil && b.result.ChatAgent != nil {
		if err := b.hydrateCodeFolders(ctx, sessionID); err != nil {
			return out
		}
		settings := b.result.ChatAgent.GetOrCreateAuthPolicy(sessionID).CodeSessionFolders()
		if err := b.persistCodeFolders(ctx, b.effectiveUserID(), childID, settings); err != nil {
			return out
		}
		if err := b.hydrateCodeFolders(ctx, childID); err != nil {
			return out
		}
	}
	b.mu.Lock()
	b.sessionID = childID
	b.contextTokens = int64(after)
	b.mu.Unlock()
	b.copyPlanFile(sessionID, childID)
	out.SessionID = childID
	out.Did = true
	return out
}

// maybeCompactToChild runs automatic threshold-based compaction at a turn
// boundary and surfaces a notice on the event stream when it fires.
func (b *localAgentBackend) maybeCompactToChild(ctx context.Context, sessionID string, emit func(string, map[string]any)) string {
	// Wire session notes into the code strategy before compaction.
	if b.result != nil && b.result.ChatAgent != nil && b.result.ChatAgent.Compactor != nil {
		if cs, ok := b.result.ChatAgent.Compactor.Strategy.(*persistentsession.CodeStrategy); ok && b.sessionNotes != nil {
			cs.SessionNotes = b.sessionNotes.Clone()
		}
	}
	res := b.compactToChild(ctx, sessionID, false)
	// Re-arm the UI hook for any within-turn safety-valve compactions.
	if b.result != nil && b.result.ChatAgent != nil && b.result.ChatAgent.Compactor != nil {
		comp := b.result.ChatAgent.Compactor
		comp.SetOnCompaction(func(beforeTokens, afterTokens int) {
			emit("compaction", map[string]any{
				"before_tokens": beforeTokens,
				"after_tokens":  afterTokens,
				"strategy":      comp.StrategyName(),
			})
			emit("usage", map[string]any{
				"input_tokens": afterTokens,
				"estimated":    true,
			})
			b.mu.Lock()
			b.contextTokens = int64(afterTokens)
			b.mu.Unlock()
		})
	}
	if !res.Did {
		return sessionID
	}
	emit("compaction", map[string]any{
		"before_tokens": res.Before,
		"after_tokens":  res.After,
		"strategy":      b.result.ChatAgent.Compactor.StrategyName(),
	})
	emit("usage", map[string]any{"input_tokens": res.After, "estimated": true})
	emit("session", map[string]any{"sessionId": res.SessionID, "isNew": false})
	return res.SessionID
}

// deriveSessionTitle produces a short, single-line title from the first user
// message of a session. Empty input yields an empty title (caller skips).
func deriveSessionTitle(message string) string {
	title := strings.TrimSpace(message)
	if title == "" {
		return ""
	}
	if idx := strings.IndexAny(title, "\r\n"); idx >= 0 {
		title = strings.TrimSpace(title[:idx])
	}
	const maxLen = 60
	if len(title) > maxLen {
		title = strings.TrimSpace(title[:maxLen]) + "…"
	}
	return title
}

// generateCodeSessionTitle performs a best-effort LLM title generation for code
// mode sessions. It mirrors the Studio title pipeline (pkg/api/chat_utils.go's
// generateStudioSessionTitle) but is self-contained for code mode. On success,
// it persists the refined title and invokes onTitle so the TUI can emit an event.
// On any failure the provisional title already in the store is left unchanged.
func (b *localAgentBackend) acceptCodeTitle(sessionID string, generation uint64, title string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.sessionID != sessionID || b.sessionGeneration != generation || b.manualTitle {
		return false
	}
	b.title = title
	return true
}

// autoTitleAllowed reports whether an automatic title may still be persisted
// for sessionID: the session is still active and the user has not renamed it.
func (b *localAgentBackend) autoTitleAllowed(sessionID string, generation uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.closed && b.sessionID == sessionID && b.sessionGeneration == generation && !b.manualTitle
}

// writeAutoTitle persists an automatic title unless the user renamed the
// session, checking and writing under titleMu (the same lock SetManualTitle
// holds). It reports whether the title was written.
func (b *localAgentBackend) writeAutoTitle(ctx context.Context, sessionID string, generation uint64, title string) bool {
	b.titleMu.Lock()
	defer b.titleMu.Unlock()
	if !b.autoTitleAllowed(sessionID, generation) || b.fileStore == nil {
		return false
	}
	if err := b.fileStore.SetSessionTitle(ctx, sessionID, title); err != nil {
		return false
	}
	b.mu.Lock()
	b.title = title
	b.mu.Unlock()
	return true
}

// errInvalidTitle is returned by SetManualTitle for an empty or too-long title.
var errInvalidTitle = errors.New("title must be 1-200 characters")

// validManualTitle trims title and reports whether it is acceptable; it is
// the desktop engine's validator, so both sides agree on the rule.
func validManualTitle(title string) (string, bool) { return engine.ValidTitle(title) }

// SetManualTitle renames the active session. The automatic title never
// replaces a manual one afterwards.
func (b *localAgentBackend) SetManualTitle(ctx context.Context, title string) error {
	t, ok := validManualTitle(title)
	if !ok {
		return errInvalidTitle
	}
	b.mu.Lock()
	id := b.publicSessionID()
	store := b.fileStore
	b.mu.Unlock()
	if id == "" {
		return errors.New("no session")
	}
	if store == nil {
		return errors.New("no session store")
	}
	// The flag is set before the write, under the title lock, so an
	// automatic title can neither slip in between nor overwrite it later.
	b.titleMu.Lock()
	defer b.titleMu.Unlock()
	b.mu.Lock()
	prev := b.manualTitle
	b.manualTitle = true
	b.mu.Unlock()
	if err := store.SetSessionTitle(ctx, id, t); err != nil {
		b.mu.Lock()
		b.manualTitle = prev
		b.mu.Unlock()
		return fmt.Errorf("set session title: %w", err)
	}
	b.mu.Lock()
	b.title = t
	b.mu.Unlock()
	return nil
}

func generateCodeSessionTitle(llm adkmodel.LLM, store *persistentsession.FileStore, sessionID, userMessage, provisionalTitle string, onTitle func(string)) {
	generateCodeSessionTitleContext(context.Background(), llm, store, sessionID, userMessage, provisionalTitle, onTitle)
}

func generateCodeSessionTitleContext(parent context.Context, llm adkmodel.LLM, store *persistentsession.FileStore, sessionID, userMessage, provisionalTitle string, onTitle func(string)) {
	generateCodeSessionTitleGuarded(parent, llm, store, sessionID, userMessage, provisionalTitle, nil, onTitle)
}

// generateCodeSessionTitleGuarded is generateCodeSessionTitleContext with an
// optional write function that checks and persists the refined title
// atomically (it returns false when the title must not be written, e.g. the
// user renamed the session while the LLM was thinking). nil writes to store.
func generateCodeSessionTitleGuarded(parent context.Context, llm adkmodel.LLM, store *persistentsession.FileStore, sessionID, userMessage, provisionalTitle string, write func(ctx context.Context, title string) bool, onTitle func(string)) {
	if llm == nil || store == nil || userMessage == "" {
		return
	}
	// Use WithStatsOnlyRouting so that if the LLM is a RoutingLLM, the title
	// call increments Stats (counts toward the summary) but does NOT append to
	// turnTiers (no badge shift — the title has no visible chat bubble).
	baseCtx := routing.WithStatsOnlyRouting(parent)
	ctx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
	defer cancel()

	prompt := fmt.Sprintf(
		"Generate a concise title (5-7 words max) for a conversation that starts with this message. "+
			"Return ONLY the title text, nothing else. "+
			"Do not include any thinking, reasoning, analysis, or explanation. "+
			"No quotes, no markdown, no punctuation at the end.\n\nUser message: %s", userMessage)

	req := &adkmodel.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText(prompt, genai.RoleUser),
		},
		Config: &genai.GenerateContentConfig{
			Temperature:     genai.Ptr(float32(0.3)),
			MaxOutputTokens: 100,
		},
	}

	var raw string
	for resp, err := range llm.GenerateContent(ctx, req, false) {
		if err != nil {
			slog.Debug("code session title LLM error", "session_id", sessionID, "error", err)
			return // provisional title stays
		}
		if resp.Content == nil {
			continue
		}
		for _, part := range resp.Content.Parts {
			if part.Text != "" && !part.Thought {
				raw += part.Text
			}
		}
	}

	title := cleanCodeSessionTitle(raw)
	if title == "" || title == provisionalTitle {
		return
	}
	if ctx.Err() != nil {
		return
	}
	setCtx, setCancel := context.WithTimeout(ctx, 5*time.Second)
	defer setCancel()
	if write != nil {
		if !write(setCtx, title) {
			return
		}
	} else if err := store.SetSessionTitle(setCtx, sessionID, title); err != nil {
		slog.Debug("failed to set refined code session title", "session_id", sessionID, "error", err)
		return
	}
	if onTitle != nil {
		onTitle(title)
	}
}

// cleanCodeSessionTitle strips thinking tags and truncates to a reasonable length.
func cleanCodeSessionTitle(raw string) string {
	title := strings.TrimSpace(raw)
	if title == "" {
		return ""
	}
	// Strip common thinking tag wrappers: <think>...</think> or <thinking>...</thinking>.
	for _, prefix := range []string{"<think>", "<thinking>"} {
		if idx := strings.Index(title, prefix); idx >= 0 {
			after := title[idx+len(prefix):]
			if closeIdx := strings.Index(after, ">"); closeIdx >= 0 {
				// Remove everything from <prefix> through the closing >
				title = title[:idx] + after[closeIdx+1:]
			} else {
				// Unclosed tag: remove from prefix to end.
				title = title[:idx]
			}
		}
	}
	title = strings.TrimSpace(title)
	// Remove surrounding quotes.
	title = strings.Trim(title, "\"'`")
	title = strings.TrimSpace(title)
	if title == "" {
		return ""
	}
	if len(title) > 80 {
		title = title[:77] + "..."
	}
	return title
}

// driveTurn runs the ADK runner loop and translates each event via emit. It is
// intentionally a slim version of ChatRunner.Run: it handles the concerns that
// matter for local host execution (text, tool calls/results, approvals via
// state delta, usage, thinking, errors) and omits Studio-only surfaces
// (network-denial prompts, tutorial blueprints, app previews) that do not apply
// when there is no sandbox and no platform.
// localPlanRuntime restores the authoritative session snapshot before consulting
// the legacy sidecar. A sidecar failure is reported and repaired on the next turn.
func (b *localAgentBackend) localPlanRuntime(ctx context.Context, sessionID string, emit func(string, map[string]any)) (*agent.PlanRuntime, error) {
	if emit == nil {
		emit = func(string, map[string]any) {}
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: sessionID})
	if err != nil {
		return nil, err
	}
	path := b.planFilePath(sessionID)
	mirror := func(s agent.PlanSnapshot) {
		if path == "" {
			return
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			emit("error", map[string]any{"error": "plan mirror failed (session snapshot saved): " + err.Error()})
			return
		}
		if err := agent.AtomicPlanSnapshotFile(path)(s); err != nil {
			emit("error", map[string]any{"error": "plan mirror failed (session snapshot saved; retry next turn): " + err.Error()})
		}
	}
	options := agent.PlanRuntimeOptions{CodeExecution: true, Workspace: b.workingDir, VerificationProgress: func(p agent.PlanVerificationProgress) {
		value := map[string]any{"plan_id": p.PlanID, "revision": p.Revision, "step": p.Step, "command": p.Command, "stage": p.Stage, "elapsed": p.Elapsed, "result": p.Result}
		emit("code_plan_verification", value)
	}, CommitSnapshot: func(s agent.PlanSnapshot) error {
		// Re-fetch by the actual app/user scope rather than a shared agent default.
		current, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: sessionID})
		if err != nil {
			return err
		}
		raw, err := json.Marshal(s)
		if err != nil {
			return err
		}
		var value map[string]any
		if err = json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if err = b.sessionSvc.AppendEvent(ctx, current.Session, &session.Event{ID: fmt.Sprintf("plan-%s-%d", s.PlanID, s.Sequence), Author: "system", Timestamp: time.Now(), Actions: session.EventActions{StateDelta: map[string]any{agent.PlanSnapshotStateKey: value}}}); err != nil {
			return err
		}
		if b.result != nil && b.result.ChatAgent != nil {
			b.result.ChatAgent.GetOrCreateAuthPolicy(sessionID).ObserveCodePlanSnapshot(s)
		}
		mirror(s)
		if s.Document.Lifecycle != "" {
			emit("plan_snapshot", map[string]any{"snapshot": s})
		}
		return nil
	}}
	if value, err := resp.Session.State().Get(agent.PlanSnapshotStateKey); err == nil && value != nil {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		var s agent.PlanSnapshot
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		runtime := agent.NewPlanRuntimeFromSnapshot(s, options)
		if err := runtime.Bootstrap(); err != nil {
			return nil, err
		}
		mirror(runtime.Snapshot())
		return runtime, nil
	}
	if raw, err := os.ReadFile(path); err == nil {
		doc, goal, steps, err := agent.ParsePlanDocument(string(raw))
		if err != nil {
			return nil, err
		}
		runtime := agent.NewPlanRuntime(agent.NewPlanState(goal, doc, steps), options)
		if err := runtime.Bootstrap(); err != nil {
			return nil, err
		}
		return runtime, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return agent.NewPlanRuntime(nil, options), nil
}

func (b *localAgentBackend) driveTurn(
	ctx context.Context,
	rnr *runner.Runner,
	chatAgent *agent.ChatAgent,
	sessionID string,
	turnIndex int,
	userMsg *genai.Content,
	emit func(string, map[string]any),
	routingLLM *routing.RoutingLLM,
) bool {
	// Bind the effective Code session identity for request-scoped consumers,
	// including delegates. The shared factory's system user is not this owner.
	ctx = store.WithUserID(ctx, b.effectiveUserID())
	ctx = store.WithSessionID(ctx, sessionID)
	runtime, err := b.localPlanRuntime(ctx, sessionID, emit)
	if err != nil {
		emit("error", map[string]any{"error": err.Error()})
		return false
	}
	ctx = agent.WithPlanRuntime(ctx, runtime)
	// Runtime-bound tools deliberately do not fall back to global callbacks.
	// Preserve this turn's graph-plan acceptance when creating the initial plan.
	ctx = tools.WithPlanCallbacks(ctx, tools.PlanCallbacks{Acceptance: func() string {
		if gp := chatAgent.GetActiveGraphPlan(); gp != nil {
			return gp.Acceptance()
		}
		return ""
	}})
	defer chatAgent.BindSessionPlanRuntime(sessionID, runtime)()
	if po := agent.PromptOverridesFromContext(ctx); po != nil {
		if runtime.Snapshot().IsFullyAccepted() {
			updated := *po
			updated.ApprovedPlanExecution, updated.ApprovedPlanExecutionExplicit = false, false
			updated.ApprovedPlanCompleted = true
			if !po.PlanMode && !po.GraphPlanMode && !po.AskMode && (strings.TrimSpace(po.SessionContext) == "" || isLocalPlanSystemContext(po.SessionContext)) {
				updated.SessionContext = agent.EscapeCurlyPlaceholders(localPlanSystemContext(runtime.Snapshot(), b.planFilePath(sessionID), true))
			}
			po = &updated
			ctx = agent.WithPromptOverrides(ctx, po)
		}
		if po.PlanMode || po.GraphPlanMode {
			// Plan mode may replace any previous plan with a fresh announcement.
			// Execution approval belongs to the new plan, not its predecessor.
			_ = runtime.AllowInitialPlanReplacement()
		}
		if po.PlanRevisionDecision != nil {
			emit("error", map[string]any{"error": "revision decisions are obsolete; valid Normal-mode revisions apply immediately", "code": agent.PlanRuntimeRevisionObsolete})
			return false
		}
		if po.ApprovedPlanExecution && len(runtime.Snapshot().Steps) > 0 {
			if err := runtime.SetApproved(); err != nil {
				emit("error", map[string]any{"error": err.Error()})
				return false
			}
		}
		// Assessment is separate from execution and runs only in the owned async turn.
		if !po.PlanMode && !po.GraphPlanMode && !po.AskMode && !po.ApprovedPlanExecutionExplicit && runtime.CodeReviewPending() {
			captured := runtime.Snapshot()
			var recent []*genai.Content
			resp, assessmentErr := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: sessionID})
			if assessmentErr == nil && resp != nil && resp.Session != nil {
				for e := range resp.Session.Events().All() {
					if e != nil && !agent.IsTurnContextEvent(e) {
						recent = append(recent, e.Content)
					}
				}
			} else if assessmentErr == nil {
				assessmentErr = fmt.Errorf("review history unavailable")
			}
			if assessmentErr == nil {
				llm := agent.LLMFromContext(ctx)
				if llm == nil {
					llm = chatAgent.LLM
				}
				intent, usage, assessErr := assessCodePhaseReview(ctx, llm, captured, userMsg, recent)
				assessmentErr = assessErr
				b.emitUsage(&session.Event{LLMResponse: adkmodel.LLMResponse{UsageMetadata: usage}}, emit)
				if assessmentErr == nil && intent == codePhaseReviewAdvance {
					assessmentErr = runtime.ContinueCodeReviewForSnapshot(captured)
					if assessmentErr == nil {
						s := runtime.Snapshot()
						emit("plan", map[string]any{"snapshot": s, "text": agent.RenderPlanFromInfoWithDoc(s.Goal, s.Document, s.Steps)})
					}
				}
			}
			if ctx.Err() != nil {
				return false
			}
			if assessmentErr != nil {
				emit("system", map[string]any{"text": "Phase review remains pending. I could not confirm approval; you can ask questions, request changes, or tell me whether to begin the next phase."})
			}
		}
		// A trusted approval may have just committed a different definition,
		// or compaction may have moved this turn to a child session. Refresh the
		// generated context from the effective runtime before model dispatch.
		if !po.PlanMode && !po.GraphPlanMode && !po.AskMode &&
			po.ApprovedPlanExecution &&
			(strings.TrimSpace(po.SessionContext) == "" || isLocalPlanSystemContext(po.SessionContext)) {
			if plan := runtime.PlanState(); plan != nil {
				updated := *po
				updated.ApprovedPlanExecution = true
				updated.ApprovedPlanCompleted = plan.IsFullyAccepted()
				updated.SessionContext = agent.EscapeCurlyPlaceholders(localPlanSystemContext(runtime.Snapshot(), b.planFilePath(sessionID), updated.ApprovedPlanCompleted))
				ctx = agent.WithPromptOverrides(ctx, &updated)
			}
		}
	}
	ctx = chatAgent.GetOrCreateAuthPolicy(sessionID).BindCodePlanExecution(ctx, sessionID, runtime)
	seenPartialText := false
	sawRealUsage := false
	// Allow the first mid-turn estimate to fire immediately (the throttle only
	// applies to subsequent tool steps within this turn).
	b.mu.Lock()
	b.lastCtxEstimate = time.Time{}
	b.mu.Unlock()
	// callIdx is how many badge-worthy GenerateContent calls we have already
	// announced this turn. TurnTiers (not Stats.Total) is the source of truth:
	// Stats also counts title-generation calls, which must not shift badges.
	// Emit routing_info as soon as a new tier is recorded so the TUI can stamp
	// the live agent bubble and tool fold before/as their events arrive.
	var callIdx int
	for event, runErr := range rnr.Run(ctx, b.effectiveUserID(), sessionID, userMsg, adkagent.RunConfig{
		StreamingMode: adkagent.StreamingModeSSE,
	}) {
		if ctx.Err() != nil {
			return false
		}
		if runErr != nil {
			emit("error", map[string]any{"error": runErr.Error()})
			return false
		}

		if routingLLM != nil {
			tiers := routingLLM.TurnTiers()
			for callIdx < len(tiers) {
				tier := tiers[callIdx]
				modelName := routingLLM.ModelNameForTier(tier)
				slog.Debug("routing-badge: emitting routing_info", "callIdx", callIdx, "tier", tier, "modelName", modelName, "tiersLen", len(tiers))
				b.emitRoutingInfo(emit, modelName, tier, routingLLM)
				callIdx++
			}
		}

		// Approval / thinking / retry surfaced through the state delta.
		if event.Actions.StateDelta != nil {
			b.processStateDelta(event.Actions.StateDelta, emit)
		}

		if agent.IsTurnContextEvent(event) {
			continue
		}
		if event.LLMResponse.Content == nil {
			if b.emitUsage(event, emit) {
				sawRealUsage = true
			}
			continue
		}

		for _, part := range event.LLMResponse.Content.Parts {
			if part.Text != "" && !part.Thought {
				if event.LLMResponse.Partial {
					seenPartialText = true
					emit("text", map[string]any{"text": part.Text})
				} else if !seenPartialText {
					emit("text", map[string]any{"text": part.Text})
				} else {
					seenPartialText = false
				}
			}
			if part.FunctionCall != nil {
				if part.FunctionCall.Name == "announce_plan" {
					continue
				}
				// Snapshot files this tool is about to modify BEFORE it runs, so
				// /rollback can restore them. The FunctionCall event is streamed
				// before the tool executes; capture is best-effort and never
				// blocks the turn.
				b.captureToolTargets(sessionID, turnIndex, part.FunctionCall.Name, part.FunctionCall.Args)
				args := part.FunctionCall.Args
				if chatAgent.Redactor != nil && args != nil {
					args = chatAgent.Redactor.RedactMap(args)
				}
				emit("tool_call", map[string]any{
					"name": part.FunctionCall.Name,
					"id":   part.FunctionCall.ID,
					"args": args,
				})
			}
			if part.FunctionResponse != nil {
				po := agent.PromptOverridesFromContext(ctx)
				planningRevision := po != nil && (po.PlanMode || po.GraphPlanMode) &&
					part.FunctionResponse.Name == "update_plan" && part.FunctionResponse.Response["status"] == string(agent.PlanRevisionResultApplied)
				if !planningRevision && (part.FunctionResponse.Name == "update_plan" || part.FunctionResponse.Name == "announce_completion") {
					s := runtime.Snapshot()
					emit("plan", map[string]any{"snapshot": s, "text": agent.RenderPlanFromInfoWithDoc(s.Goal, s.Document, s.Steps)})
				}
				if part.FunctionResponse.Name == "announce_plan" || planningRevision {
					status, _ := part.FunctionResponse.Response["status"].(string)
					if status != "ok" && !planningRevision {
						// Rejected/no-op announcements are ordinary tool results. In
						// particular, they must not create a second pending approval.
						emit("tool_result", map[string]any{
							"name":   part.FunctionResponse.Name,
							"id":     part.FunctionResponse.ID,
							"result": part.FunctionResponse.Response,
						})
						continue
					}
					if planningRevision {
						emit("tool_result", map[string]any{"name": part.FunctionResponse.Name, "id": part.FunctionResponse.ID, "result": part.FunctionResponse.Response})
					}
					// Emit the document and pending approval lifecycle atomically.
					// This prevents a prompt from ever existing without its plan.
					planPayload := map[string]any{"status": string(events.PlanPending), "snapshot": runtime.Snapshot()}
					if plan := runtime.PlanState(); plan != nil {
						goal, steps := plan.SnapshotInfo()
						doc := plan.SnapshotDoc()
						planPayload["text"] = agent.RenderPlanFromInfoWithDoc(goal, doc, steps)
						planPayload["plan_context"] = doc.Context
						planPayload["plan_what_not_to_do"] = doc.WhatNotToDo
						planPayload["plan_verification"] = doc.Verification
					}
					emit("plan", planPayload)
					// Build done payload with routing summary for plan-approval stops too.
					planDone := map[string]any{"done": true}
					if routingLLM != nil && routingLLM.Stats.Total() >= 1 {
						if summary := routingLLM.SummaryLine(); summary != "" {
							planDone["routing_summary"] = summary
						}
					}
					emit("done", planDone)
					return true
				}
				resp := part.FunctionResponse.Response
				if chatAgent.Redactor != nil && resp != nil {
					resp = chatAgent.Redactor.RedactMap(resp)
				}
				emit("tool_result", map[string]any{
					"name":   part.FunctionResponse.Name,
					"id":     part.FunctionResponse.ID,
					"result": resp,
				})
				// A tool step just completed and the context has grown. Refresh
				// the header's context figure mid-turn (throttled) so it moves
				// during long tool loops instead of only at turn end. This is a
				// no-op when a real provider reading already advanced the figure
				// this iteration.
				if !sawRealUsage {
					b.maybeEmitEstimatedContext(ctx, sessionID, emit)
				}
			}
		}

		if b.emitUsage(event, emit) {
			sawRealUsage = true
		}
	}

	// Some providers (notably local OpenAI-compatible proxies) never return
	// usage metadata, which would leave the header stuck at "Context 0". When
	// no real usage was seen this turn, estimate the context fill from the
	// session's accumulated contents (the same heuristic the compactor uses)
	// and emit a synthetic usage event so the header reflects reality.
	if !sawRealUsage {
		b.emitEstimatedContext(ctx, sessionID, emit)
	}
	return false
}

// emitRoutingInfo sends a KindRoutingInfo event when Auto routing is active.
// callModel and callTier are the tier name and model name for this specific
// LLM call, read from the authoritative turnTiers list at decision time.
// When called at turn-end with empty strings (post-turn summary emit), it
// uses the last entry from TurnTiers to populate the current-call fields.
// routingLLM is the snapshot taken at goroutine start to avoid data races with
// SetAutoRouting/SetModelPin on the main TUI goroutine.
func (b *localAgentBackend) emitRoutingInfo(emit func(string, map[string]any), callModel, callTier string, routingLLM *routing.RoutingLLM) {
	if routingLLM == nil || routingLLM.Stats.Total() == 0 {
		slog.Debug("routing-badge: emitRoutingInfo early return", "nilLLM", routingLLM == nil)
		return
	}
	// If called at turn-end without a specific call context, use the last
	// recorded tier from the authoritative ordered list.
	modelName, tier := callModel, callTier
	if modelName == "" {
		tiers := routingLLM.TurnTiers()
		if len(tiers) > 0 {
			tier = tiers[len(tiers)-1]
			modelName = routingLLM.ModelNameForTier(tier)
		}
	}
	stats := &routingLLM.Stats

	// Emit via the "routing_info" SSE type which mapSSEToEvents converts to
	// KindRoutingInfo, updating the transcript's LastRouting* fields.
	data := map[string]any{
		"routing_model":       modelName,
		"routing_is_strong":   tier == "strong",
		"routing_tier":        tier,
		"routing_strong_pct":  stats.StrongPct(),
		"routing_medium_pct":  stats.MediumPct(),
		"routing_weak_pct":    stats.WeakPct(),
		"routing_total":       stats.Total(),
		"routing_strong_name": routingLLM.StrongName,
		"routing_medium_name": routingLLM.MediumName,
		"routing_weak_name":   routingLLM.WeakName,
	}
	if routingLLM.HasPricing() {
		data["routing_cost_savings_pct"] = routingLLM.CostSavingsPct()
	}
	slog.Debug("routing-badge: emit routing_info payload", "model", modelName, "tier", tier)
	emit("routing_info", data)
}

// emitUsage emits a usage event from real provider metadata. It returns true
// when metadata was present (so callers can skip the local estimate fallback).
func (b *localAgentBackend) emitUsage(event *session.Event, emit func(string, map[string]any)) bool {
	if event == nil || event.UsageMetadata == nil || event.Partial || agent.IsTurnContextEvent(event) {
		return false
	}
	input, output := usage.ModelUsageTokens(event.UsageMetadata)
	if input+output == 0 {
		return false
	}
	emit("usage", map[string]any{
		"input_tokens":  input,
		"output_tokens": output,
		"total_tokens":  input + output,
	})
	return true
}

// Compact implements backend.CompactionBackend: it runs compaction **now**
// (child-session summary), updates the active session and context estimate, and
// returns a status line. It does not wait for the next user message.
func (b *localAgentBackend) Compact(ctx context.Context) (string, error) {
	if b.result == nil || b.result.ChatAgent == nil || b.result.ChatAgent.Compactor == nil {
		return "Compaction is disabled.", nil
	}
	b.mu.Lock()
	sessionID := b.sessionID
	b.mu.Unlock()
	if sessionID == "" {
		return "No active session to compact.", nil
	}

	_, win := b.result.ChatAgent.Compactor.TokenUsage()
	if win == 0 {
		// TokenUsage may still be zero before any model call; fall back to the
		// configured window on the compactor itself.
		win = b.result.ChatAgent.Compactor.ContextWindow
	}
	res := b.compactToChild(ctx, sessionID, true /* force */)
	if !res.Did {
		est := res.Before
		if est == 0 {
			est = int(b.estimateContextTokens(ctx, sessionID))
		}
		pct := 0.0
		if win > 0 {
			pct = float64(est) / float64(win) * 100
		}
		return fmt.Sprintf("Context is ~%s tokens (%.0f%% of %s). Not enough older history to compact further.",
			formatCodeTokens(est), pct, formatCodeTokens(win)), nil
	}
	pctAfter := 0.0
	if win > 0 {
		pctAfter = float64(res.After) / float64(win) * 100
	}
	return fmt.Sprintf("Compacted context: %s → %s tokens (now ~%.0f%% of %s). Earlier turns are preserved and remain reachable via /rollback.",
		formatCodeTokens(res.Before), formatCodeTokens(res.After), pctAfter, formatCodeTokens(win)), nil
}

// estimateContextTokens estimates the current context-window fill from all
// events stored in the session. Mirrors session.EstimateTokens (~3 chars/token)
// so it aligns with the compactor. Returns 0 when the session cannot be read or
// is empty.
func (b *localAgentBackend) estimateContextTokens(ctx context.Context, sessionID string) int64 {
	if sessionID == "" {
		return 0
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{
		AppName:   codeAppName,
		UserID:    b.effectiveUserID(),
		SessionID: sessionID,
	})
	if err != nil || resp == nil || resp.Session == nil {
		return 0
	}
	var contents []*genai.Content
	for ev := range resp.Session.Events().All() {
		if ev != nil && ev.LLMResponse.Content != nil {
			contents = append(contents, ev.LLMResponse.Content)
		}
	}
	est := persistentsession.EstimateTokens(contents)
	if est <= 0 {
		return 0
	}
	return int64(est)
}

// emitEstimatedContext estimates the current context-window fill from all
// events stored in the session and emits it as a usage event. Used when the
// provider does not report token usage.
func (b *localAgentBackend) emitEstimatedContext(ctx context.Context, sessionID string, emit func(string, map[string]any)) {
	est := b.estimateContextTokens(ctx, sessionID)
	if est <= 0 {
		return
	}
	b.mu.Lock()
	b.contextTokens = est
	b.lastCtxEstimate = time.Now()
	b.mu.Unlock()
	// Report as input tokens so it drives the header's context figure without
	// inflating cumulative "Usage" output counts. The transcript uses the max
	// input+output as the context occupancy.
	emit("usage", map[string]any{
		"input_tokens":  est,
		"output_tokens": 0,
		"total_tokens":  0,
		"estimated":     true,
	})
}

// maybeEmitEstimatedContext emits an estimated context reading like
// emitEstimatedContext, but only if at least contextEstimateInterval has
// elapsed since the last estimate. It is called between tool steps within a
// turn so the header's "Context" figure advances live during long tool loops,
// while the throttle prevents re-scanning the whole session on every step.
func (b *localAgentBackend) maybeEmitEstimatedContext(ctx context.Context, sessionID string, emit func(string, map[string]any)) {
	b.mu.Lock()
	throttled := !b.lastCtxEstimate.IsZero() && time.Since(b.lastCtxEstimate) < contextEstimateInterval
	b.mu.Unlock()
	if throttled {
		return
	}
	b.emitEstimatedContext(ctx, sessionID, emit)
}

// processStateDelta mirrors ChatRunner.processStateDelta for the local driver,
// emitting approval / auto_approved / retry / error_info / thinking payloads in
// the same shapes so mapSSEToEvents renders them correctly.
func (b *localAgentBackend) processStateDelta(delta map[string]any, emit func(string, map[string]any)) {
	if optsVal, ok := delta["approval_options"]; ok {
		toolName, _ := delta["approval_tool"].(string)
		var options []any
		switch v := optsVal.(type) {
		case []string:
			for _, s := range v {
				options = append(options, s)
			}
		case []any:
			options = v
		}
		payload := map[string]any{
			"tool":    toolName,
			"options": options,
		}
		// Code-mode authorization prompts carry a kind ("tool"/"folder") and,
		// for folder prompts, the requested out-of-project paths.
		if kind, ok := delta["approval_kind"].(string); ok && kind != "" {
			payload["kind"] = kind
		}
		if pathsVal, ok := delta["approval_paths"]; ok {
			switch v := pathsVal.(type) {
			case []string:
				payload["paths"] = v
			case []any:
				var paths []string
				for _, p := range v {
					if s, ok := p.(string); ok {
						paths = append(paths, s)
					}
				}
				payload["paths"] = paths
			}
		}
		if argsVal, ok := delta["approval_args"]; ok {
			if args, ok := argsVal.(map[string]any); ok && len(args) > 0 {
				payload["args"] = args
			}
		}
		emit("approval", payload)
	}
	if autoApproved, ok := delta["auto_approved"].(bool); ok && autoApproved {
		if toolName, ok := delta["approval_tool"].(string); ok {
			emit("auto_approved", map[string]any{"tool": toolName})
		}
	}
	if spinnerText, ok := delta["_spinner_text"].(string); ok {
		emit("thinking", map[string]any{"text": spinnerText})
	}
}

func (b *localAgentBackend) setModel(providerName, modelName string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if providerName != "" {
		b.provider = providerName
	}
	if modelName != "" {
		b.model = modelName
	}
}

func (b *localAgentBackend) ListSessions(ctx context.Context) ([]backend.SessionSummary, error) {
	_ = ctx
	// Enumerate persisted code sessions for the current working directory
	// (scoped by userID). Falls back to showing just the active in-memory
	// session if no persistent store is wired (e.g. in tests).
	if b.fileStore == nil {
		b.mu.Lock()
		id := b.sessionID
		b.mu.Unlock()
		if id == "" {
			return nil, nil
		}
		return []backend.SessionSummary{{ID: id, Title: "(current)"}}, nil
	}

	snapshot, err := b.sessionListingSnapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list code sessions: %w", err)
	}
	return b.metadataSessionSummaries(snapshot), nil
}

func (b *localAgentBackend) RecordPlanDecision(ctx context.Context, status events.PlanStatus) error {
	b.mu.Lock()
	id := b.sessionID
	b.mu.Unlock()
	if id == "" || status == "" {
		return nil
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: id})
	if err != nil {
		return fmt.Errorf("load session for plan decision: %w", err)
	}
	if resp == nil || resp.Session == nil {
		return fmt.Errorf("load session for plan decision: session not found")
	}
	ev := &session.Event{
		ID:        fmt.Sprintf("plan-decision-%d", time.Now().UnixNano()),
		Author:    "system",
		Timestamp: time.Now(),
		Actions: session.EventActions{StateDelta: map[string]any{
			planLifecycleStateKey: string(status),
		}},
	}
	if err := b.sessionSvc.AppendEvent(ctx, resp.Session, ev); err != nil {
		return fmt.Errorf("persist plan decision: %w", err)
	}
	return nil
}

// recordRoutingDecision persists the routing tier for one LLM call as a system
// event with StateDelta[routingInfoStateKey]. This mirrors RecordPlanDecision:
// a lightweight side-channel whose only payload is the tier + model name.
// loadHistory pre-scans these events and stamps both agent text and tool_call
// entries from the corresponding model event so reloaded badges match live.
// routingLLM is the snapshot taken at goroutine start to avoid data races.
func (b *localAgentBackend) recordRoutingDecision(ctx context.Context, sessionID, tier, modelName string, routingLLM *routing.RoutingLLM) {
	if sessionID == "" || tier == "" || routingLLM == nil {
		return
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{
		AppName:   codeAppName,
		UserID:    b.effectiveUserID(),
		SessionID: sessionID,
	})
	if err != nil || resp == nil || resp.Session == nil {
		slog.Debug("recordRoutingDecision: session not found", "session_id", sessionID, "error", err)
		return
	}
	ev := &session.Event{
		ID:        fmt.Sprintf("routing-decision-%d", time.Now().UnixNano()),
		Author:    "system",
		Timestamp: time.Now(),
		Actions: session.EventActions{StateDelta: map[string]any{
			routingInfoStateKey: map[string]any{
				"tier":        tier,
				"model":       modelName,
				"strong_name": routingLLM.StrongName,
				"medium_name": routingLLM.MediumName,
				"weak_name":   routingLLM.WeakName,
			},
		}},
	}
	if err := b.sessionSvc.AppendEvent(ctx, resp.Session, ev); err != nil {
		slog.Debug("recordRoutingDecision: append failed", "error", err)
	}
}

func localDelegationHistory(callID string, response map[string]any, callArgs ...map[string]any) []backend.HistoryEntry {
	var original struct {
		Tasks []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tasks"`
	}
	if len(callArgs) > 0 {
		raw, _ := json.Marshal(callArgs[0])
		_ = json.Unmarshal(raw, &original)
	}
	if response == nil {
		var results []map[string]any
		for _, task := range original.Tasks {
			results = append(results, map[string]any{"name": task.Name, "status": "interrupted"})
		}
		response = map[string]any{"batch_id": callID, "status": "interrupted", "results": results}
	}
	raw, _ := json.Marshal(response)
	var data struct {
		BatchID string `json:"batch_id"`
		Status  string `json:"status"`
		Results []struct {
			Name           string                `json:"name"`
			TaskID         string                `json:"task_id"`
			ChildSessionID string                `json:"child_session_id"`
			Attempts       int                   `json:"attempts"`
			Status         string                `json:"status"`
			Result         string                `json:"result"`
			Duration       string                `json:"duration"`
			Error          string                `json:"error"`
			History        []client.SubtaskEvent `json:"attempt_history"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	if data.BatchID == "" {
		data.BatchID = callID
	}
	msg := client.StudioMessage{Type: "subtask_execution", BatchID: data.BatchID, Status: data.Status}
	for i, result := range data.Results {
		if result.TaskID == "" {
			result.TaskID = fmt.Sprintf("%s/task-%d", data.BatchID, i+1)
		}
		description := ""
		if i < len(original.Tasks) {
			description = original.Tasks[i].Description
		}
		msg.Tasks = append(msg.Tasks, client.SubtaskInfo{Name: result.Name, Description: description, TaskID: result.TaskID, BatchID: data.BatchID, Attempt: 1})
		if len(result.History) == 0 {
			result.History = []client.SubtaskEvent{{Attempt: max(1, result.Attempts), ChildSessionID: result.ChildSessionID, Status: result.Status, Duration: result.Duration, Error: result.Error}}
		}
		for j, a := range result.History {
			a.BatchID = data.BatchID
			a.TaskID = result.TaskID
			a.TaskName = result.Name
			if a.Attempt == 0 {
				a.Attempt = j + 1
			}
			a.Type = "task_state"
			if a.Status == "failed" {
				a.Type = "task_failed"
			}
			if a.Status == "success" || a.Status == "complete" {
				a.Type = "task_complete"
			}
			msg.Events = append(msg.Events, a)
			if j == len(result.History)-1 && result.Result != "" {
				a.Type = "task_text"
				a.Text = result.Result
				msg.Events = append(msg.Events, a)
			}
		}
	}
	return studioMessagesToHistory([]client.StudioMessage{msg})
}

// localDelegationHandoff projects only the immutable versioned record. Missing,
// malformed, unsupported, or mismatched records are explicitly unavailable;
// never reconstruct them from mutable plans or arbitrary session state.
func (b *localAgentBackend) localDelegationHandoff(selected session.Session, parent, childID, name string) string {
	value, _ := selected.State().Get(agent.DelegationHandoffStateKey)
	text, ok := value.(string)
	if !ok || len(text) == 0 || len(text) > agent.DelegationHandoffMaxBytes {
		return ""
	}
	var record agent.DelegationHandoff
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return ""
	}
	if decoder.Decode(new(any)) != io.EOF || record.Version != agent.DelegationHandoffVersion ||
		record.ParentSessionID != parent || record.ChildSessionID != childID || record.Name != name || record.Attempt < 1 {
		return ""
	}
	// Initial keys can be absent after FileStore reopens. Validate every key
	// that did persist, without trusting optional selector hints as identity.
	for key, want := range map[string]string{"batch_id": record.BatchID, "task_id": record.TaskID, "child_session_id": record.ChildSessionID, persistentsession.StateKeyParentID: record.ParentSessionID} {
		if got, err := selected.State().Get(key); err == nil && got != want {
			return ""
		}
	}
	if got, err := selected.State().Get("attempt"); err == nil && fmt.Sprint(got) != strconv.Itoa(record.Attempt) {
		return ""
	}
	switch record.Plan.Status {
	case agent.DelegationPlanMatched:
		if record.Plan.Step == nil || record.Plan.Document == nil || record.Plan.Step.Name != record.PlanStep || record.Plan.PlanID == "" {
			return ""
		}
	case agent.DelegationPlanMissing, agent.DelegationPlanStepMissing:
	default:
		return ""
	}
	// Redact decoded strings, not JSON syntax; keep int64 revisions/sequences
	// exact even above the float64 integer range.
	var fields map[string]any
	decoder = json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&fields); err != nil {
		return ""
	}
	if b.result != nil && b.result.ChatAgent != nil && b.result.ChatAgent.Redactor != nil {
		fields = b.result.ChatAgent.Redactor.RedactMap(fields)
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func localDelegationOwnerAllowed(child persistentsession.SessionMeta, owner string) bool {
	// The shared delegate runner uses either the request owner or its system
	// fallback; persisted membership still scopes reads to this code session.
	const delegateAppName = "astonish"
	return (child.AppName == delegateAppName && (child.UserID == owner || child.UserID == store.SystemUserID)) ||
		(child.AppName == codeAppName && child.UserID == owner)
}

func (b *localAgentBackend) LoadDelegationDetail(ctx context.Context, task events.DelegationTaskState) ([]events.DelegationActivity, error) {
	b.mu.Lock()
	parent := b.sessionID
	b.mu.Unlock()
	if b.fileStore == nil || b.sessionSvc == nil || parent == "" {
		return nil, fmt.Errorf("delegation store unavailable")
	}
	owner := b.effectiveUserID()
	meta, err := b.fileStore.GetSessionMeta(parent)
	if err != nil || meta == nil || meta.UserID != owner || meta.AppName != codeAppName {
		return nil, fmt.Errorf("parent session not owned")
	}
	children, err := b.fileStore.ListChildren(parent)
	if err != nil {
		return nil, err
	}
	var archivedSessions []session.Session
	if task.ChildSessionID != "" {
		child, childErr := b.fileStore.GetSessionMeta(task.ChildSessionID)
		if childErr == nil && child != nil && (child.ParentID != parent || child.RollbackParentID != "") {
			_, lineage, _, lineageErr := b.resolveLocalDelegationLineage(ctx, *child, parent, owner)
			if lineageErr != nil {
				return nil, lineageErr
			}
			archivedSessions = lineage[1:]
			children = []persistentsession.SessionMeta{*child}
		}
	}
	var selected session.Session
	var selectedName string
	for _, child := range children {
		if task.ChildSessionID != "" && child.ID != task.ChildSessionID {
			continue
		}
		if task.Name != "" && child.Title != task.Name {
			continue
		}
		if !localDelegationOwnerAllowed(child, owner) {
			return nil, fmt.Errorf("child session not owned")
		}
		candidate, getErr := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: child.AppName, UserID: child.UserID, SessionID: child.ID})
		if getErr != nil || candidate == nil || candidate.Session == nil {
			continue
		}
		// FileStore restores state from event deltas, so initial attempt keys
		// can be absent after restart. An exact, owned child ID still selects
		// that attempt; tuple-only lookups require all supplied keys to exist.
		matches := true
		for key, want := range map[string]string{"batch_id": task.BatchID, "task_id": task.TaskID} {
			if want != "" {
				got, stateErr := candidate.Session.State().Get(key)
				if (stateErr != nil && task.ChildSessionID == "") || (stateErr == nil && got != want) {
					matches = false
				}
			}
		}
		if task.Attempt > 0 {
			got, stateErr := candidate.Session.State().Get("attempt")
			if (stateErr != nil && task.ChildSessionID == "") || (stateErr == nil && fmt.Sprint(got) != fmt.Sprint(task.Attempt)) {
				matches = false
			}
		}
		if !matches {
			continue
		}
		if selected != nil {
			return nil, fmt.Errorf("ambiguous task; select an exact attempt")
		}
		selected = candidate.Session
		selectedName = child.Title
	}
	if selected == nil {
		return nil, fmt.Errorf("child is not a member of this session")
	}
	provenanceParent := parent
	if childMeta, err := b.fileStore.GetSessionMeta(selected.ID()); err == nil && childMeta != nil {
		if record, lineage, _, err := b.resolveLocalDelegationLineage(ctx, *childMeta, parent, owner); err == nil {
			provenanceParent = record.ParentSessionID
			archivedSessions = lineage[1:]
		} else if childMeta.RollbackParentID != "" || childMeta.ParentID != parent {
			return nil, err
		}
	}
	out := []events.DelegationActivity{{Type: "handoff", Text: b.localDelegationHandoff(selected, provenanceParent, selected.ID(), selectedName)}}
	// Archives contain pre-compaction calls/results that the summary cannot
	// represent. Replay oldest first, deduplicating tail events retained by
	// compaction so a call/result is not displayed more than once.
	var detailEvents []*session.Event
	seenEvents := make(map[string]bool)
	appendEvents := func(source session.Session) {
		for ev := range source.Events().All() {
			if ev == nil || (ev.ID != "" && seenEvents[ev.ID]) {
				continue
			}
			if ev.ID != "" {
				seenEvents[ev.ID] = true
			}
			detailEvents = append(detailEvents, ev)
		}
	}
	for i := len(archivedSessions) - 1; i >= 0; i-- {
		appendEvents(archivedSessions[i])
	}
	appendEvents(selected)
	for _, ev := range detailEvents {
		if ev == nil {
			continue
		}
		for _, part := range eventAllParts(ev) {
			if part == nil {
				continue
			}
			a := events.DelegationActivity{Sequence: int64(len(out))}
			switch {
			case part.FunctionCall != nil:
				a.Type = "tool_call"
				a.CallID = part.FunctionCall.ID
				a.ToolName = part.FunctionCall.Name
				a.Args = part.FunctionCall.Args
			case part.FunctionResponse != nil:
				a.Type = "tool_result"
				a.CallID = part.FunctionResponse.ID
				a.ToolName = part.FunctionResponse.Name
				a.Result = part.FunctionResponse.Response
			case part.Text != "" && !part.Thought && ev.Content != nil && ev.Content.Role == "model":
				a.Type = "text"
				a.Text = part.Text
			default:
				continue
			}
			out = append(out, a)
		}
	}
	return out, nil
}

func (b *localAgentBackend) LoadHistory(ctx context.Context) ([]backend.HistoryEntry, error) {
	b.mu.Lock()
	id := b.sessionID
	b.mu.Unlock()
	return b.loadHistory(ctx, id)
}

func (b *localAgentBackend) ResumeSession(ctx context.Context, sessionID string) ([]backend.HistoryEntry, error) {
	if b.workspace != nil && b.fileStore != nil {
		meta, e := b.fileStore.GetSessionMeta(sessionID)
		if e != nil {
			return nil, e
		}
		if meta == nil || meta.AppName != codeAppName {
			return nil, fmt.Errorf("saved Code session not found")
		}
		if meta.UserID != b.effectiveUserID() {
			req, e := b.PrepareWorkspaceLaunch(ctx, backend.WorkspaceLaunchRequest{SessionID: sessionID})
			if e != nil {
				return nil, e
			}
			return nil, &backend.WorkspaceHandoffError{Request: req}
		}
	}
	if w := b.workspace; w != nil {
		r, _, err := findCodeWorkspaceSession(ctx, w, b.fileStore, sessionID)
		if err == nil && (w.record == nil || r.ID != w.record.ID) {
			req, e := b.PrepareWorkspaceLaunch(ctx, backend.WorkspaceLaunchRequest{SessionID: sessionID})
			if e != nil {
				return nil, e
			}
			return nil, &backend.WorkspaceHandoffError{Request: req}
		}
	}
	if sessionID == "" {
		return nil, fmt.Errorf("session id required")
	}
	// Compaction creates a child session linked via ParentID. The session list
	// shows roots (children are hidden); resume must open the tip of the chain
	// so the model replays [latest summary]+tail rather than the raw parent.
	activeID := sessionID
	if b.fileStore != nil {
		activeID = b.fileStore.LatestDescendant(sessionID)
		if activeID != sessionID {
			meta, err := b.fileStore.GetSessionMeta(activeID)
			if err != nil {
				return nil, err
			}
			if meta == nil || meta.AppName != codeAppName || meta.UserID != b.effectiveUserID() {
				return nil, fmt.Errorf("compacted Code session ownership mismatch")
			}
		}
	}
	// A session compacted while it was open keeps its id and gets a new
	// archive parent, so it is listed (and may be resumed) by that root while
	// its writer still holds the lock on the id it opened. Refuse a resume
	// whose tip is held elsewhere, so two processes never write one session.
	b.mu.Lock()
	holdsTip := b.sessionLock != nil && (b.sessionLockID == activeID || b.sessionID == activeID)
	b.mu.Unlock()
	if activeID != sessionID && !holdsTip && b.fileStore != nil && persistentsession.CodeSessionLocked(b.fileStore.BaseDir(), activeID) {
		return nil, fmt.Errorf("%w — close it there first", persistentsession.ErrCodeSessionLocked)
	}
	// The lock key is the root id the user asked for, never the compaction tip.
	newLock, err := b.acquireSessionLock(sessionID)
	if err != nil {
		return nil, err
	}
	lockCommitted := false
	defer func() {
		if !lockCommitted {
			_ = newLock.Close()
		}
	}()
	if err := b.hydrateCodeFolders(ctx, activeID); err != nil {
		return nil, err
	}
	hist, err := b.loadHistory(ctx, activeID)
	if err != nil {
		return nil, err
	}
	if err := b.bindCodeWorkspaceSession(ctx, activeID); err != nil {
		return nil, fmt.Errorf("record resumed workspace session: %w", err)
	}
	b.commitSessionLock(sessionID, newLock)
	lockCommitted = true
	// Estimate the resumed session's context occupancy so the header shows real
	// utilization immediately, instead of "Context 0" until the next turn.
	// Use the active (tip) session — that is the model-facing context size.
	ctxTokens := b.estimateContextTokens(ctx, activeID)

	// Load persisted title for the header (use root session's title since
	// compacted children inherit the same title).
	var title string
	if b.fileStore != nil {
		if t, tErr := b.fileStore.GetSessionTitle(ctx, sessionID); tErr == nil {
			title = t
		}
	}

	b.mu.Lock()
	b.sessionGeneration++
	b.sessionID = activeID
	b.resumed = true
	b.contextTokens = ctxTokens
	b.title = title
	b.manualTitle = false
	b.pendingPins = nil
	mode := b.activeModeLocked()
	b.mu.Unlock()
	// Reopen on this session's own model for the active mode (old sessions
	// without stored models use the configured default).
	if _, err := b.applyModePin(ctx, mode); err != nil && b.debug {
		slog.Warn("failed to restore session model", "component", "code-mode", "error", err)
	}
	return hist, nil
}

// loadHistory reads prior events from the session service and maps them to TUI
// history entries.
func (b *localAgentBackend) loadHistory(ctx context.Context, id string) ([]backend.HistoryEntry, error) {
	if id == "" {
		return nil, nil
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{
		AppName:   codeAppName,
		UserID:    b.effectiveUserID(),
		SessionID: id,
	})
	if err != nil {
		return nil, fmt.Errorf("load session %s: %w", id, err)
	}
	if resp == nil || resp.Session == nil {
		return nil, nil
	}

	// Pre-scan: identify FunctionCall IDs that were superseded by the approval
	// flow. These have no FunctionResponse because the approval protocol
	// re-issues the call with a new ID after the user approves. Emitting them
	// in history would show phantom "extra" tool executions.
	answeredIDs := make(map[string]bool)
	approvalSuperseded := make(map[string]bool)
	var allEvents []*session.Event
	for ev := range resp.Session.Events().All() {
		allEvents = append(allEvents, ev)
		if ev == nil {
			continue
		}
		// Collect FunctionResponse IDs from BOTH Content and LLMResponse.Content
		// to match the main rendering loop which reads from LLMResponse.Content.
		for _, part := range eventAllParts(ev) {
			if part.FunctionResponse != nil && part.FunctionResponse.ID != "" {
				answeredIDs[part.FunctionResponse.ID] = true
			}
		}
	}
	for i, ev := range allEvents {
		if ev == nil {
			continue
		}
		// Scan for FunctionCalls in both Content and LLMResponse.Content fields.
		for _, part := range eventAllParts(ev) {
			if part.FunctionCall == nil || part.FunctionCall.ID == "" {
				continue
			}
			if answeredIDs[part.FunctionCall.ID] {
				continue
			}
			// Look ahead for awaiting_approval=true
			for j := i + 1; j < len(allEvents); j++ {
				if allEvents[j] == nil {
					continue
				}
				if allEvents[j].Actions.StateDelta != nil {
					if awaiting, ok := allEvents[j].Actions.StateDelta["awaiting_approval"]; ok {
						if ab, isBool := awaiting.(bool); isBool && ab {
							approvalSuperseded[part.FunctionCall.ID] = true
							break
						}
					}
				}
				if eventHasUserRole(allEvents[j]) {
					break
				}
			}
		}
	}

	// Track which event indices carry awaiting_approval=true or auto_approved=true
	// so we can: (1) detect and reclassify the immediately-following user approval
	// response as a system message instead of a user bubble, and (2) suppress the
	// pre-rendered ANSI tool box text that these events carry (it was shown as a
	// transient overlay during live execution, not as inline agent text).
	approvalPromptIndices := make(map[int]bool)
	for i, ev := range allEvents {
		if ev == nil {
			continue
		}
		if ev.Actions.StateDelta != nil {
			if awaiting, ok := ev.Actions.StateDelta["awaiting_approval"]; ok {
				if ab, isBool := awaiting.(bool); isBool && ab {
					approvalPromptIndices[i] = true
				}
			}
			if autoApproved, ok := ev.Actions.StateDelta["auto_approved"]; ok {
				if ab, isBool := autoApproved.(bool); isBool && ab {
					approvalPromptIndices[i] = true
				}
			}
		}
	}

	// Track announce_plan call args by call ID so we can reconstruct the plan
	// document when the corresponding FunctionResponse is seen. During a live
	// session the plan is rendered as synthetic agent text (not stored in the
	// session); on resume we must recreate that text from the stored call args.
	announcePlanArgs := make(map[string]map[string]any)
	latestPlanOutIdx := -1

	// Pre-scan: collect routing decisions in the order they were persisted.
	// recordRoutingDecision appends one system event per LLM call at end of
	// turn; loadHistory re-applies them once per model event so both agent
	// text and tool_call entries from that call get the same badge.
	type routingDecision struct {
		tier  string
		model string
	}
	var routingDecisions []routingDecision
	for _, ev := range allEvents {
		if ev == nil || ev.Actions.StateDelta == nil {
			continue
		}
		if riVal, ok := ev.Actions.StateDelta[routingInfoStateKey]; ok {
			if riMap, ok := riVal.(map[string]any); ok {
				tier, _ := riMap["tier"].(string)
				model, _ := riMap["model"].(string)
				if tier != "" {
					routingDecisions = append(routingDecisions, routingDecision{tier: tier, model: model})
				}
			}
		}
	}
	// routingIdx tracks how many routing decisions have been consumed so far.
	// One decision is consumed per model event that produces agent text and/or
	// tool_call entries, so restored badges match the live call that produced
	// both the message and its tool fold.
	routingIdx := 0

	delegationResponses := make(map[string]map[string]any)
	for _, ev := range allEvents {
		if ev == nil {
			continue
		}
		for _, part := range eventAllParts(ev) {
			if part != nil && part.FunctionResponse != nil && part.FunctionResponse.Name == "delegate_tasks" {
				delegationResponses[part.FunctionResponse.ID] = part.FunctionResponse.Response
			}
		}
	}
	// Resolve plan identities and their original anchors before rendering. State
	// supplies the latest contents, never a new position at the end of the chat.
	var planState any
	b.mu.Lock()
	truncated := b.planHistoryTruncated[id]
	b.mu.Unlock()
	if !truncated {
		planState, _ = resp.Session.State().Get(agent.PlanSnapshotStateKey)
	}
	plans, announcementPlans := localHistoryPlans(allEvents, planState)

	var out []backend.HistoryEntry
	appendPlan := func(p *localHistoryPlan) {
		s := p.snapshot.Clone()
		ev := events.Event{Kind: events.KindPlanSnapshot, PlanSnapshot: &s}
		out = append(out, backend.HistoryEntry{Kind: "delegation", Delegation: &ev})
	}
	for _, p := range plans {
		if p.anchor < 0 && p.announcementID == "" {
			// Inherited state with no retained event belongs before the retained
			// conversation, not after its final answer.
			appendPlan(p)
		}
	}
	for i, ev := range allEvents {
		if ev == nil {
			continue
		}
		for _, p := range plans {
			if p.anchor == i && p.announcementID == "" && !p.planningRevision {
				appendPlan(p)
			}
		}
		if lifecycle, ok := ev.Actions.StateDelta[planLifecycleStateKey].(string); ok && latestPlanOutIdx >= 0 {
			out[latestPlanOutIdx].PlanStatus = events.PlanStatus(lifecycle)
		}
		if agent.IsTurnContextEvent(ev) || ev.LLMResponse.Content == nil {
			for _, p := range plans {
				if p.planningRevision && p.anchor == i {
					appendPlan(p)
				}
			}
			continue
		}
		role := ev.LLMResponse.Content.Role
		var eventRD *routingDecision
		takeEventRouting := func() *routingDecision {
			if role == "user" {
				return nil
			}
			if eventRD != nil {
				return eventRD
			}
			if routingIdx < len(routingDecisions) {
				eventRD = &routingDecisions[routingIdx]
				routingIdx++
			}
			return eventRD
		}
		stampEntryRouting := func(entry *backend.HistoryEntry) {
			if entry == nil {
				return
			}
			rd := takeEventRouting()
			if rd == nil {
				return
			}
			entry.RoutingTier = rd.tier
			entry.RoutingModel = rd.model
			entry.RoutingIsStrong = rd.tier == "strong"
		}
		for _, part := range ev.LLMResponse.Content.Parts {
			switch {
			case part.Text != "" && !part.Thought:
				kind := "agent"
				if role == "user" {
					kind = "user"
				}
				// Skip the approval prompt event text entirely. During live
				// execution this was rendered as a transient overlay (not inline
				// agent text). Re-emitting the pre-rendered ANSI tool box from
				// RenderToolBox would show a purple bordered card with tool args
				// instead of the compact activity fold.
				if approvalPromptIndices[i] {
					continue
				}
				// Reclassify the user's approval response as a system message
				// so it matches the live rendering ("Approval: Always Allow")
				// instead of appearing as an orphaned user bubble.
				if kind == "user" && isApprovalResponseEvent(i, allEvents, approvalPromptIndices, part.Text) {
					out = append(out, backend.HistoryEntry{Kind: "system", Text: "Approval: " + extractApprovalChoice(part.Text)})
					continue
				}
				if kind == "user" && strings.TrimSpace(part.Text) == planApprovalUserMessage && latestPlanOutIdx >= 0 {
					out[latestPlanOutIdx].PlanStatus = events.PlanApproved
				}
				text := part.Text
				if kind == "user" {
					text = agent.CleanUserText(text)
					if text == "" {
						continue
					}
				}
				entry := backend.HistoryEntry{Kind: kind, Text: text}
				if kind == "agent" {
					stampEntryRouting(&entry)
				}
				out = append(out, entry)
			case part.FunctionCall != nil:
				if approvalSuperseded[part.FunctionCall.ID] {
					continue
				}
				// announce_plan is never shown in the activity fold during live
				// execution — it is converted to a rendered plan text event.
				// Store the args so we can reconstruct that text when the
				// FunctionResponse arrives; do not emit a tool_call entry.
				if part.FunctionCall.Name == "announce_plan" {
					announcePlanArgs[part.FunctionCall.ID] = part.FunctionCall.Args
					continue
				}
				if part.FunctionCall.Name == "delegate_tasks" {
					out = append(out, localDelegationHistory(part.FunctionCall.ID, delegationResponses[part.FunctionCall.ID], part.FunctionCall.Args)...)
					continue
				}
				toolEntry := backend.HistoryEntry{
					Kind:     "tool_call",
					ToolName: part.FunctionCall.Name,
					ToolID:   part.FunctionCall.ID,
					Args:     part.FunctionCall.Args,
				}
				stampEntryRouting(&toolEntry)
				out = append(out, toolEntry)
			case part.FunctionResponse != nil:
				if part.FunctionResponse.Name == "delegate_tasks" {
					continue
				}
				// Reconstruct the plan document text from the stored call args,
				// mirroring the synthetic text event emitted during live execution.
				if part.FunctionResponse.Name == "announce_plan" {
					if !localHistoryPlanAnnounced(part.FunctionResponse.Response) {
						continue
					}
					if p := announcementPlans[part.FunctionResponse.ID]; p != nil {
						if p.announcementID == part.FunctionResponse.ID && !p.planningRevision {
							appendPlan(p)
						}
						continue
					}
					args := announcePlanArgs[part.FunctionResponse.ID]
					if rendered := renderPlanFromArgs(args); rendered != "" {
						out = append(out, backend.HistoryEntry{
							Kind:       "plan",
							Text:       rendered,
							PlanStatus: events.PlanPending,
							Options:    []string{"Approve & implement", "Request changes", "Decline"},
						})
						latestPlanOutIdx = len(out) - 1
					}
					continue
				}
				out = append(out, backend.HistoryEntry{
					Kind:     "tool_result",
					ToolName: part.FunctionResponse.Name,
					ToolID:   part.FunctionResponse.ID,
					Result:   part.FunctionResponse.Response,
				})
			}
		}
		// Planning revisions are presented after their tool result, matching live
		// order so history does not mistake that result for post-approval work.
		for _, p := range plans {
			if p.planningRevision && p.anchor == i {
				appendPlan(p)
			}
		}
	}
	return out, nil
}

// localHistoryPlan keeps identity, authoritative contents, and chronology
// separate: execution updates retain their anchor; planning revisions use their
// latest presentation boundary without duplicating the authoritative card.
type localHistoryPlan struct {
	snapshot         agent.PlanSnapshot
	anchor           int
	announcementID   string
	planningRevision bool
}

func localHistoryPlanSnapshot(value any) (agent.PlanSnapshot, bool) {
	raw, err := json.Marshal(value)
	var s agent.PlanSnapshot
	if err != nil || json.Unmarshal(raw, &s) != nil || s.PlanID == "" {
		return s, false
	}
	return s, true
}

func localHistoryPlanAnnounced(response map[string]any) bool {
	// Rejected calls may include the current snapshot; that does not mean the
	// requested plan was accepted. Only successful calls establish anchors.
	return response["status"] == "ok"
}

func localHistoryPlans(allEvents []*session.Event, state any) ([]*localHistoryPlan, map[string]*localHistoryPlan) {
	var plans []*localHistoryPlan
	byID := make(map[string]*localHistoryPlan)
	record := func(value any, index int) *localHistoryPlan {
		s, ok := localHistoryPlanSnapshot(value)
		if !ok {
			return nil
		}
		p := byID[s.PlanID]
		if p == nil {
			p = &localHistoryPlan{snapshot: s, anchor: index}
			plans = append(plans, p)
			byID[s.PlanID] = p
		} else if s.Sequence >= p.snapshot.Sequence {
			if index >= 0 && s.Revision > p.snapshot.Revision && s.Document.Lifecycle == "" && s.PendingRevision == nil {
				p.anchor, p.planningRevision = index, true
			}
			p.snapshot = s
		}
		return p
	}
	type announcement struct {
		id, goal string
		index    int
		plan     *localHistoryPlan
	}
	var announcements []*announcement
	args := make(map[string]map[string]any)
	for i, ev := range allEvents {
		if ev == nil {
			continue
		}
		record(ev.Actions.StateDelta[agent.PlanSnapshotStateKey], i)
		for _, part := range eventAllParts(ev) {
			if part == nil {
				continue
			}
			if call := part.FunctionCall; call != nil && call.Name == "announce_plan" {
				args[call.ID] = call.Args
			}
			if response := part.FunctionResponse; response != nil && response.Name == "update_plan" && response.Response["status"] == string(agent.PlanRevisionResultApplied) {
				if s, ok := localHistoryPlanSnapshot(response.Response["snapshot"]); ok && s.Document.Lifecycle == "" {
					if p := record(s, i); p != nil {
						p.anchor, p.planningRevision = i, true
					}
				}
			}
			if response := part.FunctionResponse; response != nil && response.Name == "announce_plan" && localHistoryPlanAnnounced(response.Response) {
				goal, _ := args[response.ID]["goal"].(string)
				announcements = append(announcements, &announcement{id: response.ID, goal: goal, index: i, plan: record(response.Response["snapshot"], i)})
			}
		}
	}
	record(state, -1)
	matched := make(map[string]*localHistoryPlan)
	// Explicit response identities take precedence over legacy inference.
	bind := func(a *announcement, p *localHistoryPlan) {
		a.plan = p
		matched[a.id] = p
		if p.announcementID == "" {
			p.announcementID = a.id
		}
	}
	for _, a := range announcements {
		if a.plan != nil {
			bind(a, a.plan)
		}
	}
	for _, p := range plans {
		if p.announcementID != "" {
			continue
		}
		// A legacy response has no identity. Prefer its matching goal; if a
		// revision changed the goal, the latest preceding successful response
		// is its anchor. Never consume a response already bound to another ID.
		var candidate *announcement
		for _, a := range announcements {
			if a.plan != nil {
				continue
			}
			if a.goal != "" && a.goal == p.snapshot.Goal {
				candidate = a
				break
			}
			if a.index <= p.anchor || p.anchor < 0 {
				candidate = a
			}
		}
		if candidate != nil {
			bind(candidate, p)
		}
	}
	return plans, matched
}

// eventAllParts returns all genai.Parts from an event's Content (accessible
// as both ev.Content and ev.LLMResponse.Content due to Go struct embedding —
// they are the same field). This helper exists for clarity and nil-safety.
func eventAllParts(ev *session.Event) []*genai.Part {
	if ev.Content == nil {
		return nil
	}
	return ev.Content.Parts
}

// eventHasUserRole returns true if the event carries a user-role message.
// (ev.Content and ev.LLMResponse.Content are the same field via Go embedding.)
// eventHasText reports whether ev carries any non-thought text part.
func eventHasText(ev *session.Event) bool {
	if ev.Content == nil {
		return false
	}
	for _, p := range ev.Content.Parts {
		if p != nil && p.Text != "" && !p.Thought {
			return true
		}
	}
	return false
}

func eventHasUserRole(ev *session.Event) bool {
	return ev.Content != nil && ev.Content.Role == "user"
}

// isApprovalResponseEvent returns true when the user-role event at index i is
// an approval response that should be reclassified as a system message. It
// checks whether the preceding event (skipping nil/empty) carried an
// awaiting_approval=true state delta, or whether the text itself matches
// known approval response patterns.
func isApprovalResponseEvent(i int, allEvents []*session.Event, approvalPromptIndices map[int]bool, text string) bool {
	// Check if a preceding event is an approval prompt.
	for prev := i - 1; prev >= 0; prev-- {
		if allEvents[prev] == nil {
			continue
		}
		if approvalPromptIndices[prev] {
			return true
		}
		// Stop once we hit a non-nil event that isn't an approval prompt.
		break
	}
	// Fallback: match known approval response patterns by content.
	return isApprovalResponseText(text)
}

// isApprovalResponseText returns true if text looks like an approval decision
// (raw short choice or rewritten authorization instruction).
func isApprovalResponseText(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	switch lower {
	case "allow", "always allow", "deny", "yes", "no", "y", "n":
		return true
	}
	if strings.HasPrefix(text, "The user authorized") || strings.HasPrefix(text, "The user denied") {
		return true
	}
	return false
}

// extractApprovalChoice extracts a short human-readable choice label from the
// raw or rewritten approval response text.
func extractApprovalChoice(text string) string {
	trimmed := strings.TrimSpace(text)
	lower := strings.ToLower(trimmed)
	// Short canonical choices — use as-is.
	switch lower {
	case "allow", "always allow", "deny", "yes", "no", "y", "n":
		return trimmed
	}
	// Rewritten authorization text: extract the choice from the prefix.
	if strings.HasPrefix(text, "The user authorized") {
		return "Allow"
	}
	if strings.HasPrefix(text, "The user denied") {
		return "Deny"
	}
	// Fallback.
	if len(trimmed) > 30 {
		return trimmed[:30] + "…"
	}
	return trimmed
}

// renderPlanFromArgs reconstructs the rendered plan document from the stored
// announce_plan FunctionCall args. This mirrors the synthetic text event that
// is emitted during live execution but is never persisted to the session store.
func renderPlanFromArgs(args map[string]any) string {
	if args == nil {
		return ""
	}
	goal, _ := args["goal"].(string)

	var steps []agent.PlanStepInfo
	if raw, ok := args["steps"].([]any); ok {
		for _, item := range raw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			step := agent.PlanStepInfo{
				Name:          stringField(m, "name"),
				Description:   stringField(m, "description"),
				Details:       stringField(m, "details"),
				Summary:       stringField(m, "summary"),
				Verify:        stringField(m, "verify"),
				ParallelGroup: stringField(m, "parallel_group"),
			}
			if filesRaw, ok := m["files"].([]any); ok {
				for _, f := range filesRaw {
					fm, ok := f.(map[string]any)
					if !ok {
						continue
					}
					step.Files = append(step.Files, agent.PlanFileChange{
						Path: stringField(fm, "path"),
						Kind: stringField(fm, "kind"),
					})
				}
			}
			steps = append(steps, step)
		}
	}

	doc := agent.PlanDocumentInfo{
		Context:      stringField(args, "context"),
		WhatNotToDo:  stringField(args, "what_not_to_do"),
		Verification: stringField(args, "verification"),
	}
	return agent.RenderPlanFromInfoWithDoc(goal, doc, steps)
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func (b *localAgentBackend) DeleteSession(ctx context.Context, sessionID string) error {
	b.runtimeMu.Lock()
	defer b.runtimeMu.Unlock()
	return b.deleteCodeSessionData(ctx, sessionID)
}

func (b *localAgentBackend) NewSession() {
	b.mu.Lock()
	b.sessionGeneration++
	b.sessionID = ""
	b.title = ""
	b.manualTitle = false
	b.usage = nil
	b.resumed = false
	rebuild := b.needsRebuild
	b.needsRebuild = false
	b.pendingPins = nil
	mode := b.activeModeLocked()
	b.mu.Unlock()
	b.releaseSessionLock()

	// Reset session notes for a fresh session.
	b.sessionNotes = persistentsession.NewSessionNotes()

	if rebuild {
		b.rebuildAgent()
	}
	// A new session starts on the default model.
	if _, err := b.applyModePin(context.Background(), mode); err != nil && b.debug {
		slog.Warn("failed to reset session model", "component", "code-mode", "error", err)
	}
}

// rebuildAgent re-runs NewWiredChatAgent with the current in-memory appConfig
// so that tools configured after process start (e.g. web search via /websearch)
// are loaded into the agent. Called from NewSession() when needsRebuild is set.
func (b *localAgentBackend) rebuildAgent() {
	ctx, finish, err := b.ownCodeWork(context.Background())
	if err != nil {
		return
	}
	defer finish()
	if !b.runtimeMu.TryLock() {
		return
	}
	defer b.runtimeMu.Unlock()
	b.mu.Lock()
	busy := len(b.ownedWork) > 1
	b.mu.Unlock()
	if busy {
		return
	}

	b.mu.Lock()
	appCfg := b.appConfig
	providerName := b.provider
	modelName := b.model
	b.mu.Unlock()

	result, err := NewWiredChatAgent(ctx, &ChatFactoryConfig{
		AppConfig:            appCfg,
		ProviderName:         providerName,
		ModelName:            modelName,
		DebugMode:            b.debug,
		AutoApprove:          b.autoApprove,
		WorkspaceDir:         b.workingDir,
		PlatformMode:         false,
		CodeMode:             true,
		AllowMissingProvider: true,
		LoadProjectContext:   true,
		SessionService:       b.fileStore,
	})
	if err != nil {
		slog.Warn("failed to rebuild agent after config change", "error", err)
		return
	}

	// Clean up old agent resources.
	if b.result.Cleanup != nil {
		b.result.Cleanup()
	}

	b.mu.Lock()
	b.result = result
	b.sessionSvc = common.NewAutoInitService(result.SessionService)
	b.provider = result.ProviderName
	b.model = result.ModelName
	b.configured = result.ProviderConfigured
	b.mu.Unlock()
}

// ReloadActiveProvider rebuilds the active provider client from the current
// persisted config so freshly written credentials (e.g. after xAI OAuth
// re-authentication) take effect immediately in the running session. Without
// this, AddProvider writes new tokens to disk but the running agent keeps its
// old in-memory transport holding the dead refresh token, causing the next turn
// to fail and re-prompt in a loop. It implements backend.ProviderReloader.
func (b *localAgentBackend) ReloadActiveProvider(ctx context.Context) error {
	_ = ctx
	b.rebuildAgent()
	b.mu.Lock()
	configured := b.configured
	b.mu.Unlock()
	if !configured {
		return fmt.Errorf("provider not configured after reload")
	}
	return nil
}

func (b *localAgentBackend) ListProviders(ctx context.Context) ([]string, error) {
	_ = ctx
	if b.appConfig == nil {
		return nil, nil
	}
	out := make([]string, 0, len(b.appConfig.Providers))
	for name := range b.appConfig.Providers {
		if name == "" || strings.HasPrefix(name, "__") {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func (b *localAgentBackend) ListModels(ctx context.Context, providerName string) ([]string, error) {
	_ = ctx
	providerName = strings.TrimSpace(providerName)
	if providerName == "" {
		return nil, fmt.Errorf("provider required")
	}
	return provider.ListModelsForProvider(ctx, providerName, b.appConfig)
}

func (b *localAgentBackend) ModelContextWindows(ctx context.Context, providerName string, models []string) map[string]backend.ModelContextWindow {
	windows := make(map[string]backend.ModelContextWindow, len(models))
	for _, modelName := range models {
		if ctx.Err() != nil {
			break
		}
		resolved := provider.ResolveContextWindowCachedFull(ctx, providerName, modelName, b.appConfig)
		windows[modelName] = backend.ModelContextWindow{Size: resolved.Size, IsFallback: resolved.IsFallback}
	}
	return windows
}

func (b *localAgentBackend) SetModelPin(ctx context.Context, providerName, modelName string) (string, string, error) {
	providerName = strings.TrimSpace(providerName)
	modelName = strings.TrimSpace(modelName)

	if b.result == nil || b.result.SwappableLLM == nil {
		return "", "", fmt.Errorf("model switching is not available in this session")
	}
	b.mu.Lock()
	mode := b.activeModeLocked()
	b.mu.Unlock()
	if providerName == "" || modelName == "" {
		// Clearing the pin of the active mode: it then follows Normal (or,
		// for Normal, the configured default).
		b.writeSessionPin(mode, persistentsession.ModelPin{})
		p, m := b.sessionPin(mode)
		if p != "" && m != "" {
			if err := b.applyPin(ctx, p, m); err != nil {
				return "", "", err
			}
		}
		info := b.Info()
		return info.Provider, info.Model, nil
	}
	if err := b.applyPin(ctx, providerName, modelName); err != nil {
		return "", "", err
	}
	// The choice belongs to this session (and this mode) only; the
	// configured default is never changed here.
	b.writeSessionPin(mode, persistentsession.ModelPin{Provider: providerName, Model: modelName})
	return providerName, modelName, nil
}

// activeModeLocked returns the active model mode (normal when unset). b.mu held.
func (b *localAgentBackend) activeModeLocked() backend.ModelMode {
	if b.activeMode == "" {
		return backend.ModelModeNormal
	}
	return b.activeMode
}

// SetModelMode makes mode active and switches to that mode's model of the
// session (backend.ModeModelBackend).
func (b *localAgentBackend) SetModelMode(ctx context.Context, mode backend.ModelMode) (string, string, error) {
	if mode == "" {
		mode = backend.ModelModeNormal
	}
	b.mu.Lock()
	b.activeMode = mode
	b.mu.Unlock()
	if _, err := b.applyModePin(ctx, mode); err != nil {
		return "", "", err
	}
	info := b.Info()
	return info.Provider, info.Model, nil
}

// applyModePin switches to the session's model for mode when it differs from
// the current one. Auto routing is left alone. When the stored model cannot
// be built (its provider was removed or lost its credential), it falls back
// to the session's Normal model, then to the configured default, and returns
// a notice saying so; it fails only when none of them works.
func (b *localAgentBackend) applyModePin(ctx context.Context, mode backend.ModelMode) (string, error) {
	if b.result == nil || b.result.SwappableLLM == nil {
		return "", nil
	}
	p, m := b.sessionPin(mode)
	b.mu.Lock()
	same := p == b.provider && m == b.model && b.configured
	auto := b.routingLLM != nil
	b.mu.Unlock()
	if p == "" || m == "" || same || auto || config.IsAutoModel(m) {
		return "", nil
	}
	firstErr := b.applyPin(ctx, p, m)
	if firstErr == nil {
		return "", nil
	}
	var fallbacks [][2]string
	if mode != backend.ModelModeNormal {
		if np, nm := b.sessionPin(backend.ModelModeNormal); np != "" && nm != "" {
			fallbacks = append(fallbacks, [2]string{np, nm})
		}
	}
	if dp, dm := b.defaultModel(); dp != "" && dm != "" && !config.IsAutoModel(dm) {
		fallbacks = append(fallbacks, [2]string{dp, dm})
	}
	for _, fb := range fallbacks {
		if fb[0] == p && fb[1] == m {
			continue
		}
		b.mu.Lock()
		already := fb[0] == b.provider && fb[1] == b.model && b.configured
		b.mu.Unlock()
		if already || b.applyPin(ctx, fb[0], fb[1]) == nil {
			return fmt.Sprintf("The session model %s/%s is not available (%v); using %s/%s. Pick another with /model.", p, m, firstErr, fb[0], fb[1]), nil
		}
	}
	return "", firstErr
}

// turnModelMode resolves the model mode of a turn: an explicit ModelMode,
// then plan for plan turns, normal for an approved plan execution, else the
// active mode (continuations resume the mode of the turn they continue).
func turnModelMode(opts backend.TurnOptions, active backend.ModelMode) backend.ModelMode {
	switch {
	case opts.ModelMode != "":
		return opts.ModelMode
	case opts.GraphPlanMode || opts.PlanMode:
		return backend.ModelModePlan
	case opts.ApprovedPlanExecution:
		return backend.ModelModeNormal
	case active == "":
		return backend.ModelModeNormal
	default:
		return active
	}
}

// setActiveModelMode makes mode active without switching models (the next
// SetModelPin writes this mode's pin).
func (b *localAgentBackend) setActiveModelMode(mode backend.ModelMode) {
	if mode == "" {
		mode = backend.ModelModeNormal
	}
	b.mu.Lock()
	b.activeMode = mode
	b.mu.Unlock()
}

// sessionPin resolves the model of mode: the session's pin for mode, then
// its Normal pin, then a pick made before the session existed, then the
// configured default.
func (b *localAgentBackend) sessionPin(mode backend.ModelMode) (string, string) {
	b.mu.Lock()
	sid := b.sessionID
	pending := b.pendingPins
	fs := b.fileStore
	b.mu.Unlock()
	var pins map[string]persistentsession.ModelPin
	if sid != "" && fs != nil {
		pins = chainModelPins(fs, sid)
	}
	if sid == "" {
		pins = pending
	}
	for _, k := range []string{string(mode), string(backend.ModelModeNormal)} {
		if pin, ok := pins[k]; ok && pin.Provider != "" && pin.Model != "" {
			return pin.Provider, pin.Model
		}
	}
	return b.defaultModel()
}

// chainModelPins merges the model pins of sid and its ancestors (compaction
// continues a session in a child): the nearest session's pin wins per mode.
func chainModelPins(fs *persistentsession.FileStore, sid string) map[string]persistentsession.ModelPin {
	out := map[string]persistentsession.ModelPin{}
	seen := map[string]bool{}
	for cur := sid; cur != "" && !seen[cur] && len(seen) < 64; {
		seen[cur] = true
		pins, _ := fs.SessionModelPins(cur)
		for k, v := range pins {
			if _, ok := out[k]; !ok {
				out[k] = v
			}
		}
		meta, err := fs.GetSessionMeta(cur)
		if err != nil || meta == nil {
			break
		}
		cur = meta.ParentID
	}
	return out
}

// writeSessionPin stores pin for mode on the active session, or keeps it
// for the session about to be created.
func (b *localAgentBackend) writeSessionPin(mode backend.ModelMode, pin persistentsession.ModelPin) {
	b.mu.Lock()
	sid := b.sessionID
	fs := b.fileStore
	if sid == "" || fs == nil {
		if sid == "" {
			if b.pendingPins == nil {
				b.pendingPins = map[string]persistentsession.ModelPin{}
			}
			if pin.Provider == "" && pin.Model == "" {
				delete(b.pendingPins, string(mode))
			} else {
				b.pendingPins[string(mode)] = pin
			}
		}
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	if err := fs.SetSessionModelPin(sid, string(mode), pin); err != nil && b.debug {
		slog.Warn("failed to store session model", "component", "code-mode", "error", err)
	}
}

// snapshotSessionPins records the models of a session that just started:
// picks made before it existed, or else the configured default as its
// Normal model, so a later default change never moves this session.
func (b *localAgentBackend) snapshotSessionPins(sessionID string) {
	b.mu.Lock()
	pending := b.pendingPins
	b.pendingPins = nil
	fs := b.fileStore
	b.mu.Unlock()
	if fs == nil || sessionID == "" {
		return
	}
	existing, _ := fs.SessionModelPins(sessionID)
	if _, ok := pending[string(backend.ModelModeNormal)]; !ok {
		if _, had := existing[string(backend.ModelModeNormal)]; !had {
			p, m := b.defaultModel()
			if p != "" && m != "" && !config.IsAutoModel(m) {
				if pending == nil {
					pending = map[string]persistentsession.ModelPin{}
				}
				pending[string(backend.ModelModeNormal)] = persistentsession.ModelPin{Provider: p, Model: m}
			}
		}
	}
	for mode, pin := range pending {
		if err := fs.SetSessionModelPin(sessionID, mode, pin); err != nil && b.debug {
			slog.Warn("failed to store session model", "component", "code-mode", "error", err)
		}
	}
}

// applyPin swaps the session's LLM to provider/model. It never changes the
// configured default.
func (b *localAgentBackend) applyPin(ctx context.Context, providerName, modelName string) error {
	if b.result == nil || b.result.SwappableLLM == nil {
		return fmt.Errorf("model switching is not available in this session")
	}
	newLLM, err := provider.GetProvider(ctx, providerName, modelName, b.appConfig)
	if err != nil {
		return fmt.Errorf("failed to switch to %s/%s: %w", providerName, modelName, err)
	}
	b.result.SwappableLLM.Swap(newLLM)

	b.mu.Lock()
	b.provider = providerName
	b.model = modelName
	b.configured = true
	b.routingLLM = nil
	b.autoRoutingCfg = nil
	b.mu.Unlock()

	// Update compactor with new context window size (mirrors HotSwapLLM in
	// the API path). InvalidateContextWindowCache forces a fresh resolve so
	// the next Info() call picks up the new model's metadata.
	provider.InvalidateContextWindowCache()
	cw := provider.ResolveContextWindowCached(ctx, providerName, modelName, b.appConfig)
	if b.result.Compactor != nil {
		b.result.Compactor.SetContextWindow(cw)
	}
	if b.result.ChatAgent != nil && b.result.ChatAgent.SubAgentManager != nil && b.result.ChatAgent.SubAgentManager.Compactor != nil {
		b.result.ChatAgent.SubAgentManager.Compactor.SetContextWindow(cw)
	}
	return nil
}

func (b *localAgentBackend) ReadArtifactContent(ctx context.Context, sessionID, path string) (backend.ArtifactContent, error) {
	_ = ctx
	_ = sessionID
	path = strings.TrimSpace(path)
	if path == "" {
		return backend.ArtifactContent{}, fmt.Errorf("artifact path required")
	}
	// Host execution: artifacts are real files on disk relative to the working
	// directory.
	resolved := path
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(b.workingDir, resolved)
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return backend.ArtifactContent{}, err
	}
	return backend.ArtifactContent{Path: path, Content: string(data)}, nil
}

// --- RollbackBackend (code-mode /rollback) ---
//
// These methods revert both the conversation and the working-directory file
// changes to an earlier user message. Chat revert truncates the session's
// events (FileStore.TruncateEvents); file revert restores per-turn snapshots
// captured before each tool wrote to disk (CheckpointStore). Code mode is the
// only backend that implements this — the platform backend has no host
// filesystem to snapshot.

// mutatingFileTools are the tool names whose call args name a file the tool is
// about to write. Kept minimal and generic: any tool that takes a path/file_path
// and writes to it. This intentionally mirrors the transcript's file-diff
// detection (write_file / edit_file) rather than special-casing any domain.
var mutatingFileTools = map[string]bool{
	"write_file": true,
	"edit_file":  true,
}

// captureToolTargets snapshots the file a mutating tool is about to modify.
// Best-effort: snapshot failures are ignored so a turn is never blocked.
func (b *localAgentBackend) captureToolTargets(sessionID string, turnIndex int, toolName string, args map[string]any) {
	if b.checkpoints == nil || sessionID == "" {
		return
	}
	if !mutatingFileTools[strings.ToLower(strings.TrimSpace(toolName))] {
		return
	}
	path := pathFromToolArgs(args)
	if path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(b.workingDir, path)
	}
	_ = b.checkpoints.Capture(sessionID, turnIndex, path)
}

// pathFromToolArgs extracts a file path from a tool call's args, checking the
// conventional "path" and "file_path" keys.
func pathFromToolArgs(args map[string]any) string {
	if args == nil {
		return ""
	}
	for _, k := range []string{"path", "file_path"} {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ListRollbackPoints returns one revert target per user message across the
// compaction chain (root ancestor → active tip), oldest first. Point IDs are
// "sessionID:eventIndex" so RollbackTo can re-activate the owning session even
// after a reload. Pre-compaction turns remain reachable because parent
// transcripts are never rewritten by compaction.
func (b *localAgentBackend) ListRollbackPoints(ctx context.Context) ([]backend.RollbackPoint, error) {
	b.mu.Lock()
	sessionID := b.sessionID
	b.mu.Unlock()
	if sessionID == "" {
		return nil, nil
	}

	// Walk root → … → tip so the picker shows the full history across restarts.
	chain := []string{sessionID}
	if b.fileStore != nil {
		chain = b.fileStore.AncestorChain(sessionID)
		if len(chain) == 0 {
			chain = []string{sessionID}
		}
	}

	var points []backend.RollbackPoint
	turnNumber := 0
	// Later sessions in the chain (descendants) contribute their full file
	// snapshot counts to earlier points' "files that would be restored".
	descendantFileTotals := make([]int, len(chain))
	if b.checkpoints != nil {
		for i := len(chain) - 1; i >= 0; i-- {
			n := b.checkpoints.FileCountFrom(chain[i], 0)
			if i+1 < len(chain) {
				n += descendantFileTotals[i+1]
			}
			descendantFileTotals[i] = n
		}
	}

	for ci, sid := range chain {
		resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{
			AppName:   codeAppName,
			UserID:    b.effectiveUserID(),
			SessionID: sid,
		})
		if err != nil || resp == nil || resp.Session == nil {
			continue
		}
		idx := -1
		for ev := range resp.Session.Events().All() {
			idx++
			if ev == nil || ev.LLMResponse.Content == nil {
				continue
			}
			if ev.LLMResponse.Content.Role != "user" {
				continue
			}
			text := firstUserText(ev.LLMResponse.Content.Parts)
			if text == "" {
				continue // skip tool-response / empty user events / summary shells
			}
			// Skip the synthetic compaction-summary seed at the start of a child
			// (authored as user/model with the "[Context Summary" marker).
			if strings.Contains(text, "[Context Summary") {
				continue
			}
			// Skip per-turn context injected by the runtime (plan instructions,
			// skills, tools metadata). These are user-role events but not
			// user-authored.
			if strings.HasPrefix(text, "[Astonish Per-Turn Context") {
				continue
			}
			turnNumber++
			label := deriveSessionTitle(text)
			ts := ""
			if !ev.Timestamp.IsZero() {
				ts = ev.Timestamp.Format("15:04:05")
			}
			fileCount := 0
			if b.checkpoints != nil {
				fileCount = b.checkpoints.FileCountFrom(sid, idx)
				// Plus every snapshot from later sessions in the chain.
				if ci+1 < len(chain) {
					fileCount += descendantFileTotals[ci+1]
				}
			}
			points = append(points, backend.RollbackPoint{
				ID:          fmt.Sprintf("%s:%d", sid, idx),
				Label:       label,
				MessageText: text,
				Timestamp:   ts,
				FileCount:   fileCount,
				TurnNumber:  turnNumber,
			})
		}
	}
	return points, nil
}

// firstUserText returns the first non-empty, non-thought text part authored by
// the user (skips function responses, which have no Text).
func firstUserText(parts []*genai.Part) string {
	for _, p := range parts {
		if p == nil {
			continue
		}
		if p.Text != "" && !p.Thought {
			return strings.TrimSpace(p.Text)
		}
	}
	return ""
}

// RollbackTo reverts the conversation and file changes to the point identified
// by pointID. Point IDs are "sessionID:eventIndex" (from ListRollbackPoints);
// a bare integer is still accepted for same-session rollbacks.
//
// Option A (compaction chain): if the point lives in an ancestor session,
// re-activate that ancestor (truncate it to the target), restore files for that
// session and every later child, then delete the later child sessions. Parent
// transcripts are never rewritten by compaction, so this works after reload.
func (b *localAgentBackend) RollbackTo(ctx context.Context, pointID string) ([]backend.HistoryEntry, error) {
	b.mu.Lock()
	activeID := b.sessionID
	b.mu.Unlock()
	if activeID == "" {
		return nil, fmt.Errorf("no active session")
	}

	ownerID, targetIdx, err := parseRollbackPointID(pointID, activeID)
	if err != nil {
		return nil, err
	}

	var rollback *codeRollbackIntent
	toDrop := []string{}
	if b.fileStore != nil {
		var release func()
		rollback, release, err = b.prepareCodeRollback(ctx, activeID, ownerID, targetIdx)
		if err != nil {
			return nil, err
		}
		defer release()
		for _, meta := range rollback.Descendants {
			toDrop = append(toDrop, meta.ID)
		}
	}

	// 1) Revert file changes: full restore of every later child, then owner from targetIdx.
	if b.checkpoints != nil {
		for i := len(toDrop) - 1; i >= 0; i-- {
			sid := toDrop[i]
			if _, err := b.checkpoints.RestoreTo(sid, 0); err != nil {
				return nil, fmt.Errorf("failed to restore files for compacted session %s: %w", sid, err)
			}
		}
		if _, err := b.checkpoints.RestoreTo(ownerID, targetIdx); err != nil {
			return nil, fmt.Errorf("failed to restore files: %w", err)
		}
	}

	// Permissions are explicit settings, not conversation history. Preserve the
	// latest choice (including revocation), never replay an earlier grant.
	var folderSettings agent.CodeSessionFolderSettings
	if rollback != nil {
		folderSettings = rollback.FolderSettings
	} else if b.result != nil && b.result.ChatAgent != nil {
		if err := b.hydrateCodeFolders(ctx, activeID); err != nil {
			return nil, err
		}
		p := b.result.ChatAgent.GetOrCreateAuthPolicy(activeID)
		folderSettings = p.CodeSessionFolders()
		p.RevokeCodePlanFullAccess()
	}
	// 2) Truncate the owning session to the events before the target message.
	if b.fileStore != nil {
		if _, err := b.fileStore.TruncateEvents(codeAppName, b.effectiveUserID(), ownerID, targetIdx); err != nil {
			return nil, fmt.Errorf("failed to truncate session: %w", err)
		}
		// TruncateEvents leaves cached state intact. History for this session
		// must use retained event snapshots, never the pre-rollback cache.
		b.mu.Lock()
		if b.planHistoryTruncated == nil {
			b.planHistoryTruncated = make(map[string]bool)
		}
		b.planHistoryTruncated[ownerID] = true
		b.mu.Unlock()
		// 3) Remove validated descendants and retire exact metadata bindings only.
		if err := b.finishCodeRollback(ctx, rollback); err != nil {
			return nil, err
		}
	}

	if b.result != nil && b.result.ChatAgent != nil {
		folderSettings.Generation++
		if err := b.persistCodeFolders(ctx, b.effectiveUserID(), ownerID, folderSettings); err != nil {
			return nil, fmt.Errorf("restore current folder permissions after rollback: %w", err)
		}
		b.folderPermissionMu.Lock()
		delete(b.folderPermissionPolicies, b.effectiveUserID()+"\x00"+ownerID)
		b.folderPermissionMu.Unlock()
		b.result.ChatAgent.GetOrCreateAuthPolicy(ownerID).RevokeCodePlanFullAccess()
		if err := b.hydrateCodeFolders(ctx, ownerID); err != nil {
			return nil, err
		}
	}
	if rollback != nil {
		if err := b.clearCodeRollback(rollback); err != nil {
			return nil, fmt.Errorf("clear rollback intent: %w", err)
		}
	}
	// 4) Re-activate the owning session and reset usage.
	ctxTokens := b.estimateContextTokens(ctx, ownerID)
	b.mu.Lock()
	b.sessionID = ownerID
	b.usage = nil
	b.contextTokens = ctxTokens
	b.mu.Unlock()

	// 5) Return the rebuilt history for the re-activated session.
	return b.loadHistory(ctx, ownerID)
}

// parseRollbackPointID parses "sessionID:eventIndex" or a bare event index
// (legacy / same-session form). When bare, ownerID defaults to activeID.
func parseRollbackPointID(pointID, activeID string) (ownerID string, targetIdx int, err error) {
	pointID = strings.TrimSpace(pointID)
	if pointID == "" {
		return "", 0, fmt.Errorf("invalid rollback point %q", pointID)
	}
	if i := strings.LastIndex(pointID, ":"); i >= 0 {
		ownerID = pointID[:i]
		idxStr := pointID[i+1:]
		targetIdx, err = strconv.Atoi(idxStr)
		if err != nil || targetIdx < 0 || ownerID == "" {
			return "", 0, fmt.Errorf("invalid rollback point %q", pointID)
		}
		return ownerID, targetIdx, nil
	}
	targetIdx, err = strconv.Atoi(pointID)
	if err != nil || targetIdx < 0 {
		return "", 0, fmt.Errorf("invalid rollback point %q", pointID)
	}
	return activeID, targetIdx, nil
}

// Verify localAgentBackend implements the optional rollback capability.
var _ backend.RollbackBackend = (*localAgentBackend)(nil)

// --- ProviderAdminBackend (code-mode local provider management) ---
// These methods let the /provider TUI overlay manage provider instances and
// persist them to the local config file (~/.config/astonish/config.yaml). They
// never touch a platform database — code mode is file-only by design.

// codeProviderTypes is the catalog of provider types offerable via /provider in
// code mode, with the fields each one needs. API keys are stored directly in
// config.yaml (plaintext) per the local-mode configuration model.
func codeProviderTypes() []backend.ProviderTypeInfo {
	apiKey := backend.ProviderField{Key: "api_key", Label: "API Key", Secret: true}
	return []backend.ProviderTypeInfo{
		{ID: "openai", DisplayName: provider.GetProviderDisplayName("openai"), Fields: []backend.ProviderField{apiKey}},
		{ID: "anthropic", DisplayName: provider.GetProviderDisplayName("anthropic"), Fields: []backend.ProviderField{apiKey}},
		{ID: "gemini", DisplayName: provider.GetProviderDisplayName("gemini"), Fields: []backend.ProviderField{apiKey}},
		{ID: "groq", DisplayName: provider.GetProviderDisplayName("groq"), Fields: []backend.ProviderField{apiKey}},
		{ID: "xai", DisplayName: provider.GetProviderDisplayName("xai"), Fields: []backend.ProviderField{apiKey}},
		{ID: "xai_oauth", DisplayName: provider.GetProviderDisplayName("xai_oauth"), Fields: []backend.ProviderField{
			{Key: "client_id", Label: "OAuth Client ID (auto-filled)", Default: "b1a00492-073a-47ea-816f-4c329264a828", Optional: true},
		}},
		{ID: "copilot_oauth", DisplayName: provider.GetProviderDisplayName("copilot_oauth"), Fields: []backend.ProviderField{
			{Key: "client_id", Label: "OAuth Client ID (auto-filled)", Default: copilot_oauth.DefaultClientID, Optional: true},
		}},
		{ID: "openrouter", DisplayName: provider.GetProviderDisplayName("openrouter"), Fields: []backend.ProviderField{apiKey}},
		{ID: "poe", DisplayName: provider.GetProviderDisplayName("poe"), Fields: []backend.ProviderField{apiKey}},
		{
			ID:          "sap_ai_core",
			DisplayName: provider.GetProviderDisplayName("sap_ai_core"),
			Fields: []backend.ProviderField{
				{Key: "client_id", Label: "Client ID"},
				{Key: "client_secret", Label: "Client Secret", Secret: true},
				{Key: "auth_url", Label: "Auth URL"},
				{Key: "base_url", Label: "Base URL"},
				{Key: "resource_group", Label: "Resource Group", Default: "default", Optional: true},
			},
		},
		{
			ID:          "litellm",
			DisplayName: provider.GetProviderDisplayName("litellm"),
			Fields: []backend.ProviderField{
				{Key: "base_url", Label: "Base URL", Default: "http://localhost:4000/v1"},
				apiKey,
			},
		},
		{
			ID:          "openai_compat",
			DisplayName: provider.GetProviderDisplayName("openai_compat"),
			Fields: []backend.ProviderField{
				{Key: "base_url", Label: "Base URL", Default: "https://api.openai.com/v1"},
				apiKey,
			},
		},
		{
			ID:          "opencode",
			DisplayName: provider.GetProviderDisplayName("opencode"),
			Fields:      []backend.ProviderField{apiKey},
		},
		{
			ID:          "ollama",
			DisplayName: provider.GetProviderDisplayName("ollama"),
			Fields: []backend.ProviderField{
				{Key: "base_url", Label: "Base URL", Default: "http://localhost:11434", Optional: true},
			},
		},
		{
			ID:          "lm_studio",
			DisplayName: provider.GetProviderDisplayName("lm_studio"),
			Fields: []backend.ProviderField{
				{Key: "base_url", Label: "Base URL", Default: "http://localhost:1234/v1", Optional: true},
			},
		},
	}
}

func (b *localAgentBackend) ProviderTypes() []backend.ProviderTypeInfo {
	return codeProviderTypes()
}

func (b *localAgentBackend) ListProviderInstances(ctx context.Context) ([]backend.ProviderInstance, error) {
	_ = ctx
	b.mu.Lock()
	defer b.mu.Unlock()
	// Code mode manages ONLY the local config.yaml providers. Platform
	// providers are intentionally never surfaced here: their credentials live
	// on the platform and must never transit to the local surface. Platform
	// runtime resolution stays entirely on the platform.
	out := make([]backend.ProviderInstance, 0, len(b.appConfig.Providers))
	if b.appConfig != nil {
		for name, inst := range b.appConfig.Providers {
			if name == "" || strings.HasPrefix(name, "__") {
				continue
			}
			out = append(out, backend.ProviderInstance{
				Name: name,
				Type: config.GetProviderType(name, inst),
			})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (b *localAgentBackend) AddProvider(ctx context.Context, name, typeID string, fields map[string]string) error {
	_ = ctx
	name = strings.TrimSpace(name)
	typeID = strings.TrimSpace(typeID)
	if name == "" {
		return fmt.Errorf("provider instance name is required")
	}
	if typeID == "" {
		return fmt.Errorf("provider type is required")
	}

	// Validate the type against the catalog and enforce required fields.
	var typeInfo *backend.ProviderTypeInfo
	for i := range codeProviderTypes() {
		if t := codeProviderTypes()[i]; t.ID == typeID {
			typeInfo = &t
			break
		}
	}
	if typeInfo == nil {
		return fmt.Errorf("unknown provider type %q", typeID)
	}

	inst := config.ProviderConfig{"type": typeID}
	for _, f := range typeInfo.Fields {
		val := strings.TrimSpace(fields[f.Key])
		if val == "" {
			if f.Optional {
				continue
			}
			return fmt.Errorf("%s is required for %s", f.Label, typeInfo.DisplayName)
		}
		inst[f.Key] = val
	}

	// Copy extra fields that are not catalog inputs (e.g. OAuth tokens
	// obtained by the TUI two-phase device-code flow).
	for k, v := range fields {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k == "" || k == "type" || v == "" {
			continue
		}
		if _, exists := inst[k]; exists {
			continue
		}
		inst[k] = v
	}

	// For xai_oauth, run the device-code flow unless the caller already
	// obtained tokens (the TUI two-phase path passes them in fields).
	if typeID == "xai_oauth" && inst["access_token"] == "" {
		if err := b.runXAIOAuthFlow(inst); err != nil {
			return fmt.Errorf("xAI OAuth authentication failed: %w", err)
		}
	}

	// For copilot_oauth, run the GitHub device-code flow unless the caller
	// already obtained a github_token (the TUI two-phase path passes it in fields).
	if typeID == "copilot_oauth" && inst["github_token"] == "" {
		if err := b.runCopilotOAuthFlow(inst); err != nil {
			return fmt.Errorf("Copilot OAuth authentication failed: %w", err)
		}
	}

	b.mu.Lock()
	if b.appConfig.Providers == nil {
		b.appConfig.Providers = make(map[string]config.ProviderConfig)
	}
	b.appConfig.Providers[name] = inst
	b.mu.Unlock()

	var accessToken, refreshToken, expiresAt string
	if typeID == "xai_oauth" && b.result != nil && b.result.CredentialStore != nil {
		accessToken, refreshToken, expiresAt = inst["access_token"], inst["refresh_token"], inst["expires_at"]
		if err := b.result.CredentialStore.SetSecretBatch(map[string]string{
			"provider." + name + ".access_token":  accessToken,
			"provider." + name + ".refresh_token": refreshToken,
			"provider." + name + ".expires_at":    expiresAt,
		}); err != nil {
			b.mu.Lock()
			delete(b.appConfig.Providers, name)
			b.mu.Unlock()
			return fmt.Errorf("failed to save OAuth credentials: %w", err)
		}
		delete(inst, "access_token")
		delete(inst, "refresh_token")
		delete(inst, "expires_at")
	}

	var githubToken string
	if typeID == "copilot_oauth" && b.result != nil && b.result.CredentialStore != nil {
		githubToken = inst["github_token"]
		if err := b.result.CredentialStore.SetSecretBatch(map[string]string{
			"provider." + name + ".github_token": githubToken,
		}); err != nil {
			b.mu.Lock()
			delete(b.appConfig.Providers, name)
			b.mu.Unlock()
			return fmt.Errorf("failed to save Copilot OAuth credentials: %w", err)
		}
		delete(inst, "github_token")
	}

	if err := b.saveAppConfig(); err != nil {
		// Roll back the in-memory change so state matches disk.
		b.mu.Lock()
		delete(b.appConfig.Providers, name)
		b.mu.Unlock()
		return fmt.Errorf("failed to save config: %w", err)
	}
	if accessToken != "" {
		inst["access_token"] = accessToken
	}
	if refreshToken != "" {
		inst["refresh_token"] = refreshToken
	}
	if expiresAt != "" {
		inst["expires_at"] = expiresAt
	}
	if githubToken != "" {
		inst["github_token"] = githubToken
	}
	return nil
}

// runXAIOAuthFlow performs the OAuth 2.0 Device Authorization Grant (RFC 8628)
// for xAI, obtaining access and refresh tokens and storing them in the provider config.
func (b *localAgentBackend) runXAIOAuthFlow(inst config.ProviderConfig) error {
	pending, err := b.StartXAIOAuth(context.Background(), inst["client_id"])
	if err != nil {
		return err
	}
	if inst["client_id"] == "" {
		inst["client_id"] = pending.ClientID
	}
	fmt.Fprintf(os.Stderr, "\n🔐 xAI OAuth: authorize in your browser\n   Code: %s\n   URL:  %s\n\n", pending.UserCode, pending.VerificationURL)
	tokens, err := b.WaitXAIOAuth(context.Background(), *pending)
	if err != nil {
		return err
	}
	for k, v := range tokens {
		inst[k] = v
	}
	return nil
}

// StartXAIOAuth requests a device code and opens the verification URL.
func (b *localAgentBackend) StartXAIOAuth(ctx context.Context, clientID string) (*backend.XAIOAuthPending, error) {
	if clientID == "" {
		clientID = xai_oauth.DefaultClientID
	}
	dcResp, err := xai_oauth.RequestDeviceCode(ctx, clientID)
	if err != nil {
		return nil, fmt.Errorf("failed to request device code: %w", err)
	}
	verifyURL := dcResp.VerificationURIComplete
	if verifyURL == "" {
		verifyURL = dcResp.VerificationURI
	}
	_ = openBrowser(verifyURL)
	// Do not write the user code to stderr/slog here: the TUI owns the
	// alt screen and displays UserCode/VerificationURL in the overlay.
	// Non-TUI callers (setup wizard / AddProvider) print after this returns.
	return &backend.XAIOAuthPending{
		ClientID:        clientID,
		DeviceCode:      dcResp.DeviceCode,
		UserCode:        dcResp.UserCode,
		VerificationURL: verifyURL,
		Interval:        dcResp.Interval,
	}, nil
}

// WaitXAIOAuth polls until the user approves the device authorization.
func (b *localAgentBackend) WaitXAIOAuth(ctx context.Context, pending backend.XAIOAuthPending) (map[string]string, error) {
	tokenResp, err := xai_oauth.PollForToken(ctx, pending.ClientID, pending.DeviceCode, pending.Interval)
	if err != nil {
		return nil, fmt.Errorf("visit %s and enter code %s — %w", pending.VerificationURL, pending.UserCode, err)
	}
	expiresAt := time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second)
	return map[string]string{
		"client_id":     pending.ClientID,
		"access_token":  tokenResp.AccessToken,
		"refresh_token": tokenResp.RefreshToken,
		"expires_at":    expiresAt.Format(time.RFC3339),
	}, nil
}

// runCopilotOAuthFlow performs the GitHub device-code OAuth flow for Copilot,
// obtaining a GitHub token and storing it in the provider config.
func (b *localAgentBackend) runCopilotOAuthFlow(inst config.ProviderConfig) error {
	pending, err := b.StartCopilotOAuth(context.Background(), inst["client_id"])
	if err != nil {
		return err
	}
	if inst["client_id"] == "" {
		inst["client_id"] = pending.ClientID
	}
	fmt.Fprintf(os.Stderr, "\n🔐 GitHub Copilot OAuth: authorize in your browser\n   Code: %s\n   URL:  %s\n\n", pending.UserCode, pending.VerificationURL)
	tokens, err := b.WaitCopilotOAuth(context.Background(), *pending)
	if err != nil {
		return err
	}
	for k, v := range tokens {
		inst[k] = v
	}
	return nil
}

// StartCopilotOAuth requests a device code and opens the verification URL.
func (b *localAgentBackend) StartCopilotOAuth(ctx context.Context, clientID string) (*backend.CopilotOAuthPending, error) {
	if clientID == "" {
		clientID = copilot_oauth.DefaultClientID
	}
	dcResp, err := copilot_oauth.RequestDeviceCode(ctx, clientID)
	if err != nil {
		return nil, fmt.Errorf("failed to request device code: %w", err)
	}
	verifyURL := dcResp.VerificationURI
	_ = openBrowser(verifyURL)
	return &backend.CopilotOAuthPending{
		ClientID:        clientID,
		DeviceCode:      dcResp.DeviceCode,
		UserCode:        dcResp.UserCode,
		VerificationURL: verifyURL,
		Interval:        dcResp.Interval,
	}, nil
}

// WaitCopilotOAuth polls until the user approves the device authorization.
func (b *localAgentBackend) WaitCopilotOAuth(ctx context.Context, pending backend.CopilotOAuthPending) (map[string]string, error) {
	tokenResp, err := copilot_oauth.PollForToken(ctx, pending.ClientID, pending.DeviceCode, pending.Interval)
	if err != nil {
		return nil, fmt.Errorf("visit %s and enter code %s — %w", pending.VerificationURL, pending.UserCode, err)
	}
	return map[string]string{
		"client_id":    pending.ClientID,
		"github_token": tokenResp.AccessToken,
	}, nil
}

// openBrowser attempts to open a URL in the user's default browser.
func openBrowser(url string) error {
	var cmd string
	var args []string

	switch {
	case fileExists("/usr/bin/open"): // macOS
		cmd = "open"
		args = []string{url}
	case fileExists("/usr/bin/xdg-open"): // Linux
		cmd = "xdg-open"
		args = []string{url}
	default:
		return fmt.Errorf("no browser opener found")
	}

	return exec.Command(cmd, args...).Start()
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (b *localAgentBackend) RemoveProvider(ctx context.Context, name string) error {
	_ = ctx
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("provider instance name is required")
	}

	b.mu.Lock()
	if b.appConfig == nil || b.appConfig.Providers[name] == nil {
		b.mu.Unlock()
		return fmt.Errorf("provider %q is not configured", name)
	}
	removed := b.appConfig.Providers[name]
	delete(b.appConfig.Providers, name)
	// If this instance was the configured default, clear the default so we
	// don't point at a provider that no longer exists.
	if b.appConfig.General.DefaultProvider == name {
		b.appConfig.General.DefaultProvider = ""
		b.appConfig.General.DefaultModel = ""
	}
	b.mu.Unlock()

	if err := b.saveAppConfig(); err != nil {
		b.mu.Lock()
		b.appConfig.Providers[name] = removed
		b.mu.Unlock()
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

// Verify localAgentBackend implements the optional provider-admin capability.
var _ backend.ProviderAdminBackend = (*localAgentBackend)(nil)
var _ backend.XAIOAuthBackend = (*localAgentBackend)(nil)

// --- WebSearchAdminBackend (code-mode local web search configuration) ---
// These methods let the /websearch TUI overlay configure web search providers
// and persist them to the local config file (~/.config/astonish/config.yaml).
// After configuration, the user starts a /new session for the tools to load.

// Verify localAgentBackend implements the optional web-search-admin capability.
var _ backend.WebSearchAdminBackend = (*localAgentBackend)(nil)

func (b *localAgentBackend) ListWebSearchProviders(ctx context.Context) ([]backend.WebSearchProvider, error) {
	_ = ctx
	b.mu.Lock()
	activeRef := ""
	if b.appConfig != nil {
		activeRef = b.appConfig.General.WebSearchTool
	}
	perplexityConfigured := b.appConfig != nil &&
		b.appConfig.PerplexityWebSearch.Provider != "" &&
		b.appConfig.PerplexityWebSearch.Model != ""
	b.mu.Unlock()

	servers := config.GetStandardServers()
	out := make([]backend.WebSearchProvider, 0, len(servers))
	for _, srv := range servers {
		if srv.Category != "web" {
			continue
		}
		installed := false
		if srv.Kind == "model" && srv.ID == "perplexity" {
			installed = perplexityConfigured
		} else {
			installed = config.IsStandardServerInstalled(srv.ID)
		}
		active := activeRef != "" && strings.HasPrefix(activeRef, srv.ID+":")
		out = append(out, backend.WebSearchProvider{
			ID:          srv.ID,
			DisplayName: srv.DisplayName,
			Description: srv.Description,
			Kind:        srv.Kind,
			Installed:   installed,
			Active:      active,
			RequiresKey: len(srv.EnvVars) > 0,
		})
	}
	return out, nil
}

func (b *localAgentBackend) GetActiveWebSearch(ctx context.Context) (string, error) {
	_ = ctx
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.appConfig == nil {
		return "", nil
	}
	return b.appConfig.General.WebSearchTool, nil
}

func (b *localAgentBackend) InstallWebSearch(ctx context.Context, serverID, apiKey string) error {
	_ = ctx
	serverID = strings.TrimSpace(serverID)
	apiKey = strings.TrimSpace(apiKey)
	if serverID == "" {
		return fmt.Errorf("server ID is required")
	}

	srv := config.GetStandardServer(serverID)
	if srv == nil {
		return fmt.Errorf("unknown web search server: %s", serverID)
	}
	if srv.Kind == "model" {
		return fmt.Errorf("use ConfigurePerplexityWebSearch for model-backed providers")
	}

	// Build env values from the API key. Standard servers have a single key env var.
	envValues := make(map[string]string)
	if len(srv.EnvVars) > 0 {
		ev := srv.EnvVars[0]
		if ev.Required && apiKey == "" {
			return fmt.Errorf("%s is required", ev.Name)
		}
		envValues[ev.Name] = apiKey
	}

	// Try credential store first, fall back to config.yaml.
	storeKeyInConfig := true
	if b.result.CredentialStore != nil && apiKey != "" {
		storeKey := "web_servers." + serverID + ".api_key"
		if err := b.result.CredentialStore.SetSecret(storeKey, apiKey); err == nil {
			storeKeyInConfig = false
		}
	}

	if err := config.InstallStandardServer(serverID, envValues, storeKeyInConfig); err != nil {
		return fmt.Errorf("failed to install %s: %w", srv.DisplayName, err)
	}

	// Refresh in-memory config to reflect the change.
	b.mu.Lock()
	if b.appConfig.WebServers == nil {
		b.appConfig.WebServers = make(map[string]config.WebServerConfig)
	}
	ws := config.WebServerConfig{}
	if storeKeyInConfig {
		ws.APIKey = apiKey
	}
	b.appConfig.WebServers[serverID] = ws
	if srv.WebSearchTool != "" {
		b.appConfig.General.WebSearchTool = srv.WebSearchTool
	}
	if srv.WebExtractTool != "" {
		b.appConfig.General.WebExtractTool = srv.WebExtractTool
	}
	b.needsRebuild = true
	b.mu.Unlock()

	return nil
}

func (b *localAgentBackend) ConfigurePerplexityWebSearch(ctx context.Context, providerName, modelName string) error {
	_ = ctx
	providerName = strings.TrimSpace(providerName)
	modelName = strings.TrimSpace(modelName)
	if providerName == "" || modelName == "" {
		return fmt.Errorf("provider and model are required")
	}

	// Validate the model looks like a Perplexity/Sonar model.
	m := strings.ToLower(modelName)
	if !strings.Contains(m, "perplexity") && !strings.Contains(m, "sonar") && !strings.Contains(m, "pplx") {
		return fmt.Errorf("selected model must contain perplexity, sonar, or pplx")
	}

	b.mu.Lock()
	b.appConfig.PerplexityWebSearch = config.PerplexityWebSearchConfig{
		Provider:          providerName,
		Model:             modelName,
		SearchContextSize: "medium",
		MaxResults:        5,
	}
	b.appConfig.General.WebSearchTool = "perplexity:perplexity_web_search"
	b.needsRebuild = true
	b.mu.Unlock()

	if err := b.saveAppConfig(); err != nil {
		// Roll back in-memory.
		b.mu.Lock()
		b.appConfig.PerplexityWebSearch = config.PerplexityWebSearchConfig{}
		b.appConfig.General.WebSearchTool = ""
		b.mu.Unlock()
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func (b *localAgentBackend) ListPerplexityOptions(ctx context.Context) ([]backend.PerplexityOption, error) {
	b.mu.Lock()
	appCfg := b.appConfig
	b.mu.Unlock()

	if appCfg == nil || len(appCfg.Providers) == 0 {
		return nil, nil
	}

	var opts []backend.PerplexityOption
	for name := range appCfg.Providers {
		models, err := provider.ListModelsForProvider(ctx, name, appCfg)
		if err != nil {
			continue
		}
		var filtered []string
		for _, model := range models {
			ml := strings.ToLower(model)
			if strings.Contains(ml, "perplexity") || strings.Contains(ml, "sonar") || strings.Contains(ml, "pplx") {
				filtered = append(filtered, model)
			}
		}
		if len(filtered) > 0 {
			sort.Strings(filtered)
			opts = append(opts, backend.PerplexityOption{
				Provider: name,
				Models:   filtered,
			})
		}
	}
	sort.Slice(opts, func(i, j int) bool { return opts[i].Provider < opts[j].Provider })
	return opts, nil
}

func (b *localAgentBackend) ClearWebSearch(ctx context.Context) error {
	_ = ctx
	b.mu.Lock()
	b.appConfig.General.WebSearchTool = ""
	b.appConfig.General.WebExtractTool = ""
	b.appConfig.PerplexityWebSearch = config.PerplexityWebSearchConfig{}
	b.needsRebuild = true
	b.mu.Unlock()

	if err := b.saveAppConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

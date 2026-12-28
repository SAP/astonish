package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// --- Full Config API types ---

// FullConfigResponse is the response for GET /api/settings/full.
type FullConfigResponse struct {
	Chat          config.ChatConfig          `json:"chat"`
	Sessions      SessionsResponse           `json:"sessions"`
	Memory        MemoryResponse             `json:"memory"`
	Daemon        config.DaemonConfig        `json:"daemon"`
	Channels      ChannelsResponse           `json:"channels"`
	Scheduler     SchedulerResponse          `json:"scheduler"`
	Browser       config.BrowserAppConfig    `json:"browser"`
	SubAgents     SubAgentsResponse          `json:"sub_agents"`
	Skills        SkillsResponse             `json:"skills"`
	AgentIdentity config.AgentIdentityConfig `json:"agent_identity"`
	Sandbox       SandboxResponse            `json:"sandbox"`
}

// SessionsResponse wraps SessionConfig with resolved defaults for the UI.
type SessionsResponse struct {
	Storage    string             `json:"storage"`
	BaseDir    string             `json:"base_dir"`
	Compaction CompactionResponse `json:"compaction"`
	Cleanup    CleanupResponse    `json:"cleanup"`
}

// CompactionResponse wraps CompactionConfig with resolved booleans.
type CompactionResponse struct {
	Enabled        bool    `json:"enabled"`
	Threshold      float64 `json:"threshold"`
	PreserveRecent int     `json:"preserve_recent"`
}

// CleanupResponse wraps SessionCleanupConfig with resolved defaults.
type CleanupResponse struct {
	MaxAgeDays int `json:"max_age_days"`
}

// MemoryResponse wraps MemoryConfig with resolved defaults.
type MemoryResponse struct {
	Enabled   bool                  `json:"enabled"`
	MemoryDir string                `json:"memory_dir"`
	VectorDir string                `json:"vector_dir"`
	Embedding EmbeddingResponse     `json:"embedding"`
	Chunking  config.ChunkingConfig `json:"chunking"`
	Search    config.SearchConfig   `json:"search"`
	Sync      SyncResponse          `json:"sync"`
}

// EmbeddingResponse wraps EmbeddingConfig with secret masking.
type EmbeddingResponse struct {
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	BaseURL        string `json:"base_url"`
	APIKey         string `json:"api_key"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

// SyncResponse wraps SyncConfig with resolved boolean.
type SyncResponse struct {
	Watch      bool `json:"watch"`
	DebounceMs int  `json:"debounce_ms"`
}

// ChannelsResponse wraps ChannelsConfig with resolved booleans and masked secrets.
type ChannelsResponse struct {
	Enabled  bool             `json:"enabled"`
	Telegram TelegramResponse `json:"telegram"`
	Email    EmailResponse    `json:"email"`
}

// TelegramResponse wraps TelegramConfig with resolved boolean and masked token.
type TelegramResponse struct {
	Enabled   bool     `json:"enabled"`
	BotToken  string   `json:"bot_token"`
	AllowFrom []string `json:"allow_from"`
}

// EmailResponse wraps EmailConfig with resolved booleans and masked password.
type EmailResponse struct {
	Enabled      bool     `json:"enabled"`
	Provider     string   `json:"provider"`
	IMAPServer   string   `json:"imap_server"`
	SMTPServer   string   `json:"smtp_server"`
	Address      string   `json:"address"`
	Username     string   `json:"username"`
	Password     string   `json:"password"`
	PollInterval int      `json:"poll_interval"`
	AllowFrom    []string `json:"allow_from"`
	Folder       string   `json:"folder"`
	MarkRead     bool     `json:"mark_read"`
	MaxBodyChars int      `json:"max_body_chars"`
}

// SchedulerResponse wraps SchedulerConfig with resolved boolean.
type SchedulerResponse struct {
	Enabled bool `json:"enabled"`
}

// SubAgentsResponse wraps SubAgentAppConfig with resolved defaults.
type SubAgentsResponse struct {
	Enabled                  bool `json:"enabled"`
	MaxDepth                 int  `json:"max_depth"`
	MaxConcurrent            int  `json:"max_concurrent"`
	ProgressCheckIntervalSec int  `json:"progress_check_interval_sec"`
	MaxTaskDurationSec       int  `json:"max_task_duration_sec"`
	ToolTimeoutSec           int  `json:"tool_timeout_sec"`
}

// SkillsResponse wraps SkillsConfig with resolved defaults.
type SkillsResponse struct {
	Enabled   bool     `json:"enabled"`
	UserDir   string   `json:"user_dir"`
	ExtraDirs []string `json:"extra_dirs"`
	Allowlist []string `json:"allowlist"`
}

// SandboxResponse wraps SandboxConfig with resolved defaults for the UI.
type SandboxResponse struct {
	Enabled   bool   `json:"enabled"`
	Memory    string `json:"memory"`
	CPU       int    `json:"cpu"`
	Processes int    `json:"processes"`
}

// --- Update request types ---

// FullConfigUpdateRequest is the request for PUT /api/settings/full.
// Only non-nil sections are updated (partial patch).
type FullConfigUpdateRequest struct {
	Chat          *ChatUpdateRequest      `json:"chat,omitempty"`
	Sessions      *SessionsUpdateRequest  `json:"sessions,omitempty"`
	Memory        *MemoryUpdateRequest    `json:"memory,omitempty"`
	Daemon        *DaemonUpdateRequest    `json:"daemon,omitempty"`
	Channels      *ChannelsUpdateRequest  `json:"channels,omitempty"`
	Scheduler     *SchedulerUpdateRequest `json:"scheduler,omitempty"`
	Browser       *BrowserUpdateRequest   `json:"browser,omitempty"`
	SubAgents     *SubAgentsUpdateRequest `json:"sub_agents,omitempty"`
	Skills        *SkillsUpdateRequest    `json:"skills,omitempty"`
	AgentIdentity *IdentityUpdateRequest  `json:"agent_identity,omitempty"`
	Sandbox       *SandboxUpdateRequest   `json:"sandbox,omitempty"`
}

// ChatUpdateRequest for updating chat settings.
type ChatUpdateRequest struct {
	SystemPrompt                       string `json:"system_prompt"`
	MaxToolCalls                       int    `json:"max_tool_calls"`
	MaxTools                           int    `json:"max_tools"`
	AutoApprove                        bool   `json:"auto_approve"`
	WorkspaceDir                       string `json:"workspace_dir"`
	FlowSaveDir                        string `json:"flow_save_dir"`
	PreProviderRetrievalTimeoutSeconds int    `json:"pre_provider_retrieval_timeout_seconds"`
}

// SessionsUpdateRequest for updating session settings.
type SessionsUpdateRequest struct {
	Storage    string                  `json:"storage"`
	BaseDir    string                  `json:"base_dir"`
	Compaction CompactionUpdateRequest `json:"compaction"`
	Cleanup    CleanupUpdateRequest    `json:"cleanup"`
}

// CompactionUpdateRequest for updating compaction settings.
type CompactionUpdateRequest struct {
	Enabled        bool    `json:"enabled"`
	Threshold      float64 `json:"threshold"`
	PreserveRecent int     `json:"preserve_recent"`
}

// CleanupUpdateRequest for updating session cleanup settings.
type CleanupUpdateRequest struct {
	MaxAgeDays int `json:"max_age_days"`
}

// MemoryUpdateRequest for updating memory settings.
type MemoryUpdateRequest struct {
	Enabled   bool                   `json:"enabled"`
	MemoryDir string                 `json:"memory_dir"`
	VectorDir string                 `json:"vector_dir"`
	Embedding EmbeddingUpdateRequest `json:"embedding"`
	Chunking  config.ChunkingConfig  `json:"chunking"`
	Search    config.SearchConfig    `json:"search"`
	Sync      SyncUpdateRequest      `json:"sync"`
}

// EmbeddingUpdateRequest for updating embedding settings.
type EmbeddingUpdateRequest struct {
	Provider       *string `json:"provider"`
	Model          string  `json:"model"`
	BaseURL        *string `json:"base_url"`
	APIKey         *string `json:"api_key"`
	TimeoutSeconds int     `json:"timeout_seconds"`
}

// SyncUpdateRequest for updating sync settings.
type SyncUpdateRequest struct {
	Watch      bool `json:"watch"`
	DebounceMs int  `json:"debounce_ms"`
}

// DaemonUpdateRequest for updating daemon settings.
type DaemonUpdateRequest struct {
	Port   int               `json:"port"`
	LogDir string            `json:"log_dir"`
	Auth   AuthUpdateRequest `json:"auth"`
}

// AuthUpdateRequest for updating auth settings.
type AuthUpdateRequest struct {
	Disabled       bool `json:"disabled"`
	SessionTTLDays int  `json:"session_ttl_days"`
}

// ChannelsUpdateRequest for updating channel settings.
type ChannelsUpdateRequest struct {
	Enabled  bool                  `json:"enabled"`
	Telegram TelegramUpdateRequest `json:"telegram"`
	Email    EmailUpdateRequest    `json:"email"`
}

// TelegramUpdateRequest for updating Telegram settings.
type TelegramUpdateRequest struct {
	Enabled   bool     `json:"enabled"`
	BotToken  string   `json:"bot_token"`
	AllowFrom []string `json:"allow_from"`
}

// EmailUpdateRequest for updating email settings.
type EmailUpdateRequest struct {
	Enabled      bool     `json:"enabled"`
	Provider     string   `json:"provider"`
	IMAPServer   string   `json:"imap_server"`
	SMTPServer   string   `json:"smtp_server"`
	Address      string   `json:"address"`
	Username     string   `json:"username"`
	Password     string   `json:"password"`
	PollInterval int      `json:"poll_interval"`
	AllowFrom    []string `json:"allow_from"`
	Folder       string   `json:"folder"`
	MarkRead     bool     `json:"mark_read"`
	MaxBodyChars int      `json:"max_body_chars"`
}

// SchedulerUpdateRequest for updating scheduler settings.
type SchedulerUpdateRequest struct {
	Enabled bool `json:"enabled"`
}

// BrowserUpdateRequest for updating browser settings.
type BrowserUpdateRequest struct {
	Headless           *bool   `json:"headless"`
	ViewportWidth      int     `json:"viewport_width"`
	ViewportHeight     int     `json:"viewport_height"`
	NoSandbox          *bool   `json:"no_sandbox"`
	ChromePath         string  `json:"chrome_path"`
	UserDataDir        string  `json:"user_data_dir"`
	NavigationTimeout  int     `json:"navigation_timeout"`
	Proxy              *string `json:"proxy"`
	RemoteCDPURL       *string `json:"remote_cdp_url"`
	HandoffBindAddress string  `json:"handoff_bind_address"`
	HandoffPort        int     `json:"handoff_port"`
}

// SubAgentsUpdateRequest for updating sub-agent settings.
type SubAgentsUpdateRequest struct {
	Enabled                  bool `json:"enabled"`
	MaxDepth                 int  `json:"max_depth"`
	MaxConcurrent            int  `json:"max_concurrent"`
	ProgressCheckIntervalSec int  `json:"progress_check_interval_sec"`
	MaxTaskDurationSec       int  `json:"max_task_duration_sec"`
	ToolTimeoutSec           int  `json:"tool_timeout_sec"`
}

// SkillsUpdateRequest for updating skills settings.
type SkillsUpdateRequest struct {
	Enabled   bool     `json:"enabled"`
	UserDir   string   `json:"user_dir"`
	ExtraDirs []string `json:"extra_dirs"`
	Allowlist []string `json:"allowlist"`
}

// IdentityUpdateRequest for updating agent identity settings.
type IdentityUpdateRequest struct {
	Name     string `json:"name"`
	Username string `json:"username"`
	Email    string `json:"email"`
	Bio      string `json:"bio"`
	Website  string `json:"website"`
	Locale   string `json:"locale"`
	Timezone string `json:"timezone"`
}

// SandboxUpdateRequest for updating sandbox settings.
type SandboxUpdateRequest struct {
	Enabled   bool   `json:"enabled"`
	Memory    string `json:"memory,omitempty"`
	CPU       int    `json:"cpu,omitempty"`
	Processes int    `json:"processes,omitempty"`
}

// --- Handlers ---

// GetFullConfigHandler handles GET /api/settings/full
func GetFullConfigHandler(w http.ResponseWriter, r *http.Request) {
	cfg := effectiveAppConfig(r)

	store := getAPICredentialStore()
	chat := cfg.Chat
	chat.PreProviderRetrievalTimeoutSeconds = int(chat.PreProviderRetrievalTimeout() / time.Second)
	// Redact response copies only; trusted runtime configuration keeps its secrets.
	browser := cfg.Browser
	browser.Proxy = redactBrowserURL(browser.Proxy)
	browser.RemoteCDPURL = redactBrowserURL(browser.RemoteCDPURL)
	browser.KasmVNCPassword = maskSecret(browser.KasmVNCPassword)

	resp := FullConfigResponse{
		Chat: chat,
		Sessions: SessionsResponse{
			Storage: cfg.Sessions.Storage,
			BaseDir: cfg.Sessions.BaseDir,
			Compaction: CompactionResponse{
				Enabled:        cfg.Sessions.Compaction.IsCompactionEnabled(),
				Threshold:      cfg.Sessions.Compaction.GetThreshold(),
				PreserveRecent: cfg.Sessions.Compaction.GetPreserveRecent(),
			},
			Cleanup: CleanupResponse{
				MaxAgeDays: cfg.Sessions.Cleanup.EffectiveMaxAgeDays(),
			},
		},
		Memory: MemoryResponse{
			Enabled:   cfg.Memory.IsMemoryEnabled(),
			MemoryDir: cfg.Memory.MemoryDir,
			VectorDir: cfg.Memory.VectorDir,
			Embedding: EmbeddingResponse{
				Provider:       cfg.Memory.Embedding.Provider,
				Model:          cfg.Memory.Embedding.Model,
				BaseURL:        redactBrowserURL(cfg.Memory.Embedding.BaseURL),
				APIKey:         maskSecret(cfg.Memory.Embedding.APIKey),
				TimeoutSeconds: int(cfg.Memory.Embedding.Timeout() / time.Second),
			},
			Chunking: cfg.Memory.Chunking,
			Search:   cfg.Memory.Search,
			Sync: SyncResponse{
				Watch:      cfg.Memory.IsWatchEnabled(),
				DebounceMs: cfg.Memory.Sync.DebounceMs,
			},
		},
		Daemon: cfg.Daemon,
		Channels: ChannelsResponse{
			Enabled: cfg.Channels.IsChannelsEnabled(),
			Telegram: TelegramResponse{
				Enabled:   cfg.Channels.Telegram.IsTelegramEnabled(),
				BotToken:  maskSecret(resolveTelegramToken(cfg, store)),
				AllowFrom: cfg.Channels.Telegram.AllowFrom,
			},
			Email: EmailResponse{
				Enabled:      cfg.Channels.Email.IsEmailEnabled(),
				Provider:     cfg.Channels.Email.Provider,
				IMAPServer:   cfg.Channels.Email.IMAPServer,
				SMTPServer:   cfg.Channels.Email.SMTPServer,
				Address:      cfg.Channels.Email.Address,
				Username:     cfg.Channels.Email.Username,
				Password:     maskSecret(resolveEmailPassword(cfg, store)),
				PollInterval: cfg.Channels.Email.GetPollInterval(),
				AllowFrom:    cfg.Channels.Email.AllowFrom,
				Folder:       cfg.Channels.Email.Folder,
				MarkRead:     cfg.Channels.Email.IsMarkRead(),
				MaxBodyChars: cfg.Channels.Email.MaxBodyChars,
			},
		},
		Scheduler: SchedulerResponse{
			Enabled: cfg.Scheduler.IsSchedulerEnabled(),
		},
		Browser: browser,
		SubAgents: SubAgentsResponse{
			Enabled:                  cfg.SubAgents.IsSubAgentsEnabled(),
			MaxDepth:                 resolveIntDefault(cfg.SubAgents.MaxDepth, 2),
			MaxConcurrent:            resolveIntDefault(cfg.SubAgents.MaxConcurrent, 5),
			ProgressCheckIntervalSec: resolveIntDefault(cfg.SubAgents.ProgressCheckIntervalSec, 600),
			MaxTaskDurationSec:       resolveIntDefault(cfg.SubAgents.MaxTaskDurationSec, 5400),
			ToolTimeoutSec:           resolveIntDefault(cfg.SubAgents.ToolTimeoutSec, 1800),
		},
		Skills: SkillsResponse{
			Enabled:   cfg.Skills.IsSkillsEnabled(),
			UserDir:   cfg.Skills.GetUserSkillsDir(),
			ExtraDirs: cfg.Skills.ExtraDirs,
			Allowlist: cfg.Skills.Allowlist,
		},
		AgentIdentity: cfg.AgentIdentity,
		Sandbox:       buildSandboxResponse(cfg),
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// UpdateFullConfigHandler handles PUT /api/settings/full
func UpdateFullConfigHandler(w http.ResponseWriter, r *http.Request) {
	// Deployment-wide configuration is platform authority, even on loopback.
	// Explicit non-platform local mode remains unchanged.
	if svc := store.FromRequest(r); svc != nil && svc.Mode == store.ModePlatform {
		if RequirePlatformAdmin(w, r) == nil {
			return
		}
	}

	var req FullConfigUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	cfg, err := config.LoadAppConfig()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Failed to load config: "+err.Error())
		return
	}

	store := getAPICredentialStore()
	_ = store // may be used by other sections (scheduler, browser, etc.)
	needsRestart := false

	if req.Chat != nil {
		cfg.Chat = config.ChatConfig{
			SystemPrompt:                       req.Chat.SystemPrompt,
			MaxToolCalls:                       req.Chat.MaxToolCalls,
			MaxTools:                           req.Chat.MaxTools,
			AutoApprove:                        req.Chat.AutoApprove,
			WorkspaceDir:                       req.Chat.WorkspaceDir,
			FlowSaveDir:                        req.Chat.FlowSaveDir,
			PreProviderRetrievalTimeoutSeconds: req.Chat.PreProviderRetrievalTimeoutSeconds,
		}
	}

	if req.Sessions != nil {
		enabled := req.Sessions.Compaction.Enabled
		maxAge := req.Sessions.Cleanup.MaxAgeDays
		cfg.Sessions = config.SessionConfig{
			Storage: req.Sessions.Storage,
			BaseDir: req.Sessions.BaseDir,
			Compaction: config.CompactionConfig{
				Enabled:        &enabled,
				Threshold:      req.Sessions.Compaction.Threshold,
				PreserveRecent: req.Sessions.Compaction.PreserveRecent,
			},
			Cleanup: config.SessionCleanupConfig{
				MaxAgeDays: &maxAge,
			},
		}
	}

	if req.Memory != nil {
		memEnabled := req.Memory.Enabled
		watchEnabled := req.Memory.Sync.Watch
		provider := fullConfigString(req.Memory.Embedding.Provider, cfg.Memory.Embedding.Provider)
		// base_url is redacted in the GET response when it embeds credentials, so
		// accept only the exact masked view (round-trips to the stored URL) or a
		// fresh explicit URL; a mismatched placeholder is rejected.
		baseURL, err := restoreBrowserURL(req.Memory.Embedding.BaseURL, cfg.Memory.Embedding.BaseURL)
		if err != nil {
			respondError(w, http.StatusBadRequest, "Invalid embedding base URL: "+err.Error())
			return
		}
		apiKey := fullConfigString(req.Memory.Embedding.APIKey, cfg.Memory.Embedding.APIKey)
		preserving := req.Memory.Embedding.APIKey == nil || isMaskedValue(apiKey)
		if isMaskedValue(apiKey) {
			if cfg.Memory.Embedding.APIKey == "" || apiKey != maskSecret(cfg.Memory.Embedding.APIKey) {
				respondError(w, http.StatusBadRequest, "Embedding API key placeholder has no matching stored secret")
				return
			}
			apiKey = cfg.Memory.Embedding.APIKey
		}
		if preserving && apiKey != "" && (provider != cfg.Memory.Embedding.Provider || baseURL != cfg.Memory.Embedding.BaseURL) {
			respondError(w, http.StatusBadRequest, "Provide an explicit embedding API key or clear it when changing destination")
			return
		}
		cfg.Memory = config.MemoryConfig{
			Enabled:   &memEnabled,
			MemoryDir: req.Memory.MemoryDir,
			VectorDir: req.Memory.VectorDir,
			Embedding: config.EmbeddingConfig{
				Provider:       provider,
				Model:          req.Memory.Embedding.Model,
				BaseURL:        baseURL,
				APIKey:         apiKey,
				TimeoutSeconds: req.Memory.Embedding.TimeoutSeconds,
			},
			Chunking: req.Memory.Chunking,
			Search:   req.Memory.Search,
			Sync: config.SyncConfig{
				Watch:      &watchEnabled,
				DebounceMs: req.Memory.Sync.DebounceMs,
			},
		}
	}

	if req.Daemon != nil {
		if cfg.Daemon.Port != req.Daemon.Port || cfg.Daemon.Auth.Disabled != req.Daemon.Auth.Disabled {
			needsRestart = true
		}
		cfg.Daemon = config.DaemonConfig{
			Port:   req.Daemon.Port,
			LogDir: req.Daemon.LogDir,
			Auth: config.StudioAuthConfig{
				Disabled:       req.Daemon.Auth.Disabled,
				SessionTTLDays: req.Daemon.Auth.SessionTTLDays,
			},
		}
	}

	// Channels configuration is no longer accepted via /api/settings/full.
	// In platform mode it must be managed exclusively through the Platform Admin
	// Channels UI (or astonish channels CLI), which writes to the platform DB.
	// The channels section has been removed from this endpoint.
	// Channels are intentionally ignored here (see comment above).
	// Any attempt to send channels in the request is dropped on the floor
	// to prevent accidental writes to config.yaml.

	if req.Scheduler != nil {
		enabled := req.Scheduler.Enabled
		cfg.Scheduler = config.SchedulerConfig{
			Enabled: &enabled,
		}
	}

	if req.Browser != nil {
		proxy, err := restoreBrowserURL(req.Browser.Proxy, cfg.Browser.Proxy)
		if err != nil {
			respondError(w, http.StatusBadRequest, "Invalid browser proxy: "+err.Error())
			return
		}
		cdpURL, err := restoreBrowserURL(req.Browser.RemoteCDPURL, cfg.Browser.RemoteCDPURL)
		if err != nil {
			respondError(w, http.StatusBadRequest, "Invalid browser remote CDP URL: "+err.Error())
			return
		}
		cfg.Browser = config.BrowserAppConfig{
			Headless:           req.Browser.Headless,
			ViewportWidth:      req.Browser.ViewportWidth,
			ViewportHeight:     req.Browser.ViewportHeight,
			NoSandbox:          req.Browser.NoSandbox,
			ChromePath:         req.Browser.ChromePath,
			UserDataDir:        req.Browser.UserDataDir,
			NavigationTimeout:  req.Browser.NavigationTimeout,
			Proxy:              proxy,
			RemoteCDPURL:       cdpURL,
			KasmVNCPort:        cfg.Browser.KasmVNCPort,
			KasmVNCPassword:    cfg.Browser.KasmVNCPassword,
			HandoffBindAddress: req.Browser.HandoffBindAddress,
			HandoffPort:        req.Browser.HandoffPort,
		}
	}

	if req.SubAgents != nil {
		toolSec, maxSec := resolveIntDefault(req.SubAgents.ToolTimeoutSec, 1800), resolveIntDefault(req.SubAgents.MaxTaskDurationSec, 5400)
		if toolSec > maxSec {
			respondError(w, http.StatusBadRequest, "sub_agents.tool_timeout_sec must not be greater than sub_agents.max_task_duration_sec")
			return
		}
		enabled := req.SubAgents.Enabled
		cfg.SubAgents = config.SubAgentAppConfig{
			Enabled:                  &enabled,
			MaxDepth:                 req.SubAgents.MaxDepth,
			MaxConcurrent:            req.SubAgents.MaxConcurrent,
			ProgressCheckIntervalSec: req.SubAgents.ProgressCheckIntervalSec,
			MaxTaskDurationSec:       req.SubAgents.MaxTaskDurationSec,
			ToolTimeoutSec:           req.SubAgents.ToolTimeoutSec,
		}
	}

	if req.Skills != nil {
		enabled := req.Skills.Enabled
		cfg.Skills = config.SkillsConfig{
			Enabled:   &enabled,
			UserDir:   req.Skills.UserDir,
			ExtraDirs: req.Skills.ExtraDirs,
			Allowlist: req.Skills.Allowlist,
		}
	}

	if req.AgentIdentity != nil {
		cfg.AgentIdentity = config.AgentIdentityConfig{
			Name:     req.AgentIdentity.Name,
			Username: req.AgentIdentity.Username,
			Email:    req.AgentIdentity.Email,
			Bio:      req.AgentIdentity.Bio,
			Website:  req.AgentIdentity.Website,
			Locale:   req.AgentIdentity.Locale,
			Timezone: req.AgentIdentity.Timezone,
		}
	}

	if req.Sandbox != nil {
		before := cfg.Sandbox
		enabled := req.Sandbox.Enabled
		cfg.Sandbox.Enabled = &enabled
		if req.Sandbox.Memory != "" {
			cfg.Sandbox.Limits.Memory = req.Sandbox.Memory
		}
		if req.Sandbox.CPU > 0 {
			cfg.Sandbox.Limits.CPU = req.Sandbox.CPU
		}
		if req.Sandbox.Processes > 0 {
			cfg.Sandbox.Limits.Processes = req.Sandbox.Processes
		}

		if sandbox.IsSandboxEnabled(&before) != sandbox.IsSandboxEnabled(&cfg.Sandbox) || before.Limits != cfg.Sandbox.Limits {
			respondError(w, http.StatusConflict, "Sandbox infrastructure changes require a daemon restart; configuration was not saved")
			return
		}
		if err := sandbox.ValidateSandboxConfig(&cfg.Sandbox); err != nil {
			respondError(w, http.StatusBadRequest, "Invalid sandbox config: "+err.Error())
			return
		}
	}

	if err := config.SaveAppConfig(cfg); err != nil {
		respondError(w, http.StatusInternalServerError, "Failed to save config: "+err.Error())
		return
	}

	// Reset the Studio chat agent so the next request picks up fresh config.
	GetChatManager().Reset()

	resp := map[string]interface{}{
		"status": "ok",
	}
	if needsRestart {
		resp["restart_required"] = true
		resp["restart_message"] = "Daemon port or authentication settings changed. Restart the daemon for changes to take effect."
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// --- Helper functions ---

// Browser URL masks deliberately hide all query values: remote browser services
// use arbitrary credential parameter names. Never return a parse error containing
// the original URL, and fail closed for malformed/opaque configuration values.
const browserURLMask = "****"

// mcpCommandSecretFlag matches a command-line flag whose name looks like it
// carries a credential (token, key, secret, password, etc.) in the common
// --flag=value, --flag:value, or space-separated "--flag value" forms. The
// value portion is redacted while the flag name is kept so the UI can still
// show the command shape. The value is required not to begin with '-' so a
// boolean secret flag immediately followed by another flag does not swallow it.
var mcpCommandSecretFlag = regexp.MustCompile(`(?i)(--?[a-z0-9_-]*(?:token|key|secret|password|passwd|pwd|credential|auth|bearer|apikey)[a-z0-9_-]*\s*[=:]\s*|--?[a-z0-9_-]*(?:token|key|secret|password|passwd|pwd|credential|auth|bearer|apikey)[a-z0-9_-]*\s+)([^-\s]\S*)`)

// redactMCPCommand masks credential-looking values embedded in an MCP server
// Command string (e.g. "npx server --api-key=sk-123" -> "npx server
// --api-key=****", and "npx server --api-key sk-123" likewise). The executable
// and flag names are preserved; only the value after a secret-named flag is
// masked. Commands without a recognizable secret flag are returned unchanged
// so ordinary invocations stay readable.
func redactMCPCommand(raw string) string {
	if raw == "" {
		return ""
	}
	return mcpCommandSecretFlag.ReplaceAllString(raw, "${1}"+browserURLMask)
}

// redactMCPArgs masks credential-looking values in an MCP server's argv slice.
// Secrets travel in Args two ways: as a single "--api-key=sk-123" token, or
// split across two elements ("--api-key", "sk-123"). The first is handled by
// redactMCPCommand's token rewrite; the second is handled here by masking the
// element that follows a secret-named flag element. A nil/empty slice is
// returned unchanged. The returned slice is a fresh copy — the stored argv is
// never mutated.
func redactMCPArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}
	out := make([]string, len(args))
	maskNext := false
	for i, a := range args {
		if maskNext {
			// Previous element was a bare secret flag; this element is its
			// value unless it is itself a flag (bool secret flag).
			if a != "" && !strings.HasPrefix(a, "-") {
				out[i] = browserURLMask
				maskNext = false
				continue
			}
			maskNext = false
		}
		// Redact an inline "--flag=secret" / "--flag:secret" token.
		red := redactMCPCommand(a)
		out[i] = red
		// A bare secret-named flag (no inline value) arms masking of the next
		// element. Detect it by a secret flag name with no '=' or ':'.
		if mcpSecretFlagName.MatchString(a) && !strings.ContainsAny(a, "=:") {
			maskNext = true
		}
	}
	return out
}

// mcpSecretFlagName matches a bare credential-looking flag element (no value),
// used to arm masking of the following argv element.
var mcpSecretFlagName = regexp.MustCompile(`(?i)^--?[a-z0-9_-]*(?:token|key|secret|password|passwd|pwd|credential|auth|bearer|apikey)[a-z0-9_-]*$`)

func redactBrowserURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" {
		return browserURLMask
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return browserURLMask
	}
	changed := false
	if u.User != nil {
		if _, hasPassword := u.User.Password(); hasPassword {
			u.User = url.UserPassword(browserURLMask, browserURLMask)
		} else {
			u.User = url.User(browserURLMask)
		}
		changed = true
	}
	for key, values := range query {
		for i, value := range values {
			if value != "" {
				query[key][i] = browserURLMask
				changed = true
			}
		}
	}
	if u.Fragment != "" {
		u.Fragment = browserURLMask
		u.RawFragment = ""
		changed = true
	}
	if !changed {
		return raw
	}
	u.RawQuery = query.Encode()
	return u.String()
}

// restoreBrowserURL accepts only the exact masked view of this stored field.
// Returning the original bytes avoids normalizing signed URLs, duplicate query
// values, or percent encodings. A different host/path/query cannot inherit secrets;
// changes require an explicit new URL (or an explicit empty string to clear it).
func restoreBrowserURL(requested *string, stored string) (string, error) {
	if requested == nil {
		return stored, nil
	}
	value := *requested
	decoded, err := url.PathUnescape(value)
	if strings.Contains(value, browserURLMask) || (err == nil && strings.Contains(decoded, browserURLMask)) {
		masked := redactBrowserURL(stored)
		if stored == "" || masked == stored || value != masked {
			return "", errors.New("placeholder has no matching stored URL; provide a complete URL or clear it")
		}
		return stored, nil
	}
	return value, nil
}

func fullConfigString(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

// buildSandboxResponse constructs the sandbox response with resolved defaults.
func buildSandboxResponse(cfg *config.AppConfig) SandboxResponse {
	limits := sandbox.EffectiveLimits(&cfg.Sandbox)
	return SandboxResponse{
		Enabled:   sandbox.IsSandboxEnabled(&cfg.Sandbox),
		Memory:    limits.Memory,
		CPU:       limits.CPU,
		Processes: limits.Processes,
	}
}

// maskSecret masks a secret string, showing only the last 4 chars.
func maskSecret(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "****"
	}
	return "****" + s[len(s)-4:]
}

// resolveTelegramToken resolves the Telegram bot token from credential store or config.
func resolveTelegramToken(cfg *config.AppConfig, store *credentials.Store) string {
	if store != nil {
		if val := store.GetSecret("channels.telegram.bot_token"); val != "" {
			return val
		}
	}
	return cfg.Channels.Telegram.BotToken
}

// resolveEmailPassword resolves the email password from credential store or config.
func resolveEmailPassword(cfg *config.AppConfig, store *credentials.Store) string {
	if store != nil {
		if val := store.GetSecret("channels.email.password"); val != "" {
			return val
		}
	}
	return cfg.Channels.Email.Password
}

// resolveIntDefault returns val if > 0, otherwise the default.
func resolveIntDefault(val, def int) int {
	if val <= 0 {
		return def
	}
	return val
}

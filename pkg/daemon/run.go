package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/SAP/astonish/pkg/a2a"
	"github.com/SAP/astonish/pkg/a2aserver"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/channels"
	emailchan "github.com/SAP/astonish/pkg/channels/email"
	slackchan "github.com/SAP/astonish/pkg/channels/slack"
	"github.com/SAP/astonish/pkg/channels/telegram"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	emailpkg "github.com/SAP/astonish/pkg/email"
	"github.com/SAP/astonish/pkg/fleet"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/mailer"
	"github.com/SAP/astonish/pkg/memory"
	"github.com/SAP/astonish/pkg/oauthserver"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	k8sbackend "github.com/SAP/astonish/pkg/sandbox/k8s"
	"github.com/SAP/astonish/pkg/sandbox/openshell"
	"github.com/SAP/astonish/pkg/scheduler"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/SAP/astonish/pkg/tools"
)

// RunConfig holds the configuration for a daemon run.
type RunConfig struct {
	Port  int
	Debug bool
}

func channelManagerConfigFromFactoryResult(result *launcher.ChatFactoryResult) *channels.ChannelManagerConfig {
	if result == nil {
		return nil
	}
	return &channels.ChannelManagerConfig{
		ProviderName:     result.ProviderName,
		ModelName:        result.ModelName,
		ToolCount:        len(result.InternalTools),
		FilesystemSkills: append([]skills.Skill(nil), result.FilesystemSkills...),
	}
}

func startupPhaseRecord(phase, outcome string, elapsed time.Duration) string {
	return fmt.Sprintf("startup phase=%s outcome=%s elapsed=%s", phase, outcome, elapsed.Round(time.Millisecond))
}

func resolveSQLiteAuthMode(mode string, orgCount int) string {
	if mode != "" {
		return mode
	}
	if orgCount > 0 {
		return config.AuthModeBuiltin
	}
	return config.AuthModeNone
}

// Run starts the daemon in the foreground. It starts the Studio HTTP server,
// writes a PID file, handles signals for graceful shutdown, and cleans up on exit.
// This function blocks until a shutdown signal is received.
func Run(cfg RunConfig) error {
	// Determine runtime mode (default/api/worker) from ASTONISH_MODE env var.
	daemonMode := config.GetDaemonMode()

	// Load app config for provider/MCP setup
	appCfg, err := config.LoadAppConfig()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	// Capture the providers declared in config.yaml *before* any platform
	// cascade clears them (cascadePlatformProviders wipes appCfg.Providers so
	// the DB is the sole runtime source). These are published to the API layer
	// so the effective-providers view can surface them read-only alongside the
	// DB-backed providers — useful for Kubernetes deploys with default providers
	// baked into config. Runtime resolution still comes exclusively from the DB.
	// Because every pod loads the same config.yaml, entries are keyed by name
	// and appear once regardless of pod count.
	configFileProviders := make(map[string]config.ProviderConfig, len(appCfg.Providers))
	for name, pCfg := range appCfg.Providers {
		inner := make(config.ProviderConfig, len(pCfg))
		for k, v := range pCfg {
			inner[k] = v
		}
		configFileProviders[name] = inner
	}
	api.SetLocalProviders(configFileProviders)

	// Validate sandbox config early so invalid values are caught at startup
	// rather than producing cryptic Incus errors during container creation.
	if err := sandbox.ValidateSandboxConfig(&appCfg.Sandbox); err != nil {
		slog.Warn("invalid sandbox config, using defaults", "error", err)
	}

	// Resolve port
	port := cfg.Port
	if port <= 0 {
		if appCfg.Daemon.Port > 0 {
			port = appCfg.Daemon.Port
		} else {
			port = 9393
		}
	}

	// Set up logging. Container-oriented modes log to stdout by default so
	// Kubernetes and other orchestrators can collect logs from the standard
	// stream. Local/default mode remains file-based for daemon logs compatibility.
	logger, err := newLoggerForMode(daemonMode, appCfg.Daemon.GetLogDir())
	if err != nil {
		return fmt.Errorf("failed to initialize logger: %w", err)
	}
	defer logger.Close()

	log.SetOutput(logger)
	log.SetFlags(0) // Logger adds its own timestamps.
	slog.SetDefault(slog.New(slog.NewTextHandler(logger, nil)))

	startupStarted := time.Now()
	logStartupPhase := func(phase, outcome string, phaseStarted time.Time) {
		logger.Printf("%s backend=%s mode=%s", startupPhaseRecord(phase, outcome, time.Since(phaseStarted)), appCfg.Storage.Backend, daemonMode)
	}

	// Back-compat for users upgrading from v2 (personal mode).
	// "file" and empty backend are no longer supported; default to sqlite (zero-config).
	if appCfg.Storage.Backend == "" || appCfg.Storage.Backend == "file" {
		appCfg.Storage.Backend = "sqlite"
		logger.Printf("Storage backend defaulted to 'sqlite' (zero-config platform mode)")
	}

	// Set up provider environment variables (credential store → config → env fallback)
	configDir, err := config.GetConfigDir()
	if err != nil {
		slog.Warn("failed to get config directory", "error", err)
	}
	var credStore *credentials.Store
	isPlatformMode := appCfg.Storage.Backend == "postgres" || appCfg.Storage.Backend == "sqlite"

	// In platform container modes (api/worker), skip the file-based credential store
	// entirely when ASTONISH_MASTER_KEY is set. All secrets come from PG — the file
	// store would only produce warnings about unwritable filesystem.
	skipFileCredStore := isPlatformMode && daemonMode != config.DaemonModeDefault && os.Getenv("ASTONISH_MASTER_KEY") != ""

	if configDir != "" && !skipFileCredStore {
		if cs, csErr := credentials.Open(configDir); csErr == nil {
			credStore = cs
			config.SetInstalledSecretGetter(cs.GetSecret)
			api.SetAPICredentialStore(cs)

			if !isPlatformMode {
				// Personal mode only: auto-migrate secrets from config.yaml (one-time)
				migrated, migrateErr := credentials.MigrateFromConfig(cs, appCfg, log.Default())
				if migrateErr != nil {
					logger.Printf("Warning: Credential migration error: %v", migrateErr)
				} else if migrated > 0 {
					if saveErr := config.SaveAppConfig(appCfg); saveErr != nil {
						logger.Printf("Warning: Failed to save scrubbed config: %v", saveErr)
					} else {
						logger.Printf("Migrated %d secrets from config.yaml to encrypted store", migrated)
					}
				}
				// Personal mode: set up provider env vars from config.yaml + filesystem credential store
				config.SetupAllProviderEnvFromStore(appCfg, cs.GetSecret)
			}
		} else {
			logger.Printf("Warning: Failed to open credential store: %v", csErr)
			if !isPlatformMode {
				config.SetupAllProviderEnv(appCfg)
			}
		}
	} else if !isPlatformMode {
		config.SetupAllProviderEnv(appCfg)
	}

	// --- Initialize store.Services for dependency injection ---
	// Backend selection: "postgres" or "sqlite" (both platform mode). Legacy "file"/empty defaulted above.
	var svc *store.Services
	var entStore *entstore.Store
	var backend platformDB // unified interface — assigned below

	// Both "postgres" and "sqlite" now use the unified entstore.
	storeStarted := time.Now()
	entCfg := entstore.Config{
		InstanceSuffix:  appCfg.Storage.Postgres.InstanceSuffix,
		MaxOpenConns:    appCfg.Storage.Postgres.GetMaxOpenConns(),
		MaxIdleConns:    appCfg.Storage.Postgres.GetMaxIdleConns(),
		ConnMaxLifetime: appCfg.Storage.Postgres.GetConnMaxLifetime(),
	}

	switch appCfg.Storage.Backend {
	case "postgres":
		entCfg.DSN = appCfg.Storage.Postgres.GetPlatformDSN()
	case "sqlite":
		entCfg.DSN = "file:" + filepath.Join(appCfg.Storage.SQLite.GetDataDir(), "platform.db")
		entCfg.DataDir = appCfg.Storage.SQLite.GetDataDir()
	default:
		logStartupPhase("platform-store", "failed", storeStarted)
		return fmt.Errorf("unsupported storage backend %q: must be 'postgres' or 'sqlite'", appCfg.Storage.Backend)
	}

	svc, entStore, err = entstore.NewPlatformServices(context.Background(), entCfg)
	if err != nil {
		// Auto-bootstrap for postgres mode
		if appCfg.Storage.Backend == "postgres" {
			logger.Printf("Platform store init failed, attempting auto-bootstrap: %v", err)
			if bootstrapErr := entstore.BootstrapPlatform(context.Background(), entCfg, nil); bootstrapErr != nil {
				return fmt.Errorf("failed to initialize platform storage: %w (auto-bootstrap also failed: %v)", err, bootstrapErr)
			}
			logger.Printf("Auto-bootstrap succeeded, retrying platform store init")
			svc, entStore, err = entstore.NewPlatformServices(context.Background(), entCfg)
			if err != nil {
				return fmt.Errorf("failed to initialize platform storage after auto-bootstrap: %w", err)
			}
		} else {
			logStartupPhase("platform-store", "failed", storeStarted)
			return fmt.Errorf("failed to initialize storage: %w", err)
		}
	}
	defer entStore.Close()
	backend = entStore
	logStartupPhase("platform-store", "complete", storeStarted)
	// Persist/learn per-model token limits from provider 400 responses (SAP Vertex).
	provider.SetSAPModelLimitsStore(entStore.ModelLimits())
	logger.Printf("Storage backend: %s (platform mode)", appCfg.Storage.Backend)

	// Run migrations
	migrationStarted := time.Now()
	if err := entStore.MigrateAllSchemas(context.Background()); err != nil {
		logStartupPhase("migrations", "failed", migrationStarted)
		return fmt.Errorf("failed to migrate storage schemas: %w", err)
	}
	logStartupPhase("migrations", "complete", migrationStarted)
	if err := seedPluginBuiltins(context.Background(), entStore); err != nil {
		logger.Printf("Warning: failed to seed built-in plugin marketplaces: %v", err)
	}

	// Storage starts in every mode, independently of worker/model/compute admission.
	filesConfigDir, _ := config.GetConfigDir()
	effectiveFiles, err := DefaultLocalFileService(appCfg, filesConfigDir)
	if err != nil {
		return fmt.Errorf("configure local file service: %w", err)
	}
	appCfg.FileService = effectiveFiles
	if err := requireSandboxedToolsForFileService(appCfg); err != nil {
		return err
	}
	fileRuntime, err := InitializeFileService(context.Background(), appCfg.FileService)
	if err != nil {
		return fmt.Errorf("initialize retained file service: %w", err)
	}
	defer fileRuntime.Close()
	if fileRuntime != nil {
		sessionFiles := &api.SharedSessionFiles{Service: &sandbox.SessionFileService{Client: fileRuntime.Client, SigningKey: fileRuntime.key, StorageInstanceID: fileRuntime.StorageInstanceID, Audience: fileRuntime.Audience, Backend: sessionFilesBackendKind(appCfg)}}
		svc.SessionFilesFactory = func(context.Context, *store.Services) (store.SessionFiles, error) { return sessionFiles, nil }
	}

	// Preserve authentication for SQLite installations created before no-auth mode.
	// An omitted mode means no-auth only for a genuinely new workspace; an existing
	// organization proves this database was already initialized under the legacy
	// authenticated setup.
	if appCfg.Storage.Backend == "sqlite" && appCfg.Storage.Auth.Mode == "" {
		orgCount, err := entStore.Organizations().Count(context.Background())
		if err != nil {
			return fmt.Errorf("detect existing SQLite workspace: %w", err)
		}
		appCfg.Storage.Auth.Mode = resolveSQLiteAuthMode(appCfg.Storage.Auth.Mode, orgCount)
		if appCfg.Storage.Auth.Mode == config.AuthModeBuiltin && orgCount > 0 {
			logger.Printf("Existing SQLite workspace detected; preserving builtin authentication")
		}
	}
	if err := config.ValidateAuthMode(appCfg.Storage.Backend, appCfg.Storage.Auth.Mode); err != nil {
		return fmt.Errorf("invalid authentication configuration: %w", err)
	}
	if appCfg.Storage.Auth.IsNoAuth(appCfg.Storage.Backend) {
		if err := store.ProvisionSingleUser(context.Background(), entStore,
			appCfg.Storage.Auth.GetDefaultOrgName(), appCfg.Storage.Auth.GetDefaultOrgSlug()); err != nil {
			return fmt.Errorf("auto-provision single user: %w", err)
		}
		logger.Printf("Single-user mode: default user and workspace ready")
	}

	// Initialize embedding
	embeddingStarted := time.Now()
	{
		embGetSecret := daemonSecretGetter(backend, credStore)
		embResult, embErr := memory.ResolveEmbeddingFunc(appCfg, &appCfg.Memory, cfg.Debug, embGetSecret)
		if embErr != nil {
			logStartupPhase("embedding", "failed", embeddingStarted)
			return fmt.Errorf("initialize semantic retrieval: %w", embErr)
		}
		backend.SetEmbedFunc(func(ctx context.Context, text string) ([]float32, error) {
			return embResult.EmbeddingFunc(ctx, text)
		})
		if embResult.Cleanup != nil {
			defer embResult.Cleanup()
		}
		logger.Printf("Memory stores: hybrid vector+keyword search enabled")
		logStartupPhase("embedding", "complete", embeddingStarted)
	}

	// In platform mode, cascade platform and default-org provider settings
	providerSetupStarted := time.Now()
	// into appCfg so the channel/fleet agent sees all configured providers.
	// This is the daemon-level equivalent of effectiveAppConfig() in HTTP handlers.
	// Provider env vars are set here (not earlier) because in platform mode
	// providers come exclusively from the database, not config.yaml.
	cascadePlatformProviders(context.Background(), backend, appCfg, logger)
	// Set up provider env vars from the DB-sourced config
	getSecret := daemonSecretGetter(backend, credStore)
	config.SetupAllProviderEnvFromStore(appCfg, getSecret)
	// Override the installed secret getter to use platform_secrets.
	// This ensures IsStandardServerInstalled() and mergeStandardServers()
	// resolve API keys from the DB in platform mode (not the file-based store).
	config.SetInstalledSecretGetter(getSecret)

	// Create the ToolVectorStore for semantic catalog search in platform mode.
	var platformToolVectorStore agent.ToolVectorStore
	var platformEmbedFunc agent.EmbedFunc
	if embedFunc := backend.GetEmbedFunc(); embedFunc != nil {
		vs, vsErr := backend.NewToolVectorStore(context.Background())
		if vsErr != nil {
			return fmt.Errorf("create semantic tool vector store: %w", vsErr)
		}
		if vs == nil {
			return fmt.Errorf("create semantic tool vector store: backend returned nil")
		}
		platformToolVectorStore = vs
		platformEmbedFunc = agent.EmbedFunc(embedFunc)
		logger.Printf("Tool discovery: vector-backed (platform mode)")
	}

	// Set up MCP environment variables
	if mcpCfg, err := config.LoadMCPConfig(); err == nil {
		config.SetupMCPEnv(mcpCfg)
	}
	logStartupPhase("provider-mcp-environment", "complete", providerSetupStarted)

	// Context for background goroutines
	ctx, ctxCancel := context.WithCancel(context.Background())
	defer ctxCancel()

	// --- Initialize session persistence ---
	// Platform mode: sessions are in the database (per-team schema).
	logger.Printf("Session store: platform mode (%s)", appCfg.Storage.Backend)

	// --- Initialize platform authentication for Studio ---
	var platformAuth *api.PlatformAuth

	platformAuth = api.NewPlatformAuth(appCfg.Storage.Auth, backend, appCfg.Storage)
	api.SetPlatformAuth(platformAuth)
	// Wire up link code store for registration email verification
	platformAuth.SetLinkCodeStoreForAuth(backend.NewLinkCodeStore())
	if appCfg.Storage.Auth.GetJWTSecret() == "" {
		logger.Printf("WARNING: No JWT secret configured (ASTONISH_JWT_SECRET env or storage.auth.jwt_secret config)")
		logger.Printf("A random key has been generated — tokens will not survive daemon restarts")
	}
	logger.Printf("Platform authentication enabled (mode: %s)", appCfg.Storage.Auth.Mode)

	// --- Initialize shared ChatAgent if channels need it ---
	// The scheduler is always-on by default but doesn't require a ChatAgent at startup:
	// - Routine jobs use the headless runner (creates its own LLM)
	// - Adaptive jobs use the shared ChatAgent if available, or fail gracefully
	// The ChatAgent is expensive to create, so we only init it when channels are enabled.
	var channelMgr *channels.ChannelManager
	var configureFleetCommands func(*channels.ChannelManager)
	var schedExec *scheduler.Executor
	var factoryResult *launcher.ChatFactoryResult
	llmPool := provider.NewPool() // Shared LLM cache for per-message provider resolution
	defer func() {
		if factoryResult != nil {
			// Preserve sandbox containers for reconnection after restart,
			// then clean up everything else (LLM, embedder, MCP, etc.).
			// ShutdownSandbox marks containers as "already shut down" so
			// Cleanup() skips destructive container removal.
			if factoryResult.ShutdownSandbox != nil {
				factoryResult.ShutdownSandbox()
			}
			factoryResult.Cleanup()
		}
	}()

	// Channel configuration now lives exclusively in the platform DB (SQLite or Postgres).
	// We consult it early to decide whether we need a ChatAgent for channels/scheduler.
	channelConfigStarted := time.Now()
	dbChannelsAtStartup := loadChannelsConfigFromDB(backend, logger)
	needsChatAgent := anyChannelEnabled(dbChannelsAtStartup) && daemonMode != config.DaemonModeAPI
	logStartupPhase("channel-configuration", "complete", channelConfigStarted)

	// Channel adapters require a fully wired ChatAgent, but neither the Studio
	// listener nor its API routes require channel adapters to be ready. Build the
	// channel agent after HTTP is listening so slow optional integrations cannot
	// delay Studio availability. The bootstrap below reuses reloadChannels to
	// apply the normal manager, allowlist, resolver, and link-handler wiring.
	if !needsChatAgent {
		logStartupPhase("channel-chat-agent-disabled", "complete", time.Now())
	}

	// initChannels creates (or recreates) the ChannelManager.
	// Channel configuration is now read exclusively from the platform DB.
	// The *config.AppConfig parameter is kept only for sandbox settings (temporary).
	initChannels := func(freshCfg *config.AppConfig) (*channels.ChannelManager, error) {
		// Load the authoritative channel configuration from the DB (single source of truth).
		chCfg := loadChannelsConfigFromDB(backend, logger)
		if !anyChannelEnabled(chCfg) {
			return nil, nil
		}
		if factoryResult == nil {
			return nil, fmt.Errorf("channels enabled but no ChatAgent available — restart the daemon")
		}

		mgr := channels.NewChannelManager(factoryResult.ChatAgent, factoryResult.SessionService, log.Default(), channelManagerConfigFromFactoryResult(factoryResult))
		mgr.SetRuntimeContextEnricher(func(ctx context.Context) context.Context {
			return api.WithChannelRuntimeContext(ctx, factoryResult.SandboxPool)
		})

		if factoryResult.CredentialStore != nil {
			mgr.SetRedactor(factoryResult.CredentialStore.Redactor())
		}

		// Wire LLM provider pool for per-message provider resolution.
		// This ensures channel messages use the 3-tier DB cascade (Platform → Org → Team)
		// to resolve providers, matching the Studio chat behavior.
		mgr.SetLLMPool(llmPool)

		// Wire sandbox-aware file reader so channel document attachments can
		// read files from inside sandbox containers.
		//
		// SECURITY (ART containment): the attachment path comes from the agent
		// (an astonish-report fence or write_file arg), so a prompt injection
		// can name a host path (e.g. config.yaml or the credential store key)
		// and have the server's real copy delivered as a Slack/Telegram/email
		// attachment. In multi-tenant platform mode (postgres OR sqlite) the
		// daemon process is shared across tenants and a host read is never
		// legitimate, so skip the host tier and read ONLY from the session's
		// sandbox container. Trusted single-tenant deployments keep the host
		// fallback for container-internal paths that are not yet pullable.
		if sandbox.IsSandboxEnabled(&freshCfg.Sandbox) {
			mgr.SetReadFileFunc(func(sessionID, path string) ([]byte, error) {
				// Tier 1: host filesystem — trusted single-tenant only.
				if !isPlatformMode {
					if data, err := os.ReadFile(path); err == nil {
						return data, nil
					}
				}

				// Tier 2: pull from the session's sandbox container.
				registry, err := sandbox.NewSessionRegistry()
				if err != nil {
					return nil, fmt.Errorf("sandbox session registry unavailable: %w", err)
				}
				entry := registry.Get(sessionID)
				if entry == nil || entry.ContainerName == "" {
					return nil, fmt.Errorf("no sandbox container for session %s", sessionID)
				}
				b, cleanup, bErr := sandbox.BackendFromAppConfig(freshCfg)
				if bErr != nil {
					return nil, fmt.Errorf("failed to connect to sandbox: %w", bErr)
				}
				if cleanup != nil {
					defer cleanup()
				}
				reader, err := b.PullFile(context.Background(), sessionID, path)
				if err != nil {
					return nil, fmt.Errorf("failed to pull %s from sandbox %s: %w", path, sessionID, err)
				}
				defer reader.Close()
				return io.ReadAll(reader)
			})
		} else if isPlatformMode {
			// Platform mode with the sandbox DISABLED: the daemon process is
			// shared across tenants and there is no confined reader, so a plain
			// host os.ReadFile would expose one tenant's files to another's
			// channel delivery. Refuse the read entirely (fail closed) rather
			// than fall through to ChannelManager.readFile's os.ReadFile
			// fallback. Platform mode requires the sandbox for document reads.
			mgr.SetReadFileFunc(func(sessionID, path string) ([]byte, error) {
				return nil, fmt.Errorf("platform mode requires the sandbox for channel document reads; refusing host read of %s", path)
			})
		}

		// Wire a browser provider for Chrome-based PDF generation. This gives
		// channel document attachments (e.g., Telegram) full Unicode/emoji support
		// and professional CSS-based layout when converting markdown to PDF.
		// Uses a dedicated headless browser to avoid interfering with the user's
		// browser session. Falls back to goldmark-pdf if Chrome is unavailable.
		pdfBrowserMgr := browser.NewManager(browser.DefaultConfig())
		mgr.BrowserPDF = pdfBrowserMgr
		defer pdfBrowserMgr.Cleanup()

		// Register Telegram if enabled (config comes exclusively from the platform DB)
		var tgConfigError string
		if chCfg.Telegram.IsTelegramEnabled() {
			botToken := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.telegram.bot_token")
			if botToken == "" {
				tgConfigError = "bot token not configured"
				logger.Printf("Warning: Telegram enabled but no bot token found")
			} else {
				// In platform mode, the DB is the sole authority for allowlists.
				// Pass empty AllowFrom here; the background refresh populates it
				// from user_channels immediately after channel init.
				tgAllowFrom := chCfg.Telegram.AllowFrom
				if backend != nil {
					tgAllowFrom = nil
				}
				tg := telegram.New(&telegram.Config{
					BotToken:  botToken,
					AllowFrom: tgAllowFrom,
					Commands:  mgr.Commands(),
				}, log.Default())
				mgr.Register(tg)
				logger.Printf("Telegram channel registered")
			}
		}

		// Register Email channel (inbound polling) only if explicitly enabled (DB is source of truth)
		var emailConfigError string
		if chCfg.Email.IsEmailEnabled() {
			pollInterval := time.Duration(chCfg.Email.GetPollInterval()) * time.Second
			emailAllowFrom := chCfg.Email.AllowFrom
			if backend != nil {
				emailAllowFrom = nil
			}

			if chCfg.Email.Provider == "msgraph" {
				// Microsoft Graph provider — uses OAuth token exchange
				tenantID := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.email.tenant_id")
				clientID := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.email.client_id")
				clientSecret := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.email.client_secret")
				refreshToken := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.email.refresh_token")
				if tenantID == "" || clientID == "" || refreshToken == "" {
					emailConfigError = "Microsoft Graph secrets not configured (tenant_id, client_id, refresh_token)"
					logger.Printf("Warning: Email channel enabled but msgraph secrets missing")
				} else if chCfg.Email.Address == "" {
					emailConfigError = "email address not configured"
					logger.Printf("Warning: Email channel enabled but no address configured")
				} else {
					tokenURL := fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/token", tenantID)
					var (
						cachedToken string
						tokenExpiry time.Time
						tokenMu     sync.Mutex
					)
					tokenFunc := func() (string, error) {
						tokenMu.Lock()
						defer tokenMu.Unlock()
						if cachedToken != "" && time.Now().Before(tokenExpiry.Add(-5*time.Minute)) {
							return cachedToken, nil
						}
						currentRefresh := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.email.refresh_token")
						if currentRefresh == "" {
							currentRefresh = refreshToken
						}
						tokenResp, err := emailpkg.ExchangeMSGraphToken(context.Background(), tokenURL, clientID, clientSecret, currentRefresh)
						if err != nil {
							return "", fmt.Errorf("msgraph token exchange: %w", err)
						}
						cachedToken = tokenResp.AccessToken
						tokenExpiry = time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second)
						if tokenResp.RefreshToken != "" && tokenResp.RefreshToken != currentRefresh {
							if ps := api.GetPlatformSecrets(); ps != nil {
								_ = ps.SetSecret("channels.email.refresh_token", tokenResp.RefreshToken)
							}
						}
						return cachedToken, nil
					}

					em := emailchan.New(&emailchan.Config{
						Provider:          "msgraph",
						Address:           chCfg.Email.Address,
						TokenFunc:         tokenFunc,
						PollInterval:      pollInterval,
						AllowFrom:         emailAllowFrom,
						Folder:            chCfg.Email.Folder,
						MarkRead:          chCfg.Email.IsMarkRead(),
						MaxBodyChars:      chCfg.Email.MaxBodyChars,
						SenderAuthMode:    chCfg.Email.GetSenderAuthMode(),
						RequireSenderAuth: chCfg.Email.RequireSenderAuth,
						TrustedAuthservID: chCfg.Email.TrustedAuthservID,
						Commands:          mgr.Commands(),
					}, log.Default())
					em.SetThreadIndex(backend.NewThreadIndex())
					mgr.Register(em)
					logger.Printf("Email channel registered via Microsoft Graph (%s)", chCfg.Email.Address)
				}
			} else {
				// IMAP/SMTP provider
				emailPassword := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.email.password")
				if emailPassword == "" {
					emailConfigError = "password not configured"
					logger.Printf("Warning: Email channel enabled but no password found")
				} else if chCfg.Email.IMAPServer == "" || chCfg.Email.SMTPServer == "" {
					emailConfigError = "IMAP/SMTP servers not configured"
					logger.Printf("Warning: Email channel enabled but IMAP/SMTP servers not configured")
				} else {
					em := emailchan.New(&emailchan.Config{
						Provider:          chCfg.Email.Provider,
						IMAPServer:        chCfg.Email.IMAPServer,
						SMTPServer:        chCfg.Email.SMTPServer,
						Address:           chCfg.Email.Address,
						Username:          chCfg.Email.Username,
						Password:          emailPassword,
						PollInterval:      pollInterval,
						AllowFrom:         emailAllowFrom,
						Folder:            chCfg.Email.Folder,
						MarkRead:          chCfg.Email.IsMarkRead(),
						MaxBodyChars:      chCfg.Email.MaxBodyChars,
						SenderAuthMode:    chCfg.Email.GetSenderAuthMode(),
						RequireSenderAuth: chCfg.Email.RequireSenderAuth,
						TrustedAuthservID: chCfg.Email.TrustedAuthservID,
						Commands:          mgr.Commands(),
					}, log.Default())
					em.SetThreadIndex(backend.NewThreadIndex())
					mgr.Register(em)
					logger.Printf("Email channel registered (%s)", chCfg.Email.Address)
				}
			}
		}

		// Register Slack if enabled (DB is source of truth)
		var slackConfigError string
		if chCfg.Slack.IsSlackEnabled() {
			botToken := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.slack.bot_token")
			appToken := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.slack.app_token")
			signingSecret := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.slack.signing_secret")
			configToken := resolveDaemonSecret(backend, factoryResult.CredentialStore, "channels.slack.config_token")
			if configToken == "" {
				configToken = chCfg.Slack.ConfigToken
			}

			mode := chCfg.Slack.GetMode()
			if mode == "socket" && botToken == "" {
				slackConfigError = "bot_token not configured"
				logger.Printf("Warning: Slack channel enabled (socket mode) but no bot token found")
			} else if mode == "socket" && appToken == "" {
				slackConfigError = "app_token not configured for socket mode"
				logger.Printf("Warning: Slack channel enabled (socket mode) but no app token found")
			} else if mode == "events" && signingSecret == "" {
				slackConfigError = "signing_secret not configured for events mode"
				logger.Printf("Warning: Slack channel enabled (events mode) but no signing secret found")
			} else {
				if chCfg.Slack.AppID == "" || configToken == "" {
					missing := []string{}
					if chCfg.Slack.AppID == "" {
						missing = append(missing, "app_id")
					}
					if configToken == "" {
						missing = append(missing, "config_token")
					}
					logger.Printf("Slack slash command manifest sync disabled (missing %s)", strings.Join(missing, " and "))
				} else {
					logger.Printf("Slack slash command manifest sync enabled for app %s", chCfg.Slack.AppID)
				}
				slAllowFrom := chCfg.Slack.AllowFrom
				if backend != nil {
					slAllowFrom = nil
				}
				sl := slackchan.New(&slackchan.Config{
					Mode:          mode,
					BotToken:      botToken,
					AppToken:      appToken,
					SigningSecret: signingSecret,
					AppID:         chCfg.Slack.AppID,
					ConfigToken:   configToken,
					CommandURL:    chCfg.Slack.CommandURL,
					AllowFrom:     slAllowFrom,
					Commands:      mgr.Commands(),
				}, log.Default())
				mgr.Register(sl)
				logger.Printf("Slack channel registered (mode: %s)", mode)
			}
		}

		// Inbound A2A is initialized independently after the Studio runtime is ready.

		if err := mgr.StartAll(ctx); err != nil {
			return mgr, fmt.Errorf("failed to start channels: %w", err)
		}
		logger.Printf("Channels started")

		// Report channel config statuses to the API layer so that
		// GET /api/channels/status includes enabled-but-not-started channels.
		cfgStatuses := map[string]api.ChannelConfigStatus{}
		if chCfg.Telegram.IsTelegramEnabled() {
			cfgStatuses["telegram"] = api.ChannelConfigStatus{Enabled: true, Error: tgConfigError}
		}
		if chCfg.Email.IsEmailEnabled() {
			cfgStatuses["email"] = api.ChannelConfigStatus{Enabled: true, Error: emailConfigError}
		}
		if chCfg.Slack.IsSlackEnabled() {
			cfgStatuses["slack"] = api.ChannelConfigStatus{Enabled: true, Error: slackConfigError}
		}
		api.SetChannelConfigStatuses(cfgStatuses)

		return mgr, nil
	}

	// initEmailTools initializes (or refreshes) email tools whenever valid
	// IMAP/SMTP credentials are configured (from the platform DB), regardless
	// of whether the email channel adapter itself is enabled.
	// Called both at startup and during reloads to pick up credential changes.
	//
	// NOTE: This must work even when factoryResult is nil (API-mode pods don't
	// build a ChatAgent). Secrets are resolved from the platform DB (backend)
	// with an optional fallback to the file-based credential store.
	initEmailTools := func() {
		if backend == nil {
			return
		}

		// Credential store fallback: nil-safe (platform DB is the primary source).
		var credStore *credentials.Store
		if factoryResult != nil {
			credStore = factoryResult.CredentialStore
		}

		emailCh := loadChannelsConfigFromDB(backend, logger).Email

		// Microsoft Graph provider uses platform secrets for OAuth tokens
		if emailCh.Provider == "msgraph" {
			if emailCh.Address == "" {
				return
			}
			// Resolve the 4 OAuth secrets from platform secrets
			tenantID := resolveDaemonSecret(backend, credStore, "channels.email.tenant_id")
			clientID := resolveDaemonSecret(backend, credStore, "channels.email.client_id")
			clientSecret := resolveDaemonSecret(backend, credStore, "channels.email.client_secret") // optional for public clients
			refreshToken := resolveDaemonSecret(backend, credStore, "channels.email.refresh_token")
			if tenantID == "" || clientID == "" || refreshToken == "" {
				logger.Printf("Warning: msgraph email provider missing required secrets (tenant_id, client_id, refresh_token)")
				return
			}
			tokenURL := fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/token", tenantID)

			// Token cache: exchange once and reuse until near expiry
			var (
				cachedToken string
				tokenExpiry time.Time
				tokenMu     sync.Mutex
			)

			tokenFunc := func() (string, error) {
				tokenMu.Lock()
				defer tokenMu.Unlock()

				// Return cached token if still valid (with 5-minute buffer)
				if cachedToken != "" && time.Now().Before(tokenExpiry.Add(-5*time.Minute)) {
					return cachedToken, nil
				}

				// Get current refresh token (may have been rotated by the API test handler)
				currentRefresh := resolveDaemonSecret(backend, credStore, "channels.email.refresh_token")
				if currentRefresh == "" {
					currentRefresh = refreshToken
				}

				tokenResp, err := emailpkg.ExchangeMSGraphToken(context.Background(), tokenURL, clientID, clientSecret, currentRefresh)
				if err != nil {
					return "", fmt.Errorf("msgraph token exchange: %w", err)
				}

				cachedToken = tokenResp.AccessToken
				tokenExpiry = time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second)

				// Persist rotated refresh token via platform secrets API
				if tokenResp.RefreshToken != "" && tokenResp.RefreshToken != currentRefresh {
					if ps := api.GetPlatformSecrets(); ps != nil {
						_ = ps.SetSecret("channels.email.refresh_token", tokenResp.RefreshToken)
					}
				}

				return cachedToken, nil
			}

			setupEmailTools(&emailToolConfig{
				Provider:     "msgraph",
				Address:      emailCh.Address,
				Folder:       emailCh.Folder,
				MaxBodyChars: emailCh.MaxBodyChars,
				TokenFunc:    tokenFunc,
			})
			logger.Printf("Email tools initialized via Microsoft Graph (%s)", emailCh.Address)
			return
		}

		// IMAP/SMTP provider — requires password
		emailPassword := resolveDaemonSecret(backend, credStore, "channels.email.password")
		if emailPassword == "" || emailCh.IMAPServer == "" ||
			emailCh.SMTPServer == "" || emailCh.Address == "" {
			return
		}
		setupEmailTools(&emailToolConfig{
			Provider:     emailCh.Provider,
			IMAPServer:   emailCh.IMAPServer,
			SMTPServer:   emailCh.SMTPServer,
			Address:      emailCh.Address,
			Username:     emailCh.Username,
			Password:     emailPassword,
			Folder:       emailCh.Folder,
			MaxBodyChars: emailCh.MaxBodyChars,
		})
		logger.Printf("Email tools initialized (%s)", emailCh.Address)
	}

	// --- Initialize email tools (independent of channel enabled state) ---
	// Email tools now read their config exclusively from the platform DB.
	initEmailTools()

	// Channel initialization is deferred until after Studio starts. The API
	// reports no active manager while optional channels are still bootstrapping.
	api.SetChannelManager(nil)

	// --- Dynamic allowlist from user_channels (platform mode) ---
	// In platform mode, channel allowlists are built exclusively from the
	// user_channels table (DB is the sole authority). Static config.yaml
	// allow_from entries are ignored — they are a personal-mode concept.
	// A background goroutine refreshes the allowlists every 60 seconds.
	var refreshAllowlistStop context.CancelFunc
	if backend != nil && channelMgr != nil {
		refreshAllowlist := func() {
			bgCtx := context.Background()
			allowlists := make(map[string][]string)

			// Telegram allowlist (from DB only)
			tgLinks, err := backend.UserChannels().ListByChannelType(bgCtx, "telegram")
			if err != nil {
				logger.Printf("[channels] Failed to refresh Telegram allowlist from DB: %v", err)
			} else {
				ids := make([]string, 0, len(tgLinks))
				for _, link := range tgLinks {
					ids = append(ids, link.ExternalID)
				}
				allowlists["telegram"] = ids
			}

			// Slack allowlist (from DB only)
			slLinks, err := backend.UserChannels().ListByChannelType(bgCtx, "slack")
			if err != nil {
				logger.Printf("[channels] Failed to refresh Slack allowlist from DB: %v", err)
			} else {
				ids := slackPlatformAllowlist(slLinks, logger)
				allowlists["slack"] = ids
			}

			// Email allowlist (from DB only)
			emLinks, err := backend.UserChannels().ListByChannelType(bgCtx, "email")
			if err != nil {
				logger.Printf("[channels] Failed to refresh Email allowlist from DB: %v", err)
			} else {
				ids := make([]string, 0, len(emLinks))
				for _, link := range emLinks {
					ids = append(ids, link.ExternalID)
				}
				allowlists["email"] = ids
			}

			channelMgr.UpdateAllowlists(allowlists)
		}

		// Initial refresh
		refreshAllowlist()

		// Periodic refresh every 60s
		refreshCtx, refreshCancel := context.WithCancel(ctx)
		refreshAllowlistStop = refreshCancel
		go func() {
			ticker := time.NewTicker(60 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-refreshCtx.Done():
					return
				case <-ticker.C:
					refreshAllowlist()
				}
			}
		}()
	}
	_ = refreshAllowlistStop // used at shutdown

	newChannelPlatformResolver := func(currentCfg *config.AppConfig) *channelPlatformResolver {
		resolver := &channelPlatformResolver{backend: backend}
		if currentCfg != nil && currentCfg.Sandbox.OpenShell.GatewayAddr != "" {
			gatewayConfig := openshell.GRPCClientConfig{
				Addr: currentCfg.Sandbox.OpenShell.GatewayAddr,
				TLS:  currentCfg.Sandbox.OpenShell.OpenShellGatewayTLS(),
			}
			resolver.gatewayConfig = &gatewayConfig
		}
		// Wire the cross-session memory merge function if PlatformReflector is available.
		if factoryResult != nil && factoryResult.ChatAgent != nil && factoryResult.ChatAgent.PlatformReflector != nil {
			resolver.memorySaveOrMerge = factoryResult.ChatAgent.PlatformReflector.MemorySaveOrMergeFunc()
		}
		return resolver
	}

	// Set platform resolver for inbound channel messages (platform mode only).
	// This enables user/channel-scoped context injection for linked channel users.
	if backend != nil && channelMgr != nil {
		channelMgr.SetPlatformResolver(newChannelPlatformResolver(appCfg))
	}

	// --- Link code store for code-based channel linking (platform mode) ---
	// Allows users to link their Telegram/Slack/Email via Studio or /link commands.
	// API pods (ASTONISH_MODE=api) don't run channel adapters but still serve
	// /api/user/channels/link-code — initialize the DB-backed store whenever we
	// have a platform backend, not only when a ChannelManager is running locally.
	if backend != nil {
		linkStore := api.NewDBLinkCodeBackend(backend.NewLinkCodeStore())
		api.SetLinkCodeStore(linkStore)

		if channelMgr != nil {
			// Set the link handler on the Telegram channel — bridges /link commands
			// to the link code store and user_channels DB.
			channelMgr.SetTelegramLinkHandler(buildTelegramLinkHandler(backend, linkStore, channelMgr))

			// Set the link handler on the Slack channel.
			channelMgr.SetSlackLinkHandler(buildSlackLinkHandler(backend, linkStore, channelMgr))
		}
	}

	// Execution has one daemon lifetime, independent of model pre-warm success.
	executionOwner, executionErr := launcher.NewSharedChatExecutionResources(store.WithServices(ctx, svc), appCfg)
	if executionErr != nil {
		return fmt.Errorf("initialize shared execution: %w", executionErr)
	}
	defer executionOwner.Close()
	sharedExecution := executionOwner.Borrow()
	if sharedExecution != nil && sharedExecution.Backend != nil {
		if err := installSessionFileStorage(sharedExecution.Backend, fileRuntime, appCfg); err != nil {
			return err
		}
	}

	// reloadChannels re-reads config, stops existing channels, and starts new
	// ones. Called by the POST /api/channels/reload endpoint so that CLI
	// commands like "astonish channels setup telegram" can activate changes
	// without a full daemon restart.
	var reloadMu sync.Mutex
	reloadChannels := func() error {
		reloadMu.Lock()
		defer reloadMu.Unlock()

		logger.Printf("Reloading channel configuration...")

		// Re-read non-provider config from disk (sandbox settings, etc.)
		freshCfg, err := config.LoadAppConfig()
		if err != nil {
			return fmt.Errorf("failed to reload config: %w", err)
		}
		// Re-apply the DB provider cascade so the factory uses current DB
		// settings (not stale config.yaml providers).
		cascadePlatformProviders(context.Background(), backend, freshCfg, logger)

		if factoryResult != nil && factoryResult.CredentialStore != nil {
			if err := factoryResult.CredentialStore.Reload(); err != nil {
				logger.Printf("Warning: failed to reload credential store: %v", err)
			}
		}

		// Stop existing channels
		if channelMgr != nil {
			shutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := channelMgr.StopAll(shutCtx); err != nil {
				logger.Printf("Warning: error stopping channels: %v", err)
			}
		}

		// Lazy-init ChatAgent if channels are now enabled (in DB) but weren't at startup.
		// We check the platform DB directly instead of config.yaml.
		reloadChCfg := loadChannelsConfigFromDB(backend, logger)
		if anyChannelEnabled(reloadChCfg) && factoryResult == nil {
			logger.Printf("Initializing ChatAgent for newly enabled channels...")
			fr, factoryErr := launcher.NewWiredChatAgent(ctx, &launcher.ChatFactoryConfig{
				ExecutionResources:      sharedExecution,
				AppConfig:               freshCfg,
				ProviderName:            freshCfg.General.DefaultProvider,
				ModelName:               freshCfg.General.DefaultModel,
				DebugMode:               cfg.Debug,
				AutoApprove:             true,
				IsDaemon:                true,
				PlatformMode:            true,
				PlatformToolVectorStore: platformToolVectorStore,
				PlatformEmbedFunc:       platformEmbedFunc,
			})
			if factoryErr != nil {
				return fmt.Errorf("failed to initialize ChatAgent: %w", factoryErr)
			}
			factoryResult = fr
			// Make distillation available to LLM tools
			tools.SetDistillAccess(newDistillBridge(fr.ChatAgent))
			// Cleanup handled by the deferred closure in Run() that reads
			// the current factoryResult at shutdown time.
		}

		// Refresh email tools and channels from the platform DB (single source of truth).
		initEmailTools()

		// Create fresh channel manager with new config (reads channels from DB)
		mgr, err := initChannels(freshCfg)
		if err != nil {
			logger.Printf("Warning: %v", err)
		}
		channelMgr = mgr
		if channelMgr != nil && configureFleetCommands != nil {
			configureFleetCommands(channelMgr)
		}
		api.SetChannelManager(channelMgr)

		// Refresh dynamic allowlist after channel reload (platform mode).
		// DB is the sole authority — static config allow_from is ignored.
		if backend != nil && channelMgr != nil {
			bgCtx := context.Background()
			allowlists := make(map[string][]string)

			// Telegram
			tgLinks, linkErr := backend.UserChannels().ListByChannelType(bgCtx, "telegram")
			if linkErr == nil {
				ids := make([]string, 0, len(tgLinks))
				for _, link := range tgLinks {
					ids = append(ids, link.ExternalID)
				}
				allowlists["telegram"] = ids
			}

			// Slack
			slLinks, linkErr := backend.UserChannels().ListByChannelType(bgCtx, "slack")
			if linkErr == nil {
				ids := slackPlatformAllowlist(slLinks, logger)
				allowlists["slack"] = ids
			}

			// Email
			emLinks, linkErr := backend.UserChannels().ListByChannelType(bgCtx, "email")
			if linkErr == nil {
				ids := make([]string, 0, len(emLinks))
				for _, link := range emLinks {
					ids = append(ids, link.ExternalID)
				}
				allowlists["email"] = ids
			}

			channelMgr.UpdateAllowlists(allowlists)
		}

		// Re-attach platform resolver after reload
		if backend != nil && channelMgr != nil {
			channelMgr.SetPlatformResolver(newChannelPlatformResolver(freshCfg))
		}

		// Initialize link code store if not yet created.
		if backend != nil && api.GetLinkCodeStore() == nil {
			linkStore := api.NewDBLinkCodeBackend(backend.NewLinkCodeStore())
			api.SetLinkCodeStore(linkStore)
		}

		// Re-attach link handlers after reload
		if backend != nil && channelMgr != nil {
			linkStore := api.GetLinkCodeStore()
			if linkStore != nil {
				channelMgr.SetTelegramLinkHandler(buildTelegramLinkHandler(backend, linkStore, channelMgr))
				channelMgr.SetSlackLinkHandler(buildSlackLinkHandler(backend, linkStore, channelMgr))
			}
		}

		logger.Printf("Channel reload complete")
		return nil
	}
	api.SetChannelReloadFunc(reloadChannels)

	// --- Start config file watcher for hot-reload ---
	configPath, configPathErr := config.GetConfigPath()
	if configPathErr != nil {
		logger.Printf("Warning: Failed to resolve config path for watcher: %v", configPathErr)
	} else {
		go func() {
			if err := WatchConfig(ctx, configPath, ConfigWatcherOpts{
				DebounceMs:     1500,
				Logger:         logger,
				GetManager:     api.GetChannelManager,
				ReloadChannels: reloadChannels,
				LastConfig:     appCfg,
			}); err != nil {
				logger.Printf("Warning: Config watcher stopped: %v", err)
			}
		}()
	}

	// --- Initialize scheduler if enabled ---
	// Skipped in API mode — only default and worker modes run the scheduler.
	var mtSched *MultiTenantScheduler

	// Register the headless runner for ALL modes (including API mode).
	// API pods need this to construct a local executor for schedule_job test
	// execution (test_first=true) without routing through the worker.
	api.SetRunHeadlessFunc(makeHeadlessRunner())

	// fleetSessionStore holds the PG-backed session store used for fleet
	// sessions in platform mode. In personal mode it remains nil, and
	// fleet session metadata is written to the file-based store instead.
	var fleetSessionStore store.SessionStore

	// Code Cloud refresh loop: records each project's default-branch tip
	// (remote SHA and check time) so the UI can show when an environment is
	// behind; it never rebuilds. Only with the code_cloud feature flag (off
	// by default).
	// Every mode records Code Cloud activity (the API pods serve the
	// terminal, previews and turns), so every mode needs the idle limit to
	// throttle activity writes well within it; only workers run the sweep.
	if limit := codeCloudIdleLimit(appCfg); limit > 0 {
		api.SetCodeCloudIdleLimit(limit) // Code Cloud and Bot sessions
	}
	if appCfg.Features.IsCodeCloudEnabled() {
		// Preview links are signed with a key derived from the platform JWT
		// secret, resolved like the auth layer (config, then environment), so
		// every replica accepts links the others issue.
		api.SetCodePreviewSecret(appCfg.Storage.Auth.GetJWTSecret())
	}
	if daemonMode != config.DaemonModeAPI && appCfg.Features.IsCodeCloudEnabled() {
		logger.Printf("[code-cloud] enabled (feature flag code_cloud)")
		for _, w := range api.CodeCloudInsecureTestFlags() {
			logger.Printf("[code-cloud] WARNING: %s is set — test-only, weakens GitHub/git protections; never set it in production", w)
		}
		if interval := codeCloudRefreshInterval(); interval > 0 {
			go runCodeCloudRefresh(ctx, backend, interval, api.CodeCloudRefreshTeam, log.Default())
		}
	}
	// Idle pause (Code Cloud and Bot sessions): stop containers of sessions
	// nobody used for the idle limit (data is kept; the next message or
	// Resume restarts them). Only workers run the sweep.
	if daemonMode != config.DaemonModeAPI {
		if limit := codeCloudIdleLimit(appCfg); limit > 0 && entStore != nil {
			logger.Printf("[sessions] idle pause after %s (sweep every %s)", limit, codeCloudIdleSweepInterval(limit))
			go runCodeCloudIdle(ctx, codeCloudIdleDeps{teams: entStore.ListTeamSandboxStores, backend: backend, sweep: api.CodeCloudIdleSweep}, limit, log.Default())
		}
	}

	// Code Cloud process-run recovery: every process that serves the API
	// continues the runs whose pod died, as their owner.
	if daemonMode != config.DaemonModeWorker && appCfg.Features.IsCodeCloudEnabled() && entStore != nil {
		if interval := codeCloudRecoverInterval(); interval > 0 {
			logger.Printf("[code-cloud] process recovery sweep every %s", interval)
			go runCodeCloudRecover(ctx, codeCloudRecoverDeps{
				teams: entStore.ListTeamSandboxStores, backend: backend,
				baseServices: svc, tenantMW: entstore.TenantMiddleware(entStore),
				recover: api.CodeProcessRecover,
			}, interval, log.Default())
		}
	}

	// Bot team-run recovery: every process that serves the API continues
	// the Bot runs whose driver died, as their owner.
	if daemonMode != config.DaemonModeWorker && entStore != nil {
		if interval := codeCloudRecoverInterval(); interval > 0 {
			logger.Printf("[bots] team recovery sweep every %s", interval)
			deps := botTeamRecoverDeps{
				backend: backend, baseServices: svc, tenantMW: entstore.TenantMiddleware(entStore),
				recover: api.BotTeamRecover, rearm: api.BotCodeRearm,
			}
			go runBotTeamRecover(ctx, deps, interval, log.Default())
			if api.CodeCloudEnabled() {
				every := api.BotCodeRearmInterval()
				if interval < every {
					every = interval
				}
				logger.Printf("[bots] Code Cloud follower sweep every %s", every)
				go runBotCodeRearm(ctx, deps, every, log.Default())
			}
		}
	}

	if appCfg.Scheduler.IsSchedulerEnabled() && daemonMode != config.DaemonModeAPI {
		schedulerStarted := time.Now()
		// Platform mode: use the multi-tenant scheduler that iterates
		// all orgs → all teams on every tick. Individual job CRUD goes
		// through the request-scoped store.SchedulerStore in API handlers.

		// Create executor with injected headless runner
		schedExec = &scheduler.Executor{
			AppConfig:    appCfg,
			ProviderName: appCfg.General.DefaultProvider,
			ModelName:    appCfg.General.DefaultModel,
			DebugMode:    cfg.Debug,
			RunHeadless:  makeHeadlessRunner(),
			BotRoutine:   botRoutineRunner(svc, entstore.TenantMiddleware(entStore)),
			// FlowResolver is nil — multi-tenant path uses context-injected FlowStore
		}
		if factoryResult != nil {
			schedExec.ChatAgent = factoryResult.ChatAgent
			schedExec.SessionService = factoryResult.SessionService
		}
		// Host fallback only — report bodies normally come from write_file args
		// captured during the adaptive run (sandbox paths are not on the host).
		//
		// SECURITY (ART containment): the report path originates from the model's
		// astonish-report fence, so a job prompt or prompt injection can name an
		// arbitrary host path (e.g. /proc/self/environ) and exfiltrate the
		// daemon's secrets into the job result. In platform/multi-tenant mode the
		// daemon is shared across tenants and this host read is never legitimate
		// — captured write_file args already supply report bodies there — so deny
		// it, mirroring the artifact-route platform denial. Trusted single-tenant
		// (personal/local) deployments retain the host fallback.
		//
		// Gate on platform mode (postgres OR sqlite), not IsPostgres() alone: a
		// SQLite platform deployment is equally multi-user. Reuse isPlatformMode
		// computed above so both the daemon and the chat test-run path share one
		// predicate.
		schedExec.ReadSessionFile = func(_, path string) ([]byte, error) {
			if isPlatformMode {
				return nil, fmt.Errorf("adaptive report host-file read is disabled in platform mode")
			}
			return os.ReadFile(path)
		}
		// Adaptive jobs: ephemeral OpenShell sandbox per run (destroy → create → destroy).
		schedExec.DestroySandbox = func(ctx context.Context, sessionID string) error {
			return sandbox.DestroySessionEverywhere(ctx, appCfg, sessionID, nil)
		}
		if factoryResult != nil && factoryResult.SandboxPool != nil {
			pool := factoryResult.SandboxPool
			schedExec.InvalidateSandboxClient = func(sessionID string) {
				pool.Remove(sessionID)
			}
		}

		// Create delivery function — uses a getter to always resolve the
		// current channelMgr, surviving channel reloads without stale closures.
		// In platform mode, use the full delivery resolver for owner/team/members modes.
		deliver := scheduler.NewPlatformDeliverFunc(func() *channels.ChannelManager {
			return channelMgr
		}, &deliveryResolver{backend: backend}, log.Default())
		// Bot routines answer in the Bot's session; a routine set to notify
		// channels sends its result through the same resolution.
		botNotify := scheduler.NewPlatformNotifyFunc(func() *channels.ChannelManager {
			return channelMgr
		}, &deliveryResolver{backend: backend})
		api.SetBotChannelNotifier(func(ctx context.Context, job *scheduler.Job, text string) error {
			return botNotify(ctx, job, text)
		})

		// Create and start the multi-tenant scheduler
		mtSched = NewMultiTenantScheduler(backend, schedExec, deliver, log.Default())
		if appCfg.Sandbox.OpenShell.GatewayAddr != "" {
			mtSched.SetGatewayConfig(openshell.GRPCClientConfig{
				Addr: appCfg.Sandbox.OpenShell.GatewayAddr,
				TLS:  appCfg.Sandbox.OpenShell.OpenShellGatewayTLS(),
			})
		}
		// Start only after Studio/Bot composition installs callbacks below.

		// Register executor for API RunNow handler
		api.SetExecutor(schedExec)

		// Resolve default org/team for fleet session store (backward compat)
		orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
		if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
			if teamStore := orgStore.ForTeam("general"); teamStore != nil {
				fleetSessionStore = teamStore.Sessions()
			}
		}

		logger.Printf("Scheduler: multi-tenant (all orgs/teams)")
		logStartupPhase("scheduler", "complete", schedulerStarted)
	} else {
		logStartupPhase("scheduler-disabled", "complete", time.Now())
	}

	// --- Initialize fleet plan activator ---
	// This bridges fleet plans to the scheduler for automated polling.
	// Requires the scheduler to be initialized.
	// In platform mode, fleet plans are read from the database.
	// Skipped in API mode — only default and worker modes run fleet monitors.
	if mtSched != nil && daemonMode != config.DaemonModeAPI {
		// Create a scheduler backed by the default team's store
		// for fleet plan job management.
		var fleetSchedBridge *fleetSchedulerBridge
		orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
		if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
			if teamStore := orgStore.ForTeam("general"); teamStore != nil {
				fleetJobStore := newPGSchedulerAdapter(teamStore.ScheduledJobs())
				fleetSched := scheduler.New(fleetJobStore, schedExec.Execute, nil, log.Default())
				fleetSchedBridge = newFleetSchedulerBridge(fleetSched)
			}
		}

		if fleetSchedBridge != nil {
			fleetRestoreStarted := time.Now()
			fleetStarter := func(fCtx context.Context, fCfg fleet.HeadlessFleetConfig) (string, error) {
				// Resolve tenant-scoped stores for the fleet session so sub-agents
				// can access team drills, credentials, skills, etc. in platform mode.
				var fleetStores *api.FleetStores
				if backend != nil && fCfg.TeamSlug != "" {
					orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
					if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
						if teamStore := orgStore.ForTeam(fCfg.TeamSlug); teamStore != nil {
							fleetStores = api.FleetStoresFromTeam(teamStore, orgStore, backend.PlatformMCPServers(), backend.PlatformSkills())
						}
					}
				}
				return api.StartHeadlessFleetSession(fCtx, fCfg, fleetSessionStore, fleetStores)
			}
			// Wrap the plan registry getter to satisfy fleet.PlanAccess interface.
			// In personal mode, returns the file-based PlanRegistry.
			// In platform mode (when backend != nil), returns a DB-backed adapter.
			planAccessFn := func() fleet.PlanAccess {
				if backend != nil {
					orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
					if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
						if teamStore := orgStore.ForTeam("general"); teamStore != nil {
							return &dbPlanAccessAdapter{
								store:        teamStore.FleetPlans(),
								monitorStore: backend.NewMonitorStateStore(orgSlug, "general"),
							}
						}
					}
				}
				reg := api.GetFleetPlanRegistry()
				if reg == nil {
					return nil
				}
				return reg
			}
			activator := fleet.NewPlanActivator(planAccessFn, fleetSchedBridge, fleetStarter)
			// Set the team slug so headless fleet sessions know which team's
			// stores to resolve. Matches the team used for plan storage above.
			activator.TeamSlug = "general"
			if backend != nil {
				orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
				if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
					if teamStore := orgStore.ForTeam("general"); teamStore != nil {
						activator.SetRunStateStore(teamStore.FleetRunStates())
					}
				}
			}

			// Wire the poll function into the scheduler executor
			if schedExec != nil {
				schedExec.FleetPoll = activator.Poll
			}

			// Wire the recover function for session recovery after restart
			activator.SetRecoverFunc(func(rCtx context.Context, rCfg fleet.RecoverFleetConfig) error {
				// Resolve tenant-scoped stores for the recovered fleet session.
				var fleetStores *api.FleetStores
				if backend != nil && rCfg.TeamSlug != "" {
					orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
					if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
						if teamStore := orgStore.ForTeam(rCfg.TeamSlug); teamStore != nil {
							fleetStores = api.FleetStoresFromTeam(teamStore, orgStore, backend.PlatformMCPServers(), backend.PlatformSkills())
						}
					}
				}
				return api.RecoverFleetSession(rCtx, rCfg, fleetSessionStore, fleetStores)
			})

			// Wire credential-based GitHub token resolver for fleet plans.
			// When a plan has credentials: { github: "some-store-entry" }, this
			// resolver extracts the token from the encrypted credential store so
			// it can be injected as GH_TOKEN into gh CLI commands.
			if backend != nil {
				// Platform mode: resolve from team credential store.
				activator.SetGHTokenResolver(func(plan *fleet.FleetPlan) string {
					orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
					orgStore, orgErr := backend.ForOrg(orgSlug)
					if orgErr != nil {
						slog.Warn("failed to get org store for fleet credentials", "plan", plan.Key, "error", orgErr)
						return ""
					}
					teamStore := orgStore.ForTeam("general")
					if teamStore == nil {
						slog.Warn("failed to open team store for fleet credentials", "plan", plan.Key)
						return ""
					}
					cs := teamStore.Credentials()
					resolved, err := fleet.ResolveCredentialsPlatform(context.Background(), plan, cs)
					if err != nil {
						slog.Warn("failed to resolve fleet credentials (platform)", "plan", plan.Key, "error", err)
					}
					return fleet.GitHubToken(resolved)
				})
			} else if credStore != nil {
				// Personal mode: resolve from file-based credential store.
				activator.SetGHTokenResolver(func(plan *fleet.FleetPlan) string {
					resolved, err := fleet.ResolveCredentials(plan, credStore)
					if err != nil {
						slog.Warn("failed to resolve fleet credentials", "plan", plan.Key, "error", err)
					}
					return fleet.GitHubToken(resolved)
				})
			}

			// Make activator available to API handlers
			api.SetPlanActivator(activator)

			// Wire auto-activation into save_fleet_plan tool so non-chat
			// plans start polling immediately after the wizard saves them.
			tools.SetPlanActivatorFunc(activator.Activate)

			// Wire the session registry so CheckForWork can detect active sessions
			activator.SetSessionRegistry(api.GetFleetSessionRegistry())

			// Restore previously activated plans (re-create monitors)
			if err := activator.RestoreActivated(); err != nil {
				logger.Printf("Warning: Failed to restore activated plans: %v", err)
				logStartupPhase("fleet-plan-restore", "failed", fleetRestoreStarted)
			} else {
				logStartupPhase("fleet-plan-restore", "complete", fleetRestoreStarted)
			}

			logger.Printf("Fleet plan activator initialized")
		}
	}

	// --- Wire fleet commands into channels ---
	// Must happen after both channelMgr and fleet registries are initialized.
	configureFleetCommands = func(channelMgr *channels.ChannelManager) {
		if channelMgr == nil {
			return
		}
		channelMgr.SetFleetDeps(&channels.FleetDeps{
			GetSessionRegistry: func() channels.FleetSessionRegistry {
				return api.GetFleetSessionRegistry()
			},
			GetPlanRegistry: func() channels.FleetPlanRegistry {
				// Platform mode: use DB store
				if backend != nil {
					orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
					if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
						if teamStore := orgStore.ForTeam("general"); teamStore != nil {
							return &dbFleetPlanRegistryAdapter{store: teamStore.FleetPlans()}
						}
					}
				}
				// Personal mode: use file-based registry
				reg := api.GetFleetPlanRegistry()
				if reg == nil {
					return nil
				}
				return &fleetPlanRegistryAdapter{reg: reg}
			},
			GetFleetRegistry: func() channels.FleetTemplateRegistry {
				// Platform mode: use DB store
				if backend != nil {
					orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
					if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
						if teamStore := orgStore.ForTeam("general"); teamStore != nil {
							return &dbFleetTemplateRegistryAdapter{store: teamStore.FleetTemplates()}
						}
					}
				}
				// Personal mode: use file-based registry
				reg := api.GetFleetRegistry()
				if reg == nil {
					return nil
				}
				return &fleetTemplateRegistryAdapter{reg: reg}
			},
			StartSessionFromPlan: func(planKey, initialMessage string) (*channels.FleetSessionStartResult, error) {
				// Resolve fleet plan store for platform mode
				var fleetPlanStore store.FleetPlanStore
				var fleetStores *api.FleetStores
				if backend != nil {
					orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
					if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
						if teamStore := orgStore.ForTeam("general"); teamStore != nil {
							fleetPlanStore = teamStore.FleetPlans()
							fleetStores = api.FleetStoresFromTeam(teamStore, orgStore, backend.PlatformMCPServers(), backend.PlatformSkills())
						}
					}
				}
				result, err := api.StartFleetSessionFromPlan(planKey, initialMessage, api.DefaultUserID(), "", nil, nil, "", fleetPlanStore, fleetStores)
				if err != nil {
					return nil, err
				}
				return &channels.FleetSessionStartResult{
					SessionID: result.Session.ID,
					FleetKey:  result.FleetKey,
					FleetName: result.FleetName,
					SetOnMessagePosted: func(fn func(sender, text string)) {
						if result.SetOnMessagePosted != nil {
							result.SetOnMessagePosted(func(msg fleet.Message) {
								fn(msg.Sender, msg.Text)
							})
						}
					},
					SetOnSessionDone: func(fn func(sessionID string, err error)) {
						if result.SetOnSessionDone != nil {
							result.SetOnSessionDone(fn)
						}
					},
				}, nil
			},
			StopSession: func(sessionID string) error {
				registry := api.GetFleetSessionRegistry()
				fs := registry.Get(sessionID)
				if fs == nil {
					return fmt.Errorf("fleet session %s not found", sessionID)
				}
				fs.Stop()
				registry.Unregister(sessionID)
				return nil
			},
		})
		logger.Printf("Fleet commands wired into channels")
	}
	if channelMgr != nil {
		configureFleetCommands(channelMgr)
	}

	// Start periodic cleanup goroutine (session expiry + orphan container pruning)
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		runPeriodicCleanup(ctx, appCfg, backend.AllChatSessionIDs, nil, logger, entStore)
	}()

	// Start transient table cleanup in platform mode (device_sessions, pending_link_codes).
	// Runs every 5 minutes — these tables have short TTLs (5-10 min) and expired rows
	// accumulate if no cleanup runs. Safe to run on any/all pods (DELETE is idempotent).
	if backend != nil {
		go func() {
			ticker := time.NewTicker(5 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					backend.CleanupExpired(context.Background())
				}
			}
		}()
	}

	// Start sandbox GC reconciler in platform mode with K8s backend.
	// Periodically reclaims orphan layers, uppers, and staging directories.
	if appCfg.Storage.Backend == "postgres" && sandbox.BackendKind(appCfg.Sandbox.BackendKind()) == sandbox.BackendKindK8s {
		platformPool, poolErr := pgxpool.New(ctx, entCfg.DSN)
		if poolErr == nil {
			defer platformPool.Close()
			cs, _, csErr := k8sbackend.NewClientFromOptions(k8sbackend.LoadConfigOptions{
				KubeconfigPath: appCfg.Sandbox.Kubernetes.KubeconfigPath,
				Context:        appCfg.Sandbox.Kubernetes.Context,
				InCluster:      appCfg.Sandbox.Kubernetes.InCluster,
			})
			if csErr == nil {
				gcNamespace := appCfg.Sandbox.Kubernetes.Namespace
				if gcNamespace == "" {
					gcNamespace = "astonish-sandbox"
				}
				evictedRetention, evictedRetentionEnabled := appCfg.Sandbox.Kubernetes.K8sEvictedUpperRetention()
				if !evictedRetentionEnabled {
					evictedRetention = 0
				}
				go k8sbackend.RunGCReconciler(ctx, k8sbackend.GCReconcilerConfig{
					Interval:                 appCfg.Sandbox.Kubernetes.K8sGCInterval(),
					LayerGracePeriod:         appCfg.Sandbox.Kubernetes.K8sLayerGracePeriod(),
					UpperGracePeriod:         appCfg.Sandbox.Kubernetes.K8sOrphanUpperGracePeriod(),
					EvictedUpperRetention:    evictedRetention,
					MaxUpperReclaimsPerCycle: appCfg.Sandbox.Kubernetes.K8sMaxUpperReclaimsPerCycle(),
					Namespace:                gcNamespace,
					LayersPVCName:            appCfg.Sandbox.Kubernetes.LayersPVCName,
					UppersPVCName:            appCfg.Sandbox.Kubernetes.UppersPVCName,
					Client:                   cs,
					PlatformPool:             platformPool,
					Layers:                   entStore.SandboxLayers(),
					SandboxSessionsQuerier: func(ctx context.Context) (map[string]bool, error) {
						return entStore.AllSandboxSessionIDs(ctx)
					},
					SandboxSessionsMetadataQuerier: func(ctx context.Context) ([]store.SandboxSessionGCInfo, error) {
						return entStore.AllSandboxSessions(ctx)
					},
					SandboxSessionDeleter: func(ctx context.Context, session store.SandboxSessionGCInfo) error {
						return entStore.DeleteSandboxSessionInTeam(ctx, session.OrgDBName, session.TeamSchema, session.SessionID)
					},
				})
			} else {
				logger.Printf("[gc-reconciler] Failed to create K8s client: %v (GC reconciler disabled)", csErr)
			}
		}
	}

	// --- OpenShell orphan reconciliation (periodic) ---
	// When the sandbox backend is OpenShell and we have a PG store, run
	// periodic orphan cleanup. First pass 30s after startup, then every 5min.
	// This handles pods orphaned from unclean shutdowns, failed DeleteSandbox
	// calls, or stale sandbox_sessions records from before the PG registry fix.
	if appCfg.Storage.Backend == "postgres" && sandbox.BackendKind(appCfg.Sandbox.BackendKind()) == sandbox.BackendKindOpenShell {
		go func() {
			// Initial delay: wait for pods to stabilize after a rolling restart.
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}

			// Run the first pass immediately, then every 5 minutes.
			ticker := time.NewTicker(5 * time.Minute)
			defer ticker.Stop()

			runOpenShellReconcile := func() {
				// Prune stale sandbox_sessions records whose chat session
				// has been deleted. Without this, AllSandboxSessionIDs returns
				// stale IDs and the reconciler thinks orphan pods are still active.
				pruned, pruneErr := entStore.PruneStaleSandboxSessions(ctx)
				if pruneErr != nil {
					slog.Warn("openshell orphan reconciler: failed to prune stale sandbox sessions", "error", pruneErr)
				} else if pruned > 0 {
					slog.Info("openshell orphan reconciler: pruned stale sandbox_sessions records", "count", pruned)
				}

				osCfg := appCfg.Sandbox.OpenShell
				gateway, gwErr := openshell.NewGatewayClientFromConfig(openshell.GRPCClientConfig{
					Addr:           osCfg.GatewayAddr,
					TLS:            osCfg.OpenShellGatewayTLS(),
					ClientCertPath: osCfg.ClientCertPath,
					ClientKeyPath:  osCfg.ClientKeyPath,
					CACertPath:     osCfg.CACertPath,
					AuthToken:      osCfg.AuthToken,
				})
				if gwErr != nil {
					slog.Warn("openshell orphan reconciler: failed to connect to gateway", "error", gwErr)
					return
				}
				defer gateway.Close()

				knownIDs, idsErr := entStore.AllSandboxSessionIDs(ctx)
				if idsErr != nil {
					slog.Warn("openshell orphan reconciler: failed to query session IDs", "error", idsErr)
					return
				}

				deleted, err := openshell.ReconcileOrphans(ctx, gateway, knownIDs, 10*time.Minute)
				if err != nil {
					slog.Warn("openshell orphan reconciler: reconciliation failed", "error", err)
					return
				}
				if len(deleted) > 0 {
					slog.Info("openshell orphan reconciler: cleanup complete",
						"deleted_count", len(deleted), "deleted_names", deleted)
				}
			}

			// First pass.
			runOpenShellReconcile()

			// Subsequent passes every 5 minutes.
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					runOpenShellReconcile()
				}
			}
		}()
	}

	// --- OpenShell idle timeout watchdog (periodic) ---
	// Evicts sandbox pods that have been idle (no exec/push/pull) for longer
	// than the configured idle timeout. Evicted sessions are transparently
	// recreated on the next tool call (see exec.go ensureSessionRunning).
	if appCfg.Storage.Backend == "postgres" && sandbox.BackendKind(appCfg.Sandbox.BackendKind()) == sandbox.BackendKindOpenShell {
		idleTimeout := appCfg.Sandbox.OpenShell.OpenShellIdleTimeout()
		if idleTimeout > 0 {
			go func() {
				// Initial delay: let the system stabilize.
				select {
				case <-ctx.Done():
					return
				case <-time.After(60 * time.Second):
				}

				ticker := time.NewTicker(5 * time.Minute)
				defer ticker.Stop()

				runIdleEviction := func() {
					osCfg := appCfg.Sandbox.OpenShell
					gateway, gwErr := openshell.NewGatewayClientFromConfig(openshell.GRPCClientConfig{
						Addr:           osCfg.GatewayAddr,
						TLS:            osCfg.OpenShellGatewayTLS(),
						ClientCertPath: osCfg.ClientCertPath,
						ClientKeyPath:  osCfg.ClientKeyPath,
						CACertPath:     osCfg.CACertPath,
						AuthToken:      osCfg.AuthToken,
					})
					if gwErr != nil {
						slog.Warn("openshell idle watchdog: failed to connect to gateway", "error", gwErr)
						return
					}
					defer gateway.Close()

					cutoff := time.Now().Add(-idleTimeout)
					sessions, listErr := entStore.ListIdleSandboxSessions(ctx, cutoff)
					if listErr != nil {
						slog.Warn("openshell idle watchdog: failed to list idle sessions", "error", listErr)
						return
					}

					var evicted int
					for _, sess := range sessions {
						sandboxID := sess.ContainerName
						if sandboxID != "" {
							if delErr := gateway.DeleteSandbox(ctx, sandboxID); delErr != nil {
								slog.Warn("openshell idle watchdog: failed to delete sandbox",
									"session", sess.SessionID, "sandbox", sandboxID, "error", delErr)
								continue
							}
						}
						if markErr := entStore.MarkSandboxSessionEvicted(ctx, sess.SessionID); markErr != nil {
							slog.Warn("openshell idle watchdog: failed to mark session evicted",
								"session", sess.SessionID, "error", markErr)
							continue
						}
						evicted++
						slog.Info("openshell idle watchdog: evicted idle sandbox",
							"session", sess.SessionID[:min(8, len(sess.SessionID))],
							"idle_for", time.Since(sess.LastActiveAt).Round(time.Second).String())
					}
					if evicted > 0 {
						slog.Info("openshell idle watchdog: eviction pass complete", "evicted", evicted)
					}
				}

				// First pass.
				runIdleEviction()

				// Subsequent passes every 5 minutes.
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						runIdleEviction()
					}
				}
			}()
		}
	}

	// Create and start the Studio server
	studioServerStarted := time.Now()
	var studioOpts []launcher.StudioOption
	studioOpts = append(studioOpts, launcher.WithStudioExecutionResources(sharedExecution))
	studioOpts = append(studioOpts, launcher.WithServices(svc))
	// Plugin sign-in redirect URIs come from the configured public URL, not
	// the caller-controlled Host header.
	api.SetPluginOAuthPublicOrigin(appCfg.Storage.Auth.OAuthServer.Issuer)
	if platformAuth != nil && strings.TrimSpace(appCfg.Storage.Auth.OAuthServer.Issuer) == "" {
		slog.Warn("storage.auth.oauth_server.issuer is not set: plugin sign-in redirect URIs fall back to the request host, and dynamic OAuth client registrations are cached only for loopback hosts (every sign-in on another host registers a new client). Set it to this instance's public URL in production.")
	}
	if platformAuth != nil && backend != nil {
		studioOpts = append(studioOpts, launcher.WithPlatformAuth(platformAuth, entStore))
		studioOpts = append(studioOpts, launcher.WithBackend(entStore))
		studioOpts = append(studioOpts, launcher.WithTenantMiddleware(entstore.TenantMiddleware(entStore)))
		api.SetPlatformBackend(entStore)
		api.SetPlatformSecrets(entStore.Secrets())
		if oauthCfg := appCfg.Storage.Auth.OAuthServer; oauthCfg.IsEnabled() {
			server, serverErr := oauthserver.New(
				newOAuthServerRuntimeConfig(oauthCfg, port, appCfg.Storage.Auth.IsBuiltinAuth()),
				entStore.OAuthServer(),
				api.NewOAuthSessionValidator(platformAuth, entStore),
			)
			if serverErr != nil {
				return fmt.Errorf("initialize OAuth server: %w", serverErr)
			}
			studioOpts = append(studioOpts, launcher.WithOAuthServer(server))
		}
	}
	studio, err := launcher.NewStudioServer(port, studioOpts...)
	if err != nil {
		logger.Printf("Failed to start HTTP server: %v", err)
		logStartupPhase("studio-server", "failed", studioServerStarted)
		return fmt.Errorf("failed to start HTTP server: %w", err)
	}
	logStartupPhase("studio-server", "complete", studioServerStarted)

	// Pre-warm the Studio chat agent in the background so the first web request is fast.
	// Also register the context builder so that Reset() can auto-PreWarm after settings changes.
	buildPreWarmCtx := func() context.Context {
		// Build an enriched Services clone for pre-warm that includes the
		// default org/team stores. Without these, the chat factory cannot
		// resolve MCP server configs (e.g., Tavily) or team settings
		// (WebSearchTool) from the database — causing standard servers to be
		// missing from the tool groups until a Reset() is triggered.
		warmSvc := &store.Services{
			Mode:             svc.Mode,
			Platform:         svc.Platform,
			TenantRouter:     svc.TenantRouter,
			PlatformSettings: svc.PlatformSettings,
		}
		if backend != nil {
			warmSvc.PlatformMCPServers = backend.PlatformMCPServers()
			orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
			if orgSlug != "" {
				warmSvc.OrgSettings = backend.OrgSettings(orgSlug)
				if orgStore, orgErr := backend.ForOrg(orgSlug); orgErr == nil {
					warmSvc.MCPServers = orgStore.OrgMCPServers()
					if teamStore := orgStore.ForTeam("general"); teamStore != nil {
						warmSvc.TeamMCPServers = teamStore.MCPServers()
						warmSvc.Settings = teamStore.Settings()
					}
				}
			}
		}
		return store.WithServices(ctx, warmSvc)
	}
	api.SetPreWarmContextFunc(buildPreWarmCtx)
	api.SetLLMPool(llmPool)

	// Required semantic retrieval was initialized above. A chat provider failure
	// must not prevent HTTP/Settings from serving so credentials can be repaired.
	// PreWarm remains retryable; never publish Bot execution from a failed bundle.
	studioPreWarmDone := make(chan struct{})
	warmCtx := buildPreWarmCtx()
	studioWarmErr := api.GetChatManager().PreWarm(warmCtx)
	if studioWarmErr != nil {
		logger.Printf("Warning: Studio chat unavailable; HTTP settings remain available: %v", studioWarmErr)
	} else {
		logger.Printf("Studio chat agent pre-warmed successfully")
	}
	close(studioPreWarmDone)

	if mtSched != nil {
		mtSched.Start(ctx)
	}
	// Daily Agent Plugins marketplace sync runs on the same runner pods as
	// the scheduler (never on API-only pods).
	if mtSched != nil {
		startPluginBackgroundSync(ctx, backend, logger)
	}

	// API pods do not initialize external channel adapters, but inbound A2A is an
	// endpoint-owned service and must remain available there. Reuse the pre-warmed
	// Studio runtime without starting Slack, Telegram, or email consumers.
	if servesA2A(daemonMode) && studioWarmErr == nil {
		dispatcher, dispatchErr := api.GetChatManager().NewEndpointDispatcher(warmCtx)
		if dispatchErr != nil {
			return fmt.Errorf("initialize A2A dispatcher: %w", dispatchErr)
		}
		taskStore := a2a.NewInMemoryTaskStore(72 * time.Hour)
		defer taskStore.Close()
		service, serviceErr := a2aserver.New(a2aserver.Config{
			TaskStore:  taskStore,
			BaseURL:    a2aServiceBaseURL(appCfg, port),
			Dispatcher: dispatcher,
			Logger:     log.Default(),
		})
		if serviceErr != nil {
			return fmt.Errorf("initialize A2A service: %w", serviceErr)
		}
		api.SetA2AService(service)
		logger.Printf("A2A service initialized for API mode")
	}

	// Discover tools for config-file (mcp_config.json) MCP servers that are not
	// yet cached, so they "just work" in a local platform install without a
	// manual Settings → MCP → Refresh. Uses the pre-warm context so network
	// policy stores / sandbox config are available for stdio discovery.
	go func() {
		api.DiscoverUncachedFileMCPServers(buildPreWarmCtx(), nil)
	}()

	// Signal handling
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	// Start serving in a goroutine
	logger.Printf("%s backend=%s mode=%s", startupPhaseRecord("serve-handoff", "complete", time.Since(startupStarted)), appCfg.Storage.Backend, daemonMode)
	errCh := make(chan error, 1)
	go func() {
		logger.Printf("HTTP server listening on http://localhost:%d", port)
		if err := studio.Serve(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	// Optional inbound channels must not delay HTTP readiness. Build their
	// shared ChatAgent and register adapters only after the listener is live.
	// reloadChannels owns the complete channel wiring path, including dynamic
	// allowlists, platform resolvers, link handlers, and API publication.
	var channelBootstrapWG sync.WaitGroup
	channelBootstrapDone := make(chan struct{})
	if needsChatAgent {
		channelBootstrapWG.Add(1)
		go func() {
			defer channelBootstrapWG.Done()
			channelBootstrapStarted := time.Now()
			logger.Printf("Background channel bootstrap waiting for Studio chat pre-warm...")
			select {
			case <-studioPreWarmDone:
			case <-ctx.Done():
				logStartupPhase("channel-bootstrap", "cancelled", channelBootstrapStarted)
				return
			}
			if ctx.Err() != nil {
				logStartupPhase("channel-bootstrap", "cancelled", channelBootstrapStarted)
				return
			}
			logger.Printf("Starting background channel bootstrap...")
			if err := reloadChannels(); err != nil {
				logger.Printf("Warning: background channel bootstrap failed: %v", err)
				logStartupPhase("channel-bootstrap", "failed", channelBootstrapStarted)
				return
			}
			logStartupPhase("channel-bootstrap", "complete", channelBootstrapStarted)
		}()
	}
	go func() {
		channelBootstrapWG.Wait()
		close(channelBootstrapDone)
	}()

	// Print to stdout for foreground mode
	fmt.Printf("Astonish daemon running (pid: %d, port: %d)\n", os.Getpid(), port)
	if logger.filePath == "" {
		fmt.Printf("Log: stdout\n")
	} else {
		fmt.Printf("Log: %s\n", logger.filePath)
	}

	// Wait for signal or server error; both paths must join borrowers.
	var serveErr error
	select {
	case sig := <-sigCh:
		logger.Printf("Received signal %v, shutting down...", sig)
		fmt.Printf("\nShutting down...\n")
	case err := <-errCh:
		if err != nil {
			logger.Printf("Server error: %v", err)
			serveErr = err
		}
	}

	// Cancel the main context to stop background goroutines (cleanup, etc.)
	ctxCancel()

	// Code Cloud process drivers release their leases so another pod
	// continues their runs at its next recovery sweep. This has its own
	// budget (up to 10 s) before the shutdown timeout below starts.
	api.CodeProcessShutdown()

	// Graceful shutdown with timeout
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Join the bootstrap before tearing down stores and process-wide integrations.
	// Channel factory construction receives the cancelled daemon context, and the
	// join prevents it from publishing a manager after daemon shutdown.
	<-channelBootstrapDone

	// Stop scheduler first (finish in-flight jobs)
	if mtSched != nil {
		logger.Printf("Stopping multi-tenant scheduler...")
		mtSched.Stop()
	}

	// Stop channels (drain in-flight messages)
	if channelMgr != nil {
		logger.Printf("Stopping channels...")
		if err := channelMgr.StopAll(shutdownCtx); err != nil {
			logger.Printf("Warning: Channel shutdown error: %v", err)
		}
	}

	// Drain HTTP admissions before reset-local cleanup or shared owner shutdown.
	if err := studio.Shutdown(shutdownCtx); err != nil {
		logger.Printf("Shutdown error: %v", err)
		serveErr = errors.Join(serveErr, fmt.Errorf("shutdown error: %w", err))
	}
	api.SetPreWarmContextFunc(nil)
	api.GetChatManager().Reset()
	if factoryResult != nil && factoryResult.Cleanup != nil {
		factoryResult.Cleanup()
	}
	if err := executionOwner.ShutdownContext(shutdownCtx); err != nil {
		logger.Printf("Shared compute shutdown not joined: %v", err)
		serveErr = errors.Join(serveErr, fmt.Errorf("shared compute shutdown: %w", err))
	}

	logger.Printf("Daemon stopped cleanly")
	return serveErr
}

// makeHeadlessRunner creates a RunHeadlessFunc that bridges the scheduler's
// executor to the launcher's headless runner, breaking the import cycle
// (scheduler -> launcher -> api).
func makeHeadlessRunner() scheduler.RunHeadlessFunc {
	return func(ctx context.Context, cfg *scheduler.HeadlessRunConfig) (string, error) {
		var agentCfg *config.AgentConfig
		var err error

		if cfg.FlowYAML != "" {
			// Platform mode: flow YAML was resolved from the store.
			agentCfg, err = config.LoadAgentFromBytes([]byte(cfg.FlowYAML))
			if err != nil {
				return "", fmt.Errorf("failed to parse flow YAML: %w", err)
			}
		} else {
			// Personal mode: load from filesystem path.
			agentCfg, err = config.LoadAgent(cfg.FlowPath)
			if err != nil {
				return "", fmt.Errorf("failed to load flow %q: %w", cfg.FlowPath, err)
			}
		}

		return launcher.RunHeadless(ctx, &launcher.HeadlessConfig{
			AgentConfig:  agentCfg,
			AppConfig:    cfg.AppConfig,
			ProviderName: cfg.ProviderName,
			ModelName:    cfg.ModelName,
			Parameters:   cfg.Parameters,
			DebugMode:    cfg.DebugMode,
		})

	}
}

// distillBridge adapts agent.ChatAgent to tools.DistillAccess,
// bridging the two packages without creating import cycles.
type distillBridge struct {
	agent *agent.ChatAgent
}

func newDistillBridge(a *agent.ChatAgent) *distillBridge {
	return &distillBridge{agent: a}
}

func (b *distillBridge) PreviewDistill(ctx context.Context, ds tools.DistillSession) (string, error) {
	return b.agent.PreviewDistill(ctx, agent.DistillSession{
		SessionID: ds.SessionID,
		AppName:   ds.AppName,
		UserID:    ds.UserID,
	})
}

func (b *distillBridge) ConfirmAndDistill(ctx context.Context, ds tools.DistillSession, print func(string)) error {
	return b.agent.ConfirmAndDistill(ctx, agent.DistillSession{
		SessionID: ds.SessionID,
		AppName:   ds.AppName,
		UserID:    ds.UserID,
	}, print)
}

// emailToolConfig holds the info needed to create an email client for tools.
type emailToolConfig struct {
	Provider     string
	IMAPServer   string
	SMTPServer   string
	Address      string
	Username     string
	Password     string
	Folder       string
	MaxBodyChars int
	// TokenFunc provides a valid OAuth2 access token (for msgraph provider).
	TokenFunc emailpkg.TokenFunc
}

// setupEmailTools creates an email client and registers it for the email tools.
func setupEmailTools(cfg *emailToolConfig) {
	emailCfg := &emailpkg.Config{
		Provider:     cfg.Provider,
		IMAPServer:   cfg.IMAPServer,
		SMTPServer:   cfg.SMTPServer,
		Address:      cfg.Address,
		Username:     cfg.Username,
		Password:     cfg.Password,
		Folder:       cfg.Folder,
		MaxBodyChars: cfg.MaxBodyChars,
		TokenFunc:    cfg.TokenFunc,
	}
	client, err := emailpkg.NewClient(emailCfg)
	if err != nil {
		slog.Warn("failed to create email client for tools", "error", err)
		return
	}
	tools.SetEmailClient(client)
	mailer.Init(client)
}

// fleetSchedulerBridge adapts scheduler.Scheduler to fleet.SchedulerAccess,
// bridging the two packages without import cycles.
type fleetSchedulerBridge struct {
	sched *scheduler.Scheduler
}

func newFleetSchedulerBridge(s *scheduler.Scheduler) *fleetSchedulerBridge {
	return &fleetSchedulerBridge{sched: s}
}

func (b *fleetSchedulerBridge) AddJob(job *fleet.SchedulerJob) error {
	sj := &scheduler.Job{
		Name: job.Name,
		Mode: scheduler.JobMode(job.Mode),
		Schedule: scheduler.JobSchedule{
			Cron: job.Cron,
		},
		Payload: scheduler.JobPayload{
			Flow: job.Flow,
		},
		Enabled: job.Enabled,
	}
	slog.Info("adding fleet scheduler job", "component", "fleet-sched-bridge", "name", job.Name, "mode", job.Mode, "cron", job.Cron, "flow", job.Flow, "enabled", job.Enabled)
	if err := b.sched.Store().Add(sj); err != nil {
		return err
	}
	job.ID = sj.ID
	b.sched.RefreshNextRun(sj.ID)
	slog.Info("fleet scheduler job created", "component", "fleet-sched-bridge", "id", sj.ID)
	return nil
}

func (b *fleetSchedulerBridge) RemoveJob(id string) error {
	return b.sched.Store().Remove(id)
}

func (b *fleetSchedulerBridge) RemoveJobByName(name string) error {
	for _, j := range b.sched.Store().List() {
		if j.Name == name {
			return b.sched.Store().Remove(j.ID)
		}
	}
	return nil // job not found is not an error
}

func (b *fleetSchedulerBridge) GetJob(id string) *fleet.SchedulerJob {
	sj := b.sched.Store().Get(id)
	if sj == nil {
		return nil
	}
	return &fleet.SchedulerJob{
		ID:      sj.ID,
		Name:    sj.Name,
		Mode:    string(sj.Mode),
		Cron:    sj.Schedule.Cron,
		Flow:    sj.Payload.Flow,
		Enabled: sj.Enabled,
	}
}

func (b *fleetSchedulerBridge) GetJobByName(name string) *fleet.SchedulerJob {
	sj := b.sched.Store().GetByName(name)
	if sj == nil {
		return nil
	}
	return &fleet.SchedulerJob{
		ID:      sj.ID,
		Name:    sj.Name,
		Mode:    string(sj.Mode),
		Cron:    sj.Schedule.Cron,
		Flow:    sj.Payload.Flow,
		Enabled: sj.Enabled,
	}
}

func (b *fleetSchedulerBridge) ValidateCron(expr string) error {
	return scheduler.ValidateCron(expr)
}

// fleetPlanRegistryAdapter adapts fleet.PlanRegistry to channels.FleetPlanRegistry.
type fleetPlanRegistryAdapter struct {
	reg *fleet.PlanRegistry
}

func (a *fleetPlanRegistryAdapter) ListPlans() []channels.FleetPlanSummary {
	plans := a.reg.ListPlans()
	result := make([]channels.FleetPlanSummary, len(plans))
	for i, p := range plans {
		result[i] = channels.FleetPlanSummary{
			Key:         p.Key,
			Name:        p.Name,
			Description: p.Description,
			ChannelType: p.ChannelType,
			AgentNames:  p.AgentNames,
		}
	}
	return result
}

// fleetTemplateRegistryAdapter adapts fleet.Registry to channels.FleetTemplateRegistry.
type fleetTemplateRegistryAdapter struct {
	reg *fleet.Registry
}

func (a *fleetTemplateRegistryAdapter) ListFleets() []channels.FleetTemplateSummary {
	fleets := a.reg.ListFleets()
	result := make([]channels.FleetTemplateSummary, len(fleets))
	for i, f := range fleets {
		result[i] = channels.FleetTemplateSummary{
			Key:         f.Key,
			Name:        f.Name,
			Description: f.Description,
			AgentNames:  f.AgentNames,
		}
	}
	return result
}

func (a *fleetTemplateRegistryAdapter) GetFleet(key string) (channels.FleetTemplateWithWizard, bool) {
	cfg, ok := a.reg.GetFleet(key)
	if !ok {
		return channels.FleetTemplateWithWizard{}, false
	}
	wizardPrompt, pinnedGroups := fleet.WizardContextForTemplate(cfg, key)
	return channels.FleetTemplateWithWizard{
		Name:               cfg.Name,
		WizardSystemPrompt: wizardPrompt,
		PinnedToolGroups:   pinnedGroups,
	}, true
}

// dbPlanAccessAdapter wraps a store.FleetPlanStore to satisfy fleet.PlanAccess
// for use by the PlanActivator in platform mode.
type dbPlanAccessAdapter struct {
	store        store.FleetPlanStore
	monitorStore fleet.MonitorStateStore
}

func (a *dbPlanAccessAdapter) GetPlan(key string) (*fleet.FleetPlan, bool) {
	planAny, ok := a.store.GetPlan(context.Background(), key)
	if !ok {
		return nil, false
	}
	plan, ok := planAny.(*fleet.FleetPlan)
	return plan, ok
}

func (a *dbPlanAccessAdapter) Save(plan *fleet.FleetPlan) error {
	return a.store.Save(context.Background(), plan)
}

func (a *dbPlanAccessAdapter) ListPlans() []fleet.PlanSummary {
	summaries := a.store.ListPlans(context.Background())
	result := make([]fleet.PlanSummary, len(summaries))
	for i, s := range summaries {
		result[i] = fleet.PlanSummary{
			Key:         s.Key,
			Name:        s.Name,
			Description: s.Description,
			CreatedFrom: s.CreatedFrom,
			ChannelType: s.ChannelType,
			AgentCount:  s.AgentCount,
			AgentNames:  s.AgentNames,
		}
	}
	return result
}

func (a *dbPlanAccessAdapter) MonitorStateStore() fleet.MonitorStateStore {
	return a.monitorStore
}

// Compile-time check
var _ fleet.PlanAccess = (*dbPlanAccessAdapter)(nil)

// dbFleetPlanRegistryAdapter adapts store.FleetPlanStore to channels.FleetPlanRegistry.
// Used in platform mode when FleetDeps needs to list plans from the DB.
type dbFleetPlanRegistryAdapter struct {
	store store.FleetPlanStore
}

func (a *dbFleetPlanRegistryAdapter) ListPlans() []channels.FleetPlanSummary {
	plans := a.store.ListPlans(context.Background())
	result := make([]channels.FleetPlanSummary, len(plans))
	for i, p := range plans {
		result[i] = channels.FleetPlanSummary{
			Key:         p.Key,
			Name:        p.Name,
			Description: p.Description,
			ChannelType: p.ChannelType,
			AgentNames:  p.AgentNames,
		}
	}
	return result
}

// dbFleetTemplateRegistryAdapter adapts store.FleetTemplateStore to channels.FleetTemplateRegistry.
// Used in platform mode when FleetDeps needs to list/get fleet templates from the DB.
type dbFleetTemplateRegistryAdapter struct {
	store store.FleetTemplateStore
}

func (a *dbFleetTemplateRegistryAdapter) ListFleets() []channels.FleetTemplateSummary {
	fleets := a.store.ListFleets(context.Background())
	result := make([]channels.FleetTemplateSummary, len(fleets))
	for i, f := range fleets {
		result[i] = channels.FleetTemplateSummary{
			Key:         f.Key,
			Name:        f.Name,
			Description: f.Description,
			AgentNames:  f.AgentNames,
		}
	}
	return result
}

func (a *dbFleetTemplateRegistryAdapter) GetFleet(key string) (channels.FleetTemplateWithWizard, bool) {
	cfgAny, ok := a.store.GetFleet(context.Background(), key)
	if !ok {
		return channels.FleetTemplateWithWizard{}, false
	}
	cfg, ok := cfgAny.(*fleet.FleetConfig)
	if !ok {
		return channels.FleetTemplateWithWizard{}, false
	}
	wizardPrompt, pinnedGroups := fleet.WizardContextForTemplate(cfg, key)
	return channels.FleetTemplateWithWizard{
		Name:               cfg.Name,
		WizardSystemPrompt: wizardPrompt,
		PinnedToolGroups:   pinnedGroups,
	}, true
}

type sessionIDProvider func(context.Context) (map[string]bool, error)

type cleanupTeamRegistryTarget struct {
	OrgSlug  string
	TeamSlug string
	Registry *sandbox.SessionRegistry
}

type cleanupCycleDeps struct {
	loadConfig          func() (*config.AppConfig, error)
	backend             func(*config.AppConfig) (sandbox.Backend, func(), error)
	backendWithSessions func(*config.AppConfig, *sandbox.SessionRegistry) (sandbox.Backend, func(), error)
	registry            func() (*sandbox.SessionRegistry, error)
	teamRegistries      func(context.Context) ([]cleanupTeamRegistryTarget, error)
}

func defaultCleanupCycleDeps(entStore *entstore.Store) cleanupCycleDeps {
	deps := cleanupCycleDeps{
		loadConfig:          config.LoadAppConfig,
		backend:             sandbox.BackendFromAppConfig,
		backendWithSessions: sandbox.BackendFromAppConfigWithSessions,
		registry:            sandbox.NewSessionRegistry,
	}
	if entStore != nil {
		deps.teamRegistries = func(ctx context.Context) ([]cleanupTeamRegistryTarget, error) {
			targets, err := entStore.ListTeamSandboxStores(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]cleanupTeamRegistryTarget, 0, len(targets))
			for _, t := range targets {
				out = append(out, cleanupTeamRegistryTarget{
					OrgSlug:  t.OrgSlug,
					TeamSlug: t.TeamSlug,
					Registry: sandbox.NewSessionRegistryFromStore(t.Store),
				})
			}
			return out, nil
		}
	}
	return deps
}

// runPeriodicCleanup runs session expiry and orphan container pruning on a timer.
// It runs once shortly after startup, then periodically based on config.
func runPeriodicCleanup(ctx context.Context, appCfg *config.AppConfig, sessionIDs sessionIDProvider, sessionStore *persistentsession.FileStore, logger *Logger, entStores ...*entstore.Store) {
	// Initial delay to avoid slowing down startup
	select {
	case <-ctx.Done():
		return
	case <-time.After(30 * time.Second):
	}

	var entStore *entstore.Store
	if len(entStores) > 0 {
		entStore = entStores[0]
	}
	deps := defaultCleanupCycleDeps(entStore)
	// Run once immediately after the initial delay
	runCleanupCycle(ctx, appCfg, sessionIDs, sessionStore, logger, deps)

	// Then run periodically
	interval := time.Duration(appCfg.Sandbox.Prune.OrphanCheckHours) * time.Hour
	if interval <= 0 {
		interval = 6 * time.Hour // default
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runCleanupCycle(ctx, appCfg, sessionIDs, sessionStore, logger, deps)
		}
	}
}

// runCleanupCycle performs a single cleanup pass: expired sessions + orphan containers.
func runCleanupCycle(parent context.Context, appCfg *config.AppConfig, sessionIDs sessionIDProvider, sessionStore *persistentsession.FileStore, logger *Logger, deps cleanupCycleDeps) {
	// Reload config to pick up changes without restart.
	if deps.loadConfig != nil {
		if freshCfg, err := deps.loadConfig(); err == nil {
			appCfg = freshCfg
		}
	}

	// 1. Clean up expired legacy file sessions.
	if sessionStore != nil {
		maxAge := appCfg.Sessions.Cleanup.EffectiveMaxAgeDays()
		if maxAge > 0 {
			deletedIDs := sessionStore.CleanupExpiredSessions(maxAge)
			for _, id := range deletedIDs {
				sandbox.TryDestroySession(appCfg, id, nil)
			}
		}
	}

	if !sandbox.IsSandboxEnabled(&appCfg.Sandbox) {
		return
	}

	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()

	snapshotAt := time.Now()
	var liveSessionIDs map[string]bool
	var err error
	switch {
	case sessionIDs != nil:
		liveSessionIDs, err = sessionIDs(ctx)
	case sessionStore != nil:
		liveSessionIDs = sessionStore.AllSessionIDs()
	default:
		err = fmt.Errorf("no live-session inventory provider configured")
	}
	if err != nil || liveSessionIDs == nil {
		if err == nil {
			err = sandbox.ErrOrphanPruneAuthorityUnavailable
		}
		logger.Printf("[cleanup] Skipped orphan pruning: authoritative live-session snapshot unavailable: %v", err)
		return
	}
	ctx = sandbox.WithOrphanSnapshotBoundary(ctx, snapshotAt)

	if deps.teamRegistries != nil {
		targets, tErr := deps.teamRegistries(ctx)
		if tErr != nil {
			logger.Printf("[cleanup] Skipped orphan pruning: tenant sandbox store enumeration failed: %v", tErr)
			return
		}
		backendFactory := deps.backendWithSessions
		if backendFactory == nil {
			backendFactory = func(cfg *config.AppConfig, reg *sandbox.SessionRegistry) (sandbox.Backend, func(), error) {
				if deps.backend != nil {
					return deps.backend(cfg)
				}
				return sandbox.BackendFromAppConfigWithSessions(cfg, reg)
			}
		}
		totalPruned := 0
		for _, target := range targets {
			if target.OrgSlug == "" || target.TeamSlug == "" {
				logger.Printf("[cleanup] Skipped orphan pruning for target with incomplete tenant scope (org=%q team=%q)", target.OrgSlug, target.TeamSlug)
				continue
			}
			b, cleanup, bErr := backendFactory(appCfg, target.Registry)
			if bErr != nil {
				logger.Printf("[cleanup] Orphan pruning backend init failed for %s/%s: %v", target.OrgSlug, target.TeamSlug, bErr)
				continue
			}
			filter := &sandbox.SessionFilter{OrgSlug: target.OrgSlug, TeamSlug: target.TeamSlug}
			pruned, pErr := sandbox.PruneOrphansForBackendFiltered(ctx, b, target.Registry, liveSessionIDs, filter)
			if cleanup != nil {
				cleanup()
			}
			if pErr != nil {
				logger.Printf("[cleanup] Orphan pruning failed for %s/%s: %v", target.OrgSlug, target.TeamSlug, pErr)
				continue
			}
			totalPruned += pruned
		}
		logger.Printf("[cleanup] Reconciled authoritative live-session snapshot: live=%d pruned=%d", len(liveSessionIDs), totalPruned)
		return
	}

	b, cleanup, err := deps.backend(appCfg)
	if err != nil {
		logger.Printf("[cleanup] Skipped orphan pruning: backend initialization failed: %v", err)
		return
	}
	if cleanup != nil {
		defer cleanup()
	}
	registry, err := deps.registry()
	if err != nil {
		logger.Printf("[cleanup] Skipped orphan pruning: session registry unavailable: %v", err)
		return
	}
	pruned, err := sandbox.PruneOrphansForBackend(ctx, b, registry, liveSessionIDs)
	if err != nil {
		logger.Printf("[cleanup] Orphan pruning failed: %v", err)
		return
	}
	logger.Printf("[cleanup] Reconciled authoritative live-session snapshot: live=%d pruned=%d", len(liveSessionIDs), pruned)
}

// cascadePlatformProviders merges platform-level and default-org provider
// settings from the platform store into appCfg. This gives the daemon-level
// channel/fleet agent access to providers configured via the admin UI.
//
// Note: This only applies Platform + Org layers. Team-level provider overrides
// are resolved per-message via the provider.Pool in the channel manager.
func cascadePlatformProviders(ctx context.Context, backend store.PlatformBackend, appCfg *config.AppConfig, logger *Logger) {
	// Merge config.yaml providers with the database cascade so the daemon can
	// run BOTH: providers baked into config.yaml (useful for Kubernetes deploys
	// with default providers) AND providers configured at runtime in the DB.
	// The daemon is a trusted process, so real API keys stay in-process here —
	// they never cross a client/API boundary (the effective-providers HTTP view
	// masks secrets separately). config.yaml is the base layer; the DB cascade
	// overlays it, so a DB entry with the same instance name wins.
	configProviders := appCfg.Providers // captured before we rebuild the map
	configDefaultProvider := appCfg.General.DefaultProvider
	configDefaultModel := appCfg.General.DefaultModel

	// Determine org settings store for the default org (if configured).
	var orgSettings store.OrgSettingsStore
	orgSlug := appCfg.Storage.Auth.GetDefaultOrgSlug()
	if orgSlug != "" {
		orgSettings = backend.OrgSettings(orgSlug)
	}

	// Delegate to the shared provider resolution function (Platform + Org only;
	// team is nil since this is the daemon-wide fallback, not per-user).
	resolved := provider.ResolveEffectiveConfig(ctx, backend.PlatformSettings(), orgSettings, nil)
	// Daemon bootstrap has no user/session context; pass empty strings so the
	// overlay chain is a no-op. Keeps every ResolveEffectiveConfig call site
	// syntactically consistent with the per-request paths.
	resolved = provider.ApplyProviderOverride(resolved, "", "")

	// Build the merged provider set: config.yaml first, then DB overrides.
	merged := make(map[string]config.ProviderConfig, len(configProviders)+len(resolved.Providers))
	for name, pCfg := range configProviders {
		merged[name] = pCfg
	}
	for name, pCfg := range resolved.Providers {
		merged[name] = pCfg // DB wins on name collision
	}
	if len(merged) == 0 {
		merged = nil
	}
	appCfg.Providers = merged

	// Defaults: DB default wins if set; otherwise keep the config.yaml default.
	if resolved.General.DefaultProvider != "" {
		appCfg.General.DefaultProvider = resolved.General.DefaultProvider
		appCfg.General.DefaultModel = resolved.General.DefaultModel
	} else {
		appCfg.General.DefaultProvider = configDefaultProvider
		appCfg.General.DefaultModel = configDefaultModel
	}

	logger.Printf("Providers merged: default=%s model=%s (%d config.yaml + %d DB → %d total)",
		appCfg.General.DefaultProvider, appCfg.General.DefaultModel,
		len(configProviders), len(resolved.Providers), len(merged))
}

// installSessionFileStorage points the sandbox backend at the shared session
// workspace volume so Chat and Code Cloud compute mount persistent /workspace.
func installSessionFileStorage(backend sandbox.Backend, runtime *FileServiceRuntime, cfg *config.AppConfig) error {
	if runtime == nil {
		return nil
	}
	setter, ok := backend.(interface {
		SetFileService(*sandbox.FileServiceClient, string, string, string, []byte)
	})
	if !ok {
		return store.ErrSessionFileUnsupported
	}
	volume := cfg.FileService.Docker.Volume
	field := "file_service.docker.volume"
	if backend.Kind() == sandbox.BackendKindK8s {
		volume, field = cfg.FileService.Kubernetes.PVCName, "file_service.kubernetes.pvc_name"
	}
	// Compute mounts the shared volume by name. An endpoint-only configuration
	// serves files but would create every sandbox with an empty volume source.
	if volume == "" {
		return fmt.Errorf("%s is required when file_service is enabled for the %s sandbox backend", field, backend.Kind())
	}
	setter.SetFileService(runtime.Client, runtime.StorageInstanceID, runtime.Audience, volume, runtime.key)
	return nil
}

// Package engine implements `astonish desktop-engine`: the private,
// loopback-only local process the Astonish desktop app (Tauri) supervises.
//
// Protocol: the parent writes a per-launch secret token as the first line of
// stdin and keeps stdin open. The engine prints exactly one JSON ready line on
// stdout, serves /local/v1/* on 127.0.0.1, and shuts down when stdin reaches
// EOF (the parent exited or closed it). See docs/architecture/desktop-app.md.
//
// With Options.PlatformSecrets set, the engine can also sign in to an Astonish
// platform (/local/v1/platform*): it runs the browser sign-in, keeps the
// tokens in the secret store and never returns a token to the webview.
package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/config"
)

// APIVersion is the route prefix version advertised in the ready line.
const APIVersion = "local/v1"

const (
	pathHealth        = "/local/v1/health"
	pathConfigSummary = "/local/v1/config/summary"
	pathRepositories  = "/local/v1/repositories"
	pathSpikeSSE      = "/local/v1/spike/sse"
	pathSpikeWS       = "/local/v1/spike/ws"
	pathCLIStatus     = "/local/v1/cli/status"
	pathCLIInstall    = "/local/v1/cli/install"
	minTokenLength    = 32
)

// Options configures Run.
type Options struct {
	Stdin      io.Reader
	Stdout     io.Writer
	DevOrigins []string
	// ConfigBase isolates the config directory (tests); "" = the user's real
	// Astonish config directory, shared with `astonish code`.
	ConfigBase string
	Version    string
	// Listen defaults to 127.0.0.1:0. Non-loopback addresses are rejected.
	Listen string
	// Sessions lists sessions and serves their history without a child; nil
	// lists only the sessions this engine is running.
	Sessions SessionStore
	// Settings manages providers and the default model; nil answers 501 on
	// the settings routes.
	Settings SettingsService
	// Extensions manages MCP servers, web search, skills, code intelligence
	// and the terminal theme; nil answers 501 on those routes.
	Extensions ExtensionsService
	// ChildCommand builds the `desktop-session` child command for args. The
	// default re-executes this binary (with XDG_CONFIG_HOME=ConfigBase when set).
	ChildCommand func(args []string) *exec.Cmd
	// PlatformSecrets stores the platform sign-in tokens (the OS keychain in
	// production, an encrypted file with ConfigBase); nil answers 501 on the
	// platform routes.
	PlatformSecrets PlatformSecrets
	// DownloadsDir is where POST /local/v1/downloads saves files; "" =
	// $ASTONISH_DESKTOP_DOWNLOADS_DIR, else ~/Downloads.
	DownloadsDir string

	// opener overrides how editor/Finder/browser programs start (tests).
	opener opener
	// configChanged observes config generation bumps (tests).
	configChanged func(gen uint64)

	// sessionIdle and sessionReapEvery override the idle reaper (tests).
	sessionIdle      time.Duration
	sessionReapEvery time.Duration
}

// ReadyEvent is the single line printed on stdout once the server listens.
type ReadyEvent struct {
	Event   string `json:"event"`
	Port    int    `json:"port"`
	Version string `json:"version"`
	API     string `json:"api"`
	// LogDir is the engine's log folder (<configDir>/logs); the desktop
	// shell opens it from the app menu (Show Logs).
	LogDir string `json:"logDir,omitempty"`
}

// Run starts the engine and blocks until ctx is cancelled or stdin closes.
func Run(ctx context.Context, opts Options) error {
	if opts.Stdin == nil || opts.Stdout == nil {
		return errors.New("desktop-engine: stdin and stdout are required")
	}
	reader := bufio.NewReader(opts.Stdin)
	line, err := reader.ReadString('\n')
	token := strings.TrimSpace(line)
	if len(token) < minTokenLength {
		return errors.New("desktop-engine: missing token on stdin")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("desktop-engine: read token: %w", err)
	}
	stdinClosed := errors.Is(err, io.EOF)

	listen := opts.Listen
	if listen == "" {
		listen = "127.0.0.1:0"
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil || !isLoopbackHost(host) {
		return fmt.Errorf("desktop-engine: refusing non-loopback listen address %q", listen)
	}
	configDir, err := config.ConfigDirFromBase(opts.ConfigBase)
	if err != nil {
		return fmt.Errorf("desktop-engine: resolve config dir: %w", err)
	}

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("desktop-engine: listen: %w", err)
	}
	defer ln.Close()

	childCmd := opts.ChildCommand
	if childCmd == nil {
		childCmd = defaultChildCommand(opts.ConfigBase)
	}
	srv := &server{
		version:              opts.Version,
		configBase:           opts.ConfigBase,
		configDir:            configDir,
		repos:                NewRepositoryStore(configDir),
		cliEnv:               defaultCLIEnv,
		store:                opts.Sessions,
		sessions:             newSessionManager(childCmd, opts.sessionIdle, opts.sessionReapEvery),
		opener:               opts.opener,
		terminals:            newTerminalManager(),
		services:             newServiceManager(),
		settings:             opts.Settings,
		extensions:           opts.Extensions,
		hiddenPorts:          devOriginPorts(opts.DevOrigins),
		authFlows:            newAuthFlows(),
		configChanged:        opts.configChanged,
		downloadsDirOverride: opts.DownloadsDir,
		vnc:                  newVNCTickets(),
	}
	origins := append(append([]string{}, DefaultOrigins...), opts.DevOrigins...)
	srv.origins = origins
	if opts.PlatformSecrets != nil {
		srv.platform = newPlatformManager(opts.PlatformSecrets, configDir, opts.opener)
		// A new sign-in or a disconnect drops every viewer and terminal
		// ticket (closing their tunnels) and runs the other cleanups.
		srv.platform.onSignInChange = srv.signInChanged
		// Code Cloud previews (code_preview.go) close on every sign-in
		// change and with the engine.
		srv.previews = newPreviewManager(srv)
		srv.signInCleanups = append(srv.signInCleanups, srv.previews.closeAll)
		defer srv.previews.closeAll()
	}
	// Session children and terminal shells never outlive the engine.
	defer srv.sessions.stopAll()
	defer srv.terminals.stopAll()
	defer srv.services.stopAll()
	httpSrv := &http.Server{
		Handler:           logRequests(requireLocalClient(token, origins, srv.routes())),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if stdinClosed {
		cancel()
	} else {
		go func() {
			_, _ = io.Copy(io.Discard, reader)
			log.Printf("desktop-engine: stdin closed, shutting down")
			cancel()
		}()
	}

	port := ln.Addr().(*net.TCPAddr).Port
	srv.port = port
	ready, _ := json.Marshal(ReadyEvent{Event: "ready", Port: port, Version: opts.Version, API: APIVersion, LogDir: filepath.Join(configDir, "logs")})
	if _, err := fmt.Fprintf(opts.Stdout, "%s\n", ready); err != nil {
		return fmt.Errorf("desktop-engine: write ready line: %w", err)
	}
	log.Printf("desktop-engine: listening on 127.0.0.1:%d (config %s)", port, configDir)

	// Resolve the login-shell environment now, so the first request does not
	// wait for it (LoginEnv caches the result).
	go LoginEnv(ctx)
	go srv.sessions.runReaper(ctx)
	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.Serve(ln) }()
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("desktop-engine: serve: %w", err)
		}
		return nil
	}
	// Stop children first so long-lived proxied streams end and Shutdown
	// does not wait on them.
	srv.sessions.stopAll()
	srv.terminals.stopAll()
	srv.services.stopAll()
	if srv.previews != nil {
		srv.previews.closeAll()
	}
	shutdownCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		_ = httpSrv.Close()
	}
	return nil
}

type server struct {
	version    string
	configBase string
	configDir  string
	repos      *RepositoryStore
	// cliEnv resolves the CLI install environment; tests override it.
	cliEnv func() (cliEnv, error)
	// store is the injected session list/history source (may be nil).
	store    SessionStore
	sessions *sessionManager
	// opener starts editor/Finder/browser programs; nil = startDetached.
	opener opener
	// terminals tracks the live terminal shells.
	terminals *terminalManager
	// services runs the Services tab's Makefile targets.
	services *serviceManager
	// port is the engine's own listening port (excluded from Preview).
	port int
	// settings manages the shared config (nil = settings routes answer 501).
	settings   SettingsService
	extensions ExtensionsService
	// hiddenPorts are the app's own UI dev server ports (from DevOrigins),
	// never offered in Preview.
	hiddenPorts   map[int]bool
	authFlows     *authFlows
	configChanged func(gen uint64)
	// platform is the platform connection (nil = platform routes answer 501).
	platform *platformManager
	// downloadsDirOverride is Options.DownloadsDir.
	downloadsDirOverride string
	// vnc holds the Bot computer viewer tickets (vnc.go).
	vnc *vncTickets
	// origins are the app's allowed Origins (DefaultOrigins plus the dev
	// origins); the proxied viewer may be framed only by them.
	origins []string
	// signInCleanups run (after the tickets are dropped) on every sign-in
	// change; features holding per-sign-in state register theirs here.
	signInCleanups []func()
	// previews are the Code Cloud preview listeners (nil without platform
	// sign-in).
	previews *previewManager
}

// signInChanged runs when the platform sign-in changes (a new sign-in or a
// disconnect): every ticket is dropped, which closes the viewer and
// terminal tunnels opened with them, then every registered cleanup runs.
func (s *server) signInChanged() {
	s.vnc.clear()
	for _, f := range s.signInCleanups {
		f()
	}
}

// bumpConfig records that the shared configuration changed: idle session
// children started before now are restarted before their next turn.
func (s *server) bumpConfig() {
	gen := s.sessions.gen.Add(1)
	if s.configChanged != nil {
		s.configChanged(gen)
	}
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pathHealth, s.handleHealth)
	mux.HandleFunc("GET "+pathConfigSummary, s.handleConfigSummary)
	mux.HandleFunc("GET "+pathRepositories, s.handleListRepositories)
	mux.HandleFunc("POST "+pathRepositories, s.handleAddRepository)
	mux.HandleFunc("DELETE "+pathRepositories+"/{id}", s.handleRemoveRepository)
	mux.HandleFunc("GET "+pathCLIStatus, s.handleCLIStatus)
	mux.HandleFunc("POST "+pathCLIInstall, s.handleCLIInstall)
	mux.HandleFunc("POST "+pathDownloads, s.handleSaveDownload)
	mux.HandleFunc("GET "+pathAppSandbox, handleAppSandbox)
	mux.HandleFunc("GET "+pathSpikeSSE, handleSpikeSSE)
	mux.HandleFunc("GET "+pathSpikeWS, handleSpikeWS())
	s.registerSessionRoutes(mux)
	s.registerSettingsRoutes(mux)
	s.registerExtensionsRoutes(mux)
	s.registerPlatformRoutes(mux)
	mux.HandleFunc("POST "+pathOpenURL, s.handleOpenURL)
	return s.withCodeTerminal(s.withVNC(s.withRemote(mux)))
}

func (s *server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.version, "configDir": s.configDir})
}

func (s *server) handleConfigSummary(w http.ResponseWriter, _ *http.Request) {
	summary, err := LoadConfigSummary(s.configBase)
	if err != nil {
		log.Printf("desktop-engine: config summary: %v", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *server) handleListRepositories(w http.ResponseWriter, r *http.Request) {
	list, err := s.repos.List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": list})
}

func (s *server) handleAddRepository(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	repo, err := s.repos.Add(r.Context(), body.Path)
	switch {
	case errors.Is(err, ErrDuplicate):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "already added", "repository": repo})
	case errors.Is(err, ErrInvalidPath):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusCreated, repo)
	}
}

func (s *server) handleRemoveRepository(w http.ResponseWriter, r *http.Request) {
	err := s.repos.Remove(r.PathValue("id"))
	switch {
	case errors.Is(err, ErrRepoNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) handleCLIStatus(w http.ResponseWriter, r *http.Request) {
	env, err := s.cliEnv()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, env.status(r.Context()))
}

func (s *server) handleCLIInstall(w http.ResponseWriter, r *http.Request) {
	var opts InstallOptions
	if r.ContentLength != 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&opts); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	env, err := s.cliEnv()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	st, err := env.install(r.Context(), opts)
	switch {
	case err == nil:
		log.Printf("desktop-engine: astonish command linked at %s", st.TargetPath)
		writeJSON(w, http.StatusOK, st)
	case errors.Is(err, ErrTargetIsFile), errors.Is(err, ErrTargetIsForeignLink),
		errors.Is(err, ErrTargetIsDirectory), errors.Is(err, ErrBundleNotInstalled):
		writeJSON(w, http.StatusConflict, map[string]any{"error": conflictCode(err), "status": st})
	case errors.Is(err, ErrCancelled):
		writeError(w, http.StatusBadRequest, ErrCancelled.Error())
	case errors.Is(err, ErrUnsupportedOS):
		writeError(w, http.StatusNotImplemented, ErrUnsupportedOS.Error())
	default:
		log.Printf("desktop-engine: cli install: %v", err)
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func conflictCode(err error) string {
	for _, e := range []error{ErrTargetIsFile, ErrTargetIsForeignLink, ErrTargetIsDirectory, ErrBundleNotInstalled} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return err.Error()
}

// logRequests records method, path and Origin (never headers or bodies, so the
// token is never logged) to the engine log for diagnostics.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A viewer or terminal ticket is a credential: only its first
		// characters are logged.
		log.Printf("desktop-engine: %s %s origin=%q", r.Method, redactTicketPath(r.URL.Path), r.Header.Get("Origin"))
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

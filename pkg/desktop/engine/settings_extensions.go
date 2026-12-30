package engine

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// MCPTransport is how an MCP server is reached.
type MCPTransport string

const (
	MCPTransportStdio MCPTransport = "stdio"
	MCPTransportSSE   MCPTransport = "sse"
	MCPTransportHTTP  MCPTransport = "http"
)

// MCPServer is one MCP server as listed in Settings. Environment values are
// never returned, only their keys.
type MCPServer struct {
	Name        string       `json:"name"`
	DisplayName string       `json:"displayName,omitempty"`
	Transport   MCPTransport `json:"transport"`
	Command     string       `json:"command,omitempty"`
	Args        []string     `json:"args"`
	URL         string       `json:"url,omitempty"`
	EnvKeys     []string     `json:"envKeys"`
	Enabled     bool         `json:"enabled"`
	// Standard marks a built-in server (CodeGraph, web search): it can only
	// be enabled or disabled.
	Standard bool `json:"standard"`
}

// MCPEnvInput is one environment entry of a saved server. Keep retains the
// stored value of Key (Value is ignored).
type MCPEnvInput struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
	Keep  bool   `json:"keep,omitempty"`
}

// MCPServerInput is the body of an MCP create/update.
type MCPServerInput struct {
	Transport MCPTransport  `json:"transport"`
	Command   string        `json:"command,omitempty"`
	Args      []string      `json:"args,omitempty"`
	URL       string        `json:"url,omitempty"`
	Env       []MCPEnvInput `json:"env,omitempty"`
	Enabled   *bool         `json:"enabled,omitempty"`
}

// MCPTestStatus is the outcome of an MCP server test.
type MCPTestStatus string

const (
	MCPTestHealthy MCPTestStatus = "healthy"
	MCPTestError   MCPTestStatus = "error"
)

// MCPTestResult is the result of starting a server and listing its tools.
type MCPTestResult struct {
	Status MCPTestStatus `json:"status"`
	Tools  []string      `json:"tools"`
	Error  string        `json:"error,omitempty"`
}

// WebSearchProvider is one web search option (the TUI's /websearch list).
type WebSearchProvider struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Kind        string `json:"kind"`
	Installed   bool   `json:"installed"`
	Active      bool   `json:"active"`
	RequiresKey bool   `json:"requiresKey"`
}

// PerplexityOption is a provider exposing Perplexity/Sonar models.
type PerplexityOption struct {
	Provider string   `json:"provider"`
	Models   []string `json:"models"`
}

// WebSearchState is the web search configuration.
type WebSearchState struct {
	Providers []WebSearchProvider `json:"providers"`
	Active    string              `json:"active"`
	// PerplexityProvider / PerplexityModel are the configured model-backed
	// search (empty when not set up). The selectable options are listed by
	// the separate, slower PerplexityOptions route.
	PerplexityProvider string `json:"perplexityProvider,omitempty"`
	PerplexityModel    string `json:"perplexityModel,omitempty"`
}

// SkillSource says where a skill comes from.
type SkillSource string

const (
	SkillBuiltin SkillSource = "builtin"
	SkillUser    SkillSource = "user"
	SkillExtra   SkillSource = "extra"
)

// SkillInfo is one skill.
type SkillInfo struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Source      SkillSource `json:"source"`
	Eligible    bool        `json:"eligible"`
	Missing     []string    `json:"missing"`
}

// SkillsState is the skills configuration.
type SkillsState struct {
	Enabled bool        `json:"enabled"`
	UserDir string      `json:"userDir"`
	Skills  []SkillInfo `json:"skills"`
}

// CodeIntelState is the code intelligence configuration.
type CodeIntelState struct {
	BuiltinTools bool `json:"builtinTools"`
	Codegraph    bool `json:"codegraph"`
	NpxAvailable bool `json:"npxAvailable"`
}

// CodegraphStatus is the state of one folder's CodeGraph index.
type CodegraphStatus string

const (
	CodegraphNone        CodegraphStatus = "none"
	CodegraphBuilding    CodegraphStatus = "building"
	CodegraphReady       CodegraphStatus = "ready"
	CodegraphFailed      CodegraphStatus = "failed"
	CodegraphUnavailable CodegraphStatus = "unavailable"
)

// CodegraphState is a folder's index state.
type CodegraphState struct {
	Status    CodegraphStatus `json:"status"`
	Error     string          `json:"error,omitempty"`
	UpdatedAt string          `json:"updatedAt,omitempty"`
}

// TerminalTheme is one `astonish code` palette.
type TerminalTheme struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Default bool   `json:"default,omitempty"`
}

// ThemeState is the terminal theme setting.
type ThemeState struct {
	Current string          `json:"current"`
	Themes  []TerminalTheme `json:"themes"`
}

// KnownFolder is a fixed folder the settings `open` route may open.
type KnownFolder string

const (
	FolderSkills KnownFolder = "skills"
	FolderConfig KnownFolder = "config"
	FolderLogs   KnownFolder = "logs"
)

// ExtensionsService manages MCP servers, web search, skills, code
// intelligence and the terminal theme, shared with `astonish code`. No method
// returns a secret value.
type ExtensionsService interface {
	ListMCP(ctx context.Context) ([]MCPServer, error)
	SaveMCP(ctx context.Context, name string, in MCPServerInput, create bool) error
	DeleteMCP(ctx context.Context, name string) error
	SetMCPEnabled(ctx context.Context, name string, on bool) error
	TestMCP(ctx context.Context, name string) (MCPTestResult, error)

	WebSearch(ctx context.Context) (WebSearchState, error)
	InstallWebSearch(ctx context.Context, id, apiKey string) error
	// PerplexityOptions lists the configured providers that offer
	// Perplexity/Sonar models. It queries every provider and can be slow.
	PerplexityOptions(ctx context.Context) ([]PerplexityOption, error)
	ConfigurePerplexity(ctx context.Context, provider, model string) error
	ClearWebSearch(ctx context.Context) error

	Skills(ctx context.Context) (SkillsState, error)
	SkillContent(ctx context.Context, name string) (string, error)
	CreateSkill(ctx context.Context, name, description string) (string, error)
	DeleteSkill(ctx context.Context, name string) error
	SetSkillsEnabled(ctx context.Context, on bool) error

	CodeIntel(ctx context.Context) (CodeIntelState, error)
	SetCodeIntel(ctx context.Context, builtinTools, codegraph bool) error
	CodegraphStatus(ctx context.Context, dir string) (CodegraphState, error)
	BuildCodegraph(ctx context.Context, dir string) error

	TerminalTheme(ctx context.Context) (ThemeState, error)
	SetTerminalTheme(ctx context.Context, id string) error

	KnownFolder(ctx context.Context, target KnownFolder) (string, error)
}

var (
	// ErrMCPExists rejects creating an MCP server whose name is taken.
	ErrMCPExists = errors.New("exists")
	// ErrMCPNotFound is returned for an unknown MCP server.
	ErrMCPNotFound = errors.New("MCP server not found")
	// ErrBuiltinServer rejects editing or deleting a built-in server.
	ErrBuiltinServer = errors.New("built-in server")
	// ErrSkillExists rejects creating a skill whose name is taken.
	ErrSkillExists = errors.New("exists")
	// ErrSkillNotFound is returned for an unknown skill.
	ErrSkillNotFound = errors.New("skill not found")
	// ErrSkillReadOnly rejects deleting a skill that is not the user's.
	ErrSkillReadOnly = errors.New("only your own skills can be deleted")
	// ErrCodegraphBusy rejects a second concurrent index build.
	ErrCodegraphBusy = errors.New("an index build is already running")
	// ErrInvalidSetting wraps a validation message.
	ErrInvalidSetting = errors.New("invalid setting")
)

var (
	mcpNameRE   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	skillNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// ValidMCPName reports whether name is an acceptable MCP server name.
func ValidMCPName(name string) bool { return mcpNameRE.MatchString(name) }

// ValidSkillName reports whether name is an acceptable skill name.
func ValidSkillName(name string) bool { return skillNameRE.MatchString(name) }

// ValidateMCPInput checks the transport-specific required fields.
func ValidateMCPInput(in MCPServerInput) error {
	switch in.Transport {
	case MCPTransportStdio, "":
		if strings.TrimSpace(in.Command) == "" {
			return errors.New("a command is required")
		}
	case MCPTransportSSE, MCPTransportHTTP:
		u, err := url.Parse(strings.TrimSpace(in.URL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("an http(s) URL is required")
		}
	default:
		return errors.New("transport must be stdio, sse or http")
	}
	for _, e := range in.Env {
		if strings.TrimSpace(e.Key) == "" {
			return errors.New("environment variable names cannot be empty")
		}
	}
	return nil
}

const (
	pathSettings     = "/local/v1/settings"
	pathSettingsMCP  = pathSettings + "/mcp"
	pathSettingsWeb  = pathSettings + "/websearch"
	pathSettingsSkl  = pathSettings + "/skills"
	pathSettingsCI   = pathSettings + "/codeintel"
	pathSettingsThm  = pathSettings + "/terminal-theme"
	pathSettingsOpen = pathSettings + "/open"
	maxSkillContent  = 256 << 10
	mcpTestLimit     = 45 * time.Second
	webSearchLimit   = 30 * time.Second
)

func (s *server) registerExtensionsRoutes(mux *http.ServeMux) {
	x := s.needExtensions
	mux.HandleFunc("GET "+pathSettingsMCP, x(s.handleListMCP))
	mux.HandleFunc("POST "+pathSettingsMCP, x(s.handleCreateMCP))
	mux.HandleFunc("PUT "+pathSettingsMCP+"/{name}", x(s.handleUpdateMCP))
	mux.HandleFunc("DELETE "+pathSettingsMCP+"/{name}", x(s.handleDeleteMCP))
	mux.HandleFunc("POST "+pathSettingsMCP+"/{name}/enabled", x(s.handleMCPEnabled))
	mux.HandleFunc("POST "+pathSettingsMCP+"/{name}/test", x(s.handleTestMCP))

	mux.HandleFunc("GET "+pathSettingsWeb, x(s.handleWebSearch))
	mux.HandleFunc("POST "+pathSettingsWeb+"/install", x(s.handleInstallWebSearch))
	mux.HandleFunc("GET "+pathSettingsWeb+"/perplexity", x(s.handlePerplexityOptions))
	mux.HandleFunc("POST "+pathSettingsWeb+"/perplexity", x(s.handlePerplexity))
	mux.HandleFunc("DELETE "+pathSettingsWeb, x(s.handleClearWebSearch))

	mux.HandleFunc("GET "+pathSettingsSkl, x(s.handleSkills))
	mux.HandleFunc("POST "+pathSettingsSkl, x(s.handleCreateSkill))
	mux.HandleFunc("PUT "+pathSettingsSkl+"/enabled", x(s.handleSkillsEnabled))
	mux.HandleFunc("GET "+pathSettingsSkl+"/{name}/content", x(s.handleSkillContent))
	mux.HandleFunc("DELETE "+pathSettingsSkl+"/{name}", x(s.handleDeleteSkill))

	mux.HandleFunc("GET "+pathSettingsCI, x(s.handleCodeIntel))
	mux.HandleFunc("PUT "+pathSettingsCI, x(s.handleSetCodeIntel))
	mux.HandleFunc("GET "+pathRepositories+"/{rid}/codegraph", x(s.handleCodegraphStatus))
	mux.HandleFunc("POST "+pathRepositories+"/{rid}/codegraph/build", x(s.handleBuildCodegraph))

	mux.HandleFunc("GET "+pathSettingsThm, x(s.handleTerminalTheme))
	mux.HandleFunc("PUT "+pathSettingsThm, x(s.handleSetTerminalTheme))

	mux.HandleFunc("POST "+pathSettingsOpen, x(s.handleOpenKnownFolder))
}

// needExtensions answers 501 when no extensions service is configured.
func (s *server) needExtensions(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.extensions == nil {
			writeError(w, http.StatusNotImplemented, "settings are not available")
			return
		}
		h(w, r)
	}
}

// writeExtensionsError maps extension sentinels to status codes.
func writeExtensionsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrMCPExists), errors.Is(err, ErrSkillExists):
		writeError(w, http.StatusConflict, "exists")
	case errors.Is(err, ErrBuiltinServer):
		writeError(w, http.StatusConflict, ErrBuiltinServer.Error())
	case errors.Is(err, ErrCodegraphBusy):
		writeError(w, http.StatusConflict, ErrCodegraphBusy.Error())
	case errors.Is(err, ErrMCPNotFound), errors.Is(err, ErrSkillNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrSkillReadOnly):
		writeError(w, http.StatusForbidden, ErrSkillReadOnly.Error())
	case errors.Is(err, ErrInvalidSetting):
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ErrInvalidSetting.Error()+": "))
	default:
		log.Printf("desktop-engine: settings: %v", err)
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// --- MCP ---

func (s *server) handleListMCP(w http.ResponseWriter, r *http.Request) {
	list, err := s.extensions.ListMCP(r.Context())
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	if list == nil {
		list = []MCPServer{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": list})
}

func (s *server) saveMCP(w http.ResponseWriter, r *http.Request, name string, in MCPServerInput, create bool) bool {
	if !ValidMCPName(name) {
		writeError(w, http.StatusBadRequest, "Use 1–64 letters, digits, dots, dashes or underscores for the name")
		return false
	}
	if err := ValidateMCPInput(in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	if err := s.extensions.SaveMCP(r.Context(), name, in, create); err != nil {
		writeExtensionsError(w, err)
		return false
	}
	s.bumpConfig()
	return true
}

func (s *server) handleCreateMCP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
		MCPServerInput
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	if s.saveMCP(w, r, body.Name, body.MCPServerInput, true) {
		writeJSON(w, http.StatusCreated, map[string]string{"name": body.Name})
	}
}

func (s *server) handleUpdateMCP(w http.ResponseWriter, r *http.Request) {
	var in MCPServerInput
	if !decodeJSONBody(w, r, maxSettingsBody, &in) {
		return
	}
	name := r.PathValue("name")
	if s.saveMCP(w, r, name, in, false) {
		writeJSON(w, http.StatusOK, map[string]string{"name": name})
	}
}

func (s *server) handleDeleteMCP(w http.ResponseWriter, r *http.Request) {
	if err := s.extensions.DeleteMCP(r.Context(), r.PathValue("name")); err != nil {
		writeExtensionsError(w, err)
		return
	}
	s.bumpConfig()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleMCPEnabled(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	if body.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	if err := s.extensions.SetMCPEnabled(r.Context(), r.PathValue("name"), *body.Enabled); err != nil {
		writeExtensionsError(w, err)
		return
	}
	s.bumpConfig()
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": *body.Enabled})
}

func (s *server) handleTestMCP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), mcpTestLimit)
	defer cancel()
	res, err := s.extensions.TestMCP(ctx, r.PathValue("name"))
	if err != nil {
		if errors.Is(err, ErrMCPNotFound) {
			writeExtensionsError(w, err)
			return
		}
		res = MCPTestResult{Status: MCPTestError, Error: err.Error()}
	}
	if res.Tools == nil {
		res.Tools = []string{}
	}
	writeJSON(w, http.StatusOK, res)
}

// --- Web search ---

func (s *server) handleWebSearch(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), webSearchLimit)
	defer cancel()
	st, err := s.extensions.WebSearch(ctx)
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	if st.Providers == nil {
		st.Providers = []WebSearchProvider{}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) handlePerplexityOptions(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), webSearchLimit)
	defer cancel()
	opts, err := s.extensions.PerplexityOptions(ctx)
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	if opts == nil {
		opts = []PerplexityOption{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"options": opts})
}

func (s *server) handleInstallWebSearch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		APIKey string `json:"apiKey"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	if strings.TrimSpace(body.ID) == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}
	if err := s.extensions.InstallWebSearch(r.Context(), body.ID, body.APIKey); err != nil {
		writeExtensionsError(w, err)
		return
	}
	s.bumpConfig()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handlePerplexity(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	if strings.TrimSpace(body.Provider) == "" || strings.TrimSpace(body.Model) == "" {
		writeError(w, http.StatusBadRequest, "provider and model are required")
		return
	}
	if err := s.extensions.ConfigurePerplexity(r.Context(), body.Provider, body.Model); err != nil {
		writeExtensionsError(w, err)
		return
	}
	s.bumpConfig()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleClearWebSearch(w http.ResponseWriter, r *http.Request) {
	if err := s.extensions.ClearWebSearch(r.Context()); err != nil {
		writeExtensionsError(w, err)
		return
	}
	s.bumpConfig()
	w.WriteHeader(http.StatusNoContent)
}

// --- Skills ---

func (s *server) handleSkills(w http.ResponseWriter, r *http.Request) {
	st, err := s.extensions.Skills(r.Context())
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	if st.Skills == nil {
		st.Skills = []SkillInfo{}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) handleSkillContent(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	content, err := s.extensions.SkillContent(r.Context(), name)
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	if len(content) > maxSkillContent {
		content = content[:maxSkillContent]
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(content))
}

func (s *server) handleCreateSkill(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	if !ValidSkillName(body.Name) {
		writeError(w, http.StatusBadRequest, "Use 1–64 lowercase letters, digits, dashes or underscores, starting with a letter or digit")
		return
	}
	path, err := s.extensions.CreateSkill(r.Context(), body.Name, strings.TrimSpace(body.Description))
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	s.bumpConfig()
	writeJSON(w, http.StatusCreated, map[string]string{"path": path})
}

func (s *server) handleDeleteSkill(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !ValidSkillName(name) {
		writeError(w, http.StatusBadRequest, "invalid skill name")
		return
	}
	if err := s.extensions.DeleteSkill(r.Context(), name); err != nil {
		writeExtensionsError(w, err)
		return
	}
	s.bumpConfig()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleSkillsEnabled(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	if body.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	if err := s.extensions.SetSkillsEnabled(r.Context(), *body.Enabled); err != nil {
		writeExtensionsError(w, err)
		return
	}
	s.bumpConfig()
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": *body.Enabled})
}

// --- Code intelligence ---

func (s *server) handleCodeIntel(w http.ResponseWriter, r *http.Request) {
	st, err := s.extensions.CodeIntel(r.Context())
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) handleSetCodeIntel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BuiltinTools *bool `json:"builtinTools"`
		Codegraph    *bool `json:"codegraph"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	cur, err := s.extensions.CodeIntel(r.Context())
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	if body.BuiltinTools != nil {
		cur.BuiltinTools = *body.BuiltinTools
	}
	if body.Codegraph != nil {
		cur.Codegraph = *body.Codegraph
	}
	if err := s.extensions.SetCodeIntel(r.Context(), cur.BuiltinTools, cur.Codegraph); err != nil {
		writeExtensionsError(w, err)
		return
	}
	s.bumpConfig()
	st, err := s.extensions.CodeIntel(r.Context())
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) handleCodegraphStatus(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	st, err := s.extensions.CodegraphStatus(r.Context(), repo.Path)
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) handleBuildCodegraph(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	if err := s.extensions.BuildCodegraph(r.Context(), repo.Path); err != nil {
		writeExtensionsError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, CodegraphState{Status: CodegraphBuilding})
}

// --- Terminal theme ---

func (s *server) handleTerminalTheme(w http.ResponseWriter, r *http.Request) {
	st, err := s.extensions.TerminalTheme(r.Context())
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) handleSetTerminalTheme(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	if err := s.extensions.SetTerminalTheme(r.Context(), strings.TrimSpace(body.ID)); err != nil {
		writeExtensionsError(w, err)
		return
	}
	st, err := s.extensions.TerminalTheme(r.Context())
	if err != nil {
		writeExtensionsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// --- Known folders ---

func (s *server) handleOpenKnownFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Target KnownFolder `json:"target"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	switch body.Target {
	case FolderSkills, FolderConfig, FolderLogs:
	default:
		writeError(w, http.StatusBadRequest, "target must be skills, config or logs")
		return
	}
	dir, err := s.extensions.KnownFolder(r.Context(), body.Target)
	if err != nil || dir == "" {
		writeError(w, http.StatusInternalServerError, "folder is not available")
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	prog := "xdg-open"
	if runtime.GOOS == "darwin" {
		prog = "open"
	}
	open := s.opener
	if open == nil {
		open = startDetached
	}
	if err := open(prog, []string{dir}, LoginEnv(r.Context())); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"opened": string(body.Target), "path": dir})
}

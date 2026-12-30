package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/engine"
	"github.com/SAP/astonish/pkg/mcp"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/tui"
	"gopkg.in/yaml.v3"
)

var _ engine.ExtensionsService = (*DesktopSettings)(nil)

const (
	mcpTestTimeout       = 40 * time.Second
	codegraphBuildLimit  = 10 * time.Minute
	codegraphServerID    = "codegraph"
	skillFileName        = "SKILL.md"
	codegraphOutputLimit = 500
)

// codegraphJob is one Settings-started index build.
type codegraphJob struct {
	status    engine.CodegraphStatus
	err       string
	updatedAt time.Time
}

// codegraphJobs tracks index builds per folder (in memory, engine lifetime).
type codegraphJobs struct {
	mu   sync.Mutex
	jobs map[string]*codegraphJob
}

func (j *codegraphJobs) get(dir string) *codegraphJob {
	j.mu.Lock()
	defer j.mu.Unlock()
	if job := j.jobs[dir]; job != nil {
		cp := *job
		return &cp
	}
	return nil
}

// start marks dir as building; false when a build is already running.
func (j *codegraphJobs) start(dir string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.jobs == nil {
		j.jobs = map[string]*codegraphJob{}
	}
	if job := j.jobs[dir]; job != nil && job.status == engine.CodegraphBuilding {
		return false
	}
	j.jobs[dir] = &codegraphJob{status: engine.CodegraphBuilding, updatedAt: time.Now()}
	return true
}

func (j *codegraphJobs) finish(dir string, err error, out string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job := &codegraphJob{status: engine.CodegraphReady, updatedAt: time.Now()}
	if err != nil {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > codegraphOutputLimit {
			msg = msg[len(msg)-codegraphOutputLimit:]
		}
		job.status, job.err = engine.CodegraphFailed, msg
	}
	j.jobs[dir] = job
}

// loginEnv returns the login environment (nil = the process environment).
func (s *DesktopSettings) loginEnv() []string {
	if s.env == nil {
		return nil
	}
	return s.env()
}

func (s *DesktopSettings) configDir() (string, error) {
	return config.ConfigDirFromBase(s.base)
}

// ensureConfigDir creates the config folder (a fresh install has none) so
// mcp_config.json can be written.
func (s *DesktopSettings) ensureConfigDir() error {
	dir, err := s.configDir()
	if err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o700)
}

// --- MCP servers ---

func transportOf(c config.MCPServerConfig) engine.MCPTransport {
	switch c.Transport {
	case "sse":
		return engine.MCPTransportSSE
	case "streamableHTTP", "streamable-http", "http":
		return engine.MCPTransportHTTP
	}
	return engine.MCPTransportStdio
}

func envKeys(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (s *DesktopSettings) ListMCP(context.Context) ([]engine.MCPServer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := config.LoadMCPConfigRaw()
	if err != nil {
		return nil, err
	}
	out := []engine.MCPServer{}
	for name, c := range config.FileMCPServers() {
		args := append([]string{}, c.Args...)
		out = append(out, engine.MCPServer{
			Name: name, Transport: transportOf(c), Command: c.Command, Args: args,
			URL: c.URL, EnvKeys: envKeys(c.Env), Enabled: c.IsEnabled(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	var std []engine.MCPServer
	for _, srv := range config.GetStandardServers() {
		if srv.Kind == "model" || len(srv.EnvVars) > 0 {
			// Key-based and model-backed servers are managed in Web search.
			continue
		}
		enabled := true
		if c, ok := raw.MCPServers[srv.ID]; ok {
			enabled = c.IsEnabled()
		}
		std = append(std, engine.MCPServer{
			Name: srv.ID, DisplayName: srv.DisplayName, Transport: engine.MCPTransportStdio,
			Command: srv.Command, Args: append([]string{}, srv.Args...), EnvKeys: []string{},
			Enabled: enabled, Standard: true,
		})
	}
	return append(out, std...), nil
}

func (s *DesktopSettings) SaveMCP(_ context.Context, name string, in engine.MCPServerInput, create bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureConfigDir(); err != nil {
		return err
	}
	if config.GetStandardServerIDs()[name] {
		return engine.ErrBuiltinServer
	}
	raw, err := config.LoadMCPConfigRaw()
	if err != nil {
		return err
	}
	existing, exists := raw.MCPServers[name]
	if create && exists {
		return engine.ErrMCPExists
	}
	if !create && !exists {
		return engine.ErrMCPNotFound
	}
	c := config.MCPServerConfig{Enabled: in.Enabled}
	if c.Enabled == nil {
		on := true
		if !create {
			on = existing.IsEnabled()
		}
		c.Enabled = &on
	}
	switch in.Transport {
	case engine.MCPTransportSSE:
		c.Transport, c.URL = "sse", strings.TrimSpace(in.URL)
	case engine.MCPTransportHTTP:
		c.Transport, c.URL = "streamableHTTP", strings.TrimSpace(in.URL)
	default:
		c.Transport = "stdio"
		c.Command = strings.TrimSpace(in.Command)
		for _, a := range in.Args {
			if a = strings.TrimSpace(a); a != "" {
				c.Args = append(c.Args, a)
			}
		}
	}
	if len(in.Env) > 0 {
		c.Env = map[string]string{}
		for _, e := range in.Env {
			key := strings.TrimSpace(e.Key)
			if e.Keep {
				v, ok := existing.Env[key]
				if !ok {
					return fmt.Errorf("%w: %s has no stored value", engine.ErrInvalidSetting, key)
				}
				c.Env[key] = v
				continue
			}
			c.Env[key] = e.Value
		}
	}
	raw.MCPServers[name] = c
	return config.SaveMCPConfig(raw)
}

func (s *DesktopSettings) DeleteMCP(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureConfigDir(); err != nil {
		return err
	}
	if config.GetStandardServerIDs()[name] {
		return engine.ErrBuiltinServer
	}
	if err := config.DeleteMCPServer(name); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return engine.ErrMCPNotFound
		}
		return err
	}
	return nil
}

func (s *DesktopSettings) SetMCPEnabled(_ context.Context, name string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureConfigDir(); err != nil {
		return err
	}
	std := config.GetStandardServerIDs()[name]
	if !std {
		if _, ok := config.FileMCPServers()[name]; !ok {
			return engine.ErrMCPNotFound
		}
	}
	if err := config.SetMCPServerEnabled(name, on); err != nil {
		if strings.Contains(err.Error(), "not found") {
			return engine.ErrMCPNotFound
		}
		return err
	}
	return nil
}

func (s *DesktopSettings) TestMCP(ctx context.Context, name string) (engine.MCPTestResult, error) {
	s.mu.Lock()
	cfg, err := config.LoadMCPConfig()
	s.mu.Unlock()
	if err != nil {
		return engine.MCPTestResult{}, err
	}
	srv, ok := cfg.MCPServers[name]
	if !ok {
		return engine.MCPTestResult{}, engine.ErrMCPNotFound
	}
	on := true
	srv.Enabled = &on
	if transportOf(srv) == engine.MCPTransportStdio {
		if _, has := srv.Env["PATH"]; !has {
			if p := envPATH(s.loginEnv()); p != "" {
				env := make(map[string]string, len(srv.Env)+1)
				for k, v := range srv.Env {
					env[k] = v
				}
				env["PATH"] = p
				srv.Env = env
			}
		}
		if cmd := srv.Command; cmd != "" && !filepath.IsAbs(cmd) {
			if p, ok := lookPathEnv(srv.Env["PATH"], cmd); ok {
				srv.Command = p
			}
		}
	}
	mgr := mcp.NewManagerFromConfig(&config.MCPConfig{MCPServers: map[string]config.MCPServerConfig{name: srv}})
	if dir, err := s.configDir(); err == nil {
		if store, err := credentials.Open(dir); err == nil && store != nil {
			mgr.SetCredentialResolver(store)
		}
	}
	defer mgr.Cleanup()
	tctx, cancel := context.WithTimeout(ctx, mcpTestTimeout)
	defer cancel()
	named, err := mgr.InitializeSingleToolset(tctx, name)
	if err != nil || named == nil {
		msg := "the server did not start"
		if err != nil {
			msg = err.Error()
		}
		return engine.MCPTestResult{Status: engine.MCPTestError, Error: msg}, nil
	}
	tools, err := named.Toolset.Tools(&minimalReadonlyContext{Context: tctx})
	if err != nil {
		msg := err.Error()
		if st := strings.TrimSpace(mcp.GetStderr(named.Stderr)); st != "" {
			msg += " (" + tailText(st, 300) + ")"
		}
		return engine.MCPTestResult{Status: engine.MCPTestError, Error: msg}, nil
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name())
	}
	sort.Strings(names)
	return engine.MCPTestResult{Status: engine.MCPTestHealthy, Tools: names}, nil
}

func tailText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func envPATH(env []string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], "PATH="); ok {
			return v
		}
	}
	return ""
}

// lookPathEnv finds name in the PATH list path ("" = the process PATH).
func lookPathEnv(path, name string) (string, bool) {
	if path == "" {
		p, err := exec.LookPath(name)
		return p, err == nil
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, true
		}
	}
	return "", false
}

// --- Web search ---

func (s *DesktopSettings) WebSearch(ctx context.Context) (engine.WebSearchState, error) {
	s.mu.Lock()
	a, err := s.load()
	s.mu.Unlock()
	if err != nil {
		return engine.WebSearchState{}, err
	}
	list, err := a.b.ListWebSearchProviders(ctx)
	if err != nil {
		return engine.WebSearchState{}, err
	}
	st := engine.WebSearchState{
		Active:             a.cfg.General.WebSearchTool,
		PerplexityProvider: a.cfg.PerplexityWebSearch.Provider,
		PerplexityModel:    a.cfg.PerplexityWebSearch.Model,
	}
	for _, p := range list {
		installed := p.Installed
		if p.RequiresKey {
			ws, ok := a.cfg.WebServers[p.ID]
			installed = a.secret("web_servers."+p.ID+".api_key") != "" || (ok && ws.APIKey != "")
		}
		st.Providers = append(st.Providers, engine.WebSearchProvider{
			ID: p.ID, DisplayName: p.DisplayName, Description: p.Description, Kind: p.Kind,
			Installed: installed, Active: p.Active, RequiresKey: p.RequiresKey,
		})
	}
	return st, nil
}

// perplexityProbeLimit bounds one provider's model listing, so one slow or
// unreachable provider cannot hold up the others.
const perplexityProbeLimit = 12 * time.Second

// isSonarModel matches the model ids /websearch accepts for Perplexity.
func isSonarModel(id string) bool {
	m := strings.ToLower(id)
	return strings.Contains(m, "perplexity") || strings.Contains(m, "sonar") || strings.Contains(m, "pplx")
}

// PerplexityOptions lists providers offering Sonar models, querying all
// providers in parallel (the TUI's ListPerplexityOptions queries them one by
// one, which takes tens of seconds with several remote providers).
func (s *DesktopSettings) PerplexityOptions(ctx context.Context) ([]engine.PerplexityOption, error) {
	s.mu.Lock()
	a, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	cfg := a.resolved()
	s.mu.Unlock()

	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		out []engine.PerplexityOption
	)
	for name := range cfg.Providers {
		if name == "" || strings.HasPrefix(name, "__") {
			continue
		}
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, perplexityProbeLimit)
			defer cancel()
			ids, err := provider.ListModelsForProvider(pctx, name, cfg)
			if err != nil {
				return
			}
			var models []string
			for _, id := range ids {
				if isSonarModel(id) {
					models = append(models, id)
				}
			}
			if len(models) == 0 {
				return
			}
			sort.Strings(models)
			mu.Lock()
			out = append(out, engine.PerplexityOption{Provider: name, Models: models})
			mu.Unlock()
		}(name)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out, nil
}

func (s *DesktopSettings) InstallWebSearch(ctx context.Context, id, apiKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.load()
	if err != nil {
		return err
	}
	srv := config.GetStandardServer(id)
	if srv == nil || srv.Category != "web" || srv.Kind == "model" {
		return fmt.Errorf("%w: unknown web search provider %q", engine.ErrInvalidSetting, id)
	}
	if strings.TrimSpace(apiKey) == "" {
		// Re-select an installed provider without replacing its key.
		ws, ok := a.cfg.WebServers[id]
		if a.secret("web_servers."+id+".api_key") == "" && (!ok || ws.APIKey == "") {
			return fmt.Errorf("%w: an API key is required", engine.ErrInvalidSetting)
		}
		a.cfg.General.WebSearchTool = srv.WebSearchTool
		a.cfg.General.WebExtractTool = srv.WebExtractTool
		return a.b.saveAppConfig()
	}
	if err := a.b.InstallWebSearch(ctx, id, apiKey); err != nil {
		return invalidSetting(err)
	}
	return nil
}

func (s *DesktopSettings) ConfigurePerplexity(ctx context.Context, providerName, model string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.load()
	if err != nil {
		return err
	}
	if _, ok := a.cfg.Providers[providerName]; !ok {
		return fmt.Errorf("%w: provider %q is not configured", engine.ErrInvalidSetting, providerName)
	}
	if err := a.b.ConfigurePerplexityWebSearch(ctx, providerName, model); err != nil {
		return invalidSetting(err)
	}
	return nil
}

func (s *DesktopSettings) ClearWebSearch(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.load()
	if err != nil {
		return err
	}
	return a.b.ClearWebSearch(ctx)
}

// invalidSetting turns validation errors into ErrInvalidSetting.
func invalidSetting(err error) error {
	msg := err.Error()
	for _, w := range []string{"required", "unknown", "must", "invalid"} {
		if strings.Contains(msg, w) {
			return fmt.Errorf("%w: %s", engine.ErrInvalidSetting, msg)
		}
	}
	return err
}

// --- Skills ---

// userSkillsDir is the user skills folder for this config base.
func (s *DesktopSettings) userSkillsDir(cfg *config.AppConfig) (string, error) {
	if cfg.Skills.UserDir != "" {
		return cfg.Skills.UserDir, nil
	}
	dir, err := s.configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "skills"), nil
}

func (s *DesktopSettings) loadSkills() (*config.AppConfig, string, []skills.Skill, error) {
	cfg, err := config.LoadAppConfigFromBase(s.base)
	if err != nil {
		return nil, "", nil, err
	}
	userDir, err := s.userSkillsDir(cfg)
	if err != nil {
		return nil, "", nil, err
	}
	merged := map[string]skills.Skill{}
	for _, sk := range skills.BuiltinSkillsForCode() {
		merged[strings.ToLower(sk.Name)] = sk
	}
	loaded, err := skills.LoadSkills(userDir, cfg.Skills.ExtraDirs, cfg.Skills.Allowlist)
	if err == nil {
		for _, sk := range loaded {
			merged[strings.ToLower(sk.Name)] = sk
		}
	}
	out := make([]skills.Skill, 0, len(merged))
	for _, sk := range merged {
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return cfg, userDir, out, nil
}

func skillSource(src string) engine.SkillSource {
	switch src {
	case "user":
		return engine.SkillUser
	case "builtin":
		return engine.SkillBuiltin
	}
	return engine.SkillExtra
}

func (s *DesktopSettings) Skills(context.Context) (engine.SkillsState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, userDir, list, err := s.loadSkills()
	if err != nil {
		return engine.SkillsState{}, err
	}
	st := engine.SkillsState{Enabled: cfg.Skills.IsSkillsEnabled(), UserDir: userDir, Skills: []engine.SkillInfo{}}
	for _, sk := range list {
		missing := append([]string{}, sk.MissingRequirements()...)
		st.Skills = append(st.Skills, engine.SkillInfo{
			Name: sk.Name, Description: sk.Description, Source: skillSource(sk.Source),
			Eligible: len(missing) == 0, Missing: missing,
		})
	}
	return st, nil
}

func (s *DesktopSettings) findSkill(name string) (*skills.Skill, string, error) {
	_, userDir, list, err := s.loadSkills()
	if err != nil {
		return nil, "", err
	}
	for i := range list {
		if strings.EqualFold(list[i].Name, name) {
			return &list[i], userDir, nil
		}
	}
	return nil, userDir, engine.ErrSkillNotFound
}

func (s *DesktopSettings) SkillContent(_ context.Context, name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sk, _, err := s.findSkill(name)
	if err != nil {
		return "", err
	}
	if sk.FilePath != "" {
		data, err := os.ReadFile(sk.FilePath)
		if err == nil {
			return string(data), nil
		}
	}
	return sk.Content, nil
}

func (s *DesktopSettings) CreateSkill(_ context.Context, name, description string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !engine.ValidSkillName(name) {
		return "", fmt.Errorf("%w: invalid skill name", engine.ErrInvalidSetting)
	}
	if _, _, err := s.findSkill(name); err == nil {
		return "", engine.ErrSkillExists
	}
	cfg, err := config.LoadAppConfigFromBase(s.base)
	if err != nil {
		return "", err
	}
	userDir, err := s.userSkillsDir(cfg)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(userDir, name)
	if _, err := os.Stat(dir); err == nil {
		return "", engine.ErrSkillExists
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if description == "" {
		description = "Describe when to use this skill."
	}
	// A YAML encoder quotes and escapes the description (quotes, backslashes,
	// ": ", line breaks), so it reads back unchanged.
	// The description is double-quoted, so even "\r" is written as an escape.
	front, err := yaml.Marshal(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "name"}, {Kind: yaml.ScalarNode, Value: name},
		{Kind: yaml.ScalarNode, Value: "description"}, {Kind: yaml.ScalarNode, Style: yaml.DoubleQuotedStyle, Value: description},
	}})
	if err != nil {
		return "", err
	}
	body := "---\n" + string(front) + "---\n\n# " + name + "\n\nWrite the instructions for this skill here.\n"
	path := filepath.Join(dir, skillFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- name validated, inside the skills folder
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", engine.ErrSkillExists
		}
		return "", err
	}
	if _, err := f.WriteString(body); err != nil {
		_ = f.Close()
		return "", err
	}
	return path, f.Close()
}

func (s *DesktopSettings) DeleteSkill(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sk, userDir, err := s.findSkill(name)
	if err != nil {
		return err
	}
	if sk.Source != "user" || sk.Directory == "" {
		return engine.ErrSkillReadOnly
	}
	root, err := filepath.Abs(userDir)
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(sk.Directory)
	if err != nil {
		return err
	}
	if rr, err := filepath.EvalSymlinks(root); err == nil {
		root = rr
	}
	if rd, err := filepath.EvalSymlinks(dir); err == nil {
		dir = rd
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return engine.ErrSkillReadOnly
	}
	return os.RemoveAll(dir)
}

func (s *DesktopSettings) SetSkillsEnabled(_ context.Context, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.load()
	if err != nil {
		return err
	}
	a.cfg.Skills.Enabled = &on
	return a.b.saveAppConfig()
}

// --- Code intelligence ---

func (s *DesktopSettings) npxAvailable() bool {
	env := s.loginEnv()
	if s.lookNpx != nil {
		return s.lookNpx(env)
	}
	_, ok := lookPathEnv(envPATH(env), "npx")
	return ok
}

func (s *DesktopSettings) CodeIntel(context.Context) (engine.CodeIntelState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := config.LoadAppConfigFromBase(s.base)
	if err != nil {
		return engine.CodeIntelState{}, err
	}
	raw, err := config.LoadMCPConfigRaw()
	if err != nil {
		return engine.CodeIntelState{}, err
	}
	cg := true
	if c, ok := raw.MCPServers[codegraphServerID]; ok {
		cg = c.IsEnabled()
	}
	return engine.CodeIntelState{BuiltinTools: cfg.CodeIntel.IsEnabled(), Codegraph: cg, NpxAvailable: s.npxAvailable()}, nil
}

func (s *DesktopSettings) SetCodeIntel(_ context.Context, builtinTools, codegraph bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureConfigDir(); err != nil {
		return err
	}
	a, err := s.load()
	if err != nil {
		return err
	}
	a.cfg.CodeIntel.Enabled = &builtinTools
	if err := a.b.saveAppConfig(); err != nil {
		return err
	}
	return config.SetMCPServerEnabled(codegraphServerID, codegraph)
}

func (s *DesktopSettings) CodegraphStatus(_ context.Context, dir string) (engine.CodegraphState, error) {
	if job := s.codegraph.get(dir); job != nil && job.status != engine.CodegraphReady {
		return engine.CodegraphState{Status: job.status, Error: job.err, UpdatedAt: job.updatedAt.UTC().Format(time.RFC3339)}, nil
	}
	if (hostCodegraphExecutor{}).IndexExists(context.Background(), dir) {
		st := engine.CodegraphState{Status: engine.CodegraphReady}
		if info, err := os.Stat(filepath.Join(dir, ".codegraph")); err == nil {
			st.UpdatedAt = info.ModTime().UTC().Format(time.RFC3339)
		}
		return st, nil
	}
	if !s.npxAvailable() {
		return engine.CodegraphState{Status: engine.CodegraphUnavailable, Error: "Requires Node.js (npx)"}, nil
	}
	return engine.CodegraphState{Status: engine.CodegraphNone}, nil
}

func (s *DesktopSettings) BuildCodegraph(_ context.Context, dir string) error {
	if s.codegraphInit == nil && !s.npxAvailable() {
		return fmt.Errorf("%w: Requires Node.js (npx)", engine.ErrInvalidSetting)
	}
	if !s.codegraph.start(dir) {
		return engine.ErrCodegraphBusy
	}
	build := s.codegraphInit
	if build == nil {
		build = BuildCodegraphIndex
	}
	env := s.loginEnv()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), codegraphBuildLimit)
		defer cancel()
		out, err := build(ctx, dir, env)
		s.codegraph.finish(dir, err, out)
	}()
	return nil
}

// --- Terminal theme ---

func (s *DesktopSettings) TerminalTheme(context.Context) (engine.ThemeState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := engine.ThemeState{}
	for _, t := range tui.BuiltinCodeThemes() {
		st.Themes = append(st.Themes, engine.TerminalTheme{ID: string(t.ID), Label: t.Label, Default: t.Default})
		if t.Default && st.Current == "" {
			st.Current = string(t.ID)
		}
	}
	if p, err := config.LoadCodeUIPreferencesFrom(s.base); err == nil && p.ThemeID != "" {
		st.Current = p.ThemeID
	}
	return st, nil
}

func (s *DesktopSettings) SetTerminalTheme(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := tui.ResolveCodeTheme(tui.CodeThemeID(id)); err != nil || id == "" {
		return fmt.Errorf("%w: unknown terminal theme %q", engine.ErrInvalidSetting, id)
	}
	return config.SaveCodeUIPreferences(config.CodeUIPreferences{ThemeID: id})
}

// --- Known folders ---

func (s *DesktopSettings) KnownFolder(_ context.Context, target engine.KnownFolder) (string, error) {
	dir, err := s.configDir()
	if err != nil {
		return "", err
	}
	switch target {
	case engine.FolderConfig:
		return dir, nil
	case engine.FolderLogs:
		return filepath.Join(dir, "logs"), nil
	case engine.FolderSkills:
		cfg, err := config.LoadAppConfigFromBase(s.base)
		if err != nil {
			return "", err
		}
		return s.userSkillsDir(cfg)
	}
	return "", fmt.Errorf("%w: unknown folder", engine.ErrInvalidSetting)
}

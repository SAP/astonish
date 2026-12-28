package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/spec"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
)

// PluginServerPrefix prefixes every MCP server contributed by a plugin.
const PluginServerPrefix = "plg_"

// SandboxPluginRoot is the in-sandbox directory plugin packages are unpacked
// into (one subdirectory per digest hex). Mirrors sandbox.PluginBundleBaseDir.
const SandboxPluginRoot = "/opt/astonish/plugins"

// SandboxPluginDataRoot is the in-sandbox parent of per-user plugin data dirs.
const SandboxPluginDataRoot = "/var/lib/astonish/plugin-data"

// maxPluginSkillFileBytes caps auxiliary skill files served from packages.
const maxPluginSkillFileBytes = 1 << 20

// ErrPluginSkillReadOnly is returned by every mutating method of the plugin
// skill store.
var ErrPluginSkillReadOnly = errors.New("plugin skills are read-only")

// RuntimeOptions controls BuildContributions.
type RuntimeOptions struct {
	// SandboxEnabled allows stdio servers (they only ever run in the sandbox).
	SandboxEnabled bool
	// Cache is the local package cache; nil uses DefaultCache().
	Cache *PackageCache
	// UserID seeds the per-user PLUGIN_DATA directory hash; when empty the
	// user id from the context is used, then the plugin key.
	UserID string
}

// Contributions is what the requesting user's enabled plugins add to a chat
// runtime.
type Contributions struct {
	// Skills are named "<plugin>:<skill>" and carry Source "plugin".
	Skills []skills.Skill
	// SkillStore is the read-only store serving Skills (nil when none).
	SkillStore store.SkillStore
	// MCPServers are keyed by "plg_<plugin>_<server>".
	MCPServers map[string]config.MCPServerConfig
	// CachedTools holds discovered tool schemas per contributed server name.
	CachedTools map[string]json.RawMessage
	// ServerPlugin maps a contributed server name to its plugin key.
	ServerPlugin map[string]string
	// ServerSource maps a contributed server name to the server name declared
	// by the plugin (the key used for catalog cached tools).
	ServerSource map[string]string
	// ServerScope maps a contributed server name to its catalog scope.
	ServerScope map[string]store.PluginScope
}

// Empty reports whether c contributes nothing.
func (c *Contributions) Empty() bool {
	return c == nil || (len(c.Skills) == 0 && len(c.MCPServers) == 0)
}

// PluginKeyForServer returns the plugin key a contributed server belongs to.
func (c *Contributions) PluginKeyForServer(server string) (string, bool) {
	if c == nil {
		return "", false
	}
	k, ok := c.ServerPlugin[server]
	return k, ok
}

type contributionsKey struct{}

// WithContributions attaches c to ctx.
func WithContributions(ctx context.Context, c *Contributions) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, contributionsKey{}, c)
}

// ContributionsFromContext returns the contributions attached to ctx, or nil.
func ContributionsFromContext(ctx context.Context) *Contributions {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(contributionsKey{}).(*Contributions)
	return c
}

// PluginKeyForServer returns the plugin key of a contributed server using the
// contributions on ctx.
func PluginKeyForServer(ctx context.Context, server string) (string, bool) {
	return ContributionsFromContext(ctx).PluginKeyForServer(server)
}

// IsPluginServerName reports whether name is a plugin-contributed server.
func IsPluginServerName(name string) bool { return strings.HasPrefix(name, PluginServerPrefix) }

var serverNameSanitizer = regexp.MustCompile(`[^a-z0-9_]+`)

const maxServerNameLen = 64

// ServerName returns the sanitized runtime name "plg_<plugin>_<server>"
// ([a-z0-9_], at most 64 characters).
func ServerName(plugin, server string) string {
	clean := func(s string) string {
		s = serverNameSanitizer.ReplaceAllString(strings.ToLower(s), "_")
		return strings.Trim(s, "_")
	}
	name := PluginServerPrefix + clean(plugin) + "_" + clean(server)
	if len(name) > maxServerNameLen {
		name = name[:maxServerNameLen-9] + "_" + shortHash(plugin+"\x00"+server, 8)
	}
	return name
}

// uniqueServerName resolves collisions with a hash suffix.
func uniqueServerName(base, key, server string, taken map[string]config.MCPServerConfig) string {
	if _, ok := taken[base]; !ok {
		return base
	}
	suffix := "_" + shortHash(key+"\x00"+server, 8)
	if len(base)+len(suffix) > maxServerNameLen {
		base = base[:maxServerNameLen-len(suffix)]
	}
	return base + suffix
}

func shortHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}

// PluginDataDir returns the in-sandbox per-user data directory of a plugin.
func PluginDataDir(userID, key string) string {
	return SandboxPluginDataRoot + "/" + shortHash(userID+key, 16)
}

// BuildContributions computes what the requesting user's enabled plugins
// contribute. Plugins that fail to materialise are logged and skipped.
func BuildContributions(ctx context.Context, svc *store.Services, opts RuntimeOptions) (*Contributions, error) {
	c := &Contributions{
		MCPServers:   map[string]config.MCPServerConfig{},
		CachedTools:  map[string]json.RawMessage{},
		ServerPlugin: map[string]string{},
		ServerSource: map[string]string{},
		ServerScope:  map[string]store.PluginScope{},
	}
	if svc == nil || svc.PluginEnablements == nil {
		return c, nil
	}
	list, err := Resolve(ctx, svc)
	if err != nil {
		return c, err
	}
	enabled := EnabledForRuntime(list)
	if len(enabled) == 0 {
		return c, nil
	}
	cache := opts.Cache
	if cache == nil {
		if cache, err = DefaultCache(); err != nil {
			return c, err
		}
	}
	userID := opts.UserID
	if userID == "" {
		userID = store.UserIDFromContext(ctx)
	}
	ps := &pluginSkillStore{byName: map[string]*pluginSkill{}}
	var errs []error
	for _, ep := range enabled {
		cat := CatalogFor(svc, ep.Scope)
		digest := ep.Record.Digest
		dir, err := cache.Ensure(ctx, cat, digest)
		if err != nil {
			slog.Warn("plugins: package unavailable, skipping plugin", "plugin", ep.Key, "error", err)
			errs = append(errs, fmt.Errorf("%s: %w", ep.Key, err))
			continue
		}
		meta := ep.Plugin
		pluginName := meta.Name
		if pluginName == "" {
			pluginName = ep.Record.Name
		}
		for _, si := range meta.Skills {
			skillDir, err := spec.ContainedPath(dir, si.RelDir)
			if err != nil {
				slog.Warn("plugins: skill path escapes package", "plugin", ep.Key, "skill", si.Name, "error", err)
				continue
			}
			name := pluginName + ":" + si.Name
			sk := skills.Skill{
				Name:        name,
				Description: si.Description,
				Directory:   skillDir,
				FilePath:    filepath.Join(skillDir, "SKILL.md"),
				Source:      "plugin",
			}
			lower := strings.ToLower(name)
			if _, dup := ps.byName[lower]; dup {
				continue
			}
			c.Skills = append(c.Skills, sk)
			ps.byName[lower] = &pluginSkill{skill: sk, pluginKey: ep.Key}
			ps.order = append(ps.order, lower)
		}
		for _, s := range meta.MCPServers {
			cfg, ok := serverConfig(ctx, s, ep, meta.Format, cat, userID, opts.SandboxEnabled)
			if !ok {
				continue
			}
			name := uniqueServerName(ServerName(pluginName, s.Name), ep.Key, s.Name, c.MCPServers)
			c.MCPServers[name] = cfg
			c.ServerPlugin[name] = ep.Key
			c.ServerSource[name] = s.Name
			c.ServerScope[name] = ep.Scope
			if tools := cachedToolsFor(s, ep); len(tools) > 0 {
				c.CachedTools[name] = append(json.RawMessage(nil), tools...)
			}
		}
	}
	if len(c.Skills) > 0 {
		c.SkillStore = ps
	}
	return c, errors.Join(errs...)
}

// serverConfig maps one plugin MCP server to a runtime config. ok is false
// when the server cannot be mounted (declared headers, OAuth servers the user
// has not connected, stdio without sandbox).
//
// A connected OAuth server is mounted with an Authorization placeholder that
// references the requesting user's own personal credential; the placeholder
// is expanded only inside the sandbox node, never on the daemon.
func serverConfig(ctx context.Context, s plugins.MCPServerSpec, ep EffectivePlugin, format plugins.ManifestFormat, cat store.PluginCatalogStore, userID string, sandboxEnabled bool) (config.MCPServerConfig, bool) {
	if s.HasHeaders {
		return config.MCPServerConfig{}, false
	}
	if s.NeedsOAuth {
		return oauthServerConfig(s, ep)
	}
	switch s.Transport {
	case plugins.TransportStreamableHTTP:
		return config.MCPServerConfig{Transport: "streamableHTTP", URL: s.URL}, s.URL != ""
	case plugins.TransportSSE:
		return config.MCPServerConfig{Transport: "sse", URL: s.URL}, s.URL != ""
	case plugins.TransportStdio:
	default:
		return config.MCPServerConfig{}, false
	}
	if !sandboxEnabled || s.Command == "" {
		return config.MCPServerConfig{}, false
	}
	digestHex, err := DigestHex(ep.Record.Digest)
	if err != nil {
		return config.MCPServerConfig{}, false
	}
	root := SandboxPluginRoot + "/" + digestHex
	uid := userID
	if uid == "" {
		uid = ep.Key
	}
	data := PluginDataDir(uid, ep.Key)
	cmd := s.Command
	if strings.HasPrefix(cmd, "./") {
		cmd = path.Join(root, strings.TrimPrefix(cmd, "./"))
	}
	args := make([]string, len(s.Args))
	for i, a := range s.Args {
		args[i] = spec.ExpandPlaceholders(a, root, data, format)
	}
	env := map[string]string{}
	for k, v := range s.Env {
		env[k] = spec.ExpandPlaceholders(v, root, data, format)
	}
	for _, v := range s.Variables {
		if ep.Enablement == nil {
			continue
		}
		if cred := ep.Enablement.Variables[v]; cred != "" {
			env[v] = fmt.Sprintf("{{CREDENTIAL:%s:value}}", cred)
		}
	}
	cwd := root
	if s.Cwd != "" && s.Cwd != "." {
		cwd = path.Join(root, path.Clean("/"+s.Cwd))
	}
	digest := ep.Record.Digest
	return config.MCPServerConfig{
		Command:   cmd,
		Args:      args,
		Env:       env,
		Transport: "stdio",
		Bundle: &config.PluginBundle{
			Digest:  digest,
			Root:    root,
			DataDir: data,
			Cwd:     cwd,
			Load: func(ctx context.Context) ([]byte, error) {
				if cat == nil {
					return nil, errors.New("plugin catalog unavailable")
				}
				return cat.GetPackage(ctx, digest)
			},
		},
	}, true
}

// oauthServerConfig mounts a remote OAuth MCP server with the requesting
// user's connected credential as an Authorization placeholder. ok is false
// when the user has not connected the server (no credential reference) or
// the server is not a supported remote OAuth server.
func oauthServerConfig(s plugins.MCPServerSpec, ep EffectivePlugin) (config.MCPServerConfig, bool) {
	if !IsOAuthServer(s) || ep.Enablement == nil {
		return config.MCPServerConfig{}, false
	}
	if !OAuthConnected(s, ep.Enablement) {
		// Not connected, or connected for a different URL (the plugin
		// moved the server): the user must sign in again.
		return config.MCPServerConfig{}, false
	}
	cred := ep.Enablement.Variables[OAuthVariable(s.Name)]
	transport := "streamableHTTP"
	if s.Transport == plugins.TransportSSE {
		transport = "sse"
	}
	return config.MCPServerConfig{
		Transport: transport,
		URL:       s.URL,
		Env:       map[string]string{"Authorization": "Bearer {{CREDENTIAL:" + cred + ":token}}"},
	}, true
}

// cachedToolsFor returns the discovered tools of plugin server s for the
// requesting user. Tool lists of signed-in (OAuth) servers are discovered
// with that user's token and kept in the user's own enablement, never in the
// shared catalog record (they can name workspaces, projects or accounts);
// other servers use the catalog record.
func cachedToolsFor(s plugins.MCPServerSpec, ep EffectivePlugin) json.RawMessage {
	if IsOAuthServer(s) {
		if ep.Enablement == nil {
			return nil
		}
		return ep.Enablement.CachedTools[s.Name]
	}
	return ep.Record.CachedTools[s.Name]
}

// MergeMCP adds c's servers to cfg without overriding existing names.
func MergeMCP(cfg *config.MCPConfig, c *Contributions) *config.MCPConfig {
	if c == nil || len(c.MCPServers) == 0 {
		return cfg
	}
	if cfg == nil {
		cfg = &config.MCPConfig{}
	}
	if cfg.MCPServers == nil {
		cfg.MCPServers = map[string]config.MCPServerConfig{}
	}
	for name, srv := range c.MCPServers {
		if _, exists := cfg.MCPServers[name]; exists {
			continue
		}
		cfg.MCPServers[name] = srv
	}
	return cfg
}

// --- read-only plugin skill store ---

type pluginSkill struct {
	skill     skills.Skill
	pluginKey string
}

type pluginSkillStore struct {
	byName map[string]*pluginSkill
	order  []string
}

// NewPluginSkillStore returns a read-only store serving the given skills
// (each must carry Directory). Exposed for tests and adapters.
func NewPluginSkillStore(list []skills.Skill) store.SkillStore {
	ps := &pluginSkillStore{byName: map[string]*pluginSkill{}}
	for _, s := range list {
		lower := strings.ToLower(s.Name)
		if _, dup := ps.byName[lower]; dup {
			continue
		}
		ps.byName[lower] = &pluginSkill{skill: s}
		ps.order = append(ps.order, lower)
	}
	return ps
}

func (p *pluginSkillStore) toStore(ps *pluginSkill, withContent bool) store.Skill {
	s := store.Skill{
		Name:        ps.skill.Name,
		Description: ps.skill.Description,
		Source:      "plugin",
		Directory:   ps.skill.Directory,
		FilePath:    ps.skill.FilePath,
		// Plugin skills are admin-curated package content; they are usable
		// by skill_lookup without a per-team validation pass.
		ValidationStatus: skills.ValidationStatusClean,
	}
	if withContent {
		if data, err := readContained(ps.skill.Directory, "SKILL.md"); err == nil {
			s.Content = string(data)
			if parsed, err := skills.ParseSkillFile(ps.skill.FilePath, data); err == nil {
				s.OS, s.RequireBins, s.RequireEnv = parsed.OS, parsed.RequireBins, parsed.RequireEnv
			}
		}
	}
	return s
}

func (p *pluginSkillStore) LoadAll(context.Context) ([]store.Skill, error) {
	out := make([]store.Skill, 0, len(p.order))
	for _, n := range p.order {
		out = append(out, p.toStore(p.byName[n], true))
	}
	return out, nil
}

func (p *pluginSkillStore) List(context.Context) ([]store.Skill, error) {
	out := make([]store.Skill, 0, len(p.order))
	for _, n := range p.order {
		out = append(out, p.toStore(p.byName[n], false))
	}
	return out, nil
}

func (p *pluginSkillStore) Get(_ context.Context, name string) (*store.Skill, error) {
	ps, ok := p.byName[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return nil, nil
	}
	s := p.toStore(ps, true)
	return &s, nil
}

func (p *pluginSkillStore) Save(context.Context, *store.Skill) error { return ErrPluginSkillReadOnly }
func (p *pluginSkillStore) Delete(context.Context, string) error     { return ErrPluginSkillReadOnly }
func (p *pluginSkillStore) UpdateValidationStatus(context.Context, string, string, string) error {
	return ErrPluginSkillReadOnly
}
func (p *pluginSkillStore) SaveFile(context.Context, string, *store.SkillFile) error {
	return ErrPluginSkillReadOnly
}
func (p *pluginSkillStore) DeleteFile(context.Context, string, string, string) error {
	return ErrPluginSkillReadOnly
}

func (p *pluginSkillStore) ListFiles(_ context.Context, skillName string) ([]store.SkillFile, error) {
	ps, ok := p.byName[strings.ToLower(strings.TrimSpace(skillName))]
	if !ok {
		return nil, nil
	}
	root := ps.skill.Directory
	var out []store.SkillFile
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "SKILL.md" || rel == ".ready" {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		dir := path.Dir(rel)
		if dir == "." {
			dir = ""
		}
		out = append(out, store.SkillFile{Path: dir, Filename: path.Base(rel), SizeBytes: info.Size(), IsExecutable: info.Mode()&0o111 != 0})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Filename < out[j].Filename
	})
	return out, nil
}

func (p *pluginSkillStore) GetFile(_ context.Context, skillName, dir, filename string) (*store.SkillFile, error) {
	ps, ok := p.byName[strings.ToLower(strings.TrimSpace(skillName))]
	if !ok {
		return nil, nil
	}
	rel := filename
	if dir != "" {
		rel = dir + "/" + filename
	}
	data, err := readContained(ps.skill.Directory, rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	info, _ := os.Stat(filepath.Join(ps.skill.Directory, filepath.FromSlash(rel)))
	f := &store.SkillFile{Path: dir, Filename: filename, Content: string(data), SizeBytes: int64(len(data))}
	if info != nil {
		f.IsExecutable = info.Mode()&0o111 != 0
	}
	return f, nil
}

// readContained reads root/rel after a containment check, capped at 1 MiB.
func readContained(root, rel string) ([]byte, error) {
	if root == "" {
		return nil, fs.ErrNotExist
	}
	p, err := spec.ContainedPath(root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fs.ErrNotExist
	}
	if info.Size() > maxPluginSkillFileBytes {
		return nil, fmt.Errorf("file %q exceeds the %d byte plugin skill file limit", rel, maxPluginSkillFileBytes)
	}
	return os.ReadFile(p)
}

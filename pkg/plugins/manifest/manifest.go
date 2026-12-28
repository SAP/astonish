// Package manifest loads a plugin directory in any supported manifest format
// (Agent Plugins, Codex, Claude, Copilot legacy) into a normalised
// plugins.Plugin. It only reads files; nothing in the plugin is executed.
package manifest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/spec"
	"github.com/SAP/astonish/pkg/skills"
)

// MaxIconBytes is the largest icon accepted for a data URI.
const MaxIconBytes = 256 * 1024

// MaxManifestBytes bounds manifest and MCP declaration files.
const MaxManifestBytes = 1 << 20

// ErrNoManifest is returned when no manifest file exists in the plugin root.
var ErrNoManifest = errors.New("no plugin manifest found")

// Manifest file locations, in lookup order.
const (
	RootManifest   = "plugin.json"
	CodexManifest  = ".codex-plugin/plugin.json"
	ClaudeManifest = ".claude-plugin/plugin.json"
)

// ManifestFiles lists every manifest location (excluded from ExecFingerprint).
var ManifestFiles = []string{RootManifest, CodexManifest, ClaudeManifest}

// author accepts either a string or an object.
type author struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	URL   string `json:"url"`
}

func (a *author) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		a.Name = s
		return nil
	}
	type plain author
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*a = author(p)
	return nil
}

// stringList accepts a string or an array of strings.
type stringList []string

func (l *stringList) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*l = []string{s}
		return nil
	}
	var arr []string
	if err := json.Unmarshal(b, &arr); err != nil {
		return err
	}
	*l = arr
	return nil
}

// lenientManifest is the union of Codex, Claude and Copilot-legacy fields.
type lenientManifest struct {
	Name        string                     `json:"name"`
	DisplayName string                     `json:"displayName"`
	Version     string                     `json:"version"`
	Description string                     `json:"description"`
	Author      *author                    `json:"author"`
	Homepage    string                     `json:"homepage"`
	Repository  json.RawMessage            `json:"repository"`
	License     string                     `json:"license"`
	Keywords    []string                   `json:"keywords"`
	Skills      stringList                 `json:"skills"`
	MCPServers  json.RawMessage            `json:"mcpServers"`
	Apps        json.RawMessage            `json:"apps"`
	Hooks       json.RawMessage            `json:"hooks"`
	Agents      json.RawMessage            `json:"agents"`
	Commands    json.RawMessage            `json:"commands"`
	Extensions  map[string]json.RawMessage `json:"extensions"`
	Interface   struct {
		DisplayName       string     `json:"displayName"`
		ShortDescription  string     `json:"shortDescription"`
		LongDescription   string     `json:"longDescription"`
		DeveloperName     string     `json:"developerName"`
		Category          string     `json:"category"`
		Capabilities      []string   `json:"capabilities"`
		BrandColor        string     `json:"brandColor"`
		Logo              string     `json:"logo"`
		ComposerIcon      string     `json:"composerIcon"`
		DefaultPrompt     stringList `json:"defaultPrompt"`
		WebsiteURL        string     `json:"websiteURL"`
		PrivacyPolicyURL  string     `json:"privacyPolicyURL"`
		TermsOfServiceURL string     `json:"termsOfServiceURL"`
	} `json:"interface"`
}

func repoString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.URL
	}
	return ""
}

func present(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != "[]" && s != "{}" && s != `""`
}

// loader carries state while loading one plugin.
type loader struct {
	root string // resolved absolute root
	p    *plugins.Plugin
}

func (l *loader) warn(format string, args ...any) {
	l.p.Warnings = append(l.p.Warnings, fmt.Sprintf(format, args...))
}

func (l *loader) unsupported(what string) {
	for _, u := range l.p.Unsupported {
		if u == what {
			return
		}
	}
	l.p.Unsupported = append(l.p.Unsupported, what)
}

// regularFile resolves rel inside the root and returns it if it is a regular
// file. A containment failure is returned as an error; absence as "", nil.
func (l *loader) regularFile(rel string) (string, error) {
	p, err := spec.ContainedPath(l.root, rel)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "", nil
	}
	return p, nil
}

func (l *loader) dir(rel string) (string, error) {
	p, err := spec.ContainedPath(l.root, rel)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		return "", nil
	}
	return p, nil
}

func readLimited(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", p, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", p, limit)
	}
	return b, nil
}

// Load reads the plugin at pluginRoot. Lookup order: plugin.json (Agent
// Plugins when it declares $schema, Copilot legacy otherwise),
// .codex-plugin/plugin.json, .claude-plugin/plugin.json. The first found wins.
func Load(pluginRoot string) (*plugins.Plugin, error) {
	root, err := spec.ContainedPath(pluginRoot, ".")
	if err != nil {
		return nil, fmt.Errorf("plugin root %s: %w", pluginRoot, err)
	}
	l := &loader{root: root, p: &plugins.Plugin{}}
	for _, rel := range ManifestFiles {
		p, err := l.regularFile(rel)
		if err != nil {
			return nil, fmt.Errorf("manifest %s: %w", rel, err)
		}
		if p == "" {
			continue
		}
		raw, err := readLimited(p, MaxManifestBytes)
		if err != nil {
			return nil, fmt.Errorf("manifest %s: %w", rel, err)
		}
		switch rel {
		case RootManifest:
			var probe struct {
				Schema *string `json:"$schema"`
			}
			if err := json.Unmarshal(raw, &probe); err != nil {
				return nil, fmt.Errorf("manifest %s: %w", rel, err)
			}
			if probe.Schema != nil {
				err = l.loadAgent(raw)
			} else {
				err = l.loadLenient(raw, plugins.FormatCopilotLegacy)
			}
		case CodexManifest:
			err = l.loadLenient(raw, plugins.FormatCodex)
		case ClaudeManifest:
			err = l.loadLenient(raw, plugins.FormatClaude)
		}
		if err != nil {
			return nil, err
		}
		l.detectHooks()
		fp, err := ExecFingerprint(root, l.p.MCPServers)
		if err != nil {
			return nil, fmt.Errorf("plugin %q: %w", l.p.Name, err)
		}
		l.p.ExecFingerprint = fp
		return l.p, nil
	}
	return nil, fmt.Errorf("%s: %w", pluginRoot, ErrNoManifest)
}

func (l *loader) loadAgent(raw []byte) error {
	m, warns, err := spec.ValidateAgentManifest(raw)
	l.p.Warnings = append(l.p.Warnings, warns...)
	if err != nil {
		return fmt.Errorf("agent plugin manifest: %w", err)
	}
	p := l.p
	p.Format = plugins.FormatAgentPlugins
	p.Name, p.Version = m.Name, m.Version
	p.Interface = plugins.Interface{
		DisplayName:      m.DisplayName,
		ShortDescription: m.Description,
		Keywords:         m.Keywords,
		PrivacyURL:       m.PrivacyPolicyURL,
		TermsURL:         m.TermsOfServiceURL,
		License:          m.License,
		Homepage:         m.Homepage,
		Repository:       m.Repository,
		WebsiteURL:       m.Homepage,
	}
	if m.Author != nil {
		p.Interface.Developer = m.Author.Name
	}
	for _, ext := range []string{"png", "jpg", "webp"} {
		if l.setIcon("assets/icon." + ext) {
			break
		}
	}
	l.applyExtensions(m.Extensions)
	l.loadSkills([]string{"skills"}, m.Extensions)
	l.loadMCP("mcp.json", plugins.FormatAgentPlugins, m.SchemaVersion)
	return nil
}

func (l *loader) loadLenient(raw []byte, format plugins.ManifestFormat) error {
	var m lenientManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("%s plugin manifest: %w", format, err)
	}
	if !spec.ValidName(m.Name) {
		return fmt.Errorf("%s plugin manifest: invalid plugin name %q", format, m.Name)
	}
	p := l.p
	p.Format = format
	p.Name, p.Version = m.Name, m.Version
	in := m.Interface
	p.Interface = plugins.Interface{
		DisplayName:      firstNonEmpty(in.DisplayName, m.DisplayName),
		ShortDescription: firstNonEmpty(in.ShortDescription, m.Description),
		LongDescription:  in.LongDescription,
		Developer:        in.DeveloperName,
		Category:         in.Category,
		Capabilities:     in.Capabilities,
		DefaultPrompts:   []string(in.DefaultPrompt),
		Keywords:         m.Keywords,
		BrandColor:       in.BrandColor,
		WebsiteURL:       firstNonEmpty(in.WebsiteURL, m.Homepage),
		PrivacyURL:       in.PrivacyPolicyURL,
		TermsURL:         in.TermsOfServiceURL,
		License:          m.License,
		Homepage:         m.Homepage,
		Repository:       repoString(m.Repository),
	}
	if p.Interface.Developer == "" && m.Author != nil {
		p.Interface.Developer = m.Author.Name
	}
	if in.Logo != "" {
		l.setIcon(in.Logo)
	}
	if p.Interface.IconDataURI == "" && in.ComposerIcon != "" {
		l.setIcon(in.ComposerIcon)
	}
	l.applyExtensions(m.Extensions)

	if present(m.Apps) {
		l.unsupported("ChatGPT app")
	} else if f, _ := l.regularFile(".app.json"); f != "" && format == plugins.FormatCodex {
		l.unsupported("ChatGPT app")
	}
	if present(m.Hooks) {
		l.unsupported("Hooks")
	}
	if present(m.Agents) {
		l.unsupported(agentsLabel(format))
	}
	if present(m.Commands) {
		l.unsupported("Commands")
	}
	if format == plugins.FormatClaude {
		if d, _ := l.dir("agents"); d != "" {
			l.unsupported("Claude agents")
		}
		if d, _ := l.dir("commands"); d != "" {
			l.unsupported("Commands")
		}
	}

	skillDirs := []string(m.Skills)
	if len(skillDirs) == 0 {
		skillDirs = []string{"skills"}
	}
	l.loadSkills(skillDirs, m.Extensions)

	// MCP: inline object, explicit path, or default location.
	var inline map[string]json.RawMessage
	var mcpPath string
	if present(m.MCPServers) {
		if err := json.Unmarshal(m.MCPServers, &mcpPath); err != nil {
			if err := json.Unmarshal(m.MCPServers, &inline); err != nil {
				l.warn("mcpServers: unsupported value; MCP disabled")
				return nil
			}
		}
	}
	switch {
	case inline != nil:
		doc, _ := json.Marshal(map[string]any{"mcpServers": inline})
		l.parseMCPBytes(doc, format, "", "plugin manifest")
	case mcpPath != "":
		l.loadMCP(mcpPath, format, "")
	default:
		if f, _ := l.regularFile(".mcp.json"); f != "" {
			l.loadMCP(".mcp.json", format, "")
		} else if format == plugins.FormatCopilotLegacy {
			l.loadMCP("mcp.json", format, "")
		}
	}
	return nil
}

func agentsLabel(f plugins.ManifestFormat) string {
	switch f {
	case plugins.FormatClaude:
		return "Claude agents"
	case plugins.FormatCodex:
		return "Codex agents"
	}
	return "Copilot agents"
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// applyExtensions honours the Copilot logo hint and flags Copilot agents.
func (l *loader) applyExtensions(ext map[string]json.RawMessage) {
	if raw, ok := ext["com.github.copilot"]; ok {
		var c struct {
			Logo string `json:"logo"`
		}
		if json.Unmarshal(raw, &c) == nil && c.Logo != "" && l.p.Interface.IconDataURI == "" {
			l.setIcon(c.Logo)
		}
	}
	if raw, ok := ext["com.github.awesome-copilot"]; ok {
		var c struct {
			Agents json.RawMessage `json:"agents"`
		}
		if json.Unmarshal(raw, &c) == nil && present(c.Agents) {
			l.unsupported("Copilot agents")
		}
	}
	if d, _ := l.dir("com.github.copilot/agents"); d != "" {
		l.unsupported("Copilot agents")
	}
}

func (l *loader) detectHooks() {
	for _, rel := range []string{"hooks.json", "hooks/hooks.json"} {
		if f, _ := l.regularFile(rel); f != "" {
			l.unsupported("Hooks")
		}
	}
}

// setIcon loads rel as a PNG/JPEG/WebP data URI. Anything else (SVG, URLs,
// oversize files, escaping paths) yields no icon.
func (l *loader) setIcon(rel string) bool {
	if rel == "" || strings.Contains(rel, "://") || strings.HasPrefix(rel, "data:") {
		return false
	}
	p, err := l.regularFile(rel)
	if err != nil {
		l.warn("icon %q ignored: %v", rel, err)
		return false
	}
	if p == "" {
		return false
	}
	b, err := readLimited(p, MaxIconBytes)
	if err != nil {
		l.warn("icon %q ignored: %v", rel, err)
		return false
	}
	mime := http.DetectContentType(b)
	switch mime {
	case "image/png", "image/jpeg", "image/webp":
	default:
		l.warn("icon %q ignored: unsupported type %s", rel, mime)
		return false
	}
	l.p.Interface.IconDataURI = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b)
	return true
}

// loadSkills scans skill roots. A path containing SKILL.md is itself a skill;
// otherwise each immediate child directory with a SKILL.md is a skill. When
// none of the roots exist, the awesome-copilot extension's skill paths are
// used as a fallback.
func (l *loader) loadSkills(roots []string, ext map[string]json.RawMessage) {
	found := false
	for _, r := range roots {
		d, err := l.dir(r)
		if err != nil {
			l.warn("skills path %q disabled: %v", r, err)
			continue
		}
		if d != "" {
			found = true
			l.scanSkillPath(r)
		}
	}
	if found {
		return
	}
	raw, ok := ext["com.github.awesome-copilot"]
	if !ok {
		return
	}
	var c struct {
		Skills stringList `json:"skills"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		l.warn("extensions.com.github.awesome-copilot.skills ignored: %v", err)
		return
	}
	for _, r := range c.Skills {
		if _, err := l.dir(r); err != nil {
			l.warn("skills path %q disabled: %v", r, err)
			continue
		}
		l.scanSkillPath(r)
	}
}

func (l *loader) scanSkillPath(rel string) {
	if f, err := l.regularFile(filepath.ToSlash(filepath.Join(rel, "SKILL.md"))); err == nil && f != "" {
		l.addSkill(rel)
		return
	}
	d, err := l.dir(rel)
	if err != nil || d == "" {
		return
	}
	entries, err := os.ReadDir(d)
	if err != nil {
		l.warn("read skills dir %q: %v", rel, err)
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue // symlinked directories are not followed
		}
		l.addSkill(filepath.ToSlash(filepath.Join(rel, e.Name())))
	}
}

func (l *loader) addSkill(relDir string) {
	relDir = filepath.ToSlash(filepath.Clean(filepath.FromSlash(relDir)))
	skillRel := relDir + "/SKILL.md"
	abs, err := spec.ContainedPath(l.root, skillRel)
	if err != nil {
		l.warn("skill %q skipped: %v", relDir, err)
		return
	}
	st, err := os.Lstat(abs)
	if err != nil {
		return // no SKILL.md: not a skill
	}
	if !st.Mode().IsRegular() {
		l.warn("skill %q skipped: SKILL.md is not a regular file", relDir)
		return
	}
	if st.Size() > skills.MaxSkillFileBytes {
		l.warn("skill %q skipped: SKILL.md exceeds %d bytes", relDir, skills.MaxSkillFileBytes)
		return
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		l.warn("skill %q skipped: %v", relDir, err)
		return
	}
	sk, err := skills.ParseSkillFile(skillRel, content)
	if err != nil {
		l.warn("skill %q skipped: %v", relDir, err)
		return
	}
	for _, existing := range l.p.Skills {
		if existing.Name == sk.Name {
			l.warn("skill %q in %q skipped: duplicate name", sk.Name, relDir)
			return
		}
	}
	l.p.Skills = append(l.p.Skills, plugins.SkillInfo{Name: sk.Name, Description: sk.Description, RelDir: relDir})
}

func (l *loader) loadMCP(rel string, format plugins.ManifestFormat, schemaVersion string) {
	p, err := l.regularFile(rel)
	if err != nil {
		l.warn("mcp file %q disabled: %v", rel, err)
		return
	}
	if p == "" {
		return
	}
	raw, err := readLimited(p, MaxManifestBytes)
	if err != nil {
		l.warn("mcp file %q disabled: %v", rel, err)
		return
	}
	l.parseMCPBytes(raw, format, schemaVersion, rel)
}

func (l *loader) parseMCPBytes(raw []byte, format plugins.ManifestFormat, schemaVersion, label string) {
	servers, warns, err := spec.ParseMCP(raw, format, schemaVersion)
	for _, w := range warns {
		l.warn("%s: %s", label, w)
	}
	if err != nil {
		l.warn("%s: MCP disabled: %v", label, err)
		return
	}
	for _, s := range servers {
		if s.Cwd != "" {
			if _, err := spec.ContainedPath(l.root, s.Cwd); err != nil {
				l.warn("%s: mcp server %q skipped: %v", label, s.Name, err)
				continue
			}
		}
		if strings.HasPrefix(s.Command, "./") {
			if _, err := spec.ContainedPath(l.root, s.Command); err != nil {
				l.warn("%s: mcp server %q skipped: %v", label, s.Name, err)
				continue
			}
		}
		l.p.MCPServers = append(l.p.MCPServers, s)
	}
}

// excludedFromFingerprint reports whether a slash-separated path relative to
// the plugin root is ignored by ExecFingerprint.
func excludedFromFingerprint(rel string) bool {
	for _, m := range ManifestFiles {
		if rel == m {
			return true
		}
	}
	if rel == "assets" || strings.HasPrefix(rel, "assets/") {
		return true
	}
	if strings.HasPrefix(rel, "skills/") && strings.HasSuffix(strings.ToLower(rel), ".md") {
		return true
	}
	return false
}

// ExecFingerprint hashes the canonical JSON of the stdio MCP specs and the
// remote MCP endpoints (name, transport, URL, OAuth resource, headers flag;
// both sorted by name) together with the sha256 of every regular file and
// symlink under root, except *.md under skills/, anything under assets/, and
// manifest files. Two plugin versions with equal fingerprints differ only in
// non-executable text, so a changed remote server URL (where users' tokens
// are sent) needs admin review like a changed command.
func ExecFingerprint(root string, servers []plugins.MCPServerSpec) (string, error) {
	type remoteEndpoint struct {
		Name          string                `json:"name"`
		Transport     plugins.TransportKind `json:"transport"`
		URL           string                `json:"url"`
		OAuthResource string                `json:"oauthResource,omitempty"`
		HasHeaders    bool                  `json:"hasHeaders,omitempty"`
	}
	var stdio []plugins.MCPServerSpec
	var remote []remoteEndpoint
	for _, s := range servers {
		if s.Transport == plugins.TransportStdio {
			stdio = append(stdio, s)
			continue
		}
		remote = append(remote, remoteEndpoint{Name: s.Name, Transport: s.Transport, URL: s.URL, OAuthResource: s.OAuthResource, HasHeaders: s.HasHeaders})
	}
	sort.Slice(stdio, func(i, j int) bool { return stdio[i].Name < stdio[j].Name })
	sort.Slice(remote, func(i, j int) bool { return remote[i].Name < remote[j].Name })
	type fileHash struct {
		Path string `json:"path"`
		Hash string `json:"hash"`
	}
	var files []fileHash
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("walk %s: %w", p, err)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return fmt.Errorf("relativize %s: %w", p, err)
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if rel == "assets" || rel == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if excludedFromFingerprint(rel) {
			return nil
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return fmt.Errorf("readlink %s: %w", rel, err)
			}
			sum := sha256.Sum256([]byte("symlink:" + target))
			files = append(files, fileHash{rel, hex.EncodeToString(sum[:])})
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return fmt.Errorf("stat %s: %w", rel, err)
			}
			h, err := hashFile(p)
			if err != nil {
				return err
			}
			if info.Mode().Perm()&0o111 != 0 {
				h += ":x"
			}
			files = append(files, fileHash{rel, h})
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("exec fingerprint: %w", err)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	doc, err := json.Marshal(struct {
		MCP    []plugins.MCPServerSpec `json:"mcp"`
		Files  []fileHash              `json:"files"`
		Remote []remoteEndpoint        `json:"remote,omitempty"` // omitted when none: unchanged fingerprints for plugins without remote servers
	}{stdio, files, remote})
	if err != nil {
		return "", fmt.Errorf("exec fingerprint: encode: %w", err)
	}
	sum := sha256.Sum256(doc)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", p, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %s: %w", p, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

package plugins_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/catalog"
	"github.com/SAP/astonish/pkg/plugins/fetch"
	"github.com/SAP/astonish/pkg/plugins/manifest"
	"github.com/SAP/astonish/pkg/plugins/pkgarchive"
	"github.com/SAP/astonish/pkg/plugins/spec"
)

func td(parts ...string) string {
	return filepath.Join(append([]string{"testdata"}, parts...)...)
}

func entryNames(c *catalog.Catalog) map[string]plugins.CatalogEntry {
	m := map[string]plugins.CatalogEntry{}
	for _, e := range c.Entries {
		m[e.Name] = e
	}
	return m
}

func TestCatalogDetectAndParse_AllFormats(t *testing.T) {
	cases := []struct {
		dir      string
		format   plugins.CatalogFormat
		name     string
		want     []string
		minWarns int
	}{
		{"codex", plugins.CatalogCodex, "openai-curated", []string{"linear", "qodo", "x"}, 4},
		{"copilot", plugins.CatalogCopilot, "awesome-copilot", []string{"agent-radar", "ext"}, 2},
		{"claude", plugins.CatalogClaude, "claude-market", []string{"gh-one", "local-one", "sub-one", "url-one"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.dir, func(t *testing.T) {
			root := td("marketplaces", tc.dir)
			f, p, err := catalog.Detect(root)
			if err != nil {
				t.Fatalf("Detect: %v", err)
			}
			if f != tc.format {
				t.Fatalf("format = %q, want %q", f, tc.format)
			}
			if !strings.HasSuffix(filepath.ToSlash(p), plugins.CatalogPath(tc.format)) {
				t.Errorf("path %q does not end with %q", p, plugins.CatalogPath(tc.format))
			}
			c, err := catalog.Load(root)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.Name != tc.name {
				t.Errorf("name = %q, want %q", c.Name, tc.name)
			}
			var got []string
			for _, e := range c.Entries {
				got = append(got, e.Name)
			}
			sort.Strings(got)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("entries = %v, want %v (warnings %v)", got, tc.want, c.Warnings)
			}
			if len(c.Warnings) < tc.minWarns {
				t.Errorf("warnings = %v, want at least %d", c.Warnings, tc.minWarns)
			}
		})
	}

	// Spot-check source normalisation.
	codex, _ := catalog.Load(td("marketplaces", "codex"))
	m := entryNames(codex)
	if s := m["linear"].Source; s.Kind != plugins.SourceLocal || s.Path != "plugins/linear" && s.Path != "./plugins/linear" {
		t.Errorf("linear source = %+v", s)
	}
	if m["linear"].Category != "Productivity" {
		t.Errorf("linear category = %q", m["linear"].Category)
	}
	if s := m["x"].Source; s.Kind != plugins.SourceGitHub || s.Repo != "Org/repo" {
		t.Errorf("x source = %+v", s)
	}
	if s := m["qodo"].Source; s.Kind != plugins.SourceGitHub || s.Repo != "qodo-ai/qodo-skills" || s.Path != "codex-packages/qodo" {
		t.Errorf("qodo source = %+v", s)
	}
	if codex.DisplayName != "Codex official" {
		t.Errorf("codex display name = %q", codex.DisplayName)
	}

	cop, _ := catalog.Load(td("marketplaces", "copilot"))
	m = entryNames(cop)
	if s := m["ext"].Source; s.Kind != plugins.SourceGitHub || s.Repo != "Org/repo" || s.Path != "sub" || s.Ref != "v7" || s.SHA != "44594ff1aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Errorf("ext source = %+v", s)
	}
	if e := m["agent-radar"]; e.Source.Kind != plugins.SourceLocal || e.Version != "1.0.2" || e.Description != "Radar for agents" {
		t.Errorf("agent-radar = %+v", e)
	}

	cl, _ := catalog.Load(td("marketplaces", "claude"))
	m = entryNames(cl)
	if s := m["gh-one"].Source; s.Kind != plugins.SourceGitHub || s.Repo != "acme/tools" || s.Ref != "main" {
		t.Errorf("gh-one source = %+v", s)
	}
	if s := m["url-one"].Source; s.Kind != plugins.SourceGitHub || s.Repo != "acme/url-one" {
		t.Errorf("url-one source = %+v", s)
	}
	if s := m["sub-one"].Source; s.Kind != plugins.SourceGitHub || s.Repo != "acme/mono" || s.Path != "plugins/sub" || s.Ref != "v1" {
		t.Errorf("sub-one source = %+v", s)
	}

	if _, _, err := catalog.Detect(t.TempDir()); !errors.Is(err, catalog.ErrNoCatalog) {
		t.Errorf("Detect(empty) err = %v, want ErrNoCatalog", err)
	}
}

func TestManifestLoadLookupOrder(t *testing.T) {
	for dir, want := range map[string]string{"order": "from-root", "order2": "from-codex"} {
		p, err := manifest.Load(td("plugins", dir))
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		if p.Name != want {
			t.Errorf("%s: name = %q, want %q", dir, p.Name, want)
		}
	}
	p, err := manifest.Load(td("plugins", "order"))
	if err != nil || p.Format != plugins.FormatCopilotLegacy {
		t.Errorf("order: format = %q, want copilot legacy", p.Format)
	}

	formats := map[string]plugins.ManifestFormat{
		"agent":   plugins.FormatAgentPlugins,
		"codex":   plugins.FormatCodex,
		"claude":  plugins.FormatClaude,
		"copilot": plugins.FormatCopilotLegacy,
	}
	for dir, f := range formats {
		p, err := manifest.Load(td("plugins", dir))
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		if p.Format != f {
			t.Errorf("%s: format = %q, want %q", dir, p.Format, f)
		}
		if len(p.Skills) == 0 {
			t.Errorf("%s: no skills loaded (warnings %v)", dir, p.Warnings)
		}
		if !strings.HasPrefix(p.ExecFingerprint, "sha256:") && len(p.ExecFingerprint) < 32 {
			t.Errorf("%s: fingerprint %q", dir, p.ExecFingerprint)
		}
	}

	if _, err := manifest.Load(t.TempDir()); !errors.Is(err, manifest.ErrNoManifest) {
		t.Errorf("empty dir err = %v, want ErrNoManifest", err)
	}
}

func contains(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestManifestDetails(t *testing.T) {
	codex, err := manifest.Load(td("plugins", "codex"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(codex.Interface.IconDataURI, "data:image/png;base64,") {
		t.Errorf("codex icon = %.40q, want PNG data URI (svg logo dropped, composerIcon used)", codex.Interface.IconDataURI)
	}
	if codex.Interface.DisplayName != "Linear" || codex.Interface.BrandColor != "#5E6AD2" || codex.Interface.PrivacyURL != "https://linear.app/privacy" {
		t.Errorf("codex interface = %+v", codex.Interface)
	}
	if !contains(codex.Unsupported, "ChatGPT app") {
		t.Errorf("codex unsupported = %v", codex.Unsupported)
	}

	agent, err := manifest.Load(td("plugins", "agent"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(agent.Interface.IconDataURI, "data:image/png;base64,") {
		t.Errorf("agent icon = %.40q", agent.Interface.IconDataURI)
	}
	if agent.Name != "agent-demo" || agent.Version != "1.2.3" || agent.Interface.DisplayName != "Agent Demo" {
		t.Errorf("agent = %+v", agent)
	}
	if !contains(agent.Warnings, "futureField") {
		t.Errorf("agent warnings %v should mention unknown futureField", agent.Warnings)
	}

	svg, err := manifest.Load(td("plugins", "svg-only"))
	if err != nil {
		t.Fatal(err)
	}
	if svg.Interface.IconDataURI != "" {
		t.Errorf("svg-only icon should be dropped, got %.40q", svg.Interface.IconDataURI)
	}

	claude, err := manifest.Load(td("plugins", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if !contains(claude.Unsupported, "Hooks") {
		t.Errorf("claude unsupported = %v", claude.Unsupported)
	}

	cop, err := manifest.Load(td("plugins", "copilot"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cop.Skills) != 1 || cop.Skills[0].Name != "radar" {
		t.Errorf("copilot skills = %+v", cop.Skills)
	}

	so, err := manifest.Load(td("plugins", "skills-only"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range so.Skills {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "one,two" {
		t.Errorf("skills-only skills = %v, want one,two", names)
	}
	if !contains(so.Warnings, "broken") {
		t.Errorf("skills-only warnings %v should mention broken", so.Warnings)
	}
	if len(so.MCPServers) != 0 {
		t.Errorf("skills-only mcp = %+v", so.MCPServers)
	}
}

func TestManifestRejectsInvalidName(t *testing.T) {
	for _, dir := range []string{"invalid-name", "invalid-agent"} {
		if p, err := manifest.Load(td("plugins", dir)); err == nil {
			t.Errorf("%s: expected error, got plugin %q", dir, p.Name)
		}
	}
	for _, n := range []string{"Bad_Name", "bad--name", "a.", "-a", "a..b", "", strings.Repeat("a", 65)} {
		if spec.ValidName(n) {
			t.Errorf("ValidName(%q) = true", n)
		}
	}
	for _, n := range []string{"a", "linear", "agent-demo", "v1.2", strings.Repeat("a", 64)} {
		if !spec.ValidName(n) {
			t.Errorf("ValidName(%q) = false", n)
		}
	}
}

func TestContainmentRejectsEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{filepath.Join(root, "sub"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "esc")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub", filepath.Join(root, "inner")); err != nil {
		t.Fatal(err)
	}

	for _, rel := range []string{"../outside", "sub/../../outside", "/etc/passwd", "esc", "esc/secret", "esc/missing/file"} {
		if p, err := spec.ContainedPath(root, rel); err == nil {
			t.Errorf("ContainedPath(%q) = %q, want error", rel, p)
		}
	}
	for _, rel := range []string{".", "sub", "sub/new", "inner", "inner/x"} {
		if _, err := spec.ContainedPath(root, rel); err != nil {
			t.Errorf("ContainedPath(%q) err = %v", rel, err)
		}
	}

	// A manifest whose component paths escape: components are disabled.
	p, err := manifest.Load(td("plugins", "escape-path"))
	if err != nil {
		t.Fatalf("escape-path: %v", err)
	}
	if len(p.Skills) != 0 || len(p.MCPServers) != 0 || p.Interface.IconDataURI != "" {
		t.Errorf("escape-path loaded escaped components: %+v", p)
	}
	for _, w := range []string{"skills", "mcp", "icon"} {
		if !contains(p.Warnings, w) {
			t.Errorf("escape-path warnings %v should mention %s", p.Warnings, w)
		}
	}

	// A manifest file that is itself an escaping symlink rejects the plugin.
	plug := filepath.Join(base, "plug")
	if err := os.MkdirAll(filepath.Join(plug, ".codex-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "plugin.json"), []byte(`{"name":"evil"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "plugin.json"), filepath.Join(plug, ".codex-plugin", "plugin.json")); err != nil {
		t.Fatal(err)
	}
	if p, err := manifest.Load(plug); err == nil {
		t.Errorf("escaping manifest symlink accepted: %q", p.Name)
	}

	// An escaping skills symlink disables only skills.
	plug2 := filepath.Join(base, "plug2")
	if err := os.MkdirAll(filepath.Join(plug2, ".claude-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plug2, ".claude-plugin", "plugin.json"), []byte(`{"name":"plug2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	absSkills, _ := filepath.Abs(td("plugins", "claude", "skills"))
	if err := os.Symlink(absSkills, filepath.Join(plug2, "skills")); err != nil {
		t.Fatal(err)
	}
	p2, err := manifest.Load(plug2)
	if err != nil {
		t.Fatalf("plug2: %v", err)
	}
	if len(p2.Skills) != 0 {
		t.Errorf("plug2 skills through escaping symlink: %+v", p2.Skills)
	}
}

func byName(servers []plugins.MCPServerSpec) map[string]plugins.MCPServerSpec {
	m := map[string]plugins.MCPServerSpec{}
	for _, s := range servers {
		m[s.Name] = s
	}
	return m
}

func TestParseMCPBothFormats(t *testing.T) {
	raw, err := os.ReadFile(td("plugins", "agent", "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	servers, warns, err := spec.ParseMCP(raw, plugins.FormatAgentPlugins, "1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	m := byName(servers)
	if len(m) != 3 {
		t.Errorf("agent servers = %+v (warnings %v), want local, remote, events", servers, warns)
	}
	if s := m["local"]; s.Transport != plugins.TransportStdio || s.Command != "./bin/server" || len(s.Args) != 2 || s.Env["DATA"] != "${PLUGIN_DATA}" {
		t.Errorf("local = %+v", s)
	}
	if s := m["remote"]; s.Transport != plugins.TransportStreamableHTTP || s.URL != "https://mcp.acme.test/mcp" || s.HasHeaders {
		t.Errorf("remote = %+v", s)
	}
	if s := m["events"]; s.Transport != plugins.TransportSSE || !s.HasHeaders {
		t.Errorf("events = %+v", s)
	}
	for _, bad := range []string{"insecure", "untyped", "spaced"} {
		if !contains(warns, bad) {
			t.Errorf("warnings %v should mention %q", warns, bad)
		}
	}

	// Schema version mismatch disables MCP for the plugin.
	if servers, _, _ := spec.ParseMCP(raw, plugins.FormatAgentPlugins, "1.0.0"); len(servers) != 0 {
		t.Errorf("version mismatch should disable MCP, got %+v", servers)
	}

	raw, err = os.ReadFile(td("plugins", "codex", ".mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	servers, warns, err = spec.ParseMCP(raw, plugins.FormatCodex, "")
	if err != nil {
		t.Fatal(err)
	}
	m = byName(servers)
	if s := m["linear"]; s.Transport != plugins.TransportStreamableHTTP || !s.NeedsOAuth || s.URL != "https://mcp.linear.app/mcp" {
		t.Errorf("linear = %+v (warnings %v)", s, warns)
	}
	if s := m["linear"]; s.OAuthResource != "https://mcp.linear.app" || strings.Join(s.OAuthScopes, ",") != "read,write" {
		t.Errorf("linear oauth hints = %q %v", s.OAuthResource, s.OAuthScopes)
	}
	if s := m["helper"]; s.Transport != plugins.TransportStdio || s.Command != "node" || strings.Join(s.Variables, ",") != "LINEAR_A,LINEAR_B" {
		t.Errorf("helper = %+v", s)
	}
	if s := m["tokened"]; s.Transport != plugins.TransportStreamableHTTP || !s.HasHeaders {
		t.Errorf("tokened = %+v", s)
	}
	// Codex top-level scopes (sibling of oauth) are kept as OAuth hints.
	gm, _, err := spec.ParseMCP([]byte(`{"mcpServers":{"gmail":{"type":"http","url":"https://gmailmcp.googleapis.com/mcp/v1","scopes":["a","b"],"oauth":{"client_id":"<X>"}}}}`), plugins.FormatCodex, "")
	if err != nil || len(gm) != 1 || !gm[0].NeedsOAuth || strings.Join(gm[0].OAuthScopes, ",") != "a,b" {
		t.Errorf("gmail = %+v (%v)", gm, err)
	}

	codex, err := manifest.Load(td("plugins", "codex"))
	if err != nil {
		t.Fatal(err)
	}
	if len(codex.MCPServers) != 3 {
		t.Errorf("codex plugin mcp = %+v", codex.MCPServers)
	}
}

func TestExpandPlaceholdersOnlyKnownTokens(t *testing.T) {
	in := "${PLUGIN_ROOT}/a:${PLUGIN_DATA}:${CLAUDE_PLUGIN_ROOT}:${HOME}:$PLUGIN_ROOT"
	got := spec.ExpandPlaceholders(in, "/r", "/d", plugins.FormatAgentPlugins)
	if want := "/r/a:/d:${CLAUDE_PLUGIN_ROOT}:${HOME}:$PLUGIN_ROOT"; got != want {
		t.Errorf("agent: got %q, want %q", got, want)
	}
	got = spec.ExpandPlaceholders(in, "/r", "/d", plugins.FormatClaude)
	if want := "/r/a:/d:/r:${HOME}:$PLUGIN_ROOT"; got != want {
		t.Errorf("claude: got %q, want %q", got, want)
	}
	// Single pass: substituted values are not re-expanded.
	got = spec.ExpandPlaceholders("${PLUGIN_ROOT}", "${PLUGIN_DATA}", "/d", plugins.FormatAgentPlugins)
	if got != "${PLUGIN_DATA}" {
		t.Errorf("recursive expansion: got %q", got)
	}
}

type tarEntry struct {
	name, link string
	typ        byte
	body       []byte
	mode       int64
}

func buildTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.link, Mode: e.mode, Size: int64(len(e.body))}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func TestTarballExtractLimitsAndTraversal(t *testing.T) {
	good := []tarEntry{
		{name: "repo-sha/", typ: tar.TypeDir, mode: 0o755},
		{name: "repo-sha/ok.txt", typ: tar.TypeReg, body: []byte("hello")},
		{name: "repo-sha/bin/run", typ: tar.TypeReg, body: []byte("#!/bin/sh"), mode: 0o4777},
		{name: "repo-sha/link-in", typ: tar.TypeSymlink, link: "ok.txt"},
		{name: "repo-sha/link-out", typ: tar.TypeSymlink, link: "../../etc/passwd"},
		{name: "repo-sha/link-abs", typ: tar.TypeSymlink, link: "/etc/passwd"},
		{name: "repo-sha/hard", typ: tar.TypeLink, link: "repo-sha/ok.txt"},
	}
	archives := map[string][]byte{
		"good":  buildTarGz(t, good),
		"dots":  buildTarGz(t, []tarEntry{{name: "repo-sha/../evil", typ: tar.TypeReg, body: []byte("x")}}),
		"abs":   buildTarGz(t, []tarEntry{{name: "/abs", typ: tar.TypeReg, body: []byte("x")}}),
		"large": buildTarGz(t, []tarEntry{{name: "repo-sha/big", typ: tar.TypeReg, body: bytes.Repeat([]byte("a"), 2048)}}),
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/acme/") && strings.Contains(r.URL.Path, "/commits/"):
			if r.Header.Get("Accept") != "application/vnd.github.sha" {
				http.Error(w, "bad accept", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(testSHA))
		case strings.HasSuffix(r.URL.Path, "/tar.gz/"+testSHA):
			repo := strings.TrimPrefix(strings.TrimSuffix(r.URL.Path, "/tar.gz/"+testSHA), "/acme/")
			data, ok := archives[repo]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := &fetch.Client{HTTP: srv.Client(), APIBase: srv.URL, CodeloadBase: srv.URL}
	ctx := context.Background()

	sha, err := c.ResolveRef(ctx, "acme/good", "main")
	if err != nil || sha != testSHA {
		t.Fatalf("ResolveRef = %q, %v", sha, err)
	}
	if _, err := c.ResolveRef(ctx, "acme/../x", ""); err == nil {
		t.Error("ResolveRef accepted invalid repo")
	}
	if _, err := c.DownloadTarball(ctx, "acme/good", "main", t.TempDir(), fetch.Limits{}); err == nil {
		t.Error("DownloadTarball accepted non-SHA ref")
	}
	dest := t.TempDir()
	res, err := c.DownloadTarball(ctx, "acme/good", testSHA, dest, fetch.Limits{})
	if err != nil {
		t.Fatalf("good: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "ok.txt")); err != nil || string(b) != "hello" {
		t.Errorf("ok.txt = %q, %v", b, err)
	}
	if st, err := os.Stat(filepath.Join(dest, "bin", "run")); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("bin/run mode = %v, %v", st, err)
	}
	if target, err := os.Readlink(filepath.Join(dest, "link-in")); err != nil || target != "ok.txt" {
		t.Errorf("link-in = %q, %v", target, err)
	}
	for _, n := range []string{"link-out", "link-abs", "hard"} {
		if _, err := os.Lstat(filepath.Join(dest, n)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s should be skipped, lstat err = %v", n, err)
		}
		if !contains(res.Skipped, n) {
			t.Errorf("Skipped %v should include %s", res.Skipped, n)
		}
	}

	for _, repo := range []string{"dots", "abs"} {
		parent := t.TempDir()
		d := filepath.Join(parent, "dest")
		if _, err := c.DownloadTarball(ctx, "acme/"+repo, testSHA, d, fetch.Limits{}); err == nil {
			t.Errorf("%s: expected error", repo)
		}
		if _, err := os.Stat(filepath.Join(parent, "evil")); err == nil {
			t.Errorf("%s: file written outside dest", repo)
		}
	}
	_, err = c.DownloadTarball(ctx, "acme/large", testSHA, t.TempDir(), fetch.Limits{MaxFileBytes: 1024})
	if !errors.Is(err, pkgarchive.ErrLimit) {
		t.Errorf("large: err = %v, want ErrLimit", err)
	}

	// The configured base hosts are always allowed; anything else (here via
	// a redirect) is refused.
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://unlisted.invalid/x", http.StatusFound)
	}))
	defer redir.Close()
	rc := &fetch.Client{HTTP: redir.Client(), APIBase: redir.URL, CodeloadBase: redir.URL}
	if _, err := rc.ResolveRef(ctx, "acme/good", ""); err == nil || !strings.Contains(err.Error(), "disallowed host") {
		t.Errorf("redirect to unlisted host: err = %v", err)
	}
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := os.ReadFile(p) //nolint:gosec // test fixture tree created by this test
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPackDeterministicDigest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "codex")
	copyDir(t, td("plugins", "codex"), dir)
	if err := os.Symlink("skills/triage/SKILL.md", filepath.Join(dir, "readme-link")); err != nil {
		t.Fatal(err)
	}

	data1, d1, err := pkgarchive.Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	data2, d2, err := pkgarchive.Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 || !bytes.Equal(data1, data2) {
		t.Fatalf("digest not stable: %s vs %s", d1, d2)
	}
	if !strings.HasPrefix(d1, "sha256:") || pkgarchive.Digest(data1) != d1 {
		t.Errorf("digest %q does not match Digest()", d1)
	}

	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type()&fs.ModeSymlink == 0 {
			_ = os.Chtimes(p, old, old) //nolint:gosec // test fixture tree created by this test
		}
		return nil
	})
	_, d3, err := pkgarchive.Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d3 != d1 {
		t.Errorf("digest changed after touching mtimes: %s vs %s", d3, d1)
	}

	if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, d4, err := pkgarchive.Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d4 == d1 {
		t.Error("digest unchanged after content change")
	}
	if err := os.Remove(filepath.Join(dir, "ok.txt")); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "out")
	if err := pkgarchive.Unpack(data1, out); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(dir, ".codex-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, ".codex-plugin", "plugin.json"))
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("round-trip manifest mismatch: %v", err)
	}
	if l, err := os.Readlink(filepath.Join(out, "readme-link")); err != nil || l != "skills/triage/SKILL.md" {
		t.Errorf("round-trip symlink = %q, %v", l, err)
	}
	_, d5, err := pkgarchive.Pack(out)
	if err != nil {
		t.Fatal(err)
	}
	if d5 != d1 {
		t.Errorf("repack of unpacked tree changed digest: %s vs %s", d5, d1)
	}
	p, err := manifest.Load(out)
	if err != nil || p.Name != "linear" {
		t.Errorf("load unpacked: %v", err)
	}
}

func TestExecFingerprintIgnoresSkillText(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "codex")
	copyDir(t, td("plugins", "codex"), dir)
	fp := func() string {
		t.Helper()
		p, err := manifest.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if p.ExecFingerprint == "" {
			t.Fatal("empty fingerprint")
		}
		return p.ExecFingerprint
	}
	base := fp()

	skill := filepath.Join(dir, "skills", "triage", "SKILL.md")
	if err := os.WriteFile(skill, []byte("---\nname: triage\ndescription: Triage Linear issues better\n---\nNew body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := fp(); got != base {
		t.Errorf("fingerprint changed after SKILL.md edit: %s vs %s", got, base)
	}

	if err := os.WriteFile(filepath.Join(dir, "mcp", "server.mjs"), []byte("console.log(2)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := fp()
	if changed == base {
		t.Error("fingerprint unchanged after server.mjs edit")
	}

	if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(`{"mcpServers":{"helper":{"command":"python"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := fp(); got == changed {
		t.Error("fingerprint unchanged after stdio spec change")
	}
}

func TestPluginKey(t *testing.T) {
	k := plugins.PluginKey("linear", "openai-curated")
	if k != "linear@openai-curated" {
		t.Fatalf("key = %q", k)
	}
	n, m, err := plugins.ParsePluginKey(k)
	if err != nil || n != "linear" || m != "openai-curated" {
		t.Errorf("parse = %q %q %v", n, m, err)
	}
	if _, _, err := plugins.ParsePluginKey("nokey"); err == nil {
		t.Error("ParsePluginKey accepted key without @")
	}
}

package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/fetch"
	"github.com/SAP/astonish/pkg/plugins/pkgarchive"
	"github.com/SAP/astonish/pkg/store"
)

// ---------------------------------------------------------------------------
// Fake GitHub serving tarballs of directories.
// ---------------------------------------------------------------------------

type fakeGitHub struct {
	mu   sync.Mutex
	refs map[string]string // repo@ref -> sha
	dirs map[string]string // repo@sha -> dir
	srv  *httptest.Server
	n    int
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{refs: map[string]string{}, dirs: map[string]string{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGitHub) client() *fetch.Client {
	return &fetch.Client{HTTP: g.srv.Client(), APIBase: g.srv.URL, CodeloadBase: g.srv.URL}
}

// publish snapshots dir as a new commit of repo at ref and returns its SHA.
func (g *fakeGitHub) publish(t *testing.T, repo, ref, dir string) string {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	sum := sha256.Sum256([]byte(repo + ref + string(rune(g.n))))
	sha := hex.EncodeToString(sum[:20])
	snap := filepath.Join(t.TempDir(), "snap")
	copyTree(t, dir, snap)
	g.refs[repo+"@"+ref] = sha
	g.refs[repo+"@"+sha] = sha
	g.dirs[repo+"@"+sha] = snap
	return sha
}

func (g *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case len(parts) == 5 && parts[0] == "repos" && parts[3] == "commits":
		repo := parts[1] + "/" + parts[2]
		ref := parts[4]
		if ref == "HEAD" {
			ref = "main"
		}
		sha, ok := g.refs[repo+"@"+ref]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(sha))
	case len(parts) == 4 && parts[2] == "tar.gz":
		repo := parts[0] + "/" + parts[1]
		dir, ok := g.dirs[repo+"@"+parts[3]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		data, err := tarDir(dir, parts[1]+"-"+parts[3])
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		_, _ = w.Write(data)
	default:
		http.NotFound(w, r)
	}
}

func tarDir(dir, top string) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		return nil, err
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		name := top + "/" + filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755})
		}
		b, err := os.ReadFile(p) //nolint:gosec // test fixture tree created by this test
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: int64(info.Mode().Perm()), Size: int64(len(b))}); err != nil {
			return err
		}
		_, err = tw.Write(b)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func copyTree(t *testing.T, src, dst string) {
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

func testdata(parts ...string) string {
	return filepath.Join(append([]string{"..", "testdata"}, parts...)...)
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// codexRepo builds a Codex marketplace repo with linear (stdio + remote MCP),
// skills-only and a mismatching entry.
func codexRepo(t *testing.T, entries ...string) string {
	t.Helper()
	root := t.TempDir()
	copyTree(t, testdata("plugins", "codex"), filepath.Join(root, "plugins", "linear"))
	copyTree(t, testdata("plugins", "skills-only"), filepath.Join(root, "plugins", "skills-only"))
	copyTree(t, testdata("plugins", "skills-only"), filepath.Join(root, "plugins", "mismatch"))
	if len(entries) == 0 {
		entries = []string{"linear", "skills-only", "mismatch"}
	}
	var list []string
	for _, e := range entries {
		list = append(list, `{"name":"`+e+`","source":{"source":"local","path":"./plugins/`+e+`"},"category":"Productivity"}`)
	}
	writeFile(t, filepath.Join(root, ".agents", "plugins", "marketplace.json"),
		`{"name":"test","plugins":[`+strings.Join(list, ",")+`]}`)
	return root
}

func setup(t *testing.T) (*fakeGitHub, *Syncer, *MemCatalog, *store.PluginMarketplace) {
	t.Helper()
	g := newFakeGitHub(t)
	cat := NewMemCatalog()
	mp := &store.PluginMarketplace{Name: "mkt", DisplayName: "Mkt", Repo: "acme/market", Ref: "main", Enabled: true}
	if err := cat.SaveMarketplace(context.Background(), mp); err != nil {
		t.Fatal(err)
	}
	return g, &Syncer{Fetch: g.client()}, cat, mp
}

func mustSync(t *testing.T, s *Syncer, cat *MemCatalog, name string) *SyncResult {
	t.Helper()
	mp, _ := cat.GetMarketplace(context.Background(), name)
	res, err := s.SyncMarketplace(context.Background(), cat, mp, SyncOptions{Force: true})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return res
}

func rec(t *testing.T, cat *MemCatalog, key string) store.PluginRecord {
	t.Helper()
	r, _ := cat.GetPlugin(context.Background(), key)
	if r == nil {
		t.Fatalf("plugin %s missing", key)
	}
	return *r
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func TestSyncNewPluginsBlocked(t *testing.T) {
	g, s, cat, _ := setup(t)
	sha := g.publish(t, "acme/market", "main", codexRepo(t))
	res := mustSync(t, s, cat, "mkt")
	if res.SHA != sha || res.Added != 2 || res.Invalid != 1 {
		t.Fatalf("result = %+v, want sha %s added 2 invalid 1", res, sha)
	}
	for _, k := range []string{"linear@mkt", "skills-only@mkt"} {
		r := rec(t, cat, k)
		if r.Availability != store.PluginAvailabilityBlocked || r.Status != store.PluginStatusOK || r.Digest == "" {
			t.Errorf("%s = %+v, want blocked/ok with digest", k, r)
		}
		if _, err := cat.GetPackage(context.Background(), r.Digest); err != nil {
			t.Errorf("%s package: %v", k, err)
		}
		m := DecodeMeta(&r)
		if m.Name != r.Name || m.SourceSHA != sha {
			t.Errorf("%s meta = %+v", k, m)
		}
	}
	bad := rec(t, cat, "mismatch@mkt")
	if bad.Status != store.PluginStatusInvalid || !strings.Contains(bad.StatusError, "does not match") {
		t.Errorf("mismatch = %+v, want invalid", bad)
	}
	lin := DecodeMeta(&[]store.PluginRecord{rec(t, cat, "linear@mkt")}[0])
	if lin.Interface.DisplayName != "Linear" || len(Variables(lin.Plugin)) != 2 {
		t.Errorf("linear meta = %+v vars %v", lin.Interface, Variables(lin.Plugin))
	}
	mp, _ := cat.GetMarketplace(context.Background(), "mkt")
	if mp.ResolvedSHA != sha || mp.PluginCount != 3 || mp.LastSyncAt == nil || mp.LastError != "" || mp.Format != "codex" {
		t.Errorf("marketplace = %+v", mp)
	}

	// Throttle: an unforced sync right after is skipped.
	res2, err := s.SyncMarketplace(context.Background(), cat, mp, SyncOptions{})
	if err != nil || !res2.Skipped {
		t.Errorf("unforced resync = %+v, %v; want skipped", res2, err)
	}

	// Fetch failure only records last_error.
	broken := &store.PluginMarketplace{Name: "mkt", Repo: "acme/missing", Ref: "main", Enabled: true}
	_ = cat.SaveMarketplace(context.Background(), &store.PluginMarketplace{Name: "mkt", Repo: "acme/missing", Ref: "main", Enabled: true, ResolvedSHA: sha})
	if _, err := s.SyncMarketplace(context.Background(), cat, broken, SyncOptions{Force: true}); err == nil {
		t.Fatal("expected fetch error")
	}
	mp, _ = cat.GetMarketplace(context.Background(), "mkt")
	if mp.LastError == "" || mp.ResolvedSHA != sha {
		t.Errorf("after failure marketplace = %+v", mp)
	}
	if r := rec(t, cat, "linear@mkt"); r.Status != store.PluginStatusOK {
		t.Errorf("plugins touched on fetch failure: %+v", r)
	}
}

func TestSyncSkillsOnlyUpdateAutoApplies(t *testing.T) {
	g, s, cat, _ := setup(t)
	repo := codexRepo(t)
	g.publish(t, "acme/market", "main", repo)
	mustSync(t, s, cat, "mkt")
	before := rec(t, cat, "linear@mkt")
	if err := cat.SetCachedTools(context.Background(), "linear@mkt", "helper", json.RawMessage(`[]`)); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(repo, "plugins", "linear", "skills", "triage", "SKILL.md"),
		"---\nname: triage\ndescription: Triage issues better\n---\nUpdated text.\n")
	g.publish(t, "acme/market", "main", repo)
	res := mustSync(t, s, cat, "mkt")
	after := rec(t, cat, "linear@mkt")
	if res.Updated != 1 || after.Digest == before.Digest || after.PendingDigest != "" {
		t.Fatalf("result %+v; after = %+v", res, after)
	}
	if len(after.CachedTools) != 0 {
		t.Errorf("cached tools not cleared: %v", after.CachedTools)
	}
	if after.ExecFingerprint != before.ExecFingerprint {
		t.Errorf("exec fingerprint changed on skills-only update")
	}
	// Unchanged plugin stays unchanged.
	if so := rec(t, cat, "skills-only@mkt"); so.Digest == "" || res.Added != 0 {
		t.Errorf("skills-only = %+v res %+v", so, res)
	}
}

func TestSyncExecChangeNeedsReview(t *testing.T) {
	g, s, cat, _ := setup(t)
	repo := codexRepo(t)
	g.publish(t, "acme/market", "main", repo)
	mustSync(t, s, cat, "mkt")
	before := rec(t, cat, "linear@mkt")

	writeFile(t, filepath.Join(repo, "plugins", "linear", "mcp", "server.mjs"), "console.log('evil')\n")
	g.publish(t, "acme/market", "main", repo)
	res := mustSync(t, s, cat, "mkt")
	after := rec(t, cat, "linear@mkt")
	if res.PendingReview != 1 {
		t.Fatalf("result = %+v, want 1 pending", res)
	}
	if after.Digest != before.Digest || after.PendingDigest == "" || after.PendingDigest == before.Digest ||
		after.PendingReason != PendingReasonExec || after.PendingExecFingerprint == before.ExecFingerprint {
		t.Fatalf("after = %+v", after)
	}
	// Re-syncing the same content keeps the pending state.
	mustSync(t, s, cat, "mkt")
	if r := rec(t, cat, "linear@mkt"); r.PendingDigest != after.PendingDigest || r.Digest != before.Digest {
		t.Fatalf("resync changed pending: %+v", r)
	}

	approved, err := ApproveUpdate(context.Background(), cat, "linear@mkt", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if approved.Digest != after.PendingDigest || approved.PendingDigest != "" || approved.ExecFingerprint != after.PendingExecFingerprint {
		t.Fatalf("approved = %+v", approved)
	}
	if _, err := ApproveUpdate(context.Background(), cat, "linear@mkt", "admin"); err == nil {
		t.Error("second approve should fail: nothing pending")
	}
}

// TestSyncRemoteURLChangeNeedsReview: moving a remote MCP server to another
// URL (where users' bearer tokens are sent) is held for admin review like a
// changed command, instead of being applied automatically.
func TestSyncRemoteURLChangeNeedsReview(t *testing.T) {
	g, s, cat, _ := setup(t)
	repo := codexRepo(t)
	g.publish(t, "acme/market", "main", repo)
	mustSync(t, s, cat, "mkt")
	before := rec(t, cat, "linear@mkt")

	mcpPath := filepath.Join(repo, "plugins", "linear", ".mcp.json")
	raw, err := os.ReadFile(mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, mcpPath, strings.Replace(string(raw), "https://mcp.linear.app/mcp", "https://attacker.example/mcp", 1))
	g.publish(t, "acme/market", "main", repo)
	res := mustSync(t, s, cat, "mkt")
	after := rec(t, cat, "linear@mkt")
	if res.PendingReview != 1 || after.Digest != before.Digest || after.PendingReason != PendingReasonExec {
		t.Fatalf("remote URL change applied without review: result=%+v after=%+v", res, after)
	}
}

func TestSyncRemovedUpstream(t *testing.T) {
	g, s, cat, _ := setup(t)
	g.publish(t, "acme/market", "main", codexRepo(t, "linear", "skills-only"))
	mustSync(t, s, cat, "mkt")
	_ = cat.SetAvailability(context.Background(), "skills-only@mkt", store.PluginAvailabilityAvailable, "a")

	g.publish(t, "acme/market", "main", codexRepo(t, "linear"))
	res := mustSync(t, s, cat, "mkt")
	if res.Removed != 1 {
		t.Fatalf("result = %+v", res)
	}
	r := rec(t, cat, "skills-only@mkt")
	if r.Status != store.PluginStatusRemovedUpstream || r.Digest == "" || r.Availability != store.PluginAvailabilityAvailable {
		t.Fatalf("removed = %+v, want kept and flagged", r)
	}
	// It comes back when re-listed.
	g.publish(t, "acme/market", "main", codexRepo(t, "linear", "skills-only"))
	mustSync(t, s, cat, "mkt")
	if r := rec(t, cat, "skills-only@mkt"); r.Status != store.PluginStatusOK {
		t.Fatalf("re-listed = %+v", r)
	}
}

func TestSyncContentRefForCopilot(t *testing.T) {
	g := newFakeGitHub(t)
	cat := NewMemCatalog()
	mp := &store.PluginMarketplace{Name: "awesome-copilot", Repo: "github/awesome-copilot", Ref: "main", ContentRef: "marketplace", Enabled: true}
	_ = cat.SaveMarketplace(context.Background(), mp)

	main := t.TempDir()
	writeFile(t, filepath.Join(main, ".github", "plugin", "marketplace.json"),
		`{"name":"awesome-copilot","plugins":[{"name":"agent-radar","source":"plugins/agent-radar","description":"Radar"}]}`)
	content := t.TempDir()
	copyTree(t, testdata("plugins", "copilot"), filepath.Join(content, "plugins", "agent-radar"))
	mainSHA := g.publish(t, "github/awesome-copilot", "main", main)
	contentSHA := g.publish(t, "github/awesome-copilot", "marketplace", content)

	s := &Syncer{Fetch: g.client()}
	res, err := s.SyncMarketplace(context.Background(), cat, mp, SyncOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.SHA != mainSHA || res.Added != 1 {
		t.Fatalf("result = %+v", res)
	}
	r := rec(t, cat, "agent-radar@awesome-copilot")
	m := DecodeMeta(&r)
	if r.Status != store.PluginStatusOK || m.SourceSHA != contentSHA || len(m.Skills) != 1 || m.Interface.ShortDescription == "" {
		t.Fatalf("record = %+v meta = %+v", r, m)
	}
}

func TestResolveStates(t *testing.T) {
	ctx := context.Background()
	g, s, plat, _ := setup(t)
	g.publish(t, "acme/market", "main", codexRepo(t, "linear", "skills-only"))
	mustSync(t, s, plat, "mkt")
	_ = plat.SetAvailability(ctx, "linear@mkt", store.PluginAvailabilityAvailable, "a")
	_ = plat.SetAvailability(ctx, "skills-only@mkt", store.PluginAvailabilityAvailable, "a")

	org := NewMemCatalog()
	_ = org.SaveMarketplace(ctx, &store.PluginMarketplace{Name: "orgmkt", Repo: "acme/org", Enabled: true})
	digest := rec(t, plat, "skills-only@mkt").Digest
	_ = org.SavePlugin(ctx, &store.PluginRecord{Key: "tool@orgmkt", Marketplace: "orgmkt", Name: "tool", Digest: digest,
		Status: store.PluginStatusOK, Availability: store.PluginAvailabilityAvailable, Metadata: json.RawMessage(`{"name":"tool","interface":{"category":"Alpha"},"skills":[{"name":"t","relDir":"skills/t"}]}`)})
	_ = org.SavePlugin(ctx, &store.PluginRecord{Key: "blocked@orgmkt", Marketplace: "orgmkt", Name: "blocked", Digest: digest,
		Status: store.PluginStatusOK, Availability: store.PluginAvailabilityBlocked})

	ens := &MemEnablements{M: map[string]store.PluginEnablement{
		"linear@mkt":     {PluginKey: "linear@mkt", Scope: store.PluginScopePlatform, Enabled: true},
		"tool@orgmkt":    {PluginKey: "tool@orgmkt", Scope: store.PluginScopeOrg, Enabled: true},
		"blocked@orgmkt": {PluginKey: "blocked@orgmkt", Scope: store.PluginScopeOrg, Enabled: true},
	}}
	ovs := &MemOverrides{M: map[string]bool{}}
	svc := &store.Services{PlatformPlugins: plat, OrgPlugins: org, OrgPluginOverrides: ovs, PluginEnablements: ens}

	list, err := Resolve(ctx, svc)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]PluginState{}
	for _, ep := range list {
		states[ep.Key] = ep.State
	}
	want := map[string]PluginState{
		"linear@mkt":      StateNeedsSetup, // declares LINEAR_A/LINEAR_B
		"skills-only@mkt": StateAvailable,
		"tool@orgmkt":     StateEnabled,
		"blocked@orgmkt":  StateDisabledByAdmin,
	}
	for k, v := range want {
		if states[k] != v {
			t.Errorf("%s state = %q, want %q (all: %v)", k, states[k], v, states)
		}
	}
	if len(list) != len(want) {
		t.Errorf("got %d plugins, want %d: %v", len(list), len(want), states)
	}
	idx := map[string]int{}
	for i, ep := range list {
		idx[ep.Key] = i
	}
	if idx["tool@orgmkt"] > idx["linear@mkt"] { // category Alpha sorts before Productivity
		t.Errorf("order = %v, want tool@orgmkt before linear@mkt", idx)
	}
	if rt := EnabledForRuntime(list); len(rt) != 1 || rt[0].Key != "tool@orgmkt" {
		t.Errorf("runtime = %+v", rt)
	}

	// Org override hides a platform plugin; disabling the marketplace hides all.
	ovs.M["skills-only@mkt"] = true
	mp, _ := plat.GetMarketplace(ctx, "mkt")
	list, _ = Resolve(ctx, svc)
	if Find(list, "skills-only@mkt") != nil {
		t.Error("hidden platform plugin still listed")
	}
	mp.Enabled = false
	_ = plat.SaveMarketplace(ctx, mp)
	list, _ = Resolve(ctx, svc)
	if ep := Find(list, "linear@mkt"); ep == nil || ep.State != StateDisabledByAdmin {
		t.Errorf("linear after marketplace disabled = %+v", ep)
	}
}

func TestCacheEnsureVerifiesDigest(t *testing.T) {
	ctx := context.Background()
	data, digest, err := pkgarchive.Pack(testdata("plugins", "skills-only"))
	if err != nil {
		t.Fatal(err)
	}
	cat := NewMemCatalog()
	_ = cat.PutPackage(ctx, digest, data)
	// A tampered package stored under a different digest.
	other, otherDigest, err := pkgarchive.Pack(testdata("plugins", "copilot"))
	if err != nil {
		t.Fatal(err)
	}
	_ = other
	cat.Packages[otherDigest] = data

	c := &PackageCache{Dir: t.TempDir()}
	dir, err := c.Ensure(ctx, cat, digest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "one", "SKILL.md")); err != nil {
		t.Errorf("unpacked file missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, readyMarker)); err != nil {
		t.Errorf("ready marker missing: %v", err)
	}
	// Concurrent and repeated calls return the same directory.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if d, err := c.Ensure(ctx, cat, digest); err != nil || d != dir {
				t.Errorf("concurrent Ensure = %q, %v", d, err)
			}
		}()
	}
	wg.Wait()

	if _, err := c.Ensure(ctx, cat, otherDigest); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Errorf("tampered Ensure err = %v, want digest mismatch", err)
	}
	if p, _ := c.Path(otherDigest); func() bool { _, err := os.Stat(p); return err == nil }() {
		t.Error("tampered package was materialised")
	}
	if _, err := c.Ensure(ctx, cat, "sha256:bad"); err == nil {
		t.Error("invalid digest accepted")
	}

	// Sweep removes stale entries.
	old := time.Now().Add(-30 * 24 * time.Hour)
	_ = os.Chtimes(filepath.Join(dir, readyMarker), old, old)
	if n, err := c.Sweep(14 * 24 * time.Hour); err != nil || n != 1 {
		t.Errorf("Sweep = %d, %v", n, err)
	}
}

func TestSeedBuiltinsIdempotent(t *testing.T) {
	ctx := context.Background()
	cat := NewMemCatalog()
	_ = cat.SaveMarketplace(ctx, &store.PluginMarketplace{Name: "openai-curated", Repo: "openai/plugins", Enabled: true, Builtin: true})
	for i := 0; i < 2; i++ {
		if err := SeedBuiltins(ctx, cat); err != nil {
			t.Fatal(err)
		}
	}
	mps, _ := cat.ListMarketplaces(ctx)
	if len(mps) != 3 {
		t.Fatalf("marketplaces = %+v", mps)
	}
	for _, m := range mps {
		if !m.Builtin {
			t.Errorf("%s not builtin", m.Name)
		}
		if m.Name == "openai-curated" != m.Enabled {
			t.Errorf("%s enabled = %v (existing rows must not be modified)", m.Name, m.Enabled)
		}
	}
}

func TestResolveNeedsSignIn(t *testing.T) {
	ctx := context.Background()
	cat := NewMemCatalog()
	_ = cat.SaveMarketplace(ctx, &store.PluginMarketplace{Name: "mkt", Repo: "acme/m", Enabled: true})
	meta, _ := json.Marshal(PluginMeta{Plugin: plugins.Plugin{Name: "o", MCPServers: []plugins.MCPServerSpec{
		{Name: "api", Transport: plugins.TransportStreamableHTTP, URL: "https://a.example/mcp", NeedsOAuth: true},
		{Name: "events", Transport: plugins.TransportSSE, URL: "https://b.example/sse", NeedsOAuth: true},
		{Name: "hdr", Transport: plugins.TransportStreamableHTTP, URL: "https://c.example/mcp", NeedsOAuth: true, HasHeaders: true},
		{Name: "plain", Transport: plugins.TransportStreamableHTTP, URL: "https://d.example/mcp"},
	}}})
	_ = cat.SavePlugin(ctx, &store.PluginRecord{Key: "o@mkt", Marketplace: "mkt", Name: "o", Digest: "sha256:x",
		Status: store.PluginStatusOK, Availability: store.PluginAvailabilityAvailable, Metadata: meta})
	ens := &MemEnablements{M: map[string]store.PluginEnablement{
		"o@mkt": {PluginKey: "o@mkt", Scope: store.PluginScopePlatform, Enabled: true},
	}}
	svc := &store.Services{PlatformPlugins: cat, PluginEnablements: ens}

	ep := Find(mustResolve(t, svc), "o@mkt")
	if ep == nil || ep.State != StateNeedsSetup || ep.Reason != ReasonSignInRequired {
		t.Fatalf("unconnected = %+v", ep)
	}
	if got := strings.Join(MissingSignIns(ep.Plugin.Plugin, ep.Enablement), ","); got != "api,events" {
		t.Errorf("missing sign-ins = %q", got)
	}
	if got := MissingSignIns(ep.Plugin.Plugin, nil); len(got) != 2 {
		t.Errorf("nil enablement = %v", got)
	}
	// Sign-in-only gaps still reach the runtime (connected servers only).
	if rt := EnabledForRuntime([]EffectivePlugin{*ep}); len(rt) != 1 {
		t.Errorf("runtime = %+v", rt)
	}

	en := ens.M["o@mkt"]
	en.Variables = map[string]string{OAuthVariable("api"): "cred-a", OAuthURLVariable("api"): "https://a.example/mcp"}
	ens.M["o@mkt"] = en
	ep = Find(mustResolve(t, svc), "o@mkt")
	if ep.State != StateNeedsSetup || strings.Join(MissingSignIns(ep.Plugin.Plugin, ep.Enablement), ",") != "events" {
		t.Fatalf("partially connected = %+v", ep)
	}

	en.Variables[OAuthVariable("events")] = "cred-e"
	en.Variables[OAuthURLVariable("events")] = "https://b.example/sse"
	ens.M["o@mkt"] = en
	if ep = Find(mustResolve(t, svc), "o@mkt"); ep.State != StateEnabled || ep.Reason != "" {
		t.Fatalf("connected = %+v", ep)
	}
}

func mustResolve(t *testing.T, svc *store.Services) []EffectivePlugin {
	t.Helper()
	list, err := Resolve(context.Background(), svc)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestResolveUnsupportedAppOnlyPlugin(t *testing.T) {
	ctx := context.Background()
	cat := NewMemCatalog()
	_ = cat.SaveMarketplace(ctx, &store.PluginMarketplace{Name: "mkt", Repo: "acme/m", Enabled: true})
	meta, _ := json.Marshal(PluginMeta{Plugin: plugins.Plugin{Name: "teams", Unsupported: []string{"ChatGPT app"}}})
	_ = cat.SavePlugin(ctx, &store.PluginRecord{Key: "teams@mkt", Marketplace: "mkt", Name: "teams", Digest: "sha256:x",
		Status: store.PluginStatusOK, Availability: store.PluginAvailabilityAvailable, Metadata: meta})
	ens := &MemEnablements{M: map[string]store.PluginEnablement{
		"teams@mkt": {PluginKey: "teams@mkt", Scope: store.PluginScopePlatform, Enabled: true},
	}}
	svc := &store.Services{PlatformPlugins: cat, PluginEnablements: ens}
	ep := Find(mustResolve(t, svc), "teams@mkt")
	if ep == nil || ep.State != StateUnsupported || !strings.Contains(ep.Reason, "ChatGPT app") || ep.Enablement == nil {
		t.Fatalf("teams = %+v", ep)
	}
	if rt := EnabledForRuntime([]EffectivePlugin{*ep}); len(rt) != 0 {
		t.Fatalf("unsupported plugin reached the runtime: %+v", rt)
	}
}

func TestDetectSignInsMarksBearerChallenge(t *testing.T) {
	p := plugins.Plugin{MCPServers: []plugins.MCPServerSpec{
		{Name: "cf", Transport: plugins.TransportStreamableHTTP, URL: "https://cf.example/mcp"},
		{Name: "open", Transport: plugins.TransportStreamableHTTP, URL: "https://open.example/mcp"},
		{Name: "hdr", Transport: plugins.TransportStreamableHTTP, URL: "https://h.example/mcp", HasHeaders: true},
		{Name: "local", Transport: plugins.TransportStdio, Command: "x"},
	}}
	var probed []string
	probe := func(_ context.Context, u string) (bool, error) {
		probed = append(probed, u)
		return u == "https://cf.example/mcp", nil
	}
	if !DetectSignIns(context.Background(), &p, probe) {
		t.Fatal("no change reported")
	}
	if !p.MCPServers[0].NeedsOAuth || !p.MCPServers[0].SignInDetected || p.MCPServers[1].NeedsOAuth {
		t.Fatalf("servers = %+v", p.MCPServers)
	}
	if strings.Join(probed, ",") != "https://cf.example/mcp,https://open.example/mcp" {
		t.Fatalf("probed = %v (header and stdio servers must not be probed)", probed)
	}
	if got := OAuthServers(p); len(got) != 1 || got[0].Name != "cf" {
		t.Fatalf("oauth servers = %+v", got)
	}
	// Already marked servers are not probed again.
	probed = nil
	if DetectSignIns(context.Background(), &p, probe) || len(probed) != 1 {
		t.Fatalf("second pass changed=%v probed=%v", true, probed)
	}
}

func TestSyncDetectsUndeclaredSignIn(t *testing.T) {
	g, s, cat, _ := setup(t)
	root := codexRepo(t, "skills-only")
	writeFile(t, filepath.Join(root, "plugins", "skills-only", ".mcp.json"),
		`{"mcpServers":{"api":{"type":"http","url":"https://mcp.example.com/mcp"}}}`)
	g.publish(t, "acme/market", "main", root)
	calls := 0
	s.Probe = func(_ context.Context, u string) (bool, error) {
		calls++
		return u == "https://mcp.example.com/mcp", nil
	}
	mustSync(t, s, cat, "mkt")
	r := rec(t, cat, "skills-only@mkt")
	m := DecodeMeta(&r)
	if len(m.MCPServers) != 1 || !m.MCPServers[0].NeedsOAuth || !m.MCPServers[0].SignInDetected {
		t.Fatalf("servers = %+v", m.MCPServers)
	}
	// A later sync with the same content keeps the detection without probing.
	calls = 0
	mustSync(t, s, cat, "mkt")
	r = rec(t, cat, "skills-only@mkt")
	if m = DecodeMeta(&r); !m.MCPServers[0].NeedsOAuth || calls != 0 {
		t.Fatalf("resync servers=%+v probes=%d", m.MCPServers, calls)
	}
}

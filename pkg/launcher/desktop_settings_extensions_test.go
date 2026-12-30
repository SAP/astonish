package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/desktop/engine"
)

const desktopMCPSecret = "mcp-secret-token-77"

func TestDesktopSettingsMCPLifecycle(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	in := engine.MCPServerInput{
		Transport: engine.MCPTransportStdio, Command: "/nonexistent/mcp", Args: []string{"--x", " "},
		Env: []engine.MCPEnvInput{{Key: "TOKEN", Value: desktopMCPSecret}},
	}
	if err := s.SaveMCP(ctx, "tool", in, true); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.SaveMCP(ctx, "tool", in, true); !errors.Is(err, engine.ErrMCPExists) {
		t.Fatalf("duplicate = %v", err)
	}
	list, err := s.ListMCP(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found *engine.MCPServer
	sawCodegraph := false
	for i := range list {
		if list[i].Name == "tool" {
			found = &list[i]
		}
		if list[i].Name == "codegraph" && list[i].Standard {
			sawCodegraph = true
		}
	}
	if found == nil || !found.Enabled || len(found.Args) != 1 || strings.Join(found.EnvKeys, ",") != "TOKEN" {
		t.Fatalf("listed = %+v", found)
	}
	if !sawCodegraph {
		t.Fatalf("built-in codegraph not listed: %+v", list)
	}
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), desktopMCPSecret) {
		t.Fatal("list exposed an env value")
	}

	// Keep retains the stored value.
	in.Env = []engine.MCPEnvInput{{Key: "TOKEN", Keep: true}}
	if err := s.SaveMCP(ctx, "tool", in, false); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if got := config.FileMCPServers()["tool"].Env["TOKEN"]; got != desktopMCPSecret {
		t.Fatalf("kept value = %q", got)
	}
	in.Env = []engine.MCPEnvInput{{Key: "OTHER", Keep: true}}
	if err := s.SaveMCP(ctx, "tool", in, false); !errors.Is(err, engine.ErrInvalidSetting) {
		t.Fatalf("keep without value = %v", err)
	}

	res, err := s.TestMCP(ctx, "tool")
	if err != nil || res.Status != engine.MCPTestError || res.Error == "" {
		t.Fatalf("test = %+v %v", res, err)
	}

	if err := s.SetMCPEnabled(ctx, "tool", false); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "mcp_config.json"))
	if !strings.Contains(string(data), `"enabled": false`) {
		t.Fatalf("mcp_config.json = %s", data)
	}
	if err := s.SetMCPEnabled(ctx, "codegraph", false); err != nil {
		t.Fatalf("toggle built-in: %v", err)
	}
	if err := s.DeleteMCP(ctx, "codegraph"); !errors.Is(err, engine.ErrBuiltinServer) {
		t.Fatalf("delete built-in = %v", err)
	}
	if err := s.SaveMCP(ctx, "codegraph", in, false); !errors.Is(err, engine.ErrBuiltinServer) {
		t.Fatalf("edit built-in = %v", err)
	}
	if err := s.DeleteMCP(ctx, "tool"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMCP(ctx, "tool"); !errors.Is(err, engine.ErrMCPNotFound) {
		t.Fatalf("second delete = %v", err)
	}
	if err := s.SetMCPEnabled(ctx, "tool", true); !errors.Is(err, engine.ErrMCPNotFound) {
		t.Fatalf("toggle missing = %v", err)
	}
}

func TestDesktopSettingsSkills(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	path, err := s.CreateSkill(ctx, "demo", "Does a demo")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if want := filepath.Join(dir, "skills", "demo", "SKILL.md"); path != want {
		t.Fatalf("path = %s, want %s", path, want)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v %v", st, err)
	}
	if _, err := s.CreateSkill(ctx, "demo", ""); !errors.Is(err, engine.ErrSkillExists) {
		t.Fatalf("duplicate = %v", err)
	}
	if _, err := s.CreateSkill(ctx, "../escape", ""); !errors.Is(err, engine.ErrInvalidSetting) {
		t.Fatalf("bad name = %v", err)
	}
	st, err := s.Skills(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var user, builtin bool
	for _, sk := range st.Skills {
		if sk.Name == "demo" && sk.Source == engine.SkillUser {
			user = true
		}
		if sk.Source == engine.SkillBuiltin {
			builtin = true
		}
	}
	if !user || !builtin || !st.Enabled || st.UserDir != filepath.Join(dir, "skills") {
		t.Fatalf("skills = %+v", st)
	}
	content, err := s.SkillContent(ctx, "demo")
	if err != nil || !strings.Contains(content, "description: \"Does a demo\"") {
		t.Fatalf("content = %q %v", content, err)
	}
	for _, sk := range st.Skills {
		if sk.Source == engine.SkillBuiltin {
			if err := s.DeleteSkill(ctx, sk.Name); !errors.Is(err, engine.ErrSkillReadOnly) {
				t.Fatalf("delete builtin = %v", err)
			}
			break
		}
	}
	if err := s.DeleteSkill(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("skill folder still exists: %v", err)
	}
	if err := s.DeleteSkill(ctx, "demo"); !errors.Is(err, engine.ErrSkillNotFound) {
		t.Fatalf("second delete = %v", err)
	}
	if err := s.SetSkillsEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Skills(ctx); st.Enabled {
		t.Fatal("skills still enabled")
	}
}

func TestDesktopSettingsTerminalTheme(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	st, err := s.TerminalTheme(ctx)
	if err != nil || st.Current == "" || len(st.Themes) < 2 {
		t.Fatalf("theme = %+v %v", st, err)
	}
	target := st.Themes[len(st.Themes)-1].ID
	if err := s.SetTerminalTheme(ctx, target); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.TerminalTheme(ctx); st.Current != target {
		t.Fatalf("current = %s, want %s", st.Current, target)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "code-ui-preferences.json"))
	if !strings.Contains(string(data), target) {
		t.Fatalf("prefs = %s", data)
	}
	if err := s.SetTerminalTheme(ctx, "neon"); !errors.Is(err, engine.ErrInvalidSetting) {
		t.Fatalf("invalid = %v", err)
	}
}

func TestDesktopSettingsCodeIntelAndCodegraph(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	s.lookNpx = func([]string) bool { return true }
	if err := s.SetCodeIntel(ctx, false, false); err != nil {
		t.Fatal(err)
	}
	st, err := s.CodeIntel(ctx)
	if err != nil || st.BuiltinTools || st.Codegraph || !st.NpxAvailable {
		t.Fatalf("codeintel = %+v %v", st, err)
	}
	if !strings.Contains(readConfigYAML(t, dir), "enabled: false") {
		t.Fatalf("config.yaml = %s", readConfigYAML(t, dir))
	}

	repo := t.TempDir()
	release := make(chan struct{})
	s.codegraphInit = func(_ context.Context, d string, _ []string) (string, error) {
		<-release
		return "ok", os.MkdirAll(filepath.Join(d, ".codegraph"), 0o700)
	}
	if cg, _ := s.CodegraphStatus(ctx, repo); cg.Status != engine.CodegraphNone {
		t.Fatalf("initial = %+v", cg)
	}
	if err := s.BuildCodegraph(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := s.BuildCodegraph(ctx, repo); !errors.Is(err, engine.ErrCodegraphBusy) {
		t.Fatalf("second build = %v", err)
	}
	if cg, _ := s.CodegraphStatus(ctx, repo); cg.Status != engine.CodegraphBuilding {
		t.Fatalf("during = %+v", cg)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		cg, _ := s.CodegraphStatus(ctx, repo)
		if cg.Status == engine.CodegraphReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never ready: %+v", cg)
		}
		time.Sleep(10 * time.Millisecond)
	}

	failed := t.TempDir()
	s.codegraphInit = func(context.Context, string, []string) (string, error) { return "boom output", errors.New("exit 1") }
	_ = s.BuildCodegraph(ctx, failed)
	deadline = time.Now().Add(5 * time.Second)
	for {
		cg, _ := s.CodegraphStatus(ctx, failed)
		if cg.Status == engine.CodegraphFailed && cg.Error == "boom output" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never failed: %+v", cg)
		}
		time.Sleep(10 * time.Millisecond)
	}

	s.lookNpx = func([]string) bool { return false }
	if cg, _ := s.CodegraphStatus(ctx, t.TempDir()); cg.Status != engine.CodegraphUnavailable {
		t.Fatalf("without npx = %+v", cg)
	}
}

func TestDesktopSettingsKnownFolders(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	for target, want := range map[engine.KnownFolder]string{
		engine.FolderConfig: dir, engine.FolderLogs: filepath.Join(dir, "logs"), engine.FolderSkills: filepath.Join(dir, "skills"),
	} {
		if got, err := s.KnownFolder(ctx, target); err != nil || got != want {
			t.Fatalf("%s = %s %v, want %s", target, got, err, want)
		}
	}
	if _, err := s.KnownFolder(ctx, "home"); err == nil {
		t.Fatal("unknown folder accepted")
	}
}

func TestDesktopSettingsWebSearchInstall(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	if err := s.InstallWebSearch(ctx, "tavily", ""); !errors.Is(err, engine.ErrInvalidSetting) {
		t.Fatalf("no key = %v", err)
	}
	if err := s.InstallWebSearch(ctx, "nope", "k"); !errors.Is(err, engine.ErrInvalidSetting) {
		t.Fatalf("unknown = %v", err)
	}
	if err := s.InstallWebSearch(ctx, "tavily", desktopMCPSecret); err != nil {
		t.Fatalf("install: %v", err)
	}
	st, err := s.WebSearch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(st.Active, "tavily:") {
		t.Fatalf("active = %q", st.Active)
	}
	for _, p := range st.Providers {
		if p.ID == "tavily" && !p.Installed {
			t.Fatalf("tavily not installed: %+v", p)
		}
	}
	if strings.Contains(readConfigYAML(t, dir), desktopMCPSecret) {
		t.Fatal("web search key written to config.yaml")
	}
	if err := s.ClearWebSearch(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.WebSearch(ctx); st.Active != "" {
		t.Fatalf("after clear = %q", st.Active)
	}
	// Re-select without a key reuses the stored one.
	if err := s.InstallWebSearch(ctx, "tavily", ""); err != nil {
		t.Fatalf("reselect: %v", err)
	}
}

package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const fakeMCPSecret = "mcp-env-secret-value"

// fakeExtensions is an in-memory ExtensionsService.
type fakeExtensions struct {
	mu        sync.Mutex
	mcp       map[string]MCPServerInput
	secrets   map[string]map[string]string
	skills    map[string]SkillSource
	skillsOn  bool
	ci        CodeIntelState
	theme     string
	building  map[string]bool
	installed map[string]bool
	folders   map[KnownFolder]string
}

func newFakeExtensions(t *testing.T) *fakeExtensions {
	dir := t.TempDir()
	return &fakeExtensions{
		mcp: map[string]MCPServerInput{}, secrets: map[string]map[string]string{},
		skills: map[string]SkillSource{"builtin-one": SkillBuiltin}, skillsOn: true,
		ci: CodeIntelState{BuiltinTools: true, Codegraph: true}, theme: "blue-gray",
		building: map[string]bool{}, installed: map[string]bool{},
		folders: map[KnownFolder]string{FolderSkills: filepath.Join(dir, "skills"), FolderConfig: dir, FolderLogs: filepath.Join(dir, "logs")},
	}
}

func (f *fakeExtensions) ListMCP(context.Context) ([]MCPServer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []MCPServer{}
	for name, in := range f.mcp {
		keys := []string{}
		for k := range f.secrets[name] {
			keys = append(keys, k)
		}
		out = append(out, MCPServer{Name: name, Transport: in.Transport, Command: in.Command, EnvKeys: keys, Enabled: in.Enabled == nil || *in.Enabled})
	}
	out = append(out, MCPServer{Name: "codegraph", Standard: true, Enabled: true, EnvKeys: []string{}})
	return out, nil
}

func (f *fakeExtensions) SaveMCP(_ context.Context, name string, in MCPServerInput, create bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name == "codegraph" {
		return ErrBuiltinServer
	}
	_, ok := f.mcp[name]
	if create && ok {
		return ErrMCPExists
	}
	if !create && !ok {
		return ErrMCPNotFound
	}
	env := map[string]string{}
	for _, e := range in.Env {
		if e.Keep {
			env[e.Key] = f.secrets[name][e.Key]
		} else {
			env[e.Key] = e.Value
		}
	}
	f.secrets[name] = env
	in.Env = nil
	f.mcp[name] = in
	return nil
}

func (f *fakeExtensions) DeleteMCP(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name == "codegraph" {
		return ErrBuiltinServer
	}
	if _, ok := f.mcp[name]; !ok {
		return ErrMCPNotFound
	}
	delete(f.mcp, name)
	return nil
}

func (f *fakeExtensions) SetMCPEnabled(_ context.Context, name string, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	in, ok := f.mcp[name]
	if !ok {
		return ErrMCPNotFound
	}
	in.Enabled = &on
	f.mcp[name] = in
	return nil
}

func (f *fakeExtensions) TestMCP(_ context.Context, name string) (MCPTestResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in, ok := f.mcp[name]
	if !ok {
		return MCPTestResult{}, ErrMCPNotFound
	}
	if strings.HasPrefix(in.Command, "/nonexistent") {
		return MCPTestResult{Status: MCPTestError, Error: "exec: " + in.Command + ": no such file"}, nil
	}
	return MCPTestResult{Status: MCPTestHealthy, Tools: []string{"a", "b"}}, nil
}

func (f *fakeExtensions) WebSearch(context.Context) (WebSearchState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return WebSearchState{Providers: []WebSearchProvider{{ID: "tavily", RequiresKey: true, Installed: f.installed["tavily"]}}}, nil
}

func (f *fakeExtensions) InstallWebSearch(_ context.Context, id, key string) error {
	if id != "tavily" {
		return ErrInvalidSetting
	}
	f.mu.Lock()
	f.installed[id] = key != ""
	f.mu.Unlock()
	return nil
}

func (f *fakeExtensions) ConfigurePerplexity(context.Context, string, string) error { return nil }
func (f *fakeExtensions) PerplexityOptions(context.Context) ([]PerplexityOption, error) {
	return []PerplexityOption{{Provider: "sap", Models: []string{"sonar-pro"}}}, nil
}
func (f *fakeExtensions) ClearWebSearch(context.Context) error { return nil }

func (f *fakeExtensions) Skills(context.Context) (SkillsState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := SkillsState{Enabled: f.skillsOn}
	for n, src := range f.skills {
		st.Skills = append(st.Skills, SkillInfo{Name: n, Source: src, Eligible: true})
	}
	return st, nil
}

func (f *fakeExtensions) SkillContent(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.skills[name]; !ok {
		return "", ErrSkillNotFound
	}
	return "# " + name, nil
}

func (f *fakeExtensions) CreateSkill(_ context.Context, name, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.skills[name]; ok {
		return "", ErrSkillExists
	}
	f.skills[name] = SkillUser
	return "/skills/" + name + "/SKILL.md", nil
}

func (f *fakeExtensions) DeleteSkill(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	src, ok := f.skills[name]
	if !ok {
		return ErrSkillNotFound
	}
	if src != SkillUser {
		return ErrSkillReadOnly
	}
	delete(f.skills, name)
	return nil
}

func (f *fakeExtensions) SetSkillsEnabled(_ context.Context, on bool) error {
	f.mu.Lock()
	f.skillsOn = on
	f.mu.Unlock()
	return nil
}

func (f *fakeExtensions) CodeIntel(context.Context) (CodeIntelState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ci, nil
}

func (f *fakeExtensions) SetCodeIntel(_ context.Context, b, c bool) error {
	f.mu.Lock()
	f.ci.BuiltinTools, f.ci.Codegraph = b, c
	f.mu.Unlock()
	return nil
}

func (f *fakeExtensions) CodegraphStatus(_ context.Context, dir string) (CodegraphState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.building[dir] {
		return CodegraphState{Status: CodegraphBuilding}, nil
	}
	return CodegraphState{Status: CodegraphNone}, nil
}

func (f *fakeExtensions) BuildCodegraph(_ context.Context, dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.building[dir] {
		return ErrCodegraphBusy
	}
	f.building[dir] = true
	return nil
}

func (f *fakeExtensions) TerminalTheme(context.Context) (ThemeState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return ThemeState{Current: f.theme, Themes: []TerminalTheme{{ID: "blue-gray", Default: true}, {ID: "nord"}}}, nil
}

func (f *fakeExtensions) SetTerminalTheme(_ context.Context, id string) error {
	if id != "blue-gray" && id != "nord" {
		return ErrInvalidSetting
	}
	f.mu.Lock()
	f.theme = id
	f.mu.Unlock()
	return nil
}

func (f *fakeExtensions) KnownFolder(_ context.Context, target KnownFolder) (string, error) {
	return f.folders[target], nil
}

func TestExtensionsRoutes(t *testing.T) {
	ext := newFakeExtensions(t)
	e := startSettingsEngineWith(t, nil, ext)
	var all strings.Builder
	check := func(method, path, body string, want int) string {
		t.Helper()
		code, out := e.call(t, method, path, body)
		all.WriteString(out)
		if code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, code, out, want)
		}
		return out
	}
	bumped := func(name string, fn func()) {
		t.Helper()
		g := e.genForTest()
		fn()
		if e.genForTest() == g {
			t.Fatalf("%s did not bump the config generation", name)
		}
	}
	unbumped := func(name string, fn func()) {
		t.Helper()
		g := e.genForTest()
		fn()
		if e.genForTest() != g {
			t.Fatalf("%s bumped the config generation", name)
		}
	}

	// MCP
	unbumped("list", func() { check("GET", pathSettingsMCP, "", 200) })
	bumped("mcp create", func() {
		check("POST", pathSettingsMCP, `{"name":"tool","transport":"stdio","command":"/nonexistent/mcp","env":[{"key":"TOKEN","value":"`+fakeMCPSecret+`"}]}`, 201)
	})
	check("POST", pathSettingsMCP, `{"name":"tool","transport":"stdio","command":"x"}`, 409)
	check("POST", pathSettingsMCP, `{"name":"bad name","transport":"stdio","command":"x"}`, 400)
	check("POST", pathSettingsMCP, `{"name":"n2","transport":"stdio"}`, 400)
	check("POST", pathSettingsMCP, `{"name":"n3","transport":"sse","url":"ftp://x"}`, 400)
	if out := check("GET", pathSettingsMCP, "", 200); !strings.Contains(out, `"envKeys":["TOKEN"]`) {
		t.Fatalf("list = %s", out)
	}
	check("PUT", pathSettingsMCP+"/tool", `{"transport":"stdio","command":"/nonexistent/mcp","env":[{"key":"TOKEN","keep":true}]}`, 200)
	if ext.secrets["tool"]["TOKEN"] != fakeMCPSecret {
		t.Fatalf("keep lost the value: %v", ext.secrets["tool"])
	}
	check("PUT", pathSettingsMCP+"/ghost", `{"transport":"stdio","command":"x"}`, 404)
	if out := check("POST", pathSettingsMCP+"/tool/test", "", 200); !strings.Contains(out, "/nonexistent/mcp") || !strings.Contains(out, `"status":"error"`) {
		t.Fatalf("test = %s", out)
	}
	check("POST", pathSettingsMCP+"/ghost/test", "", 404)
	bumped("enable", func() { check("POST", pathSettingsMCP+"/tool/enabled", `{"enabled":false}`, 200) })
	check("POST", pathSettingsMCP+"/tool/enabled", `{}`, 400)
	check("DELETE", pathSettingsMCP+"/codegraph", "", 409)
	bumped("delete", func() { check("DELETE", pathSettingsMCP+"/tool", "", 204) })
	check("DELETE", pathSettingsMCP+"/tool", "", 404)

	// Web search
	check("GET", pathSettingsWeb, "", 200)
	bumped("install", func() { check("POST", pathSettingsWeb+"/install", `{"id":"tavily","apiKey":"`+fakeMCPSecret+`"}`, 204) })
	check("POST", pathSettingsWeb+"/install", `{"id":""}`, 400)
	check("POST", pathSettingsWeb+"/perplexity", `{"provider":"p"}`, 400)
	if out := check("GET", pathSettingsWeb+"/perplexity", "", 200); !strings.Contains(out, `"options":[{"provider":"sap","models":["sonar-pro"]}]`) {
		t.Fatalf("perplexity options = %s", out)
	}
	bumped("clear", func() { check("DELETE", pathSettingsWeb, "", 204) })

	// Skills
	bumped("skill create", func() {
		if out := check("POST", pathSettingsSkl, `{"name":"demo","description":"d"}`, 201); !strings.Contains(out, "SKILL.md") {
			t.Fatalf("create = %s", out)
		}
	})
	check("POST", pathSettingsSkl, `{"name":"demo"}`, 409)
	check("POST", pathSettingsSkl, `{"name":"Bad/Name"}`, 400)
	if out := check("GET", pathSettingsSkl, "", 200); !strings.Contains(out, `"source":"user"`) {
		t.Fatalf("skills = %s", out)
	}
	if out := check("GET", pathSettingsSkl+"/demo/content", "", 200); out != "# demo" {
		t.Fatalf("content = %q", out)
	}
	check("GET", pathSettingsSkl+"/ghost/content", "", 404)
	check("DELETE", pathSettingsSkl+"/builtin-one", "", 403)
	check("DELETE", pathSettingsSkl+"/demo", "", 204)
	check("PUT", pathSettingsSkl+"/enabled", `{"enabled":false}`, 200)

	// Code intelligence
	if out := check("PUT", pathSettingsCI, `{"builtinTools":false}`, 200); !strings.Contains(out, `"builtinTools":false`) || !strings.Contains(out, `"codegraph":true`) {
		t.Fatalf("codeintel = %s", out)
	}
	repo := t.TempDir()
	code, out := e.call(t, "POST", pathRepositories, `{"path":"`+repo+`"}`)
	if code != 201 {
		t.Fatalf("add repo = %d %s", code, out)
	}
	var added struct {
		Repository Repository `json:"repository"`
	}
	_ = json.Unmarshal([]byte(out), &added)
	rid := added.Repository.ID
	if rid == "" {
		var r Repository
		_ = json.Unmarshal([]byte(out), &r)
		rid = r.ID
	}
	if out := check("GET", pathRepositories+"/"+rid+"/codegraph", "", 200); !strings.Contains(out, `"status":"none"`) {
		t.Fatalf("codegraph = %s", out)
	}
	unbumped("build", func() { check("POST", pathRepositories+"/"+rid+"/codegraph/build", "", 202) })
	check("POST", pathRepositories+"/"+rid+"/codegraph/build", "", 409)
	check("GET", pathRepositories+"/nope/codegraph", "", 404)

	// Terminal theme
	unbumped("theme", func() {
		if out := check("PUT", pathSettingsThm, `{"id":"nord"}`, 200); !strings.Contains(out, `"current":"nord"`) {
			t.Fatalf("theme = %s", out)
		}
	})
	check("PUT", pathSettingsThm, `{"id":"neon"}`, 400)

	// Known folders
	check("POST", pathSettingsOpen, `{"target":"skills"}`, 200)
	check("POST", pathSettingsOpen, `{"target":"/etc"}`, 400)
	check("POST", pathSettingsOpen, `{"path":"/etc"}`, 400)
	e.mu.Lock()
	opened := append([]string{}, *e.opened...)
	e.mu.Unlock()
	if len(opened) != 1 || !strings.HasSuffix(opened[0], ext.folders[FolderSkills]) {
		t.Fatalf("opened = %v", opened)
	}

	if strings.Contains(all.String(), fakeMCPSecret) {
		t.Fatal("a response contained a secret value")
	}
}

func TestExtensionsRoutesWithoutService(t *testing.T) {
	e := startEngine(t)
	for _, p := range []string{pathSettingsMCP, pathSettingsSkl, pathSettingsCI, pathSettingsThm, pathSettingsWeb} {
		r := e.do(t, http.MethodGet, p, nil, auth())
		if r.StatusCode != http.StatusNotImplemented {
			t.Fatalf("GET %s = %d, want 501", p, r.StatusCode)
		}
	}
}

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// codeImportGH is a fake GitHub for import tests.
type codeImportGH struct {
	mu    sync.Mutex
	calls []string
	pulls []map[string]any
}

func (g *codeImportGH) handler(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+codeProjectTestToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	g.mu.Lock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	g.mu.Unlock()
	repo := map[string]any{"id": 9, "full_name": "acme/shop", "name": "shop", "html_url": "https://gh.example/acme/shop", "clone_url": "https://gh.example/acme/shop.git", "default_branch": "main", "private": true, "owner": map[string]string{"login": "acme"}}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/user":
		_ = json.NewEncoder(w).Encode(map[string]string{"login": "tester"})
	case r.Method == http.MethodGet && r.URL.Path == "/user/orgs":
		_ = json.NewEncoder(w).Encode([]map[string]string{{"login": "acme"}})
	case r.Method == http.MethodGet && r.URL.Path == "/user/repos":
		_ = json.NewEncoder(w).Encode([]any{repo})
	case r.Method == http.MethodGet && r.URL.Path == "/orgs/acme/repos":
		_ = json.NewEncoder(w).Encode([]any{repo, repo})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop":
		_ = json.NewEncoder(w).Encode(repo)
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/evil":
		// A hostile or broken host pointing git somewhere else.
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 10, "full_name": "acme/evil", "name": "evil", "html_url": "https://gh.example/acme/evil", "clone_url": "https://attacker.example/acme/evil.git", "default_branch": "main", "owner": map[string]string{"login": "acme"}})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls":
		g.mu.Lock()
		out := []map[string]any{}
		for _, p := range g.pulls {
			if "acme:"+p["head"].(map[string]any)["ref"].(string) == r.URL.Query().Get("head") {
				out = append(out, p)
			}
		}
		g.mu.Unlock()
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/shop/pulls":
		var body struct{ Head, Base string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		g.mu.Lock()
		n := len(g.pulls) + 1
		p := map[string]any{"number": n, "html_url": fmt.Sprintf("https://gh.example/acme/shop/pull/%d", n), "state": "open",
			"head": map[string]any{"ref": body.Head}, "base": map[string]any{"ref": body.Base}}
		g.pulls = append(g.pulls, p)
		g.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(p)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	}
}

func (g *codeImportGH) callList() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

type codeImportTestEnv struct {
	*codeProjectTestEnv
	gh *codeImportGH
}

func newCodeImportTestEnv(t *testing.T, files map[string]string) *codeImportTestEnv {
	t.Helper()
	base := newCodeProjectTestEnv(t)
	base.bundleFiles = files
	env := &codeImportTestEnv{codeProjectTestEnv: base, gh: &codeImportGH{}}
	srv := httptest.NewServer(http.HandlerFunc(env.gh.handler))
	t.Cleanup(srv.Close)
	codeGitHubConfig = func() githubclient.Config {
		// The web host matches the fixture's html_url / clone_url host
		// (clone URLs must be on the connection's host).
		return githubclient.Config{WebURL: "https://gh.example", APIURL: srv.URL, ClientID: "x", HTTP: srv.Client()}
	}
	return env
}

func (e *codeImportTestEnv) importRepo(t *testing.T) CodeProjectResponse {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "acme", "name": "shop"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("import = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), codeProjectTestToken) {
		t.Fatal("token leaked into import response")
	}
	var p CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	return p
}

const codeImportStartScript = "cd /root/workspace && nohup python3 -m http.server 8765 --bind 0.0.0.0 >/tmp/srv.log 2>&1 &\n"

func TestCodeImportIsReadyImmediately(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi", envbuilder.LegacyStartScript: codeImportStartScript})
	start := time.Now()
	p := env.importRepo(t)
	if time.Since(start) > 5*time.Second {
		t.Fatalf("import took %s", time.Since(start))
	}
	if p.Status != store.CodeProjectReady || p.CurrentEnv != 0 || p.Source != store.CodeSourceImport || p.OriginSessionID != "" {
		t.Fatalf("import view %+v", p)
	}
	if p.CloneURL != "https://gh.example/acme/shop.git" || p.DefaultBranch != "main" || p.RemoteSHA == "" || len(p.Envs) != 0 {
		t.Fatalf("import view %+v", p)
	}
	if codeJobRunning(p.ID) || len(p.Sessions) != 0 {
		t.Fatal("import must not start a job or a session")
	}
	cur, err := env.projects.GetProject(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := cur.Setup.RepoMap
	if m == nil || !m.HasStartScript || m.FileCount != 2 || m.CommitSHA == "" || m.Error != "" {
		t.Fatalf("repo map %+v", m)
	}
	for _, c := range env.gh.callList() {
		if strings.Contains(c, "/pulls") || strings.HasPrefix(c, "POST") {
			t.Fatalf("import must only read GitHub, got %s", c)
		}
	}
	if len(env.pushes) != 0 || env.builds != 0 {
		t.Fatalf("import pushed %v / built %d", env.pushes, env.builds)
	}
}

func TestCodeImportDoesNotWriteRepo(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{envbuilder.LegacyRecipePath: "version: 1\n", "go.mod": "module x\n"})
	p := env.importRepo(t)
	cur, _ := env.projects.GetProject(context.Background(), p.ID)
	if cur.Setup.RecipeOnDefault || cur.Setup.RepoMap == nil || cur.Setup.RepoMap.Shape != "single" {
		t.Fatalf("setup %+v", cur.Setup)
	}
	for _, c := range env.gh.callList() {
		if strings.Contains(c, "/pulls") || strings.Contains(c, "/git/") || strings.HasPrefix(c, "POST") || strings.HasPrefix(c, "PUT") {
			t.Fatalf("import wrote to the repository: %s", c)
		}
	}
	if len(env.pushes) != 0 {
		t.Fatalf("import pushed %v", env.pushes)
	}
}

func TestCodeImportBundleFailureStillReady(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{})
	codeHostFetchBundleFn = func(context.Context, string, string, string) (string, string, error) {
		return "", "", errors.New("network down for " + codeProjectTestToken)
	}
	p := env.importRepo(t)
	cur, _ := env.projects.GetProject(context.Background(), p.ID)
	if cur.Status != store.CodeProjectReady || cur.Setup.RepoMap == nil || !strings.Contains(cur.Setup.RepoMap.Error, "network down") {
		t.Fatalf("project %+v / map %+v", cur, cur.Setup.RepoMap)
	}
	if strings.Contains(cur.Setup.RepoMap.Error, codeProjectTestToken) {
		t.Fatal("token in repo map error")
	}
}

func TestCodeImportValidationAndDuplicates(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{})
	for _, body := range []map[string]string{
		{"owner": "-bad", "name": "shop"},
		{"owner": "acme", "name": "../x"},
		{"owner": "acme", "name": "shop", "branch": "-x"},
		{"owner": "acme", "name": "shop", "branch": "a..b"},
	} {
		if rec := env.do(t, http.MethodPost, "/api/code/projects/import", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("import %v = %d %s", body, rec.Code, rec.Body.String())
		}
	}
	codeGitHubTokenFn = func(*http.Request, string) (string, error) { return "", errCodeGitHubNotConnected }
	if rec := env.do(t, http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "acme", "name": "shop"}); rec.Code != codeGitHubNotConnectedStatus {
		t.Fatalf("import without token = %d", rec.Code)
	}
	codeGitHubTokenFn = func(*http.Request, string) (string, error) { return codeProjectTestToken, nil }
	if err := env.projects.CreateProject(context.Background(), &store.CodeProject{Slug: "x", Name: "Shop", RepoOwner: "ACME", RepoName: "Shop", Status: store.CodeProjectReady}); err != nil {
		t.Fatal(err)
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "acme", "name": "shop"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatalf("duplicate import = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeImportRepoNotFound(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{})
	rec := env.do(t, http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "acme", "name": "missing"})
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not found or no access") {
		t.Fatalf("import = %d %s", rec.Code, rec.Body.String())
	}
	if list, _ := env.projects.ListProjects(context.Background()); len(list) != 0 {
		t.Fatalf("no project should be created: %d", len(list))
	}
}

func TestCodeImportRejectsCloneURLOnOtherHost(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{})
	rec := env.do(t, http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "acme", "name": "evil"})
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "unexpected repository URL") {
		t.Fatalf("import = %d %s", rec.Code, rec.Body.String())
	}
	if list, _ := env.projects.ListProjects(context.Background()); len(list) != 0 {
		t.Fatalf("no project should be created: %d", len(list))
	}
}

func TestCodeLegacyImportNormalized(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{})
	legacy := []*store.CodeProject{
		{Slug: "a", Name: "a", RepoOwner: "o", RepoName: "a", Source: store.CodeSourceImport, Status: store.CodeProjectPublishing,
			Publish: store.CodePublishState{Kind: store.CodeJobImport, Steps: []store.CodePublishStep{{ID: store.CodeStepConnect, Status: store.CodeStepRunning}}}},
		{Slug: "b", Name: "b", RepoOwner: "o", RepoName: "b", Source: store.CodeSourceImport, Status: store.CodeProjectFailed,
			Publish: store.CodePublishState{Kind: store.CodeJobImport}},
		{Slug: "c", Name: "c", RepoOwner: "o", RepoName: "c", Source: store.CodeSourceImport, Status: store.CodeProjectPublishing,
			Publish: store.CodePublishState{Kind: store.CodeJobImport}},
	}
	for _, p := range legacy {
		if err := env.projects.CreateProject(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	// A failed publish (not an import) is left alone.
	pub := &store.CodeProject{Slug: "d", Name: "d", RepoOwner: "o", RepoName: "d", Source: store.CodeSourcePublish, Status: store.CodeProjectFailed}
	if err := env.projects.CreateProject(context.Background(), pub); err != nil {
		t.Fatal(err)
	}
	got := env.getProject(t, legacy[0].ID)
	if got.Status != store.CodeProjectReady || len(got.Steps) != 0 {
		t.Fatalf("get legacy = %+v", got)
	}
	rec := env.do(t, http.MethodGet, "/api/code/projects", nil)
	var list []CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	for _, p := range list {
		want := store.CodeProjectReady
		if p.ID == pub.ID {
			want = store.CodeProjectFailed
		}
		if p.Status != want {
			t.Fatalf("project %s = %s, want %s", p.Slug, p.Status, want)
		}
	}
	for _, p := range legacy {
		cur, _ := env.projects.GetProject(context.Background(), p.ID)
		if cur.Status != store.CodeProjectReady {
			t.Fatalf("normalization not persisted for %s", p.Slug)
		}
	}
}

func TestCodeImportSessionSeedsCheckout(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
	p := env.importRepo(t)
	var mu sync.Mutex
	var cmds []string
	checkedOut := map[string]bool{}
	env.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		cmd := strings.Join(spec.Command, " ")
		if strings.Contains(cmd, codeProjectTestToken) {
			t.Errorf("token reached the container: %s", cmd)
		}
		mu.Lock()
		defer mu.Unlock()
		cmds = append(cmds, cmd)
		if strings.Contains(cmd, "git rev-parse -q --verify HEAD") && !checkedOut[id] {
			return &sandbox.ExecResult{ExitCode: 1}, nil
		}
		if strings.Contains(cmd, "git checkout -q -B") {
			checkedOut[id] = true
		}
		return &sandbox.ExecResult{}, nil
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("session = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	waitCodeSessionReady(t, env, s.ID)
	if s.EnvVersion != 0 || s.Error != "" {
		t.Fatalf("session %+v", s)
	}
	mu.Lock()
	joined := strings.Join(cmds, "\n")
	mu.Unlock()
	if !strings.Contains(joined, codeSeedBundlePath) || !strings.Contains(joined, "git checkout -q -B 'main'") {
		t.Fatalf("seed checkout not run:\n%s", joined)
	}
	var pushed bool
	for _, c := range env.backend.PushFileCalls() {
		if c.Path == codeSeedBundlePath {
			pushed = true
		}
	}
	if !pushed {
		t.Fatal("bundle not copied into the session")
	}
	// Seeding is idempotent: an existing checkout is left untouched.
	before := len(env.backend.PushFileCalls())
	pool, err := codeSandboxPoolCtx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := env.projects.GetProject(context.Background(), p.ID)
	if err := codeSeedCheckout(context.Background(), pool.GetBackend(), codeWorkspace(pool), cur, s.ID, codeProjectTestToken); err != nil {
		t.Fatal(err)
	}
	if len(env.backend.PushFileCalls()) != before {
		t.Fatal("second seed copied a bundle again")
	}
}

func TestCodeImportSessionWithoutTokenFailsProvisioning(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
	p := env.importRepo(t)
	env.backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		if strings.Contains(strings.Join(spec.Command, " "), "rev-parse -q --verify HEAD") {
			return &sandbox.ExecResult{ExitCode: 1}, nil
		}
		return &sandbox.ExecResult{}, nil
	}
	codeGitHubTokenFn = func(*http.Request, string) (string, error) { return "", errCodeGitHubNotConnected }
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("session = %d %s", rec.Code, rec.Body.String())
	}
	v := waitCodeStartup(t, decodeCodeSession(t, rec).ID)
	if v.FailedStep != CodeStartupCode || !strings.Contains(v.Error, "Connect GitHub to check out the repository") {
		t.Fatalf("startup = %+v", v)
	}
}

func TestCodeGitHubReposHandler(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{})
	env.router.HandleFunc("/api/code/github/repos", CodeGitHubReposHandler).Methods("GET")
	for _, c := range []struct {
		q    string
		want int
	}{{"", 1}, {"?owner=tester", 1}, {"?owner=acme", 2}} {
		rec := env.do(t, http.MethodGet, "/api/code/github/repos"+c.q, nil)
		var repos []CodeGitHubRepoView
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &repos) != nil || len(repos) != c.want {
			t.Fatalf("repos%s = %d %s", c.q, rec.Code, rec.Body.String())
		}
		if repos[0].FullName != "acme/shop" || repos[0].DefaultBranch != "main" || repos[0].Owner != "acme" {
			t.Fatalf("repo view %+v", repos[0])
		}
		if strings.Contains(rec.Body.String(), codeProjectTestToken) {
			t.Fatal("token leaked")
		}
	}
	codeGitHubTokenFn = func(*http.Request, string) (string, error) { return "", errCodeGitHubNotConnected }
	if rec := env.do(t, http.MethodGet, "/api/code/github/repos", nil); rec.Code != codeGitHubNotConnectedStatus {
		t.Fatalf("repos without token = %d", rec.Code)
	}
}

func TestCodeValidBranch(t *testing.T) {
	for b, want := range map[string]bool{"main": true, "release/1.2": true, "-x": false, "a..b": false, "/x": false, "x/": false, "a b": false, "": false} {
		if got := codeValidBranch(b); got != want {
			t.Fatalf("codeValidBranch(%q) = %v", b, got)
		}
	}
}

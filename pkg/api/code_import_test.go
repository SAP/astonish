package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// codeImportGH is a fake GitHub for import tests.
type codeImportGH struct {
	mu        sync.Mutex
	prState   string // open | closed
	merged    bool
	prs       int
	create422 bool
	heads     []string
}

func (g *codeImportGH) handler(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+codeProjectTestToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	repo := map[string]any{"id": 9, "full_name": "acme/shop", "name": "shop", "html_url": "https://gh.example/acme/shop", "clone_url": "https://gh.example/acme/shop.git", "default_branch": "main", "private": true, "owner": map[string]string{"login": "acme"}}
	pull := func() map[string]any {
		return map[string]any{"number": 5, "html_url": "https://gh.example/acme/shop/pull/5", "state": g.prState, "merged": g.merged, "head": map[string]string{"ref": codeOnboardingBranch}, "base": map[string]string{"ref": "main"}}
	}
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
	case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/shop/pulls":
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		g.heads = append(g.heads, body["head"]+"->"+body["base"])
		if g.create422 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"A pull request already exists"}`))
			return
		}
		g.prs++
		g.prState = "open"
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(pull())
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls":
		if r.URL.Query().Get("head") != "acme:"+codeOnboardingBranch {
			_ = json.NewEncoder(w).Encode([]any{})
			return
		}
		g.prState = "open"
		_ = json.NewEncoder(w).Encode([]any{pull()})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/shop/pulls/5":
		_ = json.NewEncoder(w).Encode(pull())
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	}
}

func (g *codeImportGH) set(state string, merged bool) {
	g.mu.Lock()
	g.prState, g.merged = state, merged
	g.mu.Unlock()
}

type codeImportTestEnv struct {
	*codeProjectTestEnv
	gh *codeImportGH
	// ws is the onboarding workspace content (path -> body).
	wsMu    sync.Mutex
	ws      map[string]string
	commits []string
}

func newCodeImportTestEnv(t *testing.T, ws map[string]string) *codeImportTestEnv {
	t.Helper()
	base := newCodeProjectTestEnv(t)
	env := &codeImportTestEnv{codeProjectTestEnv: base, gh: &codeImportGH{}, ws: ws}
	srv := httptest.NewServer(http.HandlerFunc(env.gh.handler))
	t.Cleanup(srv.Close)
	codeGitHubConfig = func() githubclient.Config {
		return githubclient.Config{WebURL: srv.URL, APIURL: srv.URL, ClientID: "x", HTTP: srv.Client()}
	}
	workspace := CodeCloudWorkspaceFor("")
	base.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		cmd := strings.Join(spec.Command, " ")
		if strings.Contains(cmd, "git ls-files") {
			env.wsMu.Lock()
			defer env.wsMu.Unlock()
			var b strings.Builder
			for p := range env.ws {
				b.WriteString(p + "\n")
			}
			return &sandbox.ExecResult{Stdout: []byte(b.String())}, nil
		}
		if strings.Contains(cmd, codeGitHubConfig().APIURL) || strings.Contains(cmd, codeProjectTestToken) {
			t.Errorf("token or GitHub API reached the container: %s", cmd)
		}
		return &sandbox.ExecResult{}, nil
	}
	base.backend.PullFileFn = func(_ string, path string) (io.ReadCloser, error) {
		env.wsMu.Lock()
		defer env.wsMu.Unlock()
		v, ok := env.ws[strings.TrimPrefix(path, workspace+"/")]
		if !ok {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(strings.NewReader(v)), nil
	}
	saved := []any{codeCommitPathsAndBundleFn, codeOnboardTurnFn}
	t.Cleanup(func() {
		codeCommitPathsAndBundleFn = saved[0].(func(context.Context, sandbox.Backend, string, string, string, string, []string, string) (string, string, error))
		codeOnboardTurnFn = saved[1].(func(context.Context, *http.Request, string, string) (string, error))
	})
	codeCommitPathsAndBundleFn = func(_ context.Context, _ sandbox.Backend, _, _, branch, base string, paths []string, _ string) (string, string, error) {
		env.wsMu.Lock()
		env.commits = append(env.commits, branch+"<-"+base+":"+strings.Join(paths, ","))
		env.wsMu.Unlock()
		f := filepath.Join(t.TempDir(), "onboard.bundle")
		_ = os.WriteFile(f, []byte("bundle"), 0o600)
		return f, strings.Repeat("c", 40), nil
	}
	codeOnboardTurnFn = func(context.Context, *http.Request, string, string) (string, error) {
		t.Errorf("unexpected agent turn")
		return "", errors.New("unexpected")
	}
	return env
}

func (e *codeImportTestEnv) importRepo(t *testing.T) CodeProjectResponse {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "acme", "name": "shop"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("import = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), codeProjectTestToken) {
		t.Fatal("token leaked into import response")
	}
	var p CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	return p
}

func codeStepStatus(p CodeProjectResponse, id store.CodeStepID) CodeProjectStepView {
	for _, s := range p.Steps {
		if s.ID == id {
			return s
		}
	}
	return CodeProjectStepView{}
}

const codeImportStartScript = "cd /root/workspace && nohup python3 -m http.server 8765 --bind 0.0.0.0 >/tmp/srv.log 2>&1 &\n"

func TestCodeImportDeterministicDetectOpensPRAndWaits(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi", envbuilder.StartScript: codeImportStartScript})
	p := env.importRepo(t)
	if p.Source != store.CodeSourceImport || p.Pipeline != store.CodeJobImport || p.OriginSessionID == "" {
		t.Fatalf("import view %+v", p)
	}
	got := env.waitProject(t, p.ID, store.CodeProjectAwaitingMerge)
	want := store.CodePipeline(store.CodeJobImport)
	for i, s := range got.Steps {
		if s.ID != want[i] {
			t.Fatalf("step order %v", got.Steps)
		}
		switch {
		case s.ID == store.CodeStepMerge && s.Status != store.CodeStepWaiting:
			t.Fatalf("merge = %+v", s)
		case s.ID == store.CodeStepPublish && s.Status != store.CodeStepPending:
			t.Fatalf("publish = %+v", s)
		case s.ID != store.CodeStepMerge && s.ID != store.CodeStepPublish && s.Status != store.CodeStepDone:
			t.Fatalf("step %s = %+v", s.ID, s)
		}
	}
	if !strings.Contains(codeStepStatus(got, store.CodeStepOnboard).Log, "no agent needed") {
		t.Fatalf("onboard log %q", codeStepStatus(got, store.CodeStepOnboard).Log)
	}
	if got.PR == nil || got.PR.Number != 5 || got.CurrentEnv != 0 || got.CloneURL != "https://gh.example/acme/shop.git" {
		t.Fatalf("awaiting view %+v", got)
	}
	// The synthesized recipe was written to the onboarding workspace.
	var wrote bool
	for _, c := range env.backend.PushFileCalls() {
		if strings.HasSuffix(c.Path, envbuilder.RecipePath) {
			r, err := envbuilder.ParseRecipe(c.Content)
			if err != nil || len(r.Ready) != 1 || r.Ready[0].Port != 8765 {
				t.Fatalf("synthesized recipe %v %s", err, c.Content)
			}
			wrote = true
		}
	}
	if !wrote {
		t.Fatal("env.yaml not written")
	}
	if len(env.commits) != 1 || env.commits[0] != codeOnboardingBranch+"<-main:.astonish" {
		t.Fatalf("commits %v", env.commits)
	}
	if len(env.pushes) != 1 || !strings.HasSuffix(env.pushes[0], "@"+codeOnboardingBranch) {
		t.Fatalf("pushes %v", env.pushes)
	}
	if len(env.gh.heads) != 1 || env.gh.heads[0] != codeOnboardingBranch+"->main" {
		t.Fatalf("PR heads %v", env.gh.heads)
	}
	// The env is built and proven before the PR, but not yet published.
	v1, err := env.projects.GetEnvVersion(context.Background(), p.ID, 1)
	if err != nil || v1.Status != store.CodeEnvBuilding || v1.Reason != "Initial (import)" {
		t.Fatalf("env v1 = %+v %v", v1, err)
	}
	// Sessions wait for the merge.
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("session before merge = %d", rec.Code)
	}
	// Checking while the PR is open changes nothing.
	rec = env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/check", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"awaiting_merge"`) {
		t.Fatalf("check open = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeImportMergeResumesWithoutRebuild(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi", envbuilder.StartScript: codeImportStartScript})
	p := env.importRepo(t)
	env.waitProject(t, p.ID, store.CodeProjectAwaitingMerge)
	env.gh.set("closed", true)
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/check", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("check = %d %s", rec.Code, rec.Body.String())
	}
	env.waitProject(t, p.ID, store.CodeProjectReady)
	got := env.getProject(t, p.ID)
	if got.CurrentEnv != 1 || len(got.Envs) != 1 || got.Envs[0].Status != store.CodeEnvProven {
		t.Fatalf("ready view %+v", got)
	}
	if env.builds != 1 || len(env.proved) != 1 {
		t.Fatalf("builds %d proofs %v: merge must not rebuild", env.builds, env.proved)
	}
	for _, s := range got.Steps {
		if s.Status != store.CodeStepDone {
			t.Fatalf("step %s = %s", s.ID, s.Status)
		}
	}
	rec = env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated || decodeCodeSession(t, rec).EnvVersion != 1 {
		t.Fatalf("session after merge = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeImportClosedPRFails(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi", envbuilder.StartScript: codeImportStartScript})
	p := env.importRepo(t)
	env.waitProject(t, p.ID, store.CodeProjectAwaitingMerge)
	env.gh.set("closed", false)
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/check", nil); rec.Code != http.StatusOK {
		t.Fatalf("check = %d %s", rec.Code, rec.Body.String())
	}
	got := env.waitProject(t, p.ID, store.CodeProjectFailed)
	if s := codeStepStatus(got, store.CodeStepMerge); s.Status != store.CodeStepFailed || !strings.Contains(s.Error, "closed without merging") {
		t.Fatalf("merge = %+v", s)
	}
}

func TestCodeImportAgentPathAndRepairBounded(t *testing.T) {
	recipe := "version: 1\nready:\n  - port: 8765\n"
	t.Run("repairs until proven", func(t *testing.T) {
		env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
		var prompts []string
		codeOnboardTurnFn = func(_ context.Context, r *http.Request, sid, prompt string) (string, error) {
			if r == nil || sid == "" {
				t.Errorf("turn without request/session")
			}
			env.wsMu.Lock()
			prompts = append(prompts, prompt)
			env.ws[envbuilder.RecipePath] = recipe
			env.ws[envbuilder.StartScript] = codeImportStartScript
			env.wsMu.Unlock()
			return "Set up a python http.server on 8765", nil
		}
		fails := 2
		codeEnvProveWithFn = func(context.Context, envbuilder.Options, []string) (envbuilder.ProofResult, error) {
			env.mu2.Lock()
			defer env.mu2.Unlock()
			if fails > 0 {
				fails--
				return envbuilder.ProofResult{Log: "never ready"}, &envbuilder.StepError{Step: envbuilder.StepReady, ExitCode: 7, Tail: "port 8765 never ready"}
			}
			return envbuilder.ProofResult{Log: "ok"}, nil
		}
		p := env.importRepo(t)
		env.waitProject(t, p.ID, store.CodeProjectAwaitingMerge)
		cur, _ := env.projects.GetProject(context.Background(), p.ID)
		if cur.Publish.RepairAttempts != 2 || len(prompts) != 3 || !strings.Contains(prompts[0], "acme/shop") ||
			!strings.Contains(prompts[1], "port 8765 never ready") || cur.Publish.OnboardNote == "" {
			t.Fatalf("repair attempts %d prompts %q note %q", cur.Publish.RepairAttempts, prompts, cur.Publish.OnboardNote)
		}
		if env.builds != 3 || len(env.commits) != 3 {
			t.Fatalf("builds %d commits %v", env.builds, env.commits)
		}
	})
	t.Run("gives up after three repairs", func(t *testing.T) {
		env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
		turns := 0
		codeOnboardTurnFn = func(context.Context, *http.Request, string, string) (string, error) {
			env.wsMu.Lock()
			turns++
			env.ws[envbuilder.RecipePath] = recipe
			env.ws[envbuilder.StartScript] = codeImportStartScript
			env.wsMu.Unlock()
			return "tried", nil
		}
		codeEnvProveWithFn = func(context.Context, envbuilder.Options, []string) (envbuilder.ProofResult, error) {
			return envbuilder.ProofResult{}, &envbuilder.StepError{Step: envbuilder.StepReady, ExitCode: 7, Tail: "never ready"}
		}
		p := env.importRepo(t)
		got := env.waitProject(t, p.ID, store.CodeProjectFailed)
		if turns != 1+codeMaxRepairAttempts {
			t.Fatalf("turns = %d", turns)
		}
		if s := codeStepStatus(got, store.CodeStepProve); s.Status != store.CodeStepFailed || !strings.Contains(s.Error, codeRepairHint) {
			t.Fatalf("prove = %+v", s)
		}
	})
	t.Run("agent without env.yaml fails onboard", func(t *testing.T) {
		env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
		codeOnboardTurnFn = func(context.Context, *http.Request, string, string) (string, error) {
			return "Which database password should I use?", nil
		}
		p := env.importRepo(t)
		got := env.waitProject(t, p.ID, store.CodeProjectFailed)
		s := codeStepStatus(got, store.CodeStepOnboard)
		if s.Status != store.CodeStepFailed || !strings.Contains(s.Error, "did not produce a valid .astonish/env.yaml") || !strings.Contains(s.Log, "database password") {
			t.Fatalf("onboard = %+v", s)
		}
	})
}

func TestCodeImportExistingRecipeSkipsAgent(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi", envbuilder.RecipePath: "version: 1\nready:\n  - port: 8765\n", envbuilder.StartScript: codeImportStartScript})
	p := env.importRepo(t)
	got := env.waitProject(t, p.ID, store.CodeProjectAwaitingMerge)
	if !strings.Contains(codeStepStatus(got, store.CodeStepOnboard).Log, "already defines") {
		t.Fatalf("onboard log %q", codeStepStatus(got, store.CodeStepOnboard).Log)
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
	codeGitHubTokenFn = func(*http.Request) (string, error) { return "", errCodeGitHubNotConnected }
	if rec := env.do(t, http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "acme", "name": "shop"}); rec.Code != codeGitHubNotConnectedStatus {
		t.Fatalf("import without token = %d", rec.Code)
	}
	codeGitHubTokenFn = func(*http.Request) (string, error) { return codeProjectTestToken, nil }
	if err := env.projects.CreateProject(context.Background(), &store.CodeProject{Slug: "x", Name: "Shop", RepoOwner: "ACME", RepoName: "Shop", Status: store.CodeProjectReady}); err != nil {
		t.Fatal(err)
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "acme", "name": "shop"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatalf("duplicate import = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeImportPRIdempotent(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi", envbuilder.StartScript: codeImportStartScript})
	env.gh.create422 = true
	p := env.importRepo(t)
	got := env.waitProject(t, p.ID, store.CodeProjectAwaitingMerge)
	if got.PR == nil || got.PR.Number != 5 || got.PR.URL == "" {
		t.Fatalf("PR from list fallback: %+v", got.PR)
	}
}

func TestCodeImportRepoNotFound(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{})
	rec := env.do(t, http.MethodPost, "/api/code/projects/import", map[string]string{"owner": "acme", "name": "missing"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("import = %d", rec.Code)
	}
	var p CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	got := env.waitProject(t, p.ID, store.CodeProjectFailed)
	if s := codeStepStatus(got, store.CodeStepConnect); !strings.Contains(s.Error, "not found or no access") {
		t.Fatalf("connect = %+v", s)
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
	codeGitHubTokenFn = func(*http.Request) (string, error) { return "", errCodeGitHubNotConnected }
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

func TestCodeTurnRecorderParsesSSE(t *testing.T) {
	rec := &codeTurnRecorder{}
	_, _ = fmt.Fprint(rec, "event: text\ndata: {\"text\":\"Hel\"}\n\nevent: text\ndata: {\"text\":\"lo\"}\n\nevent: do")
	_, _ = fmt.Fprint(rec, "ne\ndata: {\"done\":true}\n\n")
	if text, errMsg := rec.result(); text != "Hello" || errMsg != "" {
		t.Fatalf("text %q err %q", text, errMsg)
	}
	_, _ = fmt.Fprint(rec, "event: error\ndata: {\"error\":\"boom\"}\n\n")
	if _, errMsg := rec.result(); errMsg != "boom" {
		t.Fatalf("err %q", errMsg)
	}
}

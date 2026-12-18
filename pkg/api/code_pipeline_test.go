package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// codeStepsWith returns kind's pipeline with the given statuses applied in
// order (remaining steps pending).
func codeStepsWith(kind store.CodeJobKind, statuses ...store.CodeStepStatus) []store.CodePublishStep {
	steps := codePendingSteps(kind)
	for i, s := range statuses {
		steps[i].Status = s
	}
	return steps
}

func codePipeIndex(kind store.CodeJobKind, id store.CodeStepID) int {
	for i, s := range store.CodePipeline(kind) {
		if s == id {
			return i
		}
	}
	return -1
}

func TestCodeResumeIndexDependencies(t *testing.T) {
	const d, f = store.CodeStepDone, store.CodeStepFailed
	cases := []struct {
		name  string
		kind  store.CodeJobKind
		steps []store.CodePublishStep
		want  store.CodeStepID
	}{
		{"publish failure resumes at publish", store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, d, d, d, d, d, d, f), store.CodeStepPublish},
		{"legacy kind defaults to publish", "", codeStepsWith("", d, d, d, d, d, d, f), store.CodeStepPublish},
		{"prove failure reruns codify from its bundle producer", store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, d, d, d, d, d, f), store.CodeStepPush},
		{"build failure resumes at push", store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, d, d, d, f), store.CodeStepPush},
		{"capture failure rebuilds from push", store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, d, d, d, d, f), store.CodeStepPush},
		{"create_repo failure starts over", store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, f), store.CodeStepCreateRepo},
		{"rebuild build failure resumes at fetch", store.CodeJobRebuild, codeStepsWith(store.CodeJobRebuild, d, d, f), store.CodeStepFetch},
		{"rebuild prove failure resumes at fetch", store.CodeJobRebuild, codeStepsWith(store.CodeJobRebuild, d, d, d, d, f), store.CodeStepFetch},
		{"rebuild publish failure resumes at publish", store.CodeJobRebuild, codeStepsWith(store.CodeJobRebuild, d, d, d, d, d, f), store.CodeStepPublish},
		{"environment prove failure resumes at fetch", store.CodeJobEnvironment, codeStepsWith(store.CodeJobEnvironment, d, d, d, d, f), store.CodeStepFetch},
		{"environment publish failure resumes at publish", store.CodeJobEnvironment, codeStepsWith(store.CodeJobEnvironment, d, d, d, d, d, f), store.CodeStepPublish},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := codeResumeIndex(c.kind, c.steps)
			if want := codePipeIndex(c.kind, c.want); got != want {
				t.Fatalf("resume index = %d (%s), want %d (%s)", got, store.CodePipeline(c.kind)[got], want, c.want)
			}
		})
	}
	if got := codeResumeIndex(store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, d, d, d, d, d, d, d)); got != len(store.CodePipeline(store.CodeJobPublish)) {
		t.Fatalf("all done resume = %d", got)
	}
}

func (e *codeProjectTestEnv) getProject(t *testing.T, id string) CodeProjectResponse {
	t.Helper()
	rec := e.do(t, http.MethodGet, "/api/code/projects/"+id, nil)
	var p CodeProjectResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode project: %v %s", err, rec.Body.String())
	}
	return p
}

func (e *codeProjectTestEnv) publishReady(t *testing.T) CodeProjectResponse {
	t.Helper()
	_, p := e.publish(t)
	return e.waitProject(t, p.ID, store.CodeProjectReady)
}

func TestCodeRebuildPublishesNextVersionAndSupersedes(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := env.publishReady(t)
	env.mu2.Lock()
	env.bundleFiles["package-lock.json"] = `{"lockfileVersion":3}`
	env.mu2.Unlock()
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/rebuild", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("rebuild = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), codeProjectTestToken) {
		t.Fatal("token leaked into rebuild response")
	}
	got := env.waitProject(t, p.ID, store.CodeProjectReady)
	if got.CurrentEnv != 2 || got.Pipeline != store.CodeJobRebuild || got.Reason != "Manual rebuild" {
		t.Fatalf("after rebuild %+v", got)
	}
	want := store.CodePipeline(store.CodeJobRebuild)
	if len(got.Steps) != len(want) {
		t.Fatalf("steps = %+v", got.Steps)
	}
	for i, s := range got.Steps {
		if s.ID != want[i] || s.Status != store.CodeStepDone {
			t.Fatalf("step %d = %+v", i, s)
		}
	}
	if len(got.Envs) != 2 || got.Envs[0].Version != 2 || got.Envs[0].Status != store.CodeEnvProven ||
		got.Envs[0].Reason != "Manual rebuild" || got.Envs[1].Version != 1 || got.Envs[1].Status != store.CodeEnvSuperseded {
		t.Fatalf("envs = %+v", got.Envs)
	}
	v2, _ := env.projects.GetEnvVersion(context.Background(), p.ID, 2)
	if v2.LockHash == "" || v2.CommitSHA == "" || v2.CommitSHA == strings.Repeat("a", 40) || v2.TemplateSlug != "code-"+p.Slug+"-env-v2" {
		t.Fatalf("env v2 = %+v", v2)
	}
	if !reflect.DeepEqual(v2.LayerChain, []string{"@base", "layer-2"}) {
		t.Fatalf("v2 chain = %v", v2.LayerChain)
	}
	// Rebuild never pushes; it fetched the branch tip on the host.
	if len(env.pushes) != 1 || env.fetches < 1 {
		t.Fatalf("pushes = %v fetches = %d", env.pushes, env.fetches)
	}
	// A new project session boots on Env v2.
	rec = env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("project session = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	if s.EnvVersion != 2 {
		t.Fatalf("project session env = %d", s.EnvVersion)
	}
	var spec *sandbox.SessionSpec
	for _, c := range env.backend.CreateSessionCalls() {
		if c.Spec.SessionID == s.ID {
			cp := c.Spec
			spec = &cp
		}
	}
	if spec == nil || !reflect.DeepEqual(spec.LayerChain, []string{"@base", "layer-2"}) {
		t.Fatalf("project session chain = %+v", spec)
	}
}

func TestCodeRebuildAuthzAndConflicts(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := env.publishReady(t)
	path := "/api/code/projects/" + p.ID + "/rebuild"
	if rec := env.asUser(t, "intruder", http.MethodPost, path); rec.Code != http.StatusForbidden {
		t.Fatalf("rebuild by another user = %d %s", rec.Code, rec.Body.String())
	}
	// Without a GitHub token.
	codeGitHubTokenFn = func(*http.Request) (string, error) { return "", errCodeGitHubNotConnected }
	if rec := env.do(t, http.MethodPost, path, nil); rec.Code != codeGitHubNotConnectedStatus {
		t.Fatalf("rebuild without token = %d %s", rec.Code, rec.Body.String())
	}
	codeGitHubTokenFn = func(*http.Request) (string, error) { return codeProjectTestToken, nil }
	// While a rebuild runs, a second one conflicts; sessions still start
	// on the current env.
	started := env.blockBuild()
	if rec := env.do(t, http.MethodPost, path, nil); rec.Code != http.StatusAccepted {
		t.Fatalf("rebuild = %d %s", rec.Code, rec.Body.String())
	}
	<-started
	if rec := env.do(t, http.MethodPost, path, nil); rec.Code != http.StatusConflict {
		t.Fatalf("concurrent rebuild = %d %s", rec.Code, rec.Body.String())
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated || decodeCodeSession(t, rec).EnvVersion != 1 {
		t.Fatalf("session during rebuild = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/cancel", nil); rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d", rec.Code)
	}
	failed := env.waitProject(t, p.ID, store.CodeProjectFailed)
	if failed.CurrentEnv != 1 {
		t.Fatalf("cancelled rebuild must keep Env v1 current: %+v", failed)
	}
	// A project without a published env is not rebuildable.
	src, _ := env.projects.GetProject(context.Background(), p.ID)
	np := &store.CodeProject{Slug: "fresh", Name: "fresh", RepoOwner: "o", RepoName: "fresh", Status: store.CodeProjectFailed, CreatedBy: src.CreatedBy}
	if err := env.projects.CreateProject(context.Background(), np); err != nil {
		t.Fatal(err)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+np.ID+"/rebuild", nil); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), "published environment") {
		t.Fatalf("rebuild without env = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeProjectViewListsEnvs(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := env.publishReady(t)
	got := env.getProject(t, p.ID)
	if got.Source != store.CodeSourcePublish || got.Pipeline != store.CodeJobPublish || got.RemoteSHA == "" {
		t.Fatalf("view = %+v", got)
	}
	if len(got.Envs) != 1 || got.Envs[0].Version != 1 || got.Envs[0].Status != store.CodeEnvProven ||
		got.Envs[0].Reason != "Initial (published from session)" || got.Envs[0].TestBaseline == "" || got.Envs[0].CreatedAt == "" {
		t.Fatalf("envs = %+v", got.Envs)
	}
	// A project without env versions lists an empty (non-nil) array.
	np := &store.CodeProject{Slug: "empty", Name: "e", RepoOwner: "o", RepoName: "e", Status: store.CodeProjectFailed}
	if err := env.projects.CreateProject(context.Background(), np); err != nil {
		t.Fatal(err)
	}
	rec := env.do(t, http.MethodGet, "/api/code/projects/"+np.ID, nil)
	if !strings.Contains(rec.Body.String(), `"envs":[]`) || !strings.Contains(rec.Body.String(), `"source":"publish"`) {
		t.Fatalf("empty project view = %s", rec.Body.String())
	}
}

func TestCodeSessionCreateAllowedWithoutEnv(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := &store.CodeProject{Slug: "imp", Name: "imp", RepoOwner: "o", RepoName: "imp", Status: store.CodeProjectReady,
		Source: store.CodeSourceImport, CloneURL: "https://gh.example/o/imp.git", DefaultBranch: "main"}
	if err := env.projects.CreateProject(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	env.backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		if strings.Contains(strings.Join(spec.Command, " "), "rev-parse -q --verify HEAD") {
			return &sandbox.ExecResult{ExitCode: 1}, nil
		}
		return &sandbox.ExecResult{}, nil
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("session without env = %d %s", rec.Code, rec.Body.String())
	}
	if s := decodeCodeSession(t, rec); s.EnvVersion != 0 || s.Error != "" {
		t.Fatalf("session %+v", s)
	}
	// A project whose repository is not created yet still refuses.
	np := &store.CodeProject{Slug: "pub", Name: "pub", RepoOwner: "o", RepoName: "pub", Status: store.CodeProjectPublishing}
	if err := env.projects.CreateProject(context.Background(), np); err != nil {
		t.Fatal(err)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+np.ID+"/sessions", nil); rec.Code != http.StatusConflict {
		t.Fatalf("session before repo = %d", rec.Code)
	}
}

func TestCodeCodifyUsesStoredRevision(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	var recipes []*envbuilder.Recipe
	codeEnvBuildFn = func(_ context.Context, o envbuilder.Options) (*envbuilder.BuildResult, error) {
		env.mu2.Lock()
		recipes = append(recipes, o.Recipe)
		env.mu2.Unlock()
		if o.RecipeDir != "/root/.astonish/project" {
			t.Errorf("recipe dir %q", o.RecipeDir)
		}
		return &envbuilder.BuildResult{Artifact: &sandbox.TemplateArtifact{LayerID: "layer-x", SizeBytes: 1}, Chain: []string{"@base", "layer-x"}}, nil
	}
	// The published commit still carries a legacy env.yaml: it is imported
	// once as revision 1.
	p := env.publishReady(t)
	if len(recipes) != 1 || len(recipes[0].Install) != 1 || recipes[0].Install[0] != "npm ci" {
		t.Fatalf("recipe = %+v", recipes)
	}
	cur, _ := env.projects.GetProject(context.Background(), p.ID)
	rev, err := env.projects.GetRecipeRevision(context.Background(), p.ID, 1)
	if err != nil || cur.RecipeRevision != 1 || rev.Source != store.CodeRecipeImported {
		t.Fatalf("revision %+v / %v / current %d", rev, err, cur.RecipeRevision)
	}
	// Later repository changes to env.yaml are ignored: rebuilds use the
	// stored revision.
	env.mu2.Lock()
	env.bundleFiles = map[string]string{envbuilder.LegacyRecipePath: "version: 1\ninstall:\n  - make other\n"}
	env.mu2.Unlock()
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/rebuild", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("rebuild = %d %s", rec.Code, rec.Body.String())
	}
	got := env.waitProject(t, p.ID, store.CodeProjectReady)
	if len(recipes) != 2 || recipes[1].Install[0] != "npm ci" {
		t.Fatalf("rebuild recipe = %+v", recipes[1])
	}
	if got.Envs[0].RecipeRevision != 1 {
		t.Fatalf("env recipe revision %+v", got.Envs[0])
	}
}

func TestCodeCodifyDetectsWithoutRecipe(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	env.bundleFiles = map[string]string{"package.json": `{"scripts":{"dev":"vite"}}`, "package-lock.json": "{}"}
	var recipes []*envbuilder.Recipe
	codeEnvBuildFn = func(_ context.Context, o envbuilder.Options) (*envbuilder.BuildResult, error) {
		recipes = append(recipes, o.Recipe)
		return &envbuilder.BuildResult{Artifact: &sandbox.TemplateArtifact{LayerID: "layer-x", SizeBytes: 1}, Chain: []string{"@base", "layer-x"}}, nil
	}
	p := env.publishReady(t)
	want := envbuilder.Detect(map[string]bool{"package.json": true, "package-lock.json": true}, func(p string) ([]byte, error) {
		if p == "package.json" {
			return []byte(`{"scripts":{"dev":"vite"}}`), nil
		}
		return []byte("{}"), nil
	})
	raw, _ := want.Marshal()
	want, _ = envbuilder.ParseRecipe(raw)
	if len(recipes) != 1 || !reflect.DeepEqual(recipes[0], want) {
		t.Fatalf("detected recipe = %+v want %+v", recipes, want)
	}
	if rev, err := env.projects.GetRecipeRevision(context.Background(), p.ID, 1); err != nil || rev.Source != store.CodeRecipeDetected {
		t.Fatalf("revision %+v %v", rev, err)
	}
}

func TestCodeCodifyInvalidLegacyRecipeFails(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	env.bundleFiles = map[string]string{envbuilder.LegacyRecipePath: "version: 99\n"}
	codeEnvBuildFn = func(context.Context, envbuilder.Options) (*envbuilder.BuildResult, error) {
		t.Error("built with an invalid recipe")
		return nil, errors.New("no")
	}
	_, p := env.publish(t)
	failed := env.waitProject(t, p.ID, store.CodeProjectFailed)
	for _, s := range failed.Steps {
		if s.ID == store.CodeStepCodify && (s.Status != store.CodeStepFailed || !strings.Contains(s.Error, "invalid")) {
			t.Fatalf("codify = %+v", s)
		}
	}
	if revs, _ := env.projects.ListRecipeRevisions(context.Background(), p.ID); len(revs) != 0 {
		t.Fatalf("invalid recipe stored: %+v", revs)
	}
}

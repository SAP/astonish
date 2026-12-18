package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

func codeTestRepoMap(shape string) *store.CodeRepoMap {
	switch shape {
	case "docs":
		return &store.CodeRepoMap{Shape: "docs", FileCount: 3}
	case "single":
		return &store.CodeRepoMap{Shape: "single", Manifests: []store.CodeRepoManifest{{Path: ".", Kind: "node"}}, Languages: []string{"node"}, WebHints: []string{"."}}
	default:
		return &store.CodeRepoMap{Shape: "multi", HasAgentsMD: true, Manifests: []store.CodeRepoManifest{{Path: ".", Kind: "go"}, {Path: "web", Kind: "node"}}, Languages: []string{"go", "node"}}
	}
}

func TestCodeSetupAdvice(t *testing.T) {
	type want map[store.CodeSetupStepID]CodeSetupAdvice
	cases := []struct {
		name string
		p    *store.CodeProject
		want want
	}{
		{"docs", &store.CodeProject{Setup: store.CodeSetupState{RepoMap: codeTestRepoMap("docs")}}, want{
			store.CodeSetupUnderstand: CodeSetupRecommended, store.CodeSetupEnvironment: CodeSetupNotNeeded,
			store.CodeSetupPreview: CodeSetupNotNeeded, store.CodeSetupChecks: CodeSetupAfterEnvironment, store.CodeSetupRefresh: CodeSetupAfterEnvironment}},
		{"single web", &store.CodeProject{Setup: store.CodeSetupState{RepoMap: codeTestRepoMap("single")}}, want{
			store.CodeSetupUnderstand: CodeSetupRecommended, store.CodeSetupEnvironment: CodeSetupRecommended,
			store.CodeSetupPreview: CodeSetupRecommended, store.CodeSetupChecks: CodeSetupAfterEnvironment}},
		{"multi with agents.md", &store.CodeProject{Setup: store.CodeSetupState{RepoMap: codeTestRepoMap("multi")}}, want{
			store.CodeSetupUnderstand: CodeSetupOptional, store.CodeSetupEnvironment: CodeSetupRecommended, store.CodeSetupPreview: CodeSetupOptional}},
		{"with env", &store.CodeProject{CurrentEnv: 1, Setup: store.CodeSetupState{RepoMap: codeTestRepoMap("multi")}}, want{
			store.CodeSetupChecks: CodeSetupRecommended, store.CodeSetupRefresh: CodeSetupRecommended}},
		{"no map", &store.CodeProject{}, want{store.CodeSetupUnderstand: CodeSetupOptional, store.CodeSetupEnvironment: CodeSetupOptional}},
	}
	for _, c := range cases {
		for id, w := range c.want {
			if got, reason := codeSetupAdvice(c.p, id); got != w || reason == "" {
				t.Fatalf("%s/%s = %s %q, want %s", c.name, id, got, reason, w)
			}
		}
	}
	if _, r := codeSetupAdvice(&store.CodeProject{Setup: store.CodeSetupState{RepoMap: codeTestRepoMap("multi")}}, store.CodeSetupEnvironment); !strings.Contains(r, "go, node") || !strings.Contains(r, "2 manifests") {
		t.Fatalf("environment reason %q", r)
	}
}

// codeSetupEnv is an imported project with a seedable session checkout.
type codeSetupEnv struct {
	*codeImportTestEnv
	mu       sync.Mutex
	checked  map[string]bool
	agentsMD string // "" absent, "dirty", "clean"
	branch   string
	pushes   []string
}

func newCodeSetupEnv(t *testing.T) (*codeSetupEnv, CodeProjectResponse) {
	t.Helper()
	base := newCodeImportTestEnv(t, map[string]string{"package.json": `{"scripts":{"dev":"vite"}}`, "index.html": "hi"})
	e := &codeSetupEnv{codeImportTestEnv: base, checked: map[string]bool{}, branch: "astonish/setup"}
	base.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		cmd := strings.Join(spec.Command, " ")
		if strings.Contains(cmd, codeProjectTestToken) {
			t.Errorf("token reached the container: %s", cmd)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		switch {
		case strings.Contains(cmd, "rev-parse -q --verify HEAD >/dev/null 2>&1") && !strings.Contains(cmd, "git bundle"):
			if !e.checked[id] {
				return &sandbox.ExecResult{ExitCode: 1}, nil
			}
		case strings.Contains(cmd, "git checkout -q -B"):
			e.checked[id] = true
		case strings.Contains(cmd, "ls-files --error-unmatch AGENTS.md"):
			switch e.agentsMD {
			case "":
				return &sandbox.ExecResult{ExitCode: 1}, nil
			case "dirty":
				return &sandbox.ExecResult{Stdout: []byte(" M AGENTS.md\n")}, nil
			}
		case strings.Contains(cmd, "git bundle create"):
			return &sandbox.ExecResult{Stdout: []byte("branch=" + e.branch + "\nhead=" + strings.Repeat("f", 40) + "\n")}, nil
		}
		return &sandbox.ExecResult{}, nil
	}
	base.backend.PullFileFn = func(string, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("bundle")), nil
	}
	codeHostPushFn = func(_ context.Context, _, url, branch, token string, force bool) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		if token != codeProjectTestToken || force {
			return errors.New("bad push")
		}
		e.pushes = append(e.pushes, branch)
		return nil
	}
	return e, base.importRepo(t)
}

func (e *codeSetupEnv) start(t *testing.T, id string, step store.CodeSetupStepID) CodeSetupStartResponse {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/api/code/projects/"+id+"/setup/"+string(step), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("start %s = %d %s", step, rec.Code, rec.Body.String())
	}
	var out CodeSetupStartResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func codeSetupStepView(p CodeProjectResponse, id store.CodeSetupStepID) CodeSetupStepView {
	for _, s := range p.Setup.Steps {
		if s.ID == id {
			return s
		}
	}
	return CodeSetupStepView{}
}

func TestCodeSetupStartStepCreatesSession(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	if len(p.Setup.Steps) != 5 || p.Setup.Steps[0].ID != store.CodeSetupUnderstand || p.Setup.RepoMap == nil {
		t.Fatalf("setup view %+v", p.Setup)
	}
	if rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/setup/bogus", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown step = %d", rec.Code)
	}
	out := e.start(t, p.ID, store.CodeSetupEnvironment)
	if out.Session.ID == "" || out.Session.Error != "" || out.Session.ProjectID != p.ID || out.Kickoff == "" {
		t.Fatalf("start = %+v", out)
	}
	got := e.getProject(t, p.ID)
	st := codeSetupStepView(got, store.CodeSetupEnvironment)
	if st.Status != store.CodeSetupInProgress || st.SessionID != out.Session.ID || st.StartedAt == nil || st.Title != "Set up the environment" {
		t.Fatalf("step %+v", st)
	}
	// Redo of a done step resets it to in progress in a new session.
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	cur.Setup.SetStep(store.CodeSetupEnvironment, store.CodeSetupStepState{Status: store.CodeSetupDone, SessionID: out.Session.ID})
	_ = e.projects.UpdateProject(context.Background(), cur)
	again := e.start(t, p.ID, store.CodeSetupEnvironment)
	st = codeSetupStepView(e.getProject(t, p.ID), store.CodeSetupEnvironment)
	if again.Session.ID == out.Session.ID || st.Status != store.CodeSetupInProgress || st.SessionID != again.Session.ID {
		t.Fatalf("redo %+v / %+v", again.Session, st)
	}
	codeGitHubTokenFn = func(*http.Request) (string, error) { return "", errCodeGitHubNotConnected }
	if rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/setup/understand", nil); rec.Code != codeGitHubNotConnectedStatus {
		t.Fatalf("start without GitHub = %d", rec.Code)
	}
}

func TestCodeSetupContextForStepSession(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	out := e.start(t, p.ID, store.CodeSetupEnvironment)
	cur, step, ok := codeSetupStepForSession(context.Background(), e.projects, out.Session.ID)
	if !ok || step != store.CodeSetupEnvironment {
		t.Fatalf("lookup = %v %s", ok, step)
	}
	ctx := CodeCloudSetupContext(step, cur, "/root/workspace")
	for _, want := range []string{"SETUP STEP — Set up the environment", "kind: node", "save_environment", "ask the user", "there is no time limit"} {
		if !strings.Contains(ctx, want) {
			t.Fatalf("context lacks %q:\n%s", want, ctx)
		}
	}
	if _, _, ok := codeSetupStepForSession(context.Background(), e.projects, "other"); ok {
		t.Fatal("non-setup session resolved to a step")
	}
	plain := decodeCodeSession(t, e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil))
	if _, _, ok := codeSetupStepForSession(context.Background(), e.projects, plain.ID); ok {
		t.Fatal("plain project session resolved to a step")
	}
}

func (e *codeSetupEnv) complete(t *testing.T, id string, step store.CodeSetupStepID, sid string) CodeSetupCompleteResponse {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/api/code/projects/"+id+"/setup/"+string(step)+"/complete", map[string]string{"sessionId": sid})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d %s", rec.Code, rec.Body.String())
	}
	var out CodeSetupCompleteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func TestCodeSetupUnderstandCheck(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupUnderstand).Session.ID
	if out := e.complete(t, p.ID, store.CodeSetupUnderstand, sid); out.Done || out.Message != "Commit AGENTS.md first" {
		t.Fatalf("absent = %+v", out)
	}
	e.mu.Lock()
	e.agentsMD = "dirty"
	e.mu.Unlock()
	out := e.complete(t, p.ID, store.CodeSetupUnderstand, sid)
	if out.Done || codeSetupStepView(out.Project, store.CodeSetupUnderstand).Note != "Commit AGENTS.md first" {
		t.Fatalf("dirty = %+v", out)
	}
	e.mu.Lock()
	e.agentsMD = "clean"
	e.mu.Unlock()
	out = e.complete(t, p.ID, store.CodeSetupUnderstand, sid)
	st := codeSetupStepView(out.Project, store.CodeSetupUnderstand)
	if !out.Done || st.Status != store.CodeSetupDone || st.CompletedAt == nil || st.Note != "" {
		t.Fatalf("clean = %+v", out)
	}
	if rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/setup/understand/complete", map[string]string{"sessionId": "not-mine"}); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign session = %d", rec.Code)
	}
}

func TestCodeSetupPreviewCheck(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupPreview).Session.ID
	saved := codeScanPortsFn
	t.Cleanup(func() { codeScanPortsFn = saved })
	var ports []int
	codeScanPortsFn = func(context.Context, sandbox.Backend, string) ([]int, error) { return ports, nil }
	if out := e.complete(t, p.ID, store.CodeSetupPreview, sid); out.Done || !strings.Contains(out.Message, "Nothing is listening") {
		t.Fatalf("no port = %+v", out)
	}
	ports = []int{5173}
	if out := e.complete(t, p.ID, store.CodeSetupPreview, sid); !out.Done || !strings.Contains(out.Message, "5173") {
		t.Fatalf("listening = %+v", out)
	}
}

func TestCodeSetupRefreshCheck(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupRefresh).Session.ID
	if out := e.complete(t, p.ID, store.CodeSetupRefresh, sid); out.Done || !strings.Contains(out.Message, "Merge the branch") {
		t.Fatalf("no recipe = %+v", out)
	}
	e.mu2.Lock()
	e.bundleFiles[envbuilder.RecipePath] = "version: 1\n"
	e.mu2.Unlock()
	if out := e.complete(t, p.ID, store.CodeSetupRefresh, sid); !out.Done {
		t.Fatalf("recipe on main = %+v", out)
	}
	if cur, _ := e.projects.GetProject(context.Background(), p.ID); !cur.Setup.RecipeOnDefault {
		t.Fatal("recipeOnDefault not set")
	}
}

func (e *codeSetupEnv) saveEnv(t *testing.T, id, sid string) {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/api/code/projects/"+id+"/environment", map[string]string{"sessionId": sid})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("save environment = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeEnvironmentPipelineFromSessionBranch(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	e.mu2.Lock()
	e.bundleFiles[envbuilder.RecipePath] = "version: 1\ninstall:\n  - npm ci\nready:\n  - port: 5173\n"
	e.mu2.Unlock()
	var fetched []string
	inner := codeHostFetchBundleFn
	codeHostFetchBundleFn = func(ctx context.Context, url, branch, token string) (string, string, error) {
		e.mu.Lock()
		fetched = append(fetched, branch)
		e.mu.Unlock()
		return inner(ctx, url, branch, token)
	}
	e.saveEnv(t, p.ID, sid)
	got := e.waitProject(t, p.ID, store.CodeProjectReady)
	if got.CurrentEnv != 1 || got.Pipeline != store.CodeJobEnvironment || len(got.Envs) != 1 || got.Envs[0].Status != store.CodeEnvProven {
		t.Fatalf("project %+v", got)
	}
	if got.Steps[0].ID != store.CodeStepSync || got.Steps[0].Status != store.CodeStepDone {
		t.Fatalf("steps %+v", got.Steps)
	}
	e.mu.Lock()
	pushes, fetches := append([]string(nil), e.pushes...), append([]string(nil), fetched...)
	e.mu.Unlock()
	if len(pushes) != 1 || pushes[0] != "astonish/setup" || len(fetches) == 0 || fetches[len(fetches)-1] != "astonish/setup" {
		t.Fatalf("pushes %v fetches %v", pushes, fetches)
	}
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	if cur.Setup.EnvBranch != "astonish/setup" {
		t.Fatalf("env branch %q", cur.Setup.EnvBranch)
	}
	if st := codeSetupStepView(got, store.CodeSetupEnvironment); st.Status != store.CodeSetupDone || st.CompletedAt == nil {
		t.Fatalf("environment step %+v", st)
	}
	// The fake proof records a test baseline: checks counts as done.
	if st := codeSetupStepView(got, store.CodeSetupChecks); st.Status != store.CodeSetupDone {
		t.Fatalf("checks step %+v", st)
	}
	// A rebuild follows the setup branch while the default branch has no recipe.
	cur.Setup.RecipeOnDefault = false
	_ = e.projects.UpdateProject(context.Background(), cur)
	e.mu.Lock()
	fetched = nil
	e.mu.Unlock()
	if rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/rebuild", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("rebuild = %d %s", rec.Code, rec.Body.String())
	}
	e.waitProject(t, p.ID, store.CodeProjectReady)
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(fetched) == 0 || fetched[0] != "astonish/setup" {
		t.Fatalf("rebuild fetched %v", fetched)
	}
}

func TestCodeEnvironmentFailureKeepsStepInProgress(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	e.mu2.Lock()
	e.bundleFiles[envbuilder.RecipePath] = "version: 1\ninstall:\n  - npm ci\nready:\n  - port: 5173\n"
	e.proveErr = &envbuilder.StepError{Step: envbuilder.StepReady, ExitCode: 7, Tail: "never ready"}
	e.mu2.Unlock()
	e.saveEnv(t, p.ID, sid)
	got := e.waitProject(t, p.ID, store.CodeProjectFailed)
	if st := codeSetupStepView(got, store.CodeSetupEnvironment); st.Status != store.CodeSetupInProgress {
		t.Fatalf("step after failure %+v", st)
	}
	var proveErr string
	for _, s := range got.Steps {
		if s.ID == store.CodeStepProve {
			proveErr = s.Error
		}
	}
	if proveErr == "" {
		t.Fatalf("no prove error in %+v", got.Steps)
	}
	// Fixing the recipe and saving again succeeds.
	e.saveEnv(t, p.ID, sid)
	got = e.waitProject(t, p.ID, store.CodeProjectReady)
	if st := codeSetupStepView(got, store.CodeSetupEnvironment); st.Status != store.CodeSetupDone || got.CurrentEnv != 2 {
		t.Fatalf("after second save %+v env %d", st, got.CurrentEnv)
	}
}

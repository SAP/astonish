package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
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
	cmds     []string
	checked  map[string]bool
	agentsMD string // "" absent, "dirty", "clean"
	branch   string
	pushes   []string
	pushErr  error
	// recipe holds files the agent wrote in a session (session/path ->
	// content); daemon pushes are read back from the mock backend.
	recipe map[string]string
}

// sessionFile returns a file a test or the daemon wrote into session id.
func (e *codeSetupEnv) sessionFile(id, p string) (string, bool) {
	e.mu.Lock()
	v, ok := e.recipe[id+":"+p]
	e.mu.Unlock()
	if ok {
		return v, true
	}
	calls := e.backend.PushFileCalls()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].SessionID == id && calls[i].Path == p {
			return string(calls[i].Content), true
		}
	}
	return "", false
}

// writeRecipe simulates the agent editing the session's recipe dir.
func (e *codeSetupEnv) writeRecipe(sid, yaml, script string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.recipe[sid+":/root/.astonish/project/env.yaml"] = yaml
	if script != "" {
		e.recipe[sid+":/root/.astonish/project/start-services.sh"] = script
	}
}

func newCodeSetupEnv(t *testing.T) (*codeSetupEnv, CodeProjectResponse) {
	t.Helper()
	base := newCodeImportTestEnv(t, map[string]string{"package.json": `{"scripts":{"dev":"vite"}}`, "index.html": "hi"})
	e := &codeSetupEnv{codeImportTestEnv: base, checked: map[string]bool{}, branch: "astonish/setup", recipe: map[string]string{}}
	base.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		cmd := strings.Join(spec.Command, " ")
		if strings.Contains(cmd, codeProjectTestToken) {
			t.Errorf("token reached the container: %s", cmd)
		}
		if len(spec.Command) == 3 && spec.Command[0] == "test" && spec.Command[1] == "-f" {
			if _, ok := e.sessionFile(id, spec.Command[2]); !ok {
				return &sandbox.ExecResult{ExitCode: 1}, nil
			}
			return &sandbox.ExecResult{}, nil
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		e.cmds = append(e.cmds, cmd)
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
	base.backend.PullFileFn = func(id, p string) (io.ReadCloser, error) {
		if v, ok := e.sessionFile(id, p); ok {
			return io.NopCloser(strings.NewReader(v)), nil
		}
		return io.NopCloser(strings.NewReader("bundle")), nil
	}
	codeHostPushFn = func(_ context.Context, _, url, branch, token string, force bool) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		if token != codeProjectTestToken || force {
			return errors.New("bad push")
		}
		if e.pushErr != nil {
			return e.pushErr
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
	if st.Branch != "" {
		t.Fatalf("environment step got a branch %q", st.Branch)
	}
	e.mu.Lock()
	for _, c := range e.cmds {
		if strings.Contains(c, "git checkout -q -b") || strings.Contains(c, "git commit") {
			e.mu.Unlock()
			t.Fatalf("environment step touched git: %q", c)
		}
	}
	e.mu.Unlock()
	// The current (here: detected) recipe is written to the recipe dir.
	if y, ok := e.sessionFile(out.Session.ID, "/root/.astonish/project/env.yaml"); !ok || !strings.Contains(y, "version: 1") {
		t.Fatalf("recipe not pushed to the session: %q", y)
	}
	if cur, _ := e.projects.GetProject(context.Background(), p.ID); cur.RecipeRevision != 1 {
		t.Fatalf("recipe revision %d", cur.RecipeRevision)
	}
	// The understand step still gets its own branch.
	und := e.start(t, p.ID, store.CodeSetupUnderstand)
	if want := "astonish/understand-" + und.Session.ID[:8]; codeSetupStepView(e.getProject(t, p.ID), store.CodeSetupUnderstand).Branch != want {
		t.Fatalf("understand branch, want %q", want)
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
	if strings.Contains(CodeCloudSetupContext(step, cur, "/root/workspace", true), "Docker:") {
		t.Fatal("docker question without docker hints")
	}
	cur.Setup.RepoMap.DockerHints = []string{"Dockerfile: Dockerfile"}
	if ctx := CodeCloudSetupContext(step, cur, "/root/workspace", true); !strings.Contains(ctx, "requires: [docker]") {
		t.Fatalf("docker question missing:\n%s", ctx)
	}
	ctx := CodeCloudSetupContext(step, cur, "/root/workspace", true)
	for _, want := range []string{"SETUP STEP — Set up the environment", "kind: node", "Save as environment", "environment_status", "does not change the repository", "/root/.astonish/project/env.yaml", "ask the user", "there is no time limit", "setup_checklist", "ask_user", "service_start", "astonish setup", "Makefile", "astonish-service start"} {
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
	if out := e.complete(t, p.ID, store.CodeSetupRefresh, sid); out.Done || !strings.Contains(out.Message, "Set up the environment first") {
		t.Fatalf("no env = %+v", out)
	}
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	cur.CurrentEnv = 1
	_ = e.projects.UpdateProject(context.Background(), cur)
	if out := e.complete(t, p.ID, store.CodeSetupRefresh, sid); !out.Done {
		t.Fatalf("with env = %+v", out)
	}
}

func (e *codeSetupEnv) saveEnv(t *testing.T, id, sid string) {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/api/code/projects/"+id+"/environment", map[string]string{"sessionId": sid})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("save environment = %d %s", rec.Code, rec.Body.String())
	}
}

const codeSetupRecipe = "version: 1\ninstall:\n  - npm ci\nready:\n  - port: 5173\n"

func TestCodeEnvironmentSaveStoresRevisionWithoutGit(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	e.writeRecipe(sid, codeSetupRecipe, "cd /root/workspace && npm run dev &\n")
	fetchesBefore := e.fetches
	e.saveEnv(t, p.ID, sid)
	got := e.waitProject(t, p.ID, store.CodeProjectReady)
	if got.CurrentEnv != 1 || got.Pipeline != store.CodeJobEnvironment || len(got.Envs) != 1 || got.Envs[0].Status != store.CodeEnvProven || got.Envs[0].RecipeRevision != 2 {
		t.Fatalf("project %+v", got)
	}
	if got.Steps[0].ID != store.CodeStepFetch || got.RecipeRevision != 2 || !strings.Contains(got.Reason, "recipe revision 2") {
		t.Fatalf("steps %+v reason %q rev %d", got.Steps, got.Reason, got.RecipeRevision)
	}
	rev, err := e.projects.GetRecipeRevision(context.Background(), p.ID, 2)
	if err != nil || rev.Source != store.CodeRecipeFromSession || rev.SessionID != sid || rev.RecipeYAML != codeSetupRecipe || !strings.Contains(rev.StartScript, "npm run dev") {
		t.Fatalf("revision %+v %v", rev, err)
	}
	// The default branch is fetched; nothing is pushed and no PR opened.
	if e.fetches == fetchesBefore {
		t.Fatal("save did not build from the default branch")
	}
	e.mu.Lock()
	pushes := append([]string(nil), e.pushes...)
	for _, c := range e.cmds {
		if strings.Contains(c, "git commit") || strings.Contains(c, "git bundle create") {
			e.mu.Unlock()
			t.Fatalf("save touched git: %s", c)
		}
	}
	e.mu.Unlock()
	if len(pushes) != 0 {
		t.Fatalf("pushes %v", pushes)
	}
	e.gh.mu.Lock()
	pulls := len(e.gh.pulls)
	e.gh.mu.Unlock()
	if pulls != 0 || got.PR != nil {
		t.Fatalf("pull requests %d / %+v", pulls, got.PR)
	}
	st := codeSetupStepView(got, store.CodeSetupEnvironment)
	if st.Status != store.CodeSetupDone || st.CompletedAt == nil || st.Branch != "" || st.PRNumber != 0 {
		t.Fatalf("environment step %+v", st)
	}
	if st := codeSetupStepView(got, store.CodeSetupChecks); st.Status != store.CodeSetupDone {
		t.Fatalf("checks step %+v", st)
	}
	// Saving the unchanged recipe reuses the revision.
	e.saveEnv(t, p.ID, sid)
	got = e.waitProject(t, p.ID, store.CodeProjectReady)
	if revs, _ := e.projects.ListRecipeRevisions(context.Background(), p.ID); len(revs) != 2 || got.CurrentEnv != 2 {
		t.Fatalf("revisions %d env %d", len(revs), got.CurrentEnv)
	}
	// Rebuild fetches the default branch with the current revision.
	var fetched []string
	inner := codeHostFetchBundleFn
	codeHostFetchBundleFn = func(ctx context.Context, url, branch, token string) (string, string, error) {
		e.mu.Lock()
		fetched = append(fetched, branch)
		e.mu.Unlock()
		return inner(ctx, url, branch, token)
	}
	if rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/rebuild", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("rebuild = %d %s", rec.Code, rec.Body.String())
	}
	got = e.waitProject(t, p.ID, store.CodeProjectReady)
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(fetched) == 0 || fetched[0] != "main" || got.Envs[0].RecipeRevision != 2 {
		t.Fatalf("rebuild fetched %v env %+v", fetched, got.Envs[0])
	}
}

func TestCodeEnvironmentSaveRejectsInvalidRecipe(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	e.writeRecipe(sid, "version: 99\n", "")
	rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/environment", map[string]string{"sessionId": sid})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "version") {
		t.Fatalf("invalid recipe = %d %s", rec.Code, rec.Body.String())
	}
	if codeJobRunning(p.ID) {
		t.Fatal("job started for an invalid recipe")
	}
}

func TestCodeSetupSessionHasNoGitPushTool(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	pool, err := codeSandboxPoolCtx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/studio/chat", nil)
	var names []string
	for _, tl := range codeCloudNativeTools(req, true, pool, sid, nil) {
		names = append(names, tl.Name())
	}
	joined := strings.Join(names, ",")
	if strings.Contains(joined, "git_push") || strings.Contains(joined, "save_environment") || !strings.Contains(joined, "environment_status") || !strings.Contains(joined, "setup_step_complete") || !strings.Contains(joined, "git_pull") {
		t.Fatalf("tools %v", names)
	}
	plain := decodeCodeSession(t, e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil))
	names = nil
	for _, tl := range codeCloudNativeTools(req, true, pool, plain.ID, nil) {
		names = append(names, tl.Name())
	}
	if !strings.Contains(strings.Join(names, ","), "git_push") {
		t.Fatalf("plain session lost git_push: %v", names)
	}
}

func TestCodeEnvironmentFailureKeepsStepInProgress(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	e.writeRecipe(sid, codeSetupRecipe, "")
	e.mu2.Lock()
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

func TestCodeDockerToolUnsupported(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	ok, msg := codeEnableDocker(context.Background(), e.backend, sid, nil)
	if ok || msg != "this sandbox backend cannot run Docker" {
		t.Fatalf("unsupported backend = %v %q", ok, msg)
	}
	rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/docker", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "cannot run Docker") || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("route = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeDockerToolEnables(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	e.backend.Caps.SupportsNestedDocker = true
	inner := e.backend.ExecResultFn
	e.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		if strings.Contains(strings.Join(spec.Command, " "), "ServerVersion") {
			e.mu.Lock()
			e.cmds = append(e.cmds, strings.Join(spec.Command, " "))
			e.mu.Unlock()
			return &sandbox.ExecResult{Stdout: []byte("27.3.1\n")}, nil
		}
		return inner(id, spec)
	}
	e.mu.Lock()
	e.cmds = nil
	e.mu.Unlock()
	rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/docker", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":true`) || !strings.Contains(rec.Body.String(), "Docker 27.3.1 is running") {
		t.Fatalf("route = %d %s", rec.Code, rec.Body.String())
	}
	if calls := e.backend.NestedDockerCallsSnapshot(); len(calls) == 0 || calls[len(calls)-1] != sid {
		t.Fatalf("prepare calls %v", calls)
	}
	e.mu.Lock()
	var cmds []string
	for _, c := range e.cmds {
		cmds = append(cmds, c+"\x00")
	}
	e.mu.Unlock()
	idx := func(sub string) int {
		for i, c := range cmds {
			if strings.Contains(c, sub) {
				return i
			}
		}
		return -1
	}
	install, up, info := idx("command -v dockerd"), idx("sh -c "+envbuilder.DockerUpPath+"\x00"), idx("ServerVersion")
	if install < 0 || up <= install || info <= up {
		t.Fatalf("order install=%d up=%d info=%d in %v", install, up, info, cmds)
	}
	for _, c := range cmds {
		if strings.Contains(c, "git commit") || strings.Contains(c, "git push") {
			t.Fatalf("enable_docker must not commit or push: %s", c)
		}
	}
}

func TestCodeSessionDockerRouteOwnerOnly(t *testing.T) {
	e, _ := newCodeSetupEnv(t)
	if rec := e.do(t, http.MethodPost, "/api/code/sessions/not-a-session/docker", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session = %d", rec.Code)
	}
}

func TestCodeSetupContextDockerAdvice(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	out := e.start(t, p.ID, store.CodeSetupEnvironment)
	cur, step, _ := codeSetupStepForSession(context.Background(), e.projects, out.Session.ID)
	cur.Setup.RepoMap.DockerHints = []string{"Dockerfile: Dockerfile"}
	capable := CodeCloudSetupContext(step, cur, "/root/workspace", true)
	for _, want := range []string{"enable_docker", "requires: [docker]", "images are not saved", "Never mount or reach a host Docker socket"} {
		if !strings.Contains(capable, want) {
			t.Fatalf("capable context lacks %q:\n%s", want, capable)
		}
	}
	incapable := CodeCloudSetupContext(step, cur, "/root/workspace", false)
	if !strings.Contains(incapable, "Docker is not available on this sandbox backend") || strings.Contains(incapable, "enable_docker") {
		t.Fatalf("incapable context:\n%s", incapable)
	}
}

func TestCodeProvisionPreparesNestedDocker(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	e.backend.Caps.SupportsNestedDocker = true
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	calls := e.backend.NestedDockerCallsSnapshot()
	found := false
	for _, c := range calls {
		found = found || c == sid
	}
	if !found {
		t.Fatalf("provision did not prepare nested docker for %s: %v", sid, calls)
	}
}

func TestCodeRunBootstrapStartsDockerFirst(t *testing.T) {
	env := newCodeTestEnv(t, true)
	sp := GetChatManager().components.SandboxPool
	sess := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	if got := codeRunBootstrap(context.Background(), sp, sess.ID); got != "absent" {
		t.Fatalf("bootstrap = %q", got)
	}
	env.mu.Lock()
	defer env.mu.Unlock()
	var cmd string
	for _, c := range env.execs {
		if strings.Contains(c, "start-services.sh") {
			cmd = c
		}
	}
	// The recipe dir script runs first; the legacy workspace script is the
	// fallback for environments built before recipes moved out of the repo.
	if a, b := strings.Index(cmd, "/root/.astonish/project/start-services.sh"), strings.Index(cmd, "/root/workspace/.astonish/start-services.sh"); a < 0 || b < a {
		t.Fatalf("bootstrap order recipe dir=%d legacy=%d: %s", a, b, cmd)
	}
	up, start := strings.Index(cmd, envbuilder.DockerUpPath), strings.Index(cmd, "; sh ")
	if up < 0 || start < 0 || up > start || !strings.Contains(cmd, "[ -x "+envbuilder.DockerUpPath+" ]") {
		t.Fatalf("bootstrap must start Docker (when installed) before the start script: %s", cmd)
	}
}

func TestCodeDockerScopedBackendForwardsNestedDocker(t *testing.T) {
	m := mock.New()
	b := &codeScopedBackend{Backend: m}
	if _, ok := sandbox.SupportsNestedDocker(b); ok {
		t.Fatal("scoped backend must follow the wrapped capability (off)")
	}
	m.Caps.SupportsNestedDocker = true
	nd, ok := sandbox.SupportsNestedDocker(b)
	if !ok || nd.PrepareNestedDocker(context.Background(), "envb-1") != nil || m.NestedDockerCallsSnapshot()[0] != "envb-1" {
		t.Fatal("scoped backend must forward PrepareNestedDocker")
	}
}

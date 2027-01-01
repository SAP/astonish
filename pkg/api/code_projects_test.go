package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// memCodeProjects is an in-memory store.CodeProjectStore for handler tests.
type memCodeProjects struct {
	// failProvenPut makes the next N writes of a Proven env version fail.
	failProvenPut int
	// failListRoles makes ListRoleSessions fail (delete-abort tests).
	failListRoles bool
	// failListProjects makes ListProjects fail.
	failListProjects bool
	mu               sync.Mutex
	projects         map[string]*store.CodeProject
	envs             map[string]*store.CodeEnvVersion
	bindings         map[string]*store.CodeSessionBinding
	procs            map[string]*memCodeProcess
}

func newMemCodeProjects() *memCodeProjects {
	return &memCodeProjects{projects: map[string]*store.CodeProject{}, envs: map[string]*store.CodeEnvVersion{}, bindings: map[string]*store.CodeSessionBinding{}}
}

func cloneJSON[T any](v *T) *T {
	raw, _ := json.Marshal(v)
	var out T
	_ = json.Unmarshal(raw, &out)
	return &out
}

func (m *memCodeProjects) CreateProject(_ context.Context, p *store.CodeProject) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.projects {
		if e.Slug == p.Slug {
			return store.ErrCodeProjectExists
		}
	}
	if p.ID == "" {
		p.ID = uuid.NewString()
	}
	p.CreatedAt, p.UpdatedAt = time.Now(), time.Now()
	m.projects[p.ID] = cloneJSON(p)
	return nil
}
func (m *memCodeProjects) GetProject(_ context.Context, id string) (*store.CodeProject, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return nil, store.ErrCodeProjectNotFound
	}
	return cloneJSON(p), nil
}
func (m *memCodeProjects) ListProjects(context.Context) ([]*store.CodeProject, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failListProjects {
		return nil, errors.New("injected list failure")
	}
	var out []*store.CodeProject
	for _, p := range m.projects {
		out = append(out, cloneJSON(p))
	}
	return out, nil
}
func (m *memCodeProjects) UpdateProject(_ context.Context, p *store.CodeProject) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[p.ID]; !ok {
		return store.ErrCodeProjectNotFound
	}
	p.UpdatedAt = time.Now()
	m.projects[p.ID] = cloneJSON(p)
	return nil
}
func (m *memCodeProjects) DeleteProject(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.projects, id)
	// Mirrors the Ent store: origin, agent and process-holding bindings
	// become standalone; other project bindings go.
	for sid, b := range m.bindings {
		if b.ProjectID != id {
			continue
		}
		_, hasProc := m.procs[sid]
		if b.Role == store.CodeSessionOrigin || b.Role == store.CodeSessionAgent || hasProc {
			b.ProjectID, b.EnvVersion = "", 0
			continue
		}
		delete(m.bindings, sid)
	}
	return nil
}
func (m *memCodeProjects) SetProjectRemote(_ context.Context, id, sha string, checkedAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return store.ErrCodeProjectNotFound
	}
	at := checkedAt
	p.RemoteSHA, p.CheckedAt, p.UpdatedAt = sha, &at, time.Now()
	return nil
}
func envKey(p string, v int) string { return p + "#" + string(rune('0'+v)) }
func (m *memCodeProjects) PutEnvVersion(_ context.Context, v *store.CodeEnvVersion) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v.Status == store.CodeEnvProven && m.failProvenPut > 0 {
		m.failProvenPut--
		return errors.New("injected store failure")
	}
	m.envs[envKey(v.ProjectID, v.Version)] = cloneJSON(v)
	return nil
}
func (m *memCodeProjects) GetEnvVersion(_ context.Context, p string, v int) (*store.CodeEnvVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.envs[envKey(p, v)]
	if !ok {
		return nil, store.ErrCodeEnvVersionNotFound
	}
	return cloneJSON(e), nil
}
func (m *memCodeProjects) ListEnvVersions(_ context.Context, p string) ([]*store.CodeEnvVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*store.CodeEnvVersion
	for _, e := range m.envs {
		if e.ProjectID == p {
			out = append(out, cloneJSON(e))
		}
	}
	return out, nil
}
func (m *memCodeProjects) DeleteEnvVersion(_ context.Context, p string, v int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := envKey(p, v)
	if _, ok := m.envs[k]; !ok {
		return store.ErrCodeEnvVersionNotFound
	}
	delete(m.envs, k)
	return nil
}
func (m *memCodeProjects) BindSession(_ context.Context, b *store.CodeSessionBinding) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bindings[b.SessionID] = cloneJSON(b)
	return nil
}
func (m *memCodeProjects) GetBinding(_ context.Context, id string) (*store.CodeSessionBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bindings[id]
	if !ok {
		return nil, nil
	}
	return cloneJSON(b), nil
}
func (m *memCodeProjects) ListBindings(_ context.Context, p string) ([]*store.CodeSessionBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*store.CodeSessionBinding
	for _, b := range m.bindings {
		if b.ProjectID == p && b.Role != store.CodeSessionAgent {
			out = append(out, cloneJSON(b))
		}
	}
	return out, nil
}
func (m *memCodeProjects) BindRoleSession(_ context.Context, roleID, parentID, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	parent, ok := m.bindings[parentID]
	if !ok {
		return fmt.Errorf("parent session %s is not bound", parentID)
	}
	if parent.Role == store.CodeSessionAgent || roleID == parentID {
		return fmt.Errorf("invalid parent %s", parentID)
	}
	if cur, ok := m.bindings[roleID]; ok && (cur.Role != store.CodeSessionAgent || cur.ParentSessionID != parentID) {
		return fmt.Errorf("session %s is already bound", roleID)
	}
	m.bindings[roleID] = &store.CodeSessionBinding{SessionID: roleID, ProjectID: parent.ProjectID, EnvVersion: parent.EnvVersion,
		Role: store.CodeSessionAgent, UserID: userID, ParentSessionID: parentID, CreatedAt: time.Now()}
	return nil
}
func (m *memCodeProjects) ListRoleSessions(_ context.Context, parentID string) ([]*store.CodeSessionBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failListRoles {
		return nil, errors.New("injected list failure")
	}
	var out []*store.CodeSessionBinding
	for _, b := range m.bindings {
		if b.Role == store.CodeSessionAgent && b.ParentSessionID == parentID {
			out = append(out, cloneJSON(b))
		}
	}
	return out, nil
}
func (m *memCodeProjects) UnbindSession(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.bindings, id)
	delete(m.procs, id)
	return nil
}
func (m *memCodeProjects) UnbindSessionTree(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for sid, b := range m.bindings {
		if sid == id || b.ParentSessionID == id {
			delete(m.bindings, sid)
			delete(m.procs, sid)
		}
	}
	return nil
}

// memCodeProcess is the in-memory process state of one binding.
type memCodeProcess struct {
	rec        store.CodeProcessRecord
	leaseOwner string
	leaseUntil time.Time
}

func (m *memCodeProjects) EnsureStandaloneBinding(_ context.Context, id, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.bindings[id]; !ok {
		m.bindings[id] = &store.CodeSessionBinding{SessionID: id, Role: store.CodeSessionProject, UserID: userID, CreatedAt: time.Now()}
	}
	return nil
}

func (m *memCodeProjects) proc(id string) *memCodeProcess {
	if m.procs == nil {
		m.procs = map[string]*memCodeProcess{}
	}
	p := m.procs[id]
	if p == nil {
		p = &memCodeProcess{}
		m.procs[id] = p
	}
	return p
}

func (m *memCodeProjects) GetProcess(_ context.Context, id string) (*store.CodeProcessRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.bindings[id]; !ok {
		return nil, nil
	}
	p := m.proc(id)
	rec := *cloneJSON(&p.rec)
	rec.Rev = p.rec.Rev
	rec.LeaseOwner = p.leaseOwner
	if !p.leaseUntil.IsZero() {
		u := p.leaseUntil
		rec.LeaseUntil = &u
	}
	return &rec, nil
}

func (m *memCodeProjects) CASProcess(_ context.Context, id string, expect int64, rec store.CodeProcessRecord) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.bindings[id]; !ok {
		return 0, store.ErrCodeProcessConflict
	}
	p := m.proc(id)
	if p.rec.Rev != expect {
		return 0, store.ErrCodeProcessConflict
	}
	next := *cloneJSON(&rec)
	next.Rev = expect + 1
	p.rec = next
	return next.Rev, nil
}

func (m *memCodeProjects) AcquireProcessLease(_ context.Context, id, owner string, until time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.bindings[id]; !ok {
		return store.ErrCodeProjectNotFound
	}
	p := m.proc(id)
	if p.leaseOwner != "" && p.leaseOwner != owner && time.Now().Before(p.leaseUntil) {
		return store.ErrCodeProcessLeased
	}
	p.leaseOwner, p.leaseUntil = owner, until
	return nil
}

func (m *memCodeProjects) ReleaseProcessLease(_ context.Context, id, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.procs[id]; p != nil && p.leaseOwner == owner {
		p.leaseOwner, p.leaseUntil = "", time.Time{}
	}
	return nil
}

func (m *memCodeProjects) ListRecoverableProcesses(_ context.Context, now time.Time, limit int) ([]*store.CodeSessionBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*store.CodeSessionBinding
	for id, p := range m.procs {
		b := m.bindings[id]
		if b == nil || b.Role == store.CodeSessionAgent || len(p.rec.Run) == 0 {
			continue
		}
		var head struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(p.rec.Run, &head) != nil || head.Status != "running" {
			continue
		}
		if p.leaseOwner != "" && now.Before(p.leaseUntil) {
			continue
		}
		cp := *b
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

const codeProjectTestToken = "gho_project_test_secret"

type codeProjectTestEnv struct {
	*codeTestEnv
	projects *memCodeProjects
	pushes   []string
	builds   int
	proved   []string
	proveErr error
	// proveOpts are the options of every proof.
	proveOpts []envbuilder.Options
	// remoteHead is the default branch tip codeHostRemoteHeadFn reports.
	remoteHead string
	// bundleFiles is the content of the commit codify reads (path -> body).
	bundleFiles map[string]string
	// fetches counts host fetches of the default branch (rebuild).
	fetches int
	// fetchBranches are the branches of every host fetch, in order.
	fetchBranches []string
	mu2           sync.Mutex
}

func newCodeProjectTestEnv(t *testing.T) *codeProjectTestEnv {
	t.Helper()
	base := newCodeTestEnv(t, true)
	env := &codeProjectTestEnv{codeTestEnv: base, projects: newMemCodeProjects(), bundleFiles: map[string]string{
		envbuilder.LegacyRecipePath: "version: 1\ninstall:\n  - npm ci\nready:\n  - port: 5173\n",
	}}
	codeProjectStoreOverride = env.projects
	t.Cleanup(func() { codeProjectStoreOverride = nil })
	base.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		return &sandbox.ExecResult{}, nil
	}

	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+codeProjectTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/user/repos":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "full_name": "tester/todo", "name": "todo", "html_url": "https://gh.example/tester/todo", "clone_url": "https://gh.example/tester/todo.git", "default_branch": "main", "private": true, "owner": map[string]string{"login": "tester"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(gh.Close)

	savedGH, savedToken, savedCommit, savedPush, savedFetch := codeGitHubConfig, codeGitHubTokenFn, codeCommitAndBundleFn, codeHostPushFn, codeHostFetchBundleFn
	savedProve, savedPersist, savedFiles, savedAfter, savedHead := codeEnvProveSnapshotFn, codePersistTemplateFn, codeBundleFilesFn, codeAfterPublishFn, codeHostRemoteHeadFn
	t.Cleanup(func() {
		codeGitHubConfig, codeGitHubTokenFn, codeCommitAndBundleFn, codeHostPushFn, codeHostFetchBundleFn = savedGH, savedToken, savedCommit, savedPush, savedFetch
		codeEnvProveSnapshotFn, codePersistTemplateFn, codeBundleFilesFn, codeAfterPublishFn, codeHostRemoteHeadFn = savedProve, savedPersist, savedFiles, savedAfter, savedHead
	})
	env.remoteHead = strings.Repeat("d", 40)
	codeHostRemoteHeadFn = func(_ context.Context, _, _, token string) (string, error) {
		if token != codeProjectTestToken {
			return "", errors.New("bad token")
		}
		env.mu2.Lock()
		defer env.mu2.Unlock()
		return env.remoteHead, nil
	}
	savedEnvDelete := codeDeleteEnvTemplateFn
	t.Cleanup(func() { codeDeleteEnvTemplateFn = savedEnvDelete })
	// Template rows live in the platform store, which handler tests don't
	// wire; deletion is covered by code_env_gc_test.go.
	codeDeleteEnvTemplateFn = func(context.Context, sandbox.Backend, string, *store.CodeEnvVersion) error { return nil }
	codeBundleFilesFn = func(context.Context, string) (map[string]bool, func(string) ([]byte, error), func(), error) {
		env.mu2.Lock()
		snap := map[string]string{}
		for k, v := range env.bundleFiles {
			snap[k] = v
		}
		env.mu2.Unlock()
		files := map[string]bool{}
		for k := range snap {
			files[k] = true
		}
		read := func(p string) ([]byte, error) {
			v, ok := snap[p]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(v), nil
		}
		return files, read, func() {}, nil
	}
	codeGitHubConfig = func() githubclient.Config {
		// The web host matches the fixture's clone_url host (clone URLs must be on the connection's host).
		return githubclient.Config{WebURL: "https://gh.example", APIURL: gh.URL, HTTP: gh.Client()}
	}
	codeGitHubTokenFn = func(*http.Request, string) (string, error) { return codeProjectTestToken, nil }
	codeCommitAndBundleFn = func(_ context.Context, _ sandbox.Backend, _, _, _, _, _ string) (string, string, error) {
		f := filepath.Join(t.TempDir(), "b.bundle")
		_ = os.WriteFile(f, []byte("bundle"), 0o600)
		return f, strings.Repeat("a", 40), nil
	}
	codeHostPushFn = func(_ context.Context, _, url, branch, token string, _ bool) error {
		env.mu2.Lock()
		env.pushes = append(env.pushes, url+"@"+branch)
		env.mu2.Unlock()
		if token != codeProjectTestToken {
			return errors.New("bad token")
		}
		return nil
	}
	codeHostFetchBundleFn = func(_ context.Context, _, branch, token string) (string, string, error) {
		env.mu2.Lock()
		env.fetches++
		env.fetchBranches = append(env.fetchBranches, branch)
		n := env.fetches
		env.mu2.Unlock()
		if token != codeProjectTestToken {
			return "", "", errors.New("bad token")
		}
		f := filepath.Join(t.TempDir(), "fetch.bundle")
		_ = os.WriteFile(f, []byte("bundle"), 0o600)
		return f, strings.Repeat(string(rune('a'+n)), 40), nil
	}
	base.backend.SnapshotFn = func(_ string, o sandbox.SnapshotOptions) (*sandbox.TemplateArtifact, error) {
		found := false
		for _, f := range o.Forbidden {
			found = found || f == codeProjectTestToken
		}
		if !found {
			t.Errorf("snapshot forbidden list must carry the token: %v", o.Forbidden)
		}
		if !reflect.DeepEqual(o.Exclude, sandbox.DefaultSnapshotExcludes) {
			t.Errorf("snapshot excludes = %v", o.Exclude)
		}
		env.mu2.Lock()
		env.builds++
		layer := "layer-" + string(rune('0'+env.builds))
		env.mu2.Unlock()
		return &sandbox.TemplateArtifact{LayerID: layer, SizeBytes: 42}, nil
	}
	codeEnvProveSnapshotFn = func(_ context.Context, o envbuilder.Options, chain []string) (envbuilder.ProofResult, error) {
		env.mu2.Lock()
		defer env.mu2.Unlock()
		env.proved = append(env.proved, chain[len(chain)-1])
		env.proveOpts = append(env.proveOpts, o)
		if env.proveErr != nil {
			err := env.proveErr
			env.proveErr = nil
			return envbuilder.ProofResult{Log: "boot failed"}, err
		}
		return envbuilder.ProofResult{Log: "no start script\n", Ports: []int{5173}}, nil
	}
	codePersistTemplateFn = func(context.Context, store.SandboxTemplateScope, string, string, string, *sandbox.TemplateArtifact) error {
		return nil
	}
	return env
}

func (e *codeProjectTestEnv) waitProject(t *testing.T, id string, want store.CodeProjectStatus) CodeProjectResponse {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var p CodeProjectResponse
	for time.Now().Before(deadline) {
		rec := e.do(t, http.MethodGet, "/api/code/projects/"+id, nil)
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		if p.Status == want && !codeJobRunning(id) {
			return p
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("project %s did not reach %s: %+v", id, want, p)
	return p
}

func (e *codeProjectTestEnv) publish(t *testing.T) (CodeSessionResponse, CodeProjectResponse) {
	t.Helper()
	s := decodeCodeSession(t, e.do(t, http.MethodPost, "/api/code/sessions", map[string]string{"title": "Todo"}))
	rec := e.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/publish", map[string]any{"owner": "tester", "ownerType": "user", "name": "todo", "private": true})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), codeProjectTestToken) {
		t.Fatal("token leaked into response")
	}
	var p CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	return s, p
}

func TestCodeProjectsRequireTeamStore(t *testing.T) {
	env := newCodeTestEnv(t, true)
	if rec := env.do(t, http.MethodGet, "/api/code/projects", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("list without store = %d", rec.Code)
	}
}

func TestCodePublishRequiresGitHub(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	codeGitHubTokenFn = func(*http.Request, string) (string, error) { return "", errCodeGitHubNotConnected }
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/publish", map[string]any{"owner": "tester", "name": "todo"})
	if rec.Code != codeGitHubNotConnectedStatus {
		t.Fatalf("publish without github = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodePublishValidatesName(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	for _, name := range []string{"", "bad name", "x/y", strings.Repeat("a", 101)} {
		rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/publish", map[string]any{"owner": "tester", "name": name})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("name %q = %d", name, rec.Code)
		}
	}
}

func TestCodePublishPipelineHappyPath(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	_, p := env.publish(t)
	got := env.waitProject(t, p.ID, store.CodeProjectReady)
	if got.CurrentEnv != 1 || got.Env == nil || got.Env.SizeBytes != 42 {
		t.Fatalf("unexpected project %+v", got)
	}
	if len(got.Steps) != len(store.CodePublishSteps) {
		t.Fatalf("steps = %+v", got.Steps)
	}
	for i, s := range got.Steps {
		if s.ID != store.CodePublishSteps[i] || s.Status != store.CodeStepDone {
			t.Fatalf("step %d = %+v", i, s)
		}
	}
	if got.RepoURL != "https://gh.example/tester/todo" {
		t.Fatalf("repo url = %q", got.RepoURL)
	}
	if len(env.pushes) != 1 || env.pushes[0] != "https://gh.example/tester/todo.git@main" {
		t.Fatalf("pushes = %v", env.pushes)
	}
	ev, _ := env.projects.GetEnvVersion(context.Background(), p.ID, 1)
	if ev.Status != store.CodeEnvProven || ev.ProvenAt == nil || !reflect.DeepEqual(ev.LayerChain, []string{"@base", "layer-1"}) {
		t.Fatalf("env version = %+v", ev)
	}
}

func TestCodePublishFailureMarksStepAndRetryResumes(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	env.proveErr = errors.New("prover session could not boot on port 5173")
	_, p := env.publish(t)
	failed := env.waitProject(t, p.ID, store.CodeProjectFailed)
	var prove CodeProjectStepView
	for _, s := range failed.Steps {
		if s.ID == store.CodeStepProve {
			prove = s
		}
	}
	if prove.Status != store.CodeStepFailed || !strings.Contains(prove.Error, "5173") || !strings.Contains(prove.Log, "5173") {
		t.Fatalf("prove step = %+v", prove)
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/retry", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
	ready := env.waitProject(t, p.ID, store.CodeProjectReady)
	if ready.CurrentEnv != 1 {
		t.Fatalf("after retry %+v", ready)
	}
	// The repository is created once; retry reuses it.
	if len(env.pushes) != 1 {
		t.Fatalf("retry must not push again for the same commit: %v", env.pushes)
	}
	// Retry re-snapshots, so the env records the new layer and prove checks
	// it — never the failed run's layer.
	if !reflect.DeepEqual(env.proved, []string{"layer-1", "layer-2"}) {
		t.Fatalf("proved layers = %v, want the retry to prove the rebuilt layer", env.proved)
	}
	ev, _ := env.projects.GetEnvVersion(context.Background(), p.ID, 1)
	if ev.LayerID != "layer-2" || !reflect.DeepEqual(ev.LayerChain, []string{"@base", "layer-2"}) {
		t.Fatalf("env version after retry = %+v", ev)
	}
}

func TestCodeSessionResponseIncludesBinding(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	s, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectReady)
	got := decodeCodeSession(t, env.do(t, http.MethodGet, "/api/code/sessions/"+s.ID, nil))
	if got.ProjectID != p.ID || got.Role != string(store.CodeSessionOrigin) || got.EnvVersion != 0 {
		t.Fatalf("origin session view = %+v", got)
	}
}

func TestCodeProjectSessionUsesEnvChain(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	_, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectReady)
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("project session = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	if s.ProjectID != p.ID || s.EnvVersion != 1 || s.Role != string(store.CodeSessionProject) {
		t.Fatalf("project session view = %+v", s)
	}
	waitCodeSessionReady(t, env, s.ID)
	var spec *sandbox.SessionSpec
	for _, c := range env.backend.CreateSessionCalls() {
		if c.Spec.SessionID == s.ID {
			cp := c.Spec
			spec = &cp
		}
	}
	if spec == nil || !reflect.DeepEqual(spec.LayerChain, []string{"@base", "layer-1"}) {
		t.Fatalf("project session chain = %+v", spec)
	}
	// A new session aligns its checkout to the default branch.
	aligned := false
	for _, c := range env.backend.ExecCalls() {
		if c.SessionID == s.ID && strings.Contains(strings.Join(c.Spec.Command, " "), "git checkout -q -f -B") {
			aligned = true
		}
	}
	if !aligned {
		t.Fatal("new project session did not align its checkout")
	}
	if !env.execRan(s.ID, "checkout -q -f -B 'main'") || !env.execRan(s.ID, "--set-upstream-to=origin/'main' 'main'") {
		t.Fatal("default-branch align did not check out main with upstream")
	}
	if got := env.lastFetchBranch(); got != "main" {
		t.Fatalf("align fetched %q, want main", got)
	}
	// Deleting the project is refused while sessions are bound.
	if rec := env.do(t, http.MethodDelete, "/api/code/projects/"+p.ID, nil); rec.Code != http.StatusConflict {
		t.Fatalf("delete with sessions = %d", rec.Code)
	}
}

// blockBuild makes the prove step wait until its context is cancelled.
func (e *codeProjectTestEnv) blockBuild() chan struct{} {
	started := make(chan struct{})
	var once sync.Once
	codeEnvProveSnapshotFn = func(ctx context.Context, _ envbuilder.Options, _ []string) (envbuilder.ProofResult, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return envbuilder.ProofResult{}, ctx.Err()
	}
	return started
}

func TestCodePublishCancelStopsRunningJob(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	started := env.blockBuild()
	_, p := env.publish(t)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("prove never started")
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/cancel", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body.String())
	}
	failed := env.waitProject(t, p.ID, store.CodeProjectFailed)
	for _, s := range failed.Steps {
		if s.ID == store.CodeStepProve && (s.Status != store.CodeStepFailed || s.Error != codeCancelledMsg) {
			t.Fatalf("prove step after cancel = %+v", s)
		}
	}
}

func TestCodeProjectCancelUnsticksOrphanedPublish(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	// A project left "publishing" by a daemon restart has no job.
	p := &store.CodeProject{Slug: "x", Name: "x", RepoOwner: "o", RepoName: "x", Status: store.CodeProjectPublishing,
		Publish: store.CodePublishState{Steps: []store.CodePublishStep{{ID: store.CodeStepBuild, Status: store.CodeStepRunning}}}}
	if err := env.projects.CreateProject(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/cancel", nil); rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body.String())
	}
	got, _ := env.projects.GetProject(context.Background(), p.ID)
	if got.Status != store.CodeProjectFailed {
		t.Fatalf("status = %s", got.Status)
	}
}

func TestCodeProjectDeleteFailedAndRunning(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	env.proveErr = errors.New("ready check failed")
	_, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectFailed)
	// Only the origin binding exists: deletion is allowed.
	if rec := env.do(t, http.MethodDelete, "/api/code/projects/"+p.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete failed project = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(t, http.MethodGet, "/api/code/projects/"+p.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get after delete = %d", rec.Code)
	}

	// Deleting while publishing stops the job first.
	started := env.blockBuild()
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", map[string]string{"title": "Two"}))
	rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/publish", map[string]any{"owner": "tester", "ownerType": "user", "name": "two", "private": true})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body.String())
	}
	var p2 CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &p2)
	<-started
	if rec := env.do(t, http.MethodDelete, "/api/code/projects/"+p2.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete running project = %d %s", rec.Code, rec.Body.String())
	}
	if codeJobRunning(p2.ID) {
		t.Fatal("job still running after delete")
	}
}

// asUser issues a request as another platform user (non-admin member).
func (e *codeProjectTestEnv) asUser(t *testing.T, userID, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req = req.WithContext(WithPlatformUser(req.Context(), &PlatformUser{ID: userID, Role: "member"}))
	req = req.WithContext(store.WithServices(req.Context(), &store.Services{Mode: store.ModePlatform}))
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func TestCodePublishRetryAfterPublishFailureNeverPublishesUnprovenLayer(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	env.projects.failProvenPut = 1
	_, p := env.publish(t)
	failed := env.waitProject(t, p.ID, store.CodeProjectFailed)
	for _, s := range failed.Steps {
		if s.ID == store.CodeStepProve && s.Status != store.CodeStepDone {
			t.Fatalf("setup: prove should have passed, got %+v", s)
		}
		if s.ID == store.CodeStepPublish && s.Status != store.CodeStepFailed {
			t.Fatalf("setup: publish should have failed, got %+v", s)
		}
	}
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/retry", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
	env.waitProject(t, p.ID, store.CodeProjectReady)
	env.mu2.Lock()
	proved := append([]string(nil), env.proved...)
	builds := env.builds
	env.mu2.Unlock()
	// Publish only needs persisted state: the retry resumes at publish,
	// never rebuilds, and publishes exactly the layer that was proven.
	if builds != 1 {
		t.Fatalf("snapshots = %d, retry at publish must not snapshot again", builds)
	}
	if !reflect.DeepEqual(proved, []string{"layer-1"}) {
		t.Fatalf("proved = %v", proved)
	}
	ev, _ := env.projects.GetEnvVersion(context.Background(), p.ID, 1)
	if ev.LayerID != proved[len(proved)-1] || ev.Status != store.CodeEnvProven {
		t.Fatalf("env after retry = %+v, want proven %s", ev, proved[len(proved)-1])
	}
}

func TestCodePublishRetryAfterProveFailureReproves(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	env.proveErr = errors.New("prover could not boot")
	_, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectFailed)
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/retry", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
	env.waitProject(t, p.ID, store.CodeProjectReady)
	env.mu2.Lock()
	proved := append([]string(nil), env.proved...)
	builds := env.builds
	env.mu2.Unlock()
	// Prove needs the snapshot: the retry snapshots again and proves the
	// new layer.
	if builds != 2 || !reflect.DeepEqual(proved, []string{"layer-1", "layer-2"}) {
		t.Fatalf("snapshots = %d proved = %v", builds, proved)
	}
	ev, _ := env.projects.GetEnvVersion(context.Background(), p.ID, 1)
	if ev.LayerID != "layer-2" || ev.Status != store.CodeEnvProven || !strings.Contains(ev.ProofLog, "Ports: 5173") {
		t.Fatalf("env after retry = %+v", ev)
	}
}

func TestCodeProjectRetryCancelRequireCreator(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	env.proveErr = errors.New("ready check failed")
	_, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectFailed)
	if rec := env.asUser(t, "intruder", http.MethodPost, "/api/code/projects/"+p.ID+"/retry"); rec.Code != http.StatusForbidden {
		t.Fatalf("retry by another user = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.asUser(t, "intruder", http.MethodPost, "/api/code/projects/"+p.ID+"/cancel"); rec.Code != http.StatusForbidden {
		t.Fatalf("cancel by another user = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.asUser(t, "intruder", http.MethodDelete, "/api/code/projects/"+p.ID); rec.Code != http.StatusForbidden {
		t.Fatalf("delete by another user = %d %s", rec.Code, rec.Body.String())
	}
	// The creator can still retry.
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/retry", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("retry by creator = %d %s", rec.Code, rec.Body.String())
	}
	env.waitProject(t, p.ID, store.CodeProjectReady)
}

func TestCodePublishCancelAtStartIsHonored(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := &store.CodeProject{Slug: "cancel-start", Name: "x", RepoOwner: "o", RepoName: "x", Status: store.CodeProjectPublishing,
		Publish: store.CodePublishState{TargetVersion: 1}}
	if err := env.projects.CreateProject(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	ctx, ok := codeJobStart(p.ID, context.Background())
	if !ok {
		t.Fatal("job did not start")
	}
	// Cancel lands before the goroutine runs: it must not be lost.
	go func() { codeJobCancel(p.ID, 5*time.Second) }()
	time.Sleep(20 * time.Millisecond)
	job := &codeJob{projectID: p.ID, store: env.projects}
	job.run(ctx)
	got, _ := env.projects.GetProject(context.Background(), p.ID)
	if got.Status != store.CodeProjectFailed {
		t.Fatalf("status after early cancel = %s", got.Status)
	}
	for _, s := range got.Publish.Steps {
		if s.Status == store.CodeStepRunning {
			t.Fatalf("step left running: %+v", s)
		}
	}
	if codeJobRunning(p.ID) {
		t.Fatal("job still registered")
	}
}

func TestCodePublishRejectsInvalidOwner(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	for _, owner := range []string{"-bad", "a/b", "../x", "a b", strings.Repeat("a", 40)} {
		rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/publish", map[string]any{"owner": owner, "name": "todo"})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("owner %q = %d", owner, rec.Code)
		}
	}
}

func TestCodePublishSlugCollisionGetsSuffix(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	slugs := map[string]bool{}
	for _, name := range []string{"my.app", "my_app"} {
		s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", map[string]string{"title": name}))
		rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/publish", map[string]any{"owner": "tester", "ownerType": "user", "name": name, "private": true})
		if rec.Code != http.StatusAccepted {
			t.Fatalf("publish %s = %d %s", name, rec.Code, rec.Body.String())
		}
		var p CodeProjectResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		slugs[p.Slug] = true
		env.waitProject(t, p.ID, store.CodeProjectReady)
	}
	if len(slugs) != 2 {
		t.Fatalf("slugs = %v", slugs)
	}
	// A true duplicate (same owner/name, any case) is still a conflict.
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	if rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/publish", map[string]any{"owner": "Tester", "name": "MY.APP"}); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate = %d %s", rec.Code, rec.Body.String())
	}
}

// A project with no recorded creator is not open to every member: only a
// team admin may act on it (Retry is creator-only, so nobody may retry it).
func TestCodeProjectWithoutCreatorFailsClosed(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := &store.CodeProject{Slug: "orphan", Name: "x", RepoOwner: "o", RepoName: "x", Status: store.CodeProjectFailed,
		Publish: store.CodePublishState{TargetVersion: 1}}
	if err := env.projects.CreateProject(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/api/code/projects/" + p.ID + "/retry"},
		{http.MethodPost, "/api/code/projects/" + p.ID + "/cancel"},
		{http.MethodDelete, "/api/code/projects/" + p.ID},
	} {
		if rec := env.asUser(t, "member", c.method, c.path); rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s by member on creator-less project = %d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
}

// execRan reports whether an exec in session id contained frag.
func (e *codeProjectTestEnv) execRan(id, frag string) bool {
	for _, c := range e.backend.ExecCalls() {
		if c.SessionID == id && strings.Contains(strings.Join(c.Spec.Command, " "), frag) {
			return true
		}
	}
	return false
}

func (e *codeProjectTestEnv) lastFetchBranch() string {
	e.mu2.Lock()
	defer e.mu2.Unlock()
	if len(e.fetchBranches) == 0 {
		return ""
	}
	return e.fetchBranches[len(e.fetchBranches)-1]
}

// knowBranches makes codeHostRemoteHeadFn report only the given branches.
func (e *codeProjectTestEnv) knowBranches(branches ...string) {
	known := map[string]bool{}
	for _, b := range branches {
		known[b] = true
	}
	codeHostRemoteHeadFn = func(_ context.Context, _, branch, token string) (string, error) {
		if token != codeProjectTestToken {
			return "", errors.New("bad token")
		}
		if !known[branch] {
			return "", fmt.Errorf("branch %s not found", branch)
		}
		return strings.Repeat("e", 40), nil
	}
}

func (e *codeProjectTestEnv) sessionCount(t *testing.T) int {
	t.Helper()
	var list []CodeSessionResponse
	rec := e.do(t, http.MethodGet, "/api/code/sessions", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	return len(list)
}

func TestCodeProjectSessionOnBranch(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	_, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectReady)
	env.knowBranches("main", "feature/x")
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{"title": "p6c", "branch": "feature/x"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("branch session = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	waitCodeSessionReady(t, env, s.ID)
	if got := env.lastFetchBranch(); got != "feature/x" {
		t.Fatalf("fetched %q, want feature/x", got)
	}
	if !env.execRan(s.ID, "checkout -q -f -B 'feature/x'") || !env.execRan(s.ID, "--set-upstream-to=origin/'feature/x' 'feature/x'") {
		t.Fatal("branch session did not check out feature/x with upstream")
	}
	// The default branch named explicitly behaves as no branch.
	rec = env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{"branch": "main"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("default branch session = %d %s", rec.Code, rec.Body.String())
	}
	waitCodeSessionReady(t, env, decodeCodeSession(t, rec).ID)
	if got := env.lastFetchBranch(); got != "main" {
		t.Fatalf("fetched %q, want main", got)
	}
}

func TestCodeProjectSessionBranchRefused(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	_, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectReady)
	env.knowBranches("main", "feature/x")
	before := env.sessionCount(t)
	url := "/api/code/projects/" + p.ID + "/sessions"
	for _, b := range []string{"-x", "a..b", "/a", "a b"} {
		if rec := env.do(t, http.MethodPost, url, map[string]string{"branch": b}); rec.Code != http.StatusBadRequest {
			t.Fatalf("branch %q = %d %s", b, rec.Code, rec.Body.String())
		}
	}
	rec := env.do(t, http.MethodPost, url, map[string]string{"branch": "nope"})
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Branch not found on GitHub") {
		t.Fatalf("unknown branch = %d %s", rec.Code, rec.Body.String())
	}
	codeHostRemoteHeadFn = func(context.Context, string, string, string) (string, error) {
		return "", errors.New("dial tcp: timeout with " + codeProjectTestToken)
	}
	rec = env.do(t, http.MethodPost, url, map[string]string{"branch": "feature/x"})
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), codeProjectTestToken) {
		t.Fatalf("unreachable GitHub = %d %s", rec.Code, rec.Body.String())
	}
	// A malformed body is refused.
	req := httptest.NewRequest(http.MethodPost, url, strings.NewReader("{"))
	mrec := httptest.NewRecorder()
	env.router.ServeHTTP(mrec, req)
	if rec := mrec; rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body = %d %s", rec.Code, rec.Body.String())
	}
	saved := codeGitHubTokenFn
	codeGitHubTokenFn = func(*http.Request, string) (string, error) { return "", errCodeGitHubNotConnected }
	rec = env.do(t, http.MethodPost, url, map[string]string{"branch": "feature/x"})
	codeGitHubTokenFn = saved
	if rec.Code != codeGitHubNotConnectedStatus {
		t.Fatalf("no token = %d %s", rec.Code, rec.Body.String())
	}
	cur, _ := env.projects.GetProject(context.Background(), p.ID)
	cur.CloneURL = ""
	if err := env.projects.UpdateProject(context.Background(), cur); err != nil {
		t.Fatal(err)
	}
	if rec := env.do(t, http.MethodPost, url, map[string]string{"branch": "feature/x"}); rec.Code != http.StatusConflict {
		t.Fatalf("no clone URL = %d %s", rec.Code, rec.Body.String())
	}
	if got := env.sessionCount(t); got != before {
		t.Fatalf("refused requests created sessions: %d -> %d", before, got)
	}
}

func TestCodeProjectSessionBranchSeed(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
	p := env.importRepo(t)
	env.knowBranches("main", "feature/x")
	env.backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		if strings.Contains(strings.Join(spec.Command, " "), "git rev-parse -q --verify HEAD") {
			return &sandbox.ExecResult{ExitCode: 1}, nil
		}
		return &sandbox.ExecResult{}, nil
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{"branch": "feature/x"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("branch session = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	waitCodeSessionReady(t, env, s.ID)
	if got := env.lastFetchBranch(); got != "feature/x" {
		t.Fatalf("seed fetched %q, want feature/x", got)
	}
	if !env.execRan(s.ID, "checkout -q -B 'feature/x'") || !env.execRan(s.ID, "--set-upstream-to=origin/'feature/x' 'feature/x'") {
		t.Fatal("seed did not check out feature/x with upstream")
	}
	if v, _, _ := codeStartup.get(s.ID); len(v.Steps) < 2 || v.Steps[1].Label != "Getting the latest feature/x" {
		t.Fatalf("startup steps %+v", v.Steps)
	}
}

func TestCodeProjectSessionBranchRetryKeepsBranch(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	_, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectReady)
	env.knowBranches("main", "feature/x")
	var mu sync.Mutex
	fail := true
	env.backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if fail && strings.Contains(strings.Join(spec.Command, " "), "checkout -q -f -B 'feature/x'") {
			return &sandbox.ExecResult{ExitCode: 1, Stderr: []byte("boom")}, nil
		}
		return &sandbox.ExecResult{}, nil
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{"branch": "feature/x"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("branch session = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	// A failed checkout of an explicit branch fails the code step.
	if v := waitCodeStartup(t, s.ID); v.FailedStep != CodeStartupCode {
		t.Fatalf("startup = %+v", v)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	saved := codeContainerBranchFn
	t.Cleanup(func() { codeContainerBranchFn = saved })
	codeContainerBranchFn = func(context.Context, sandbox.ToolNodePool, string, *store.CodeProject) string { return "feature/x" }
	env.mu2.Lock()
	env.fetchBranches = nil
	env.mu2.Unlock()
	if rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/startup/retry", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
	waitCodeSessionReady(t, env, s.ID)
	if got := env.lastFetchBranch(); got != "feature/x" {
		t.Fatalf("retry fetched %q, want feature/x", got)
	}
}

func TestCodeContainerBranch(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	pool, err := codeSandboxPoolCtx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sess := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	waitCodeSessionReady(t, env, sess.ID)
	p := &store.CodeProject{DefaultBranch: "main"}
	for out, want := range map[string]string{"feature/x\n": "feature/x", "main": "", "": "", "-bad": ""} {
		env.backend.ExecResultFn = func(string, sandbox.ExecSpec) (*sandbox.ExecResult, error) {
			return &sandbox.ExecResult{Stdout: []byte(out)}, nil
		}
		if got := codeContainerBranch(context.Background(), pool, sess.ID, p); got != want {
			t.Fatalf("container branch for %q = %q, want %q", out, got, want)
		}
	}
}

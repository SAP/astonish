package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
	"github.com/SAP/astonish/pkg/store"
)

// codeDockerKindBackend reports the Docker kind so the alias removal path runs.
type codeDockerKindBackend struct{ *mock.MockBackend }

func (codeDockerKindBackend) Kind() sandbox.BackendKind { return sandbox.BackendKindDocker }

// seedEnvTemplates creates template rows and layers for each version.
func seedEnvTemplates(t *testing.T, templates *mockTemplateStore, layers *mockLayerStore, team, slugPrefix string, versions ...int) map[int]string {
	t.Helper()
	ctx := context.Background()
	out := map[int]string{}
	for _, v := range versions {
		layer := slugPrefix + "-layer-" + string(rune('0'+v))
		slug := slugPrefix + "-env-v" + string(rune('0'+v))
		_ = layers.PutLayer(ctx, &store.SandboxLayer{LayerID: layer, RefCount: 1})
		_ = templates.Create(ctx, &store.SandboxTemplate{ID: slug, Slug: slug, Scope: store.SandboxTemplateScopeTeam, OwnerID: team, TopLayerID: &layer, Version: 1})
		out[v] = slug
	}
	return out
}

type codeGCEnv struct {
	ps        *memCodeProjects
	templates *mockTemplateStore
	layers    *mockLayerStore
	backend   *mock.MockBackend
	pool      sandbox.ToolNodePool
	project   *store.CodeProject
	mu        sync.Mutex
	deleted   []int
}

func newCodeGCEnv(t *testing.T, statuses map[int]store.CodeEnvStatus, current int) *codeGCEnv {
	t.Helper()
	ctx := context.Background()
	e := &codeGCEnv{ps: newMemCodeProjects(), templates: newMockTemplateStore(), layers: newMockLayerStore(), backend: mock.New()}
	e.pool = sandbox.NewBackendPool(codeDockerKindBackend{e.backend}, sandbox.ResourceLimits{})
	e.project = &store.CodeProject{Slug: "acme-shop", Name: "shop", RepoOwner: "acme", RepoName: "shop", Status: store.CodeProjectReady, CurrentEnv: current}
	if err := e.ps.CreateProject(ctx, e.project); err != nil {
		t.Fatal(err)
	}
	var versions []int
	for v := range statuses {
		versions = append(versions, v)
	}
	slugs := seedEnvTemplates(t, e.templates, e.layers, "general", "code-acme-shop", versions...)
	for v, st := range statuses {
		if err := e.ps.PutEnvVersion(ctx, &store.CodeEnvVersion{ProjectID: e.project.ID, Version: v, Status: st, TemplateSlug: slugs[v], LayerID: "code-acme-shop-layer-" + string(rune('0'+v))}); err != nil {
			t.Fatal(err)
		}
	}
	savedStores, savedDelete := codeEnvTemplateStoresFn, codeDeleteEnvTemplateFn
	t.Cleanup(func() { codeEnvTemplateStoresFn, codeDeleteEnvTemplateFn = savedStores, savedDelete })
	codeEnvTemplateStoresFn = func() (store.SandboxTemplateStore, store.LayerStore) { return e.templates, e.layers }
	codeDeleteEnvTemplateFn = func(ctx context.Context, b sandbox.Backend, team string, env *store.CodeEnvVersion) error {
		e.mu.Lock()
		e.deleted = append(e.deleted, env.Version)
		e.mu.Unlock()
		return codeDeleteEnvTemplate(ctx, b, team, env)
	}
	return e
}

func (e *codeGCEnv) job() *codeJob {
	return &codeJob{projectID: e.project.ID, store: e.ps, pool: e.pool, team: "general"}
}

func (e *codeGCEnv) versions(t *testing.T) map[int]bool {
	t.Helper()
	envs, err := e.ps.ListEnvVersions(context.Background(), e.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int]bool{}
	for _, v := range envs {
		out[v.Version] = true
	}
	return out
}

func TestCodeGCKeepsCurrentAndTwoSuperseded(t *testing.T) {
	e := newCodeGCEnv(t, map[int]store.CodeEnvStatus{
		1: store.CodeEnvFailed, 2: store.CodeEnvSuperseded, 3: store.CodeEnvSuperseded, 4: store.CodeEnvSuperseded, 5: store.CodeEnvProven,
	}, 5)
	codeGCEnvs(context.Background(), e.job(), e.project)
	got := e.versions(t)
	for v, want := range map[int]bool{1: false, 2: false, 3: true, 4: true, 5: true} {
		if got[v] != want {
			t.Fatalf("Env v%d kept=%v, want %v (versions %v)", v, got[v], want, got)
		}
	}
	// v1 and v2: template rows gone, layers reclaimed, aliases removed.
	for _, v := range []int{1, 2} {
		slug := "code-acme-shop-env-v" + string(rune('0'+v))
		if e.templates.has(slug) {
			t.Fatalf("template %s still present", slug)
		}
		if rc := e.layers.refCount("code-acme-shop-layer-" + string(rune('0'+v))); rc != -1 {
			t.Fatalf("layer of v%d not reclaimed (ref %d)", v, rc)
		}
	}
	if !e.templates.has("code-acme-shop-env-v3") || !e.templates.has("code-acme-shop-env-v5") {
		t.Fatal("kept versions lost their templates")
	}
	var removed []string
	for _, c := range e.backend.DeleteTemplateCalls() {
		removed = append(removed, c.TemplateID)
	}
	joined := strings.Join(removed, ",")
	for _, want := range []string{"code-acme-shop-layer-1", "code-acme-shop-env-v1", "code-acme-shop-layer-2", "code-acme-shop-env-v2"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("DeleteTemplate calls %v miss %s", removed, want)
		}
	}
	if strings.Contains(joined, "v3") || strings.Contains(joined, "v5") || strings.Contains(joined, "layer-5") {
		t.Fatalf("kept version touched: %v", removed)
	}
}

func TestCodeGCSkipsPinnedLiveVersion(t *testing.T) {
	e := newCodeGCEnv(t, map[int]store.CodeEnvStatus{
		1: store.CodeEnvSuperseded, 2: store.CodeEnvSuperseded, 3: store.CodeEnvSuperseded, 4: store.CodeEnvProven,
	}, 4)
	ctx := context.Background()
	// A live project session still uses Env v1; another bound to v2 is gone.
	if _, err := e.backend.CreateSession(ctx, sandbox.SessionSpec{SessionID: "live"}); err != nil {
		t.Fatal(err)
	}
	_ = e.ps.BindSession(ctx, &store.CodeSessionBinding{SessionID: "live", ProjectID: e.project.ID, EnvVersion: 1, Role: store.CodeSessionProject})
	_ = e.ps.BindSession(ctx, &store.CodeSessionBinding{SessionID: "gone", ProjectID: e.project.ID, EnvVersion: 1, Role: store.CodeSessionOrigin})
	codeGCEnvs(ctx, e.job(), e.project)
	got := e.versions(t)
	if !got[1] || !got[2] || !got[3] || !got[4] {
		t.Fatalf("versions %v: pinned v1 and newest two superseded must stay", got)
	}
	if len(e.deleted) != 0 {
		t.Fatalf("deleted %v", e.deleted)
	}
	// Once the session is gone, v1 is collected.
	_ = e.backend.DestroySession(ctx, "live")
	codeGCEnvs(ctx, e.job(), e.project)
	if got := e.versions(t); got[1] || !got[2] || !got[3] {
		t.Fatalf("after session gone: %v", got)
	}
}

func TestCodeGCKeepsBuildingVersion(t *testing.T) {
	e := newCodeGCEnv(t, map[int]store.CodeEnvStatus{
		1: store.CodeEnvSuperseded, 2: store.CodeEnvSuperseded, 3: store.CodeEnvSuperseded, 4: store.CodeEnvProven, 5: store.CodeEnvBuilding,
	}, 4)
	codeGCEnvs(context.Background(), e.job(), e.project)
	got := e.versions(t)
	if !got[5] || !got[4] || !got[3] || !got[2] || got[1] {
		t.Fatalf("versions %v", got)
	}
}

// Non-current proven versions (never published) share the keep budget with
// superseded ones instead of being kept forever.
func TestCodeGCEnvsCapsProvenNonCurrent(t *testing.T) {
	e := newCodeGCEnv(t, map[int]store.CodeEnvStatus{
		1: store.CodeEnvSuperseded, 2: store.CodeEnvProven, 3: store.CodeEnvSuperseded,
		4: store.CodeEnvProven, 5: store.CodeEnvProven, 6: store.CodeEnvProven, 7: store.CodeEnvBuilding,
	}, 3)
	codeGCEnvs(context.Background(), e.job(), e.project)
	got := e.versions(t)
	// Kept: building v7, current v3, newest two of the rest (v6, v5).
	for v, want := range map[int]bool{1: false, 2: false, 3: true, 4: false, 5: true, 6: true, 7: true} {
		if got[v] != want {
			t.Fatalf("Env v%d kept=%v, want %v (versions %v)", v, got[v], want, got)
		}
	}
	// A proven version pinned by a live session survives over budget.
	e2 := newCodeGCEnv(t, map[int]store.CodeEnvStatus{1: store.CodeEnvProven, 2: store.CodeEnvProven, 3: store.CodeEnvProven, 4: store.CodeEnvProven}, 4)
	ctx := context.Background()
	if _, err := e2.backend.CreateSession(ctx, sandbox.SessionSpec{SessionID: "live"}); err != nil {
		t.Fatal(err)
	}
	_ = e2.ps.BindSession(ctx, &store.CodeSessionBinding{SessionID: "live", ProjectID: e2.project.ID, EnvVersion: 1, Role: store.CodeSessionProject})
	codeGCEnvs(ctx, e2.job(), e2.project)
	if got := e2.versions(t); !got[1] || !got[2] || !got[3] || !got[4] {
		t.Fatalf("pinned proven: %v", got)
	}
}

func TestCodeGCSharedLayerSurvives(t *testing.T) {
	e := newCodeGCEnv(t, map[int]store.CodeEnvStatus{1: store.CodeEnvFailed, 2: store.CodeEnvProven}, 2)
	// Another template row references v1's layer.
	ctx := context.Background()
	shared := "code-acme-shop-layer-1"
	_ = e.layers.IncrementRefCount(ctx, shared)
	codeGCEnvs(ctx, e.job(), e.project)
	if rc := e.layers.refCount(shared); rc != 1 {
		t.Fatalf("shared layer ref = %d, want 1 (bytes must stay)", rc)
	}
	for _, c := range e.backend.DeleteTemplateCalls() {
		if c.TemplateID == shared {
			t.Fatal("shared layer bytes deleted")
		}
	}
}

func TestCodeProjectDeleteRemovesAllEnvTemplates(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := env.publishReady(t)
	var deleted []int
	savedDelete := codeDeleteEnvTemplateFn
	t.Cleanup(func() { codeDeleteEnvTemplateFn = savedDelete })
	codeDeleteEnvTemplateFn = func(_ context.Context, _ sandbox.Backend, team string, e *store.CodeEnvVersion) error {
		if team != "general" || e.TemplateSlug != "code-"+p.Slug+"-env-v1" {
			t.Errorf("delete %s/%s", team, e.TemplateSlug)
		}
		deleted = append(deleted, e.Version)
		return nil
	}
	s, _ := env.projects.GetProject(context.Background(), p.ID)
	if rec := env.do(t, http.MethodDelete, "/api/code/sessions/"+s.OriginSessionID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete origin = %d", rec.Code)
	}
	if rec := env.do(t, http.MethodDelete, "/api/code/projects/"+p.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete project = %d %s", rec.Code, rec.Body.String())
	}
	if len(deleted) != 1 || deleted[0] != 1 {
		t.Fatalf("deleted env templates %v", deleted)
	}
	if _, err := env.projects.GetEnvVersion(context.Background(), p.ID, 1); err == nil {
		t.Fatal("env version row survived")
	}
}

func TestCodeProjectDeleteStopsOnTemplateError(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := env.publishReady(t)
	savedDelete := codeDeleteEnvTemplateFn
	t.Cleanup(func() { codeDeleteEnvTemplateFn = savedDelete })
	codeDeleteEnvTemplateFn = func(context.Context, sandbox.Backend, string, *store.CodeEnvVersion) error {
		return errors.New("disk busy")
	}
	rec := env.do(t, http.MethodDelete, "/api/code/projects/"+p.ID, nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "Could not remove environment Env v1") {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := env.projects.GetProject(context.Background(), p.ID); err != nil {
		t.Fatalf("project must stay after a failed template delete: %v", err)
	}
}

func TestDeleteTeamTemplateStateWrapperUnchanged(t *testing.T) {
	ctx := context.Background()
	templates, layers := newMockTemplateStore(), newMockLayerStore()
	layer := "l1"
	_ = layers.PutLayer(ctx, &store.SandboxLayer{LayerID: layer, RefCount: 1})
	_ = templates.Create(ctx, &store.SandboxTemplate{ID: "t1", Slug: "team-general", Scope: store.SandboxTemplateScopeTeam, OwnerID: "general", TopLayerID: &layer})
	// A Code Cloud env template of the same team is not touched.
	other := "l2"
	_ = layers.PutLayer(ctx, &store.SandboxLayer{LayerID: other, RefCount: 1})
	_ = templates.Create(ctx, &store.SandboxTemplate{ID: "t2", Slug: "code-x-env-v1", Scope: store.SandboxTemplateScopeTeam, OwnerID: "general", TopLayerID: &other})
	if got := deleteTeamTemplateStateWith(ctx, "general", templates, layers); got != layer {
		t.Fatalf("layer = %q", got)
	}
	if templates.has("t1") || !templates.has("t2") || layers.refCount(layer) != 0 || layers.refCount(other) != 1 {
		t.Fatal("wrapper must only delete the team default template")
	}
	if got := deleteTeamTemplateStateWith(ctx, "general", templates, layers); got != "" {
		t.Fatalf("second call = %q", got)
	}
}

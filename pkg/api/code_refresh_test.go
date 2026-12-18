package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

type codeRefreshEnv struct {
	*codeProjectTestEnv
	head  atomic.Value // string
	heads atomic.Int32
	pool  sandbox.ToolNodePool
}

func newCodeRefreshEnv(t *testing.T) (*codeRefreshEnv, CodeProjectResponse) {
	t.Helper()
	base := newCodeProjectTestEnv(t)
	e := &codeRefreshEnv{codeProjectTestEnv: base}
	e.head.Store(strings.Repeat("a", 40))
	saved := codeHostRemoteHeadFn
	t.Cleanup(func() { codeHostRemoteHeadFn = saved })
	codeHostRemoteHeadFn = func(_ context.Context, url, branch, token string) (string, error) {
		e.heads.Add(1)
		if token != codeProjectTestToken || branch != "main" || url == "" {
			return "", errors.New("bad remote head call")
		}
		return e.head.Load().(string), nil
	}
	pool, err := codeSandboxPoolCtx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e.pool = pool
	p := base.publishReady(t)
	return e, p
}

func (e *codeRefreshEnv) refresh(t *testing.T, id string) {
	t.Helper()
	p, err := e.projects.GetProject(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := codeRefreshProject(context.Background(), e.projects, e.pool, p, codeProjectTestToken); err != nil {
		t.Fatalf("refresh: %v", err)
	}
}

func (e *codeRefreshEnv) setFiles(files map[string]string) {
	e.mu2.Lock()
	e.bundleFiles = files
	e.mu2.Unlock()
}

const codeRefreshRecipe = "version: 1\ninstall:\n  - npm ci\nready:\n  - port: 5173\n"

func TestCodeRefreshAppOnlyPushUpdatesRemoteSHA(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	head := strings.Repeat("b", 40)
	e.head.Store(head)
	e.setFiles(map[string]string{envbuilder.RecipePath: codeRefreshRecipe, "index.html": "new page"})
	e.refresh(t, p.ID)
	if codeJobRunning(p.ID) {
		t.Fatal("app-only push started a rebuild")
	}
	got := e.getProject(t, p.ID)
	if got.RemoteSHA != head || got.CheckedAt == nil || got.CurrentEnv != 1 || len(got.Envs) != 1 {
		t.Fatalf("after app-only push %+v", got)
	}
	// The same tip is not fetched again.
	fetches := e.fetches
	e.refresh(t, p.ID)
	if e.fetches != fetches {
		t.Fatal("unchanged tip fetched again")
	}
}

func TestCodeRefreshEnvYAMLChangeStartsRebuild(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	head := strings.Repeat("c", 40)
	e.head.Store(head)
	e.setFiles(map[string]string{envbuilder.RecipePath: codeRefreshRecipe + "smoke:\n  - port: 5173\n"})
	e.refresh(t, p.ID)
	got := e.waitProject(t, p.ID, store.CodeProjectReady)
	if got.CurrentEnv != 2 || got.Reason != "env.yaml changed" || got.Pipeline != store.CodeJobRebuild {
		t.Fatalf("after env.yaml push %+v", got)
	}
	if got.Envs[0].Reason != "env.yaml changed" || got.Envs[1].Status != store.CodeEnvSuperseded {
		t.Fatalf("envs %+v", got.Envs)
	}
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	if cur.Publish.SourceSHA != head {
		t.Fatalf("source sha %q", cur.Publish.SourceSHA)
	}
}

func TestCodeRefreshLockfileChangeStartsRebuild(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	e.head.Store(strings.Repeat("d", 40))
	e.setFiles(map[string]string{envbuilder.RecipePath: codeRefreshRecipe, "package-lock.json": `{"lockfileVersion":3}`})
	e.refresh(t, p.ID)
	got := e.waitProject(t, p.ID, store.CodeProjectReady)
	if got.CurrentEnv != 2 || got.Reason != "lockfile changed" {
		t.Fatalf("after lockfile push %+v", got)
	}
}

func TestCodeRefreshSkipsFailedRebuildForSameCommit(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	head := strings.Repeat("e", 40)
	e.head.Store(head)
	e.setFiles(map[string]string{envbuilder.RecipePath: codeRefreshRecipe + "packages:\n  - jq\n"})
	codeEnvBuildFn = func(context.Context, envbuilder.Options) (*envbuilder.BuildResult, error) {
		e.mu2.Lock()
		e.builds++
		e.mu2.Unlock()
		return nil, &envbuilder.StepError{Step: envbuilder.StepInstall, ExitCode: 100, Tail: "E: Unable to locate package jq"}
	}
	e.refresh(t, p.ID)
	failed := e.waitProject(t, p.ID, store.CodeProjectFailed)
	if failed.CurrentEnv != 1 {
		t.Fatalf("failed rebuild changed the current env: %+v", failed)
	}
	builds := e.builds
	codeRefreshEvaluated.Delete(p.ID) // e.g. after a daemon restart
	e.refresh(t, p.ID)
	if codeJobRunning(p.ID) || e.builds != builds {
		t.Fatal("a failed automatic rebuild was retried for the same commit")
	}
	// A newer commit is tried again.
	e.head.Store(strings.Repeat("f", 40))
	e.refresh(t, p.ID)
	e.waitProject(t, p.ID, store.CodeProjectFailed)
	if e.builds != builds+1 {
		t.Fatalf("new commit not rebuilt: builds %d", e.builds)
	}
}

func TestCodeRefreshNoTokenSkips(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	calls := e.heads.Load()
	team := CodeCloudTeam{TeamSlug: "general", Projects: e.projects, TokenFor: func(context.Context, string) (string, error) {
		return "", errCodeGitHubNotConnected
	}}
	if err := CodeCloudRefreshTeam(context.Background(), team); err != nil {
		t.Fatal(err)
	}
	if e.heads.Load() != calls {
		t.Fatal("refresh without a token reached GitHub")
	}
	// With the creator's token the project is checked.
	var asked []string
	team.TokenFor = func(_ context.Context, uid string) (string, error) {
		asked = append(asked, uid)
		return codeProjectTestToken, nil
	}
	e.head.Store(strings.Repeat("9", 40))
	if err := CodeCloudRefreshTeam(context.Background(), team); err != nil {
		t.Fatal(err)
	}
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	if e.heads.Load() != calls+1 || cur.RemoteSHA != strings.Repeat("9", 40) || len(asked) != 1 || asked[0] != cur.CreatedBy {
		t.Fatalf("heads %d asked %v remote %s", e.heads.Load(), asked, cur.RemoteSHA)
	}
}

func TestCodeRefreshSessionStartTriggersCheck(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	calls := e.heads.Load()
	if rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil); rec.Code != http.StatusCreated {
		t.Fatalf("session = %d", rec.Code)
	}
	deadline := time.Now().Add(3 * time.Second)
	for e.heads.Load() == calls && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if e.heads.Load() == calls {
		t.Fatal("session start did not check the project")
	}
}

func TestCodeRefreshSkipsDefaultBranchWithoutRecipe(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	e.setFiles(map[string]string{"package.json": `{"scripts":{"dev":"vite"}}`, "package-lock.json": "{\"v\":2}"})
	e.head.Store(strings.Repeat("d", 40))
	builds := e.builds
	e.refresh(t, p.ID)
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	if cur.RemoteSHA != strings.Repeat("d", 40) || cur.Setup.RecipeOnDefault || codeJobRunning(p.ID) || e.builds != builds {
		t.Fatalf("remote %s recipeOnDefault %v running %v builds %d", cur.RemoteSHA, cur.Setup.RecipeOnDefault, codeJobRunning(p.ID), e.builds)
	}
	// Once the recipe lands on the default branch it is recorded.
	e.setFiles(map[string]string{envbuilder.RecipePath: codeRefreshRecipe})
	e.head.Store(strings.Repeat("e", 40))
	e.refresh(t, p.ID)
	cur, _ = e.projects.GetProject(context.Background(), p.ID)
	if !cur.Setup.RecipeOnDefault {
		t.Fatal("recipeOnDefault not recorded")
	}
}

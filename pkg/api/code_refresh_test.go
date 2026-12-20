package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// A default-branch commit only records the tip and marks the project
// behind; nothing is rebuilt, whatever the commit changed.
func TestCodeRefreshOnlyMarksBehind(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	if got := e.getProject(t, p.ID); got.Behind || got.Env == nil || got.Env.CommitSHA != strings.Repeat("a", 40) {
		t.Fatalf("fresh project = %+v", got)
	}
	snaps := len(e.backend.SnapshotCalls())
	head := strings.Repeat("b", 40)
	e.head.Store(head)
	e.mu2.Lock()
	e.bundleFiles = map[string]string{"package-lock.json": `{"lockfileVersion":3}`}
	e.mu2.Unlock()
	e.refresh(t, p.ID)
	if codeJobRunning(p.ID) || len(e.backend.SnapshotCalls()) != snaps {
		t.Fatal("refresh started a job")
	}
	got := e.getProject(t, p.ID)
	if got.RemoteSHA != head || got.CheckedAt == nil || got.CurrentEnv != 1 || len(got.Envs) != 1 || !got.Behind {
		t.Fatalf("after push %+v", got)
	}
}

func TestCodeRefreshNoTokenSkips(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	calls := e.heads.Load()
	team := CodeCloudTeam{TeamSlug: "general", Projects: e.projects, TokenFor: func(context.Context, string, string) (string, error) {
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
	team.TokenFor = func(_ context.Context, uid, _ string) (string, error) {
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

// A setup change written while the remote head is being read survives the
// refresh: the refresh writes only remote_sha and checked_at.
func TestCodeRefreshDoesNotOverwriteConcurrentUpdate(t *testing.T) {
	e, p := newCodeRefreshEnv(t)
	head := strings.Repeat("c", 40)
	stale, err := e.projects.GetProject(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	inner := codeHostRemoteHeadFn
	codeHostRemoteHeadFn = func(ctx context.Context, url, branch, token string) (string, error) {
		cur, err := e.projects.GetProject(ctx, p.ID)
		if err != nil {
			return "", err
		}
		cur.Setup.SetStep(store.CodeSetupUnderstand, store.CodeSetupStepState{Status: store.CodeSetupDone, Note: "concurrent"})
		if err := e.projects.UpdateProject(ctx, cur); err != nil {
			return "", err
		}
		if _, err := inner(ctx, url, branch, token); err != nil {
			return "", err
		}
		return head, nil
	}
	if err := codeRefreshProject(context.Background(), e.projects, e.pool, stale, codeProjectTestToken); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	got, err := e.projects.GetProject(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st := got.Setup.Step(store.CodeSetupUnderstand); st.Status != store.CodeSetupDone || st.Note != "concurrent" {
		t.Fatalf("concurrent setup change lost: %+v", st)
	}
	if got.RemoteSHA != head || got.CheckedAt == nil {
		t.Fatalf("remote not recorded: sha=%q checked=%v", got.RemoteSHA, got.CheckedAt)
	}
}

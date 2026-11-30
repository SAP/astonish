package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui/backend"
	adksession "google.golang.org/adk/session"
)

func TestCodeWorkspaceRollbackCompaction(t *testing.T) {
	for _, rounds := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(rounds), func(t *testing.T) {
			ctx := context.Background()
			dir := workspaceLaunchRepo(t)
			b := newFileStoreBackend(t, t.TempDir(), codeUserIDForDir(dir))
			b.workingDir = dir
			m, err := codeWorkspaceTestContext(ctx, dir, b)
			if err != nil {
				t.Fatal(err)
			}
			r, err := m.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			b.workspace.record = r
			lease, err := m.AcquireLease(ctx, r.Project, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Close()
			created, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID})
			if err != nil {
				t.Fatal(err)
			}
			active := created.Session.ID()
			b.sessionID = active
			if err := b.bindCodeWorkspaceSession(ctx, active); err != nil {
				t.Fatal(err)
			}
			comp := persistentsession.NewCompactor(100)
			comp.PreserveRecent = 2
			b.result = &ChatFactoryResult{ChatAgent: &agent.ChatAgent{Compactor: comp}}
			for round := 0; round < rounds; round++ {
				resp, err := b.fileStore.Get(ctx, &adksession.GetRequest{AppName: codeAppName, UserID: b.userID, SessionID: active})
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 8; i++ {
					seedUserEvent(t, b.fileStore, resp.Session, fmt.Sprintf("r%d-e%d", round, i), strings.Repeat("x", 200)+fmt.Sprint(i))
				}
				if out := b.compactToChild(ctx, active, true); !out.Did {
					t.Fatalf("compaction: %+v", out)
				}
			}
			chain := b.fileStore.AncestorChain(active)
			survivor := chain[0]
			marker := filepath.Join(r.Root, "retained.txt")
			if err := os.WriteFile(marker, []byte("retained"), 0600); err != nil {
				t.Fatal(err)
			}
			points, err := b.ListRollbackPoints(ctx)
			if err != nil || len(points) == 0 {
				t.Fatalf("points: %v %v", points, err)
			}
			if _, err := b.RollbackTo(ctx, survivor+":1"); err != nil {
				t.Fatal(err)
			}
			for _, id := range chain[1:] {
				if meta, _ := b.fileStore.GetSessionMeta(id); meta != nil {
					t.Fatalf("deleted metadata remains: %s", id)
				}
			}
			saved, err := m.Get(ctx, r.Project, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(saved.Sessions) != 1 || saved.Sessions[0].SessionID != survivor {
				t.Fatalf("rollback left stale bindings: %+v", saved.Sessions)
			}
			if data, err := os.ReadFile(marker); err != nil || string(data) != "retained" {
				t.Fatalf("checkout changed: %s %v", data, err)
			}
			// A rollback must not release the current writer or remove its checkout.
			if other, err := m.AcquireLease(ctx, r.Project, r.ID); err == nil {
				other.Close()
				t.Fatal("writer lease lost")
			}
			if err := lease.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
			if err != nil {
				t.Fatal(err)
			}
			b.fileStore, b.sessionSvc = reopened, reopened
			b.workspace.record = nil // original checkout preparing a fresh-process handoff
			rows, err := b.ListCodeWorkspaces(ctx)
			if err != nil || len(rows) != 1 || rows[0].ResumeError != "" || rows[0].SessionID != survivor {
				t.Fatalf("row cannot resume after reopen: %+v %v", rows, err)
			}
			sessions, err := b.ListSessions(ctx)
			if err != nil || len(sessions) != 1 || sessions[0].ID != survivor {
				t.Fatalf("sessions: %+v %v", sessions, err)
			}
			req, err := b.PrepareWorkspaceLaunch(ctx, backend.WorkspaceLaunchRequest{Mode: backend.WorkspaceCurrent, WorkspaceID: r.ID})
			if err != nil || req.SessionID != survivor || req.WorkingDir != r.InvocationDir {
				t.Fatalf("handoff: %+v %v", req, err)
			}
			args, err := codeWorkspaceHandoffArgs(&CodeConfig{}, req)
			if err != nil || !strings.Contains(strings.Join(args, " "), "--resume "+survivor) {
				t.Fatalf("handoff args: %v %v", args, err)
			}
		})
	}
}

func TestCodeWorkspaceRollbackRetryFolderRevocation(t *testing.T) {
	ctx := context.Background()
	b := newFileStoreBackend(t, t.TempDir(), "rollback-permissions")
	b.result = &ChatFactoryResult{ChatAgent: &agent.ChatAgent{}}
	owner := seedSession(t, b, "survivor")
	settings := agent.CodeSessionFolderSettings{AllFolders: true, Generation: 3}
	if err := b.persistCodeFolders(ctx, b.userID, owner, settings); err != nil {
		t.Fatal(err)
	}
	child, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID, State: map[string]any{persistentsession.StateKeyParentID: owner}})
	if err != nil {
		t.Fatal(err)
	}
	b.sessionID = child.Session.ID()
	if err := b.persistCodeFolders(ctx, b.userID, b.sessionID, settings); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("after delete")
	b.sessionSvc = &rollbackFailService{Service: b.fileStore, afterDelete: func() error { return injected }}
	point := owner + ":2" // retain the survivor's grant, not its later revocation
	if _, err := b.RollbackTo(ctx, point); !errors.Is(err, injected) {
		t.Fatalf("initial failure: %v", err)
	}
	store, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
	if err != nil {
		t.Fatal(err)
	}
	fresh := &localAgentBackend{fileStore: store, sessionSvc: store, userID: b.userID, sessionID: owner, result: &ChatFactoryResult{ChatAgent: &agent.ChatAgent{}}}
	if err := fresh.Open(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fresh.RevokeCodePermission(ctx, backend.CodePermissionSessionAllFolders); err != nil {
		t.Fatal(err)
	}
	want := fresh.result.ChatAgent.GetOrCreateAuthPolicy(owner).CodeSessionFolders()
	if want.AllFolders || want.Generation != 4 {
		t.Fatalf("revocation did not persist: %+v", want)
	}
	// Another failure after truncation must retain the reduction in the journal.
	fresh.sessionSvc = &rollbackFailService{Service: store, afterDelete: func() error { return injected }}
	if _, err := fresh.RollbackTo(ctx, point); !errors.Is(err, injected) {
		t.Fatalf("retry failure: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(store.BaseDir(), "rollback-"+owner+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var intent codeRollbackIntent
	if err := json.Unmarshal(data, &intent); err != nil {
		t.Fatal(err)
	}
	if intent.FolderSettings != want {
		t.Fatalf("retry journal lost newer revocation: %+v want %+v", intent.FolderSettings, want)
	}
	store, err = persistentsession.NewFileStore(store.BaseDir())
	if err != nil {
		t.Fatal(err)
	}
	fresh.fileStore, fresh.sessionSvc = store, store
	fresh.result = &ChatFactoryResult{ChatAgent: &agent.ChatAgent{}}
	if _, err := fresh.RollbackTo(ctx, point); err != nil {
		t.Fatal(err)
	}
	if got := fresh.result.ChatAgent.GetOrCreateAuthPolicy(owner).CodeSessionFolders(); got.AllFolders || got.Generation != want.Generation+1 {
		t.Fatalf("retry regranted folder authority: %+v", got)
	}
}

func TestCodeWorkspaceRollbackRejectsUnrelatedIntentActive(t *testing.T) {
	ctx := context.Background()
	dir := workspaceLaunchRepo(t)
	b := newFileStoreBackend(t, t.TempDir(), codeUserIDForDir(dir))
	b.workingDir = dir
	m, err := codeWorkspaceTestContext(ctx, dir, b)
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	b.workspace.record = r
	owner := seedSession(t, b, "owner")
	child, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID, State: map[string]any{persistentsession.StateKeyParentID: owner}})
	if err != nil {
		t.Fatal(err)
	}
	b.sessionID = child.Session.ID()
	if err := b.bindCodeWorkspaceSession(ctx, b.sessionID); err != nil {
		t.Fatal(err)
	}
	unrelated := seedSession(t, b, "unrelated")
	b.sessionID = unrelated
	ownerMeta, err := b.fileStore.GetSessionMeta(owner)
	if err != nil {
		t.Fatal(err)
	}
	childMeta, err := b.fileStore.GetSessionMeta(child.Session.ID())
	if err != nil {
		t.Fatal(err)
	}
	intent := codeRollbackIntent{Owner: *ownerMeta, Descendants: []persistentsession.SessionMeta{*childMeta}, Active: unrelated, Target: 0, Storage: b.fileStore.BaseDir(), Project: r.Project, WorkspaceID: r.ID}
	data, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(b.fileStore.BaseDir(), "rollback-"+owner+".json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	paths := []string{path, filepath.Join(m.Root(), r.Project.ID, "registry.json")}
	for _, id := range []string{owner, child.Session.ID(), unrelated} {
		transcript := filepath.Join(b.fileStore.BaseDir(), codeAppName, b.userID, id+".jsonl")
		plan := filepath.Join(b.fileStore.BaseDir(), codeAppName, b.userID, id+".PLAN.md")
		if err := os.WriteFile(plan, []byte("retained plan"), 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, transcript, plan)
	}
	before := make(map[string]string)
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		before[p] = string(raw)
	}
	indexBefore, err := b.fileStore.Index().Load()
	if err != nil {
		t.Fatal(err)
	}
	_, rollbackErr := b.RollbackTo(ctx, owner+":0")
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil || string(raw) != before[p] {
			t.Errorf("malformed intent changed %s: %v", p, err)
		}
	}
	indexAfter, err := b.fileStore.Index().Load()
	if err != nil || !reflect.DeepEqual(indexBefore, indexAfter) {
		t.Errorf("malformed intent changed metadata: %v", err)
	}
	if b.sessionID != unrelated {
		t.Errorf("malformed intent changed current session: %s", b.sessionID)
	}
	if !errors.Is(rollbackErr, gitutil.ErrWorkspaceOwnership) {
		t.Fatalf("unrelated durable active accepted: %v", rollbackErr)
	}
}

// Fail after a real successful index deletion, not before mutation: retries must
// recover identities that no longer exist in the reopened FileStore.
type rollbackFailService struct {
	adksession.Service
	afterDelete func() error
}

func (s *rollbackFailService) Delete(ctx context.Context, req *adksession.DeleteRequest) error {
	if err := s.Service.Delete(ctx, req); err != nil {
		return err
	}
	return s.afterDelete()
}

func TestCodeWorkspaceRollbackFailureRetry(t *testing.T) {
	for _, failure := range []string{"partial-index", "final-index", "registry"} {
		t.Run(failure, func(t *testing.T) {
			ctx := context.Background()
			dir := workspaceLaunchRepo(t)
			b := newFileStoreBackend(t, t.TempDir(), codeUserIDForDir(dir))
			b.workingDir = dir
			m, err := codeWorkspaceTestContext(ctx, dir, b)
			if err != nil {
				t.Fatal(err)
			}
			r, err := m.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			b.workspace.record = r
			active := seedSession(t, b, "rollback retry")
			b.sessionID = active
			if err := b.bindCodeWorkspaceSession(ctx, active); err != nil {
				t.Fatal(err)
			}
			comp := persistentsession.NewCompactor(100)
			comp.PreserveRecent = 2
			b.result = &ChatFactoryResult{ChatAgent: &agent.ChatAgent{Compactor: comp}}
			for round := 0; round < 3; round++ {
				resp, err := b.fileStore.Get(ctx, &adksession.GetRequest{AppName: codeAppName, UserID: b.userID, SessionID: active})
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 8; i++ {
					seedUserEvent(t, b.fileStore, resp.Session, fmt.Sprintf("r%d-e%d", round, i), strings.Repeat("x", 200))
				}
				if out := b.compactToChild(ctx, active, true); !out.Did {
					t.Fatalf("compaction: %+v", out)
				}
			}
			chain := b.fileStore.AncestorChain(active)
			owner := chain[0]
			settings := agent.CodeSessionFolderSettings{AllFolders: true, Generation: 3}
			if err := b.persistCodeFolders(ctx, b.userID, active, settings); err != nil {
				t.Fatal(err)
			}
			before, err := m.Get(ctx, r.Project, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			lease, err := m.AcquireLease(ctx, r.Project, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Close()
			injected := errors.New("injected rollback deletion failure")
			registry := filepath.Join(m.Root(), r.Project.ID, "registry.json")
			var registryData []byte
			deletes := 0
			b.sessionSvc = &rollbackFailService{Service: b.fileStore, afterDelete: func() error {
				deletes++
				if failure == "partial-index" && deletes == 1 {
					return injected
				}
				if deletes == len(chain)-1 {
					if failure == "final-index" {
						return injected
					}
					if failure == "registry" {
						var err error
						registryData, err = os.ReadFile(registry)
						if err != nil {
							return err
						}
						return os.WriteFile(registry, []byte("broken registry"), 0600)
					}
				}
				return nil
			}}
			if _, err := b.RollbackTo(ctx, owner+":1"); err == nil || (failure != "registry" && !errors.Is(err, injected)) {
				t.Fatalf("failure not propagated: %v", err)
			}
			intent := filepath.Join(b.fileStore.BaseDir(), "rollback-"+owner+".json")
			if _, err := os.Stat(intent); err != nil {
				t.Fatalf("lost retry intent: %v", err)
			}
			if failure == "registry" {
				if err := os.WriteFile(registry, registryData, 0600); err != nil {
					t.Fatal(err)
				}
			}
			saved, err := m.Get(ctx, r.Project, r.ID)
			if err != nil || !reflect.DeepEqual(saved, before) {
				t.Fatalf("failed rollback changed workspace: %+v %v", saved, err)
			}
			store, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
			if err != nil {
				t.Fatal(err)
			}
			fresh := &localAgentBackend{fileStore: store, sessionSvc: store, workspace: b.workspace, workingDir: dir, userID: b.userID, result: &ChatFactoryResult{ChatAgent: &agent.ChatAgent{}}}
			if _, err := fresh.ResumeSession(ctx, owner); err != nil {
				t.Fatalf("ordinary reopen resume: %v", err)
			}
			if failure == "partial-index" && fresh.sessionID == owner {
				t.Fatal("resume did not follow surviving descendant")
			}
			activeMeta, err := store.GetSessionMeta(fresh.sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Index().Update(fresh.sessionID, func(meta *persistentsession.SessionMeta) { meta.UserID = "foreign-owner" }); err != nil {
				t.Fatal(err)
			}
			if _, release, err := fresh.prepareCodeRollback(ctx, fresh.sessionID, owner, 1); !errors.Is(err, gitutil.ErrWorkspaceOwnership) {
				if release != nil {
					release()
				}
				t.Fatalf("changed retry identity accepted: %v", err)
			}
			if err := store.Index().Update(fresh.sessionID, func(meta *persistentsession.SessionMeta) { meta.UserID = activeMeta.UserID }); err != nil {
				t.Fatal(err)
			}
			if _, release, err := fresh.prepareCodeRollback(ctx, "unrelated-retry", owner, 1); !errors.Is(err, gitutil.ErrWorkspaceOwnership) {
				if release != nil {
					release()
				}
				t.Fatalf("unrelated retry accepted: %v", err)
			}
			if _, err := fresh.RollbackTo(ctx, owner+":2"); !errors.Is(err, gitutil.ErrWorkspaceOwnership) {
				t.Fatalf("changed target accepted: %v", err)
			}
			if _, err := fresh.RollbackTo(ctx, owner+":1"); err != nil {
				t.Fatalf("reopen retry: %v", err)
			}
			if got := fresh.result.ChatAgent.GetOrCreateAuthPolicy(owner).CodeSessionFolders(); !got.AllFolders || got.Generation != settings.Generation+1 {
				t.Fatalf("retry lost latest folder settings: %+v", got)
			}
			saved, err = m.Get(ctx, r.Project, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := *before
			want.Sessions = nil
			for _, binding := range before.Sessions {
				if binding.SessionID == owner {
					want.Sessions = append(want.Sessions, binding)
				}
			}
			if !reflect.DeepEqual(*saved, want) {
				t.Fatalf("retry changed more than descendant bindings: %+v want %+v", saved, want)
			}
			if _, err := os.Stat(intent); !os.IsNotExist(err) {
				t.Fatalf("intent remains: %v", err)
			}
			if other, err := m.AcquireLease(ctx, r.Project, r.ID); err == nil {
				other.Close()
				t.Fatal("rollback released writer")
			}
		})
	}
}

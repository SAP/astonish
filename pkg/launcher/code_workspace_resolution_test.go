package launcher

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui/backend"
	adksession "google.golang.org/adk/session"
)

func TestCodeWorkspaceRowResumesConversation(t *testing.T) {
	for _, descendantOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "root-and-tip", true: "tip-only"}[descendantOnly], func(t *testing.T) {
			dir := workspaceLaunchRepo(t)
			ctx := context.Background()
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
			root, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID})
			if err != nil {
				t.Fatal(err)
			}
			tip, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID, State: map[string]any{persistentsession.StateKeyParentID: root.Session.ID()}})
			if err != nil {
				t.Fatal(err)
			}
			if err = b.fileStore.UpdateSessionMeta(root.Session.ID(), func(meta *persistentsession.SessionMeta) { meta.Title = "Authoritative root title" }); err != nil {
				t.Fatal(err)
			}
			ids := []string{tip.Session.ID()}
			if !descendantOnly {
				ids = append(ids, root.Session.ID())
			}
			for _, id := range ids {
				if err = m.BindSession(ctx, r.Project, r.ID, gitutil.SessionBinding{SessionID: id, UserID: b.userID, AppName: codeAppName}); err != nil {
					t.Fatal(err)
				}
			}
			req, err := b.PrepareWorkspaceLaunch(ctx, backend.WorkspaceLaunchRequest{Mode: backend.WorkspaceCurrent, WorkspaceID: r.ID})
			if err != nil || req.SessionID != root.Session.ID() || req.WorkingDir != r.InvocationDir {
				t.Fatalf("row lost conversation: %+v %v", req, err)
			}
			saved, err := m.Get(ctx, r.Project, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			owner, err := resolveWorkspaceConversation(ctx, b.workspace, b.fileStore, *saved)
			if err != nil || owner.Title != "Authoritative root title" {
				t.Fatalf("owner differs from resumed root: %+v %v", owner, err)
			}
			args, err := codeWorkspaceHandoffArgs(&CodeConfig{}, req)
			if err != nil || !strings.Contains(strings.Join(args, " "), "--resume "+root.Session.ID()) {
				t.Fatalf("resume missing from process handoff: %v %v", args, err)
			}
		})
	}
}

func TestCodeWorkspaceRowRejectsInvalidConversation(t *testing.T) {
	for _, scenario := range []string{"orphan", "missing-meta", "wrong-user", "wrong-app", "multiple-roots", "foreign-parent"} {
		t.Run(scenario, func(t *testing.T) {
			dir := workspaceLaunchRepo(t)
			ctx := context.Background()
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
			if scenario != "orphan" {
				created, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID})
				if err != nil {
					t.Fatal(err)
				}
				binding := gitutil.SessionBinding{SessionID: created.Session.ID(), UserID: b.userID, AppName: codeAppName}
				switch scenario {
				case "missing-meta":
					binding.SessionID = "missing"
				case "wrong-user":
					binding.UserID = "foreign"
				case "wrong-app":
					binding.AppName = "foreign"
				case "foreign-parent":
					parent, e := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: "foreign"})
					if e != nil {
						t.Fatal(e)
					}
					if e = b.fileStore.UpdateSessionMeta(created.Session.ID(), func(meta *persistentsession.SessionMeta) { meta.ParentID = parent.Session.ID() }); e != nil {
						t.Fatal(e)
					}
				}
				if err = m.BindSession(ctx, r.Project, r.ID, binding); err != nil {
					t.Fatal(err)
				}
				if scenario == "multiple-roots" {
					other, e := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID})
					if e != nil {
						t.Fatal(e)
					}
					if e = m.BindSession(ctx, r.Project, r.ID, gitutil.SessionBinding{SessionID: other.Session.ID(), UserID: b.userID, AppName: codeAppName}); e != nil {
						t.Fatal(e)
					}
				}
			}
			_, err = b.PrepareWorkspaceLaunch(ctx, backend.WorkspaceLaunchRequest{Mode: backend.WorkspaceCurrent, WorkspaceID: r.ID})
			if err == nil {
				t.Fatal("invalid workspace silently started fresh or guessed a conversation")
			}
			if _, err = os.Stat(r.Root); err != nil {
				t.Fatalf("checkout not retained: %v", err)
			}
		})
	}
}

func TestCodeWorkspaceMoveAlreadyBoundRejected(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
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
	root, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID})
	if err != nil {
		t.Fatal(err)
	}
	tip, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID, State: map[string]any{persistentsession.StateKeyParentID: root.Session.ID()}})
	if err != nil {
		t.Fatal(err)
	}
	if err = m.BindSession(ctx, r.Project, r.ID, gitutil.SessionBinding{SessionID: tip.Session.ID(), AppName: codeAppName, UserID: b.userID}); err != nil {
		t.Fatal(err)
	}
	_, err = b.PrepareWorkspaceLaunch(ctx, backend.WorkspaceLaunchRequest{Mode: backend.WorkspaceIndependent, SessionID: root.Session.ID()})
	if err == nil {
		t.Fatal("already-bound conversation moved to a second checkout")
	}
	rows, err := m.List(ctx, r.Project)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rejected move created checkout: %d %v", len(rows), err)
	}
}

// dirWorkspaceFixture creates a workspace and, optionally, a saved owner
// conversation in the real Code session store used by resolveCodeWorkspace.
func dirWorkspaceFixture(t *testing.T, bind bool) (*gitutil.WorkspaceRecord, *persistentsession.FileStore, string) {
	t.Helper()
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	r, err := w.manager.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	store, err := codeWorkspaceFileStore()
	if err != nil {
		t.Fatal(err)
	}
	owner := ""
	if bind {
		user := codeUserIDForDir(r.InvocationDir)
		created, err := store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: user})
		if err != nil {
			t.Fatal(err)
		}
		owner = created.Session.ID()
		if err = w.manager.BindSession(ctx, w.project, r.ID, gitutil.SessionBinding{SessionID: owner, AppName: codeAppName, UserID: user}); err != nil {
			t.Fatal(err)
		}
	}
	return r, store, owner
}

func TestCodeWorkspaceDirResumesOwningSession(t *testing.T) {
	r, _, owner := dirWorkspaceFixture(t, true)
	cfg := &CodeConfig{WorkingDir: r.InvocationDir}
	w, err := resolveCodeWorkspace(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	if cfg.SessionID != owner || w.record == nil || w.record.ID != r.ID {
		t.Fatalf("--dir did not resume the owning conversation: %q want %q", cfg.SessionID, owner)
	}
}

func TestCodeWorkspaceDirFreshWhenUnbound(t *testing.T) {
	r, _, _ := dirWorkspaceFixture(t, false)
	cfg := &CodeConfig{WorkingDir: r.InvocationDir}
	w, err := resolveCodeWorkspace(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	if cfg.SessionID != "" || w.record == nil {
		t.Fatalf("unbound workspace should open fresh: %q", cfg.SessionID)
	}
}

func TestCodeWorkspaceRejectsSecondConversation(t *testing.T) {
	r, store, owner := dirWorkspaceFixture(t, true)
	ctx := context.Background()
	cfg := &CodeConfig{WorkingDir: r.InvocationDir}
	w, err := resolveCodeWorkspace(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	user := codeUserIDForDir(r.InvocationDir)
	b := &localAgentBackend{workspace: w, workingDir: r.InvocationDir, userID: user, fileStore: store, sessionSvc: store}
	if err := b.bindCodeWorkspaceSession(ctx, owner); err != nil {
		t.Fatal("owner rebinding refused", err)
	}
	other, err := store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: user})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.bindCodeWorkspaceSession(ctx, other.Session.ID()); err == nil || !strings.Contains(err.Error(), "another conversation") {
		t.Fatal("second conversation bound to workspace", err)
	}
	saved, err := w.manager.Get(ctx, w.project, r.ID)
	if err != nil || len(saved.Sessions) != 1 || saved.Sessions[0].SessionID != owner {
		t.Fatalf("bindings changed: %+v %v", saved, err)
	}
}

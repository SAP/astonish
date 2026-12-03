package launcher

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui/backend"
	adksession "google.golang.org/adk/session"
)

func TestCodeWorkspaceCompactedRootDestination(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
	cfg := &CodeConfig{WorkingDir: dir, Workspace: backend.WorkspaceIndependent}
	w, err := resolveCodeWorkspace(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	storage, err := codeSessionsDir(&config.AppConfig{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := persistentsession.NewFileStore(storage)
	if err != nil {
		t.Fatal(err)
	}
	root, err := store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: w.owner})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: w.owner, State: map[string]any{persistentsession.StateKeyParentID: root.Session.ID()}})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.manager.BindSession(ctx, w.project, w.record.ID, gitutil.SessionBinding{SessionID: child.Session.ID(), UserID: w.owner, AppName: codeAppName}); err != nil {
		t.Fatal(err)
	}
	w.close()
	current, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	b := &localAgentBackend{workspace: current, workingDir: dir, userID: current.owner, fileStore: store, sessionSvc: store}
	list, err := b.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].WorkspaceMode != backend.WorkspaceIndependent || list[0].WorkspaceID != w.record.ID || list[0].WorkspacePath != cfg.WorkingDir {
		t.Fatalf("compacted root must be listed as workspace: %+v", list)
	}
	req, err := b.PrepareWorkspaceLaunch(ctx, backend.WorkspaceLaunchRequest{Mode: backend.WorkspaceCurrent, WorkingDir: dir, SessionID: root.Session.ID()})
	if err != nil || req.WorkingDir != cfg.WorkingDir || req.WorkspaceID != w.record.ID {
		t.Fatalf("wrong handoff: %+v %v", req, err)
	}
	_, err = b.ResumeSession(ctx, root.Session.ID())
	var handoff *backend.WorkspaceHandoffError
	if !errors.As(err, &handoff) || handoff.Request.WorkingDir != cfg.WorkingDir {
		t.Fatalf("wrong resume: %v", err)
	}
	resume := &CodeConfig{WorkingDir: dir, SessionID: root.Session.ID()}
	reopened, err := resolveCodeWorkspace(ctx, resume)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	if reopened.record == nil || reopened.record.ID != w.record.ID || resume.WorkingDir != cfg.WorkingDir {
		t.Fatalf("wrong startup destination: %+v", resume)
	}
}

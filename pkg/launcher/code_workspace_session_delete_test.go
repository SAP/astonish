package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui/backend"
	adksession "google.golang.org/adk/session"
)

func TestCodeSessionDeletionWorkspace(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "dedicated", true: "shared"}[shared], func(t *testing.T) {
			dir := workspaceLaunchRepo(t)
			ctx := context.Background()
			cfg := &CodeConfig{WorkingDir: dir, Workspace: backend.WorkspaceIndependent}
			w, err := resolveCodeWorkspace(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer w.close()
			b := newFileStoreBackend(t, filepath.Join(t.TempDir(), "sessions"), w.owner)
			b.checkpoints, err = persistentsession.NewCheckpointStore(b.fileStore.BaseDir())
			if err != nil {
				t.Fatal(err)
			}
			b.workspace, b.workingDir = w, cfg.WorkingDir
			id := seedSession(t, b, "Delete workspace")
			if err := b.bindCodeWorkspaceSession(ctx, id); err != nil {
				t.Fatal(err)
			}
			child, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: w.owner, State: map[string]any{persistentsession.StateKeyParentID: id}})
			if err != nil {
				t.Fatal(err)
			}
			if err := b.bindCodeWorkspaceSession(ctx, child.Session.ID()); err != nil {
				t.Fatal(err)
			}
			grandchild, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: w.owner, State: map[string]any{persistentsession.StateKeyParentID: child.Session.ID()}})
			if err != nil {
				t.Fatal(err)
			}
			if err := b.bindCodeWorkspaceSession(ctx, grandchild.Session.ID()); err != nil {
				t.Fatal(err)
			}
			var other string
			if shared {
				other = seedSession(t, b, "Keep workspace")
				if err := b.bindCodeWorkspaceSession(ctx, other); err != nil {
					t.Fatal(err)
				}
			}
			root := w.record.Root
			if err := os.WriteFile(filepath.Join(root, "file"), []byte("dirty"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := b.checkpoints.Capture(id, 1, filepath.Join(root, "file")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(b.planFilePath(id), []byte("plan"), 0600); err != nil {
				t.Fatal(err)
			}
			w.close()
			current, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			b.workspace, b.workingDir, b.userID = current, dir, current.owner
			if err := b.DeleteSession(ctx, id); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(b.fileStore.BaseDir(), "checkpoints", id)); !os.IsNotExist(err) {
				t.Fatalf("checkpoints retained: %v", err)
			}
			for _, sid := range []string{id, child.Session.ID(), grandchild.Session.ID()} {
				meta, _ := b.fileStore.GetSessionMeta(sid)
				if meta != nil {
					t.Fatalf("session retained %s: %+v", sid, meta)
				}
				if _, err := os.Stat(filepath.Join(b.fileStore.BaseDir(), codeAppName, w.owner, sid+".jsonl")); !os.IsNotExist(err) {
					t.Fatalf("transcript retained: %v", err)
				}
				if _, err := os.Stat(filepath.Join(b.fileStore.BaseDir(), codeAppName, w.owner, sid+".PLAN.md")); !os.IsNotExist(err) {
					t.Fatalf("plan retained: %v", err)
				}
			}
			if shared {
				if _, err := os.Stat(root); err != nil {
					t.Fatal("shared workspace removed", err)
				}
				if err := b.DeleteSession(ctx, other); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Fatalf("workspace retained: %v", err)
			}
			records, err := current.manager.List(ctx, current.project)
			if err != nil || len(records) != 0 {
				t.Fatalf("bindings retained: %+v %v", records, err)
			}
			if workspaceLaunchGit(t, dir, "status", "--porcelain") != "" {
				t.Fatal("original modified")
			}
		})
	}
}

// Deleting a sole-owner session with keepWorkspace=true removes the transcript
// but retains the workspace checkout and its registry record (now an orphan).
func TestCodeSessionDeletionKeepWorkspace(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
	cfg := &CodeConfig{WorkingDir: dir, Workspace: backend.WorkspaceIndependent}
	w, err := resolveCodeWorkspace(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	b := newFileStoreBackend(t, filepath.Join(t.TempDir(), "sessions"), w.owner)
	b.checkpoints, err = persistentsession.NewCheckpointStore(b.fileStore.BaseDir())
	if err != nil {
		t.Fatal(err)
	}
	b.workspace, b.workingDir = w, cfg.WorkingDir
	id := seedSession(t, b, "Keep workspace on delete")
	if err := b.bindCodeWorkspaceSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	root := w.record.Root
	w.close()
	current, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	b.workspace, b.workingDir, b.userID = current, dir, current.owner
	if err := b.DeleteCodeSession(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	// Transcript is gone.
	if meta, _ := b.fileStore.GetSessionMeta(id); meta != nil {
		t.Fatalf("transcript retained: %+v", meta)
	}
	if _, err := os.Stat(filepath.Join(b.fileStore.BaseDir(), codeAppName, w.owner, id+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("transcript file retained: %v", err)
	}
	// Workspace checkout and its registry record survive (the binding stays).
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("workspace removed despite keepWorkspace: %v", err)
	}
	records, err := current.manager.List(ctx, current.project)
	if err != nil || len(records) != 1 {
		t.Fatalf("expected 1 retained workspace record, got %+v %v", records, err)
	}
}

func TestCodeSessionDeletionFailureReopenRetry(t *testing.T) {
	for _, failure := range []string{"transcript", "index"} {
		t.Run(failure, func(t *testing.T) {
			dir := workspaceLaunchRepo(t)
			ctx := context.Background()
			cfg := &CodeConfig{WorkingDir: dir, Workspace: backend.WorkspaceIndependent}
			w, err := resolveCodeWorkspace(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer w.close()
			b := newFileStoreBackend(t, t.TempDir(), w.owner)
			b.workspace, b.workingDir = w, cfg.WorkingDir
			id := seedSession(t, b, "Retry deletion")
			if err := b.bindCodeWorkspaceSession(ctx, id); err != nil {
				t.Fatal(err)
			}
			root, recordID := w.record.Root, w.record.ID
			// Read the durable binding, not the launch-time record snapshot.
			records, err := w.manager.List(ctx, w.project)
			if err != nil || len(records) != 1 {
				t.Fatalf("saved workspace: %+v %v", records, err)
			}
			bindings := append([]gitutil.SessionBinding(nil), records[0].Sessions...)
			workspaceLaunchGit(t, dir, "branch", "keep-retry")
			beforeBranches := workspaceLaunchGit(t, dir, "show-ref", "--heads")
			beforeFiles := workspaceLaunchGit(t, dir, "diff", "HEAD")
			beforeStatus := workspaceLaunchGit(t, dir, "status", "--porcelain")
			w.close()
			current, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer current.close()
			b.workspace, b.workingDir, b.userID = current, dir, current.owner
			transcript := filepath.Join(b.fileStore.BaseDir(), codeAppName, w.owner, id+".jsonl")
			obstruction := transcript
			wantError := "remove session transcript"
			if failure == "index" {
				obstruction = filepath.Join(b.fileStore.BaseDir(), "index.json.lock")
				wantError = "delete saved session"
			}
			if err := os.Remove(obstruction); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := os.Mkdir(obstruction, 0700); err != nil {
				t.Fatal(err)
			}
			blocker := filepath.Join(obstruction, "blocker")
			if err := os.WriteFile(blocker, []byte("prevent removal"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := b.DeleteSession(ctx, id); err == nil || !strings.Contains(err.Error(), wantError) {
				t.Fatalf("expected %s failure, got %v", failure, err)
			}
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Fatalf("workspace not removed: %v", err)
			}
			current.close()
			fresh, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer fresh.close()
			store, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
			if err != nil {
				t.Fatal(err)
			}
			reopened := &localAgentBackend{workspace: fresh, workingDir: dir, userID: fresh.owner, fileStore: store, sessionSvc: store}
			metas, err := reopened.projectSessionMetas(ctx)
			if err != nil || len(metas) != 1 || metas[0].ID != id || metas[0].UserID != w.owner {
				t.Fatalf("failed deletion lost project discovery after reopen: %+v %v", metas, err)
			}
			records, err = fresh.manager.List(ctx, fresh.project)
			if err != nil || len(records) != 1 || records[0].ID != recordID || records[0].State != gitutil.WorkspaceRemoved || !reflect.DeepEqual(records[0].Sessions, bindings) {
				t.Fatalf("removed tombstone/exact bindings lost: %+v %v; want %+v", records, err, bindings)
			}
			if err := os.Remove(blocker); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(obstruction); err != nil {
				t.Fatal(err)
			}
			if err := reopened.DeleteSession(ctx, id); err != nil {
				t.Fatalf("retry failed: %v", err)
			}
			metas, err = reopened.projectSessionMetas(ctx)
			if err != nil || len(metas) != 0 {
				t.Fatalf("session retained after retry: %+v %v", metas, err)
			}
			records, err = fresh.manager.List(ctx, fresh.project)
			if err != nil || len(records) != 0 {
				t.Fatalf("workspace bindings retained after retry: %+v %v", records, err)
			}
			if _, err := os.Stat(transcript); !os.IsNotExist(err) {
				t.Fatalf("transcript retained: %v", err)
			}
			if got := workspaceLaunchGit(t, dir, "show-ref", "--heads"); got != beforeBranches {
				t.Fatalf("original branches changed: %s -> %s", beforeBranches, got)
			}
			if workspaceLaunchGit(t, dir, "diff", "HEAD") != beforeFiles || workspaceLaunchGit(t, dir, "status", "--porcelain") != beforeStatus {
				t.Fatal("original files/index changed")
			}
		})
	}
}

func TestCodeSessionDeletionActiveAndBusy(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
	cfg := &CodeConfig{WorkingDir: dir, Workspace: backend.WorkspaceIndependent}
	w, err := resolveCodeWorkspace(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	b := newFileStoreBackend(t, t.TempDir(), w.owner)
	b.workspace, b.workingDir = w, cfg.WorkingDir
	id := seedSession(t, b, "Active")
	if err := b.bindCodeWorkspaceSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	var handoff *backend.WorkspaceHandoffError
	if err := b.DeleteSession(ctx, id); !errors.As(err, &handoff) || handoff.Request.DeleteSessionID != id || handoff.Request.WorkingDir != w.project.OriginalRoot {
		t.Fatalf("active deletion handoff: %v", err)
	}
	if _, err := os.Stat(w.record.Root); err != nil {
		t.Fatal("removed before shutdown", err)
	}
	current, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	b.workspace, b.userID, b.workingDir = current, current.owner, dir
	if err := b.DeleteSession(ctx, id); !errors.Is(err, gitutil.ErrWorkspaceBusy) {
		t.Fatalf("busy deletion: %v", err)
	}
	meta, err := b.fileStore.GetSessionMeta(id)
	if err != nil || meta == nil {
		t.Fatal("failed cleanup lost retry session")
	}
	w.close()
	if err := b.DeleteSession(ctx, id); err != nil {
		t.Fatal(err)
	}
}

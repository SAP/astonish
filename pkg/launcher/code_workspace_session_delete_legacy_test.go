package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/store"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

func seedDeletionLegacy(t *testing.T, b *localAgentBackend, parent, user string) string {
	t.Helper()
	id := "legacy-delete-child"
	capture, err := json.Marshal(agent.DelegationHandoff{Version: agent.DelegationHandoffVersion, ParentSessionID: parent, ChildSessionID: id, Name: "legacy delegate", Attempt: 1, BatchID: "batch", TaskID: "task", Plan: agent.DelegationPlanContext{Status: agent.DelegationPlanMissing}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := b.fileStore.Create(context.Background(), &adksession.CreateRequest{AppName: "astonish", UserID: user, SessionID: id, State: map[string]any{persistentsession.StateKeyParentID: parent}})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.fileStore.AppendEvent(context.Background(), resp.Session, &adksession.Event{Actions: adksession.EventActions{StateDelta: map[string]any{agent.DelegationHandoffStateKey: string(capture)}}}); err != nil {
		t.Fatal(err)
	}
	if err := b.fileStore.SetSessionTitle(context.Background(), id, "legacy delegate"); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestCodeSessionDeletionLegacyLineage(t *testing.T) {
	for _, mode := range []string{"owner", "system", "compacted", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			b := newFileStoreBackend(t, t.TempDir(), "owner")
			root := seedSession(t, b, "delete legacy tree")
			user, parent := b.userID, root
			if mode == "system" {
				user = store.SystemUserID
			}
			if mode == "rollback" {
				parent = "original-parent"
			}
			child := seedDeletionLegacy(t, b, parent, user)
			if mode == "rollback" {
				if err := b.fileStore.Index().Update(child, func(m *persistentsession.SessionMeta) { m.ParentID = root; m.RollbackParentID = parent }); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "compacted" {
				for range 2 {
					if _, err := b.fileStore.ArchiveAndReplaceEvents("astonish", user, child, persistentsession.ContentsToSessionEvents([]*genai.Content{genai.NewContentFromText("summary", "model")})); err != nil {
						t.Fatal(err)
					}
				}
			}
			metas, err := b.fileStore.Index().Load()
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
			if err != nil {
				t.Fatal(err)
			}
			b.fileStore, b.sessionSvc = reopened, reopened
			if err := b.DeleteSession(ctx, root); err != nil {
				t.Fatal(err)
			}
			for _, meta := range metas.Sessions {
				if got, _ := b.fileStore.GetSessionMeta(meta.ID); got != nil {
					t.Fatalf("retained %s", meta.ID)
				}
				if _, err := os.Stat(filepath.Join(b.fileStore.BaseDir(), meta.AppName, meta.UserID, meta.ID+".jsonl")); !os.IsNotExist(err) {
					t.Fatalf("retained transcript %s: %v", meta.ID, err)
				}
			}
		})
	}
}

func TestCodeSessionDeletionLegacyUnproven(t *testing.T) {
	for _, mode := range []string{"missing", "spoof-parent", "foreign-user", "foreign-grandchild"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			b := newFileStoreBackend(t, t.TempDir(), "owner")
			root := seedSession(t, b, "keep")
			parent, user := root, b.userID
			if mode == "spoof-parent" {
				parent = "wrong-parent"
			}
			if mode == "foreign-user" {
				user = "foreign"
			}
			child := seedDeletionLegacy(t, b, parent, user)
			if mode == "spoof-parent" {
				if err := b.fileStore.Index().Update(child, func(m *persistentsession.SessionMeta) { m.ParentID = root }); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "missing" {
				if err := os.WriteFile(filepath.Join(b.fileStore.BaseDir(), "astonish", user, child+".jsonl"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				reopened, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
				if err != nil {
					t.Fatal(err)
				}
				b.fileStore, b.sessionSvc = reopened, reopened
			}
			if mode == "foreign-grandchild" {
				if _, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: "other", UserID: user, State: map[string]any{persistentsession.StateKeyParentID: child}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.DeleteSession(ctx, root); err == nil {
				t.Fatal("unproven tree accepted")
			}
			for _, id := range []string{root, child} {
				if got, _ := b.fileStore.GetSessionMeta(id); got == nil {
					t.Fatalf("deleted %s on rejection", id)
				}
			}
		})
	}
}

func TestCodeSessionDeletionLegacyDurableRetry(t *testing.T) {
	for _, mode := range []string{"partial-index", "partial-transcript", "rollback-tamper", "missing-proof", "proof-identity"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			dir := workspaceLaunchRepo(t)
			w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer w.close()
			b := newFileStoreBackend(t, t.TempDir(), w.owner)
			b.workspace, b.workingDir = w, dir
			root := seedSession(t, b, "retry")
			child := seedDeletionLegacy(t, b, root, store.SystemUserID)
			archive, err := b.fileStore.ArchiveAndReplaceEvents("astonish", store.SystemUserID, child, persistentsession.ContentsToSessionEvents([]*genai.Content{genai.NewContentFromText("summary", "model")}))
			if err != nil {
				t.Fatal(err)
			}
			injected := errors.New("partial index failure")
			b.sessionSvc = deletionFailureService{Service: b.fileStore, after: func(req *adksession.DeleteRequest) error {
				if req.SessionID == child {
					return injected
				}
				return nil
			}}
			transcript := filepath.Join(b.fileStore.BaseDir(), "astonish", store.SystemUserID, child+".jsonl")
			var saved []byte
			if mode == "partial-transcript" {
				saved, err = os.ReadFile(transcript)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(transcript); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(transcript, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(transcript, "block"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = b.DeleteSession(ctx, root)
			if mode == "partial-transcript" {
				if err == nil {
					t.Fatal("expected transcript failure")
				}
				if err := os.Remove(filepath.Join(transcript, "block")); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(transcript); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(transcript, saved, 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if !errors.Is(err, injected) {
					t.Fatalf("expected partial failure: %v", err)
				}
				if got, _ := b.fileStore.GetSessionMeta(child); got != nil {
					t.Fatal("child index not removed")
				}
			}
			if mode == "rollback-tamper" {
				if err := b.fileStore.Index().Update(archive, func(m *persistentsession.SessionMeta) { m.RollbackParentID = "spoof" }); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "missing-proof" || mode == "proof-identity" {
				data, err := os.ReadFile(b.deletionIntentPath(root))
				if err != nil {
					t.Fatal(err)
				}
				var doc map[string]any
				if err := json.Unmarshal(data, &doc); err != nil {
					t.Fatal(err)
				}
				if mode == "missing-proof" {
					delete(doc, "legacy_delegations")
				} else {
					proofs := doc["legacy_delegations"].([]any)
					proof := proofs[0].(map[string]any)
					members := proof["sessions"].([]any)
					members[0].(map[string]any)["userId"] = "spoof"
				}
				data, err = json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(b.deletionIntentPath(root), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			reopened, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
			if err != nil {
				t.Fatal(err)
			}
			freshW, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer freshW.close()
			fresh := &localAgentBackend{workspace: freshW, workingDir: dir, userID: freshW.owner, fileStore: reopened, sessionSvc: reopened}
			err = fresh.DeleteSession(ctx, root)
			if mode != "partial-index" && mode != "partial-transcript" {
				if err == nil {
					t.Fatal("tampered retry accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(fresh.deletionIntentPath(root)); !os.IsNotExist(err) {
				t.Fatalf("intent retained: %v", err)
			}
			for _, id := range []string{root, archive, child} {
				if got, _ := reopened.GetSessionMeta(id); got != nil {
					t.Fatalf("retained %s", id)
				}
			}
		})
	}
}

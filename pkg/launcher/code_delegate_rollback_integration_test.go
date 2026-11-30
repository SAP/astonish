package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tui/events"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

func TestCodeDelegateRollbackIntegration(t *testing.T) {
	for _, mode := range []string{"current", "compacted", "chat"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			b := newFileStoreBackend(t, t.TempDir(), "delegate-owner")
			b.workingDir = t.TempDir()
			app := codeAppName
			if mode == "chat" {
				app = "astonish"
			}
			parent, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: app, UserID: b.userID})
			if err != nil {
				t.Fatal(err)
			}
			sid := parent.Session.ID()
			b.sessionID = sid
			for i := 0; i < 8; i++ {
				seedUserEvent(t, b.fileStore, parent.Session, "event", strings.Repeat("x", 200))
			}
			mgr := agent.NewSubAgentManager(agent.SubAgentConfig{})
			runtime, err := NewScopedChatRuntime(ctx, ChatRuntimeDependencies{Config: &ChatFactoryConfig{AppConfig: &config.AppConfig{}, CodeMode: mode != "chat", AutoApprove: true, WorkspaceDir: b.workingDir}, LLM: &botFactoryTestModel{}, Sessions: b.fileStore, Catalog: &ChatCatalog{SubAgentManager: mgr}}, ChatRuntimeHooks{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(runtime.Cleanup)
			b.result = runtime
			ctx = store.WithUserID(ctx, b.userID)
			var handoff *agent.DelegationHandoffInput
			if mode == "compacted" {
				var handoffErr error
				handoff, handoffErr = agent.CaptureDelegationPlan(ctx).ForTask("Return a short result.", "", "")
				if handoffErr != nil {
					t.Fatal(handoffErr)
				}
			}
			result := mgr.RunTask(ctx, agent.SubAgentTask{Name: "rollback delegate", Description: "Return a short result.", ParentID: sid, Handoff: handoff})
			if result.Status != "success" {
				t.Fatalf("delegate failed: %+v", result)
			}
			meta, err := b.fileStore.GetSessionMeta(result.ChildSessionID)
			if err != nil || meta.AppName != app || meta.UserID != b.userID || meta.ParentID != sid {
				t.Fatalf("delegate identity: %+v %v", meta, err)
			}
			if mode != "chat" {
				reopened := newFileStoreBackend(t, b.fileStore.BaseDir(), b.userID)
				history, resumeErr := reopened.ResumeSession(ctx, sid)
				if resumeErr != nil || reopened.sessionID != sid || len(history) != 8 || history[0].Text != strings.Repeat("x", 200) {
					t.Fatalf("completed delegation diverted parent resume: session=%s history=%+v err=%v", reopened.sessionID, history, resumeErr)
				}
				if chain := reopened.fileStore.AncestorChain(result.ChildSessionID); len(chain) != 1 || chain[0] != result.ChildSessionID {
					t.Fatalf("delegation was treated as compaction: %v", chain)
				}
				bad := mgr.RunTask(store.WithUserID(ctx, "foreign-owner"), agent.SubAgentTask{Name: "foreign", ParentID: sid})
				if bad.Status == "success" {
					t.Fatal("foreign parent owner accepted")
				}
				bad = mgr.RunTask(ctx, agent.SubAgentTask{Name: "override", ParentID: sid, SessionState: map[string]any{persistentsession.StateKeyParentID: "foreign-parent"}})
				if bad.Status == "success" {
					t.Fatal("parent state override accepted")
				}
			}
			if mode == "chat" {
				return
			}
			owner := sid
			if mode == "compacted" {
				comp := persistentsession.NewCompactor(100)
				comp.PreserveRecent = 2
				runtime.ChatAgent.Compactor = comp
				if out := b.compactToChild(ctx, sid, true); !out.Did {
					t.Fatalf("compaction: %+v", out)
				}
				owner = b.fileStore.AncestorChain(sid)[0]
			}
			if _, err := b.RollbackTo(ctx, owner+":1"); err != nil {
				t.Fatal(err)
			}
			if meta, _ := b.fileStore.GetSessionMeta(result.ChildSessionID); meta != nil {
				t.Fatal("delegate survived rollback")
			}
		})
	}
}

func TestCodeRollbackLegacyDelegatePreservation(t *testing.T) {
	for _, mode := range []string{"current", "ancestor", "delegate-compacted", "retry", "repeat-retry", "foreign-user", "unproven"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			b := newFileStoreBackend(t, t.TempDir(), "legacy-owner")
			owner := seedSession(t, b, "owner")
			parent := owner
			if mode != "current" {
				child, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID, State: map[string]any{persistentsession.StateKeyParentID: owner}})
				if err != nil {
					t.Fatal(err)
				}
				parent = child.Session.ID()
			}
			b.sessionID = parent
			uid := b.userID
			if mode == "foreign-user" {
				uid = "foreign"
			}
			state := map[string]any{persistentsession.StateKeyParentID: parent, "batch_id": "legacy-batch", "task_id": "legacy-task", "child_session_id": "legacy-child", "attempt": 1}
			if mode == "unproven" {
				delete(state, "task_id")
			}
			var legacy *adksession.CreateResponse
			var err error
			if mode == "unproven" || mode == "foreign-user" {
				legacy, err = b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: "astonish", UserID: uid, SessionID: "legacy-child", State: state})
			} else {
				// Reproduce the old Code assembly: shared Chat app identity, exact
				// Code parent and durable public-delegate handoff.
				mgr := agent.NewSubAgentManager(agent.SubAgentConfig{})
				runtime, buildErr := NewScopedChatRuntime(ctx, ChatRuntimeDependencies{Config: &ChatFactoryConfig{AppConfig: &config.AppConfig{}, AutoApprove: true}, LLM: &botFactoryTestModel{}, Sessions: b.fileStore, Catalog: &ChatCatalog{SubAgentManager: mgr}}, ChatRuntimeHooks{})
				if buildErr != nil {
					t.Fatal(buildErr)
				}
				t.Cleanup(runtime.Cleanup)
				handoff, handoffErr := agent.CaptureDelegationPlan(ctx).ForTask("Return legacy result.", "", "")
				if handoffErr != nil {
					t.Fatal(handoffErr)
				}
				result := mgr.RunTask(store.WithUserID(ctx, uid), agent.SubAgentTask{BatchID: "legacy-batch", TaskID: "legacy-task", ChildSessionID: "legacy-child", Name: "legacy delegate", Description: "Return legacy result.", ParentID: parent, Handoff: handoff})
				if result.Status != "success" {
					t.Fatalf("legacy delegate: %+v", result)
				}
				resp, getErr := b.fileStore.Get(ctx, &adksession.GetRequest{AppName: "astonish", UserID: uid, SessionID: "legacy-child"})
				err = getErr
				if resp != nil {
					legacy = &adksession.CreateResponse{Session: resp.Session}
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			seedUserEvent(t, b.fileStore, legacy.Session, "legacy-event", "keep legacy history")
			var archives []string
			archiveData := map[string]string{}
			if mode == "delegate-compacted" {
				for range 2 {
					archive, archiveErr := b.fileStore.ArchiveAndReplaceEvents("astonish", uid, "legacy-child", persistentsession.ContentsToSessionEvents([]*genai.Content{genai.NewContentFromText("delegate summary", "model")}))
					if archiveErr != nil {
						t.Fatal(archiveErr)
					}
					archives = append(archives, archive)
					data, readErr := os.ReadFile(filepath.Join(b.fileStore.BaseDir(), "astonish", uid, archive+".jsonl"))
					if readErr != nil {
						t.Fatal(readErr)
					}
					archiveData[archive] = string(data)
				}
			}
			foreignChild, foreignErr := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: "foreign-app", UserID: "foreign-owner", SessionID: "foreign-grandchild", State: map[string]any{persistentsession.StateKeyParentID: "legacy-child"}})
			if foreignErr != nil {
				t.Fatal(foreignErr)
			}
			seedUserEvent(t, b.fileStore, foreignChild.Session, "foreign-event", "foreign retained")
			foreignBefore, foreignErr := b.fileStore.GetSessionMeta("foreign-grandchild")
			if foreignErr != nil {
				t.Fatal(foreignErr)
			}
			foreignPath := filepath.Join(b.fileStore.BaseDir(), "foreign-app", "foreign-owner", "foreign-grandchild.jsonl")
			foreignData, foreignErr := os.ReadFile(foreignPath)
			if foreignErr != nil {
				t.Fatal(foreignErr)
			}
			reopen, reopenErr := persistentsession.NewFileStore(b.fileStore.BaseDir())
			if reopenErr != nil {
				t.Fatal(reopenErr)
			}
			b.fileStore, b.sessionSvc = reopen, reopen
			path := filepath.Join(b.fileStore.BaseDir(), "astonish", uid, "legacy-child.jsonl")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			indexBefore, err := b.fileStore.Index().Load()
			if err != nil {
				t.Fatal(err)
			}
			priorOwner := owner
			if mode == "repeat-retry" {
				// Preserve P -> O once, then compact O to archive A. The second
				// journal captures O, while the immutable handoff still captures P.
				if _, err := b.RollbackTo(ctx, owner+":0"); err != nil {
					t.Fatal(err)
				}
				first, err := b.fileStore.GetSessionMeta("legacy-child")
				if err != nil || first.ParentID != owner || first.RollbackParentID != parent {
					t.Fatalf("first preservation: %+v %v", first, err)
				}
				resp, err := b.fileStore.Get(ctx, &adksession.GetRequest{AppName: codeAppName, UserID: uid, SessionID: owner})
				if err != nil {
					t.Fatal(err)
				}
				seedUserEvent(t, b.fileStore, resp.Session, "second-cycle", "compact the retained owner")
				archive, err := b.fileStore.ArchiveAndReplaceEvents(codeAppName, uid, owner, persistentsession.ContentsToSessionEvents([]*genai.Content{genai.NewContentFromText("owner summary", "model")}))
				if err != nil {
					t.Fatal(err)
				}
				b.sessionID, owner = owner, archive
			}
			if mode == "retry" || mode == "repeat-retry" {
				injected := errors.New("injected after reparent and delete")
				b.sessionSvc = &rollbackFailService{Service: b.fileStore, afterDelete: func() error { return injected }}
				if _, failure := b.RollbackTo(ctx, owner+":0"); !errors.Is(failure, injected) {
					t.Fatalf("failure not injected: %v", failure)
				}
				if mode == "repeat-retry" {
					moved, err := b.fileStore.GetSessionMeta("legacy-child")
					if err != nil || moved.ParentID != owner || moved.RollbackParentID != parent {
						t.Fatalf("second preservation: %+v %v", moved, err)
					}
					data, err := os.ReadFile(filepath.Join(b.fileStore.BaseDir(), "rollback-"+owner+".json"))
					if err != nil {
						t.Fatal(err)
					}
					var intent codeRollbackIntent
					if err := json.Unmarshal(data, &intent); err != nil {
						t.Fatal(err)
					}
					if len(intent.Preserved) != 1 || intent.Preserved[0].ParentID != priorOwner || intent.Preserved[0].RollbackParentID != parent {
						t.Fatalf("journal lost pre-move edge or original capture: %+v", intent.Preserved)
					}
				}
				reopened, reopenErr := persistentsession.NewFileStore(b.fileStore.BaseDir())
				if reopenErr != nil {
					t.Fatal(reopenErr)
				}
				b.fileStore, b.sessionSvc = reopened, reopened
				if _, resumeErr := b.ResumeSession(ctx, owner); resumeErr != nil {
					t.Fatal(resumeErr)
				}
				if mode == "repeat-retry" {
					original, err := b.fileStore.GetSessionMeta("legacy-child")
					if err != nil {
						t.Fatal(err)
					}
					for _, mutation := range []func(*persistentsession.SessionMeta){
						func(m *persistentsession.SessionMeta) { m.ParentID = "unrelated-parent" },
						func(m *persistentsession.SessionMeta) { m.RollbackParentID = priorOwner },
						func(m *persistentsession.SessionMeta) { m.UserID = "foreign-owner" },
					} {
						if err := b.fileStore.Index().Update(original.ID, mutation); err != nil {
							t.Fatal(err)
						}
						before, err := b.fileStore.Index().Load()
						if err != nil {
							t.Fatal(err)
						}
						if _, err := b.RollbackTo(ctx, owner+":0"); !errors.Is(err, gitutil.ErrWorkspaceOwnership) {
							t.Fatalf("retry accepted changed edge, provenance or owner: %v", err)
						}
						after, err := b.fileStore.Index().Load()
						if err != nil || !reflect.DeepEqual(before, after) {
							t.Fatalf("rejected retry mutated metadata: %v", err)
						}
						if err := b.fileStore.Index().Update(original.ID, func(m *persistentsession.SessionMeta) { *m = *original }); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			_, err = b.RollbackTo(ctx, owner+":0")
			if mode == "foreign-user" || mode == "unproven" {
				if !errors.Is(err, gitutil.ErrWorkspaceOwnership) {
					t.Fatalf("untrusted child accepted: %v", err)
				}
				after, _ := b.fileStore.Index().Load()
				if !reflect.DeepEqual(indexBefore, after) {
					t.Fatal("foreign metadata changed")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				rootID := "legacy-child"
				if len(archives) > 0 {
					rootID = archives[0]
				}
				meta, err := b.fileStore.GetSessionMeta(rootID)
				if err != nil || meta.ParentID != owner {
					t.Fatalf("legacy not preserved under retained owner: %+v %v", meta, err)
				}
				reopened, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := reopened.Get(ctx, &adksession.GetRequest{AppName: "astonish", UserID: uid, SessionID: "legacy-child"}); err != nil {
					t.Fatal(err)
				}
				b.fileStore, b.sessionSvc, b.sessionID = reopened, reopened, owner
				rows, detailErr := b.LoadDelegationDetail(ctx, events.DelegationTaskState{ChildSessionID: "legacy-child", Name: "legacy delegate", BatchID: "legacy-batch", TaskID: "legacy-task", Attempt: 1})
				if detailErr != nil || len(rows) < 2 || rows[0].Text == "" {
					t.Fatalf("preserved delegation detail lost: %+v %v", rows, detailErr)
				}
				if mode == "delegate-compacted" {
					var originalResult, compactedSummary bool
					for _, row := range rows {
						originalResult = originalResult || row.Text == "controlled result"
						compactedSummary = compactedSummary || row.Text == "delegate summary"
					}
					if !originalResult || !compactedSummary {
						t.Fatalf("detail did not replay both archived and current history: %+v", rows)
					}
				}
				if parent != owner {
					original := *meta
					if err := b.fileStore.Index().Update(rootID, func(m *persistentsession.SessionMeta) { m.RollbackParentID = "unrelated" }); err != nil {
						t.Fatal(err)
					}
					if _, err := b.LoadDelegationDetail(ctx, events.DelegationTaskState{ChildSessionID: "legacy-child", Name: "legacy delegate"}); err == nil {
						t.Fatal("unproven reparent provenance accepted")
					}
					if err := b.fileStore.Index().Update(rootID, func(m *persistentsession.SessionMeta) { *m = original }); err != nil {
						t.Fatal(err)
					}
				}
				for _, archive := range archives {
					data, readErr := os.ReadFile(filepath.Join(b.fileStore.BaseDir(), "astonish", uid, archive+".jsonl"))
					if readErr != nil || string(data) != archiveData[archive] {
						t.Fatalf("archive mutated: %s %v", archive, readErr)
					}
				}
			}
			foreignAfter, foreignErr := b.fileStore.GetSessionMeta("foreign-grandchild")
			if foreignErr != nil || !reflect.DeepEqual(foreignBefore, foreignAfter) {
				t.Fatalf("foreign subtree metadata mutated: %+v %v", foreignAfter, foreignErr)
			}
			foreignAfterData, foreignErr := os.ReadFile(foreignPath)
			if foreignErr != nil || string(foreignAfterData) != string(foreignData) {
				t.Fatalf("foreign subtree data mutated: %v", foreignErr)
			}
			after, readErr := os.ReadFile(path)
			if readErr != nil || string(after) != string(before) {
				t.Fatalf("legacy data changed: %v", readErr)
			}
		})
	}
}

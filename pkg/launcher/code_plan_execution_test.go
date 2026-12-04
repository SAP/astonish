package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	adkmodel "google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/pathscope"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/SAP/astonish/pkg/tui"
	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
)

func TestCodeThemeValidationBeforeStartup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	before, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []tui.CodeThemeID{"unknown"} {
		err := RunCodeTUI(context.Background(), &CodeConfig{ThemeID: name, Provider: "missing-provider", WorkingDir: filepath.Join(home, "missing")})
		if err == nil || !strings.Contains(err.Error(), "available: blue-gray") {
			t.Fatalf("validation did not precede setup: %v", err)
		}
	}
	after, _ := os.Getwd()
	if before != after {
		t.Fatal("invalid theme changed cwd")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("invalid theme wrote settings: %v %v", entries, err)
	}
}

func TestCodeFolderApprovalPreflightPreservesPending(t *testing.T) {
	ctx := context.Background()
	b, _ := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
	p := b.result.ChatAgent.GetOrCreateAuthPolicy(b.sessionID)
	req := &agent.PendingAuthorization{Kind: "folder", Tool: "read_file", Paths: []string{"/outside"}, Options: agent.FolderApprovalOptions()}
	p.SetPending(req)
	fail := true
	p.ConfigureCodeSessionFolders(agent.CodeSessionFolderSettings{}, func(agent.CodeSessionFolderSettings) error {
		if fail {
			return fmt.Errorf("disk full")
		}
		return nil
	})
	for _, id := range []string{"other", b.sessionID} {
		if err := b.PrepareCodeFolderApproval(ctx, id, req.Tool, req.Paths, req.Options[2]); err == nil {
			t.Fatal("failed/stale preflight granted")
		}
		if p.Pending() == nil || p.CodeSessionFolders().AllFolders {
			t.Fatal("failed preflight changed pending/grant")
		}
	}
	fail = false
	if err := b.PrepareCodeFolderApproval(ctx, b.sessionID, req.Tool, req.Paths, req.Options[2]); err != nil {
		t.Fatal(err)
	}
	if !p.CodeSessionFolders().AllFolders || p.Pending() == nil {
		t.Fatal("preflight consumed response route")
	}
	if p.AllToolsAllowedForSession() {
		t.Fatal("folder consent enabled tools")
	}
	p.ClearPending()
	b.subAgentAuthPending = true
	b.subAgentAuthRequest = req
	if err := b.PrepareCodeFolderApproval(ctx, b.sessionID, req.Tool, req.Paths, req.Options[2]); err != nil {
		t.Fatal(err)
	}
}

func TestCodePlanPermissionReenableAcceptance(t *testing.T) {
	ctx := context.Background()
	b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
	codePlanAnnounce(t, b, m, false)
	s := codePlanSnapshot(t, b)
	if err := b.ReenableCodePlanFullAccess(ctx, b.sessionID, s.PlanID, s.Revision); err == nil {
		t.Fatal("enabled unapproved plan")
	}
	r, err := b.localPlanRuntime(ctx, b.sessionID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.ApproveCodeExecution(s.PlanID, s.Revision, agent.CodePlanReviewEachPhase); err != nil {
		t.Fatal(err)
	}
	s = r.Snapshot()
	for _, bad := range []struct {
		session, plan string
		rev           int64
	}{{"other", s.PlanID, s.Revision}, {b.sessionID, "other", s.Revision}, {b.sessionID, s.PlanID, s.Revision + 1}} {
		if b.ReenableCodePlanFullAccess(ctx, bad.session, bad.plan, bad.rev) == nil {
			t.Fatal("stale identity enabled")
		}
	}
	lazy := &lazyCodeBackend{inner: b}
	for i := 0; i < 2; i++ {
		if err := lazy.ReenableCodePlanFullAccess(ctx, b.sessionID, s.PlanID, s.Revision); err != nil {
			t.Fatal(err)
		}
		p, err := b.CodePermissions(ctx)
		if err != nil || !p.PlanFullAccess {
			t.Fatalf("projection %+v %v", p, err)
		}
		if got := r.Snapshot(); got.Sequence != s.Sequence || got.Document.CodeExecutionMode != s.Document.CodeExecutionMode {
			t.Fatal("reenable altered plan")
		}
		if err := b.RevokeCodePermission(ctx, backend.CodePermissionPlanFullAccess); err != nil {
			t.Fatal(err)
		}
	}
}

// These acceptance tests replace only the provider. RunTurn, the ADK runner,
// plan tools, shell verification, session store and event bridge are real.
type codeReviewFixtureModel struct {
	execution   *revisionScriptModel
	assess      func(context.Context, *adkmodel.LLMRequest) (*adkmodel.LLMResponse, error)
	assessments int
}

func (m *codeReviewFixtureModel) Name() string { return m.execution.Name() }
func (m *codeReviewFixtureModel) GenerateContent(ctx context.Context, req *adkmodel.LLMRequest, stream bool) iter.Seq2[*adkmodel.LLMResponse, error] {
	if req.Config != nil && req.Config.ResponseMIMEType == "application/json" && req.Config.MaxOutputTokens == 128 {
		return func(yield func(*adkmodel.LLMResponse, error) bool) {
			m.assessments++
			if m.assess != nil {
				r, e := m.assess(ctx, req)
				yield(r, e)
				return
			}
			reply := ""
			for _, p := range req.Contents[len(req.Contents)-1].Parts {
				reply += p.Text
			}
			intent := "retain"
			switch reply {
			case "continue", "Alright, it seems all good, no visible regression, let's start phase 2", "alright, let's continue, all good so far", "Yes, begin phase two now.":
				intent = "advance"
			}
			yield(&adkmodel.LLMResponse{Content: genai.NewContentFromText(`{"intent":"`+intent+`"}`, "model")}, nil)
		}
	}
	return m.execution.GenerateContent(ctx, req, stream)
}

func codePlanAcceptanceBackend(t *testing.T, dir, workspace, id string) (*localAgentBackend, *revisionScriptModel) {
	t.Helper()
	b := newFileStoreBackend(t, dir, "code-execution-owner")
	b.workingDir = workspace
	if err := os.MkdirAll(filepath.Join(workspace, ".codegraph"), 0755); err != nil {
		t.Fatal(err)
	}
	if id == "" {
		id = seedSession(t, b, "implement two verified phases")
	}
	b.sessionID, b.configured = id, true
	m := &revisionScriptModel{}
	announce, err := tools.NewAnnouncePlanTool()
	if err != nil {
		t.Fatal(err)
	}
	update, err := tools.NewUpdatePlanTool()
	if err != nil {
		t.Fatal(err)
	}
	complete, err := tools.NewAnnounceCompletionTool()
	if err != nil {
		t.Fatal(err)
	}
	c := agent.NewChatAgent(&codeReviewFixtureModel{execution: m}, []tool.Tool{announce, update, complete}, nil, b.sessionSvc, &agent.SystemPromptBuilder{CodeMode: true}, false, true)
	b.result = &ChatFactoryResult{ChatAgent: c}
	return b, m
}

// TestCodeSessionFolderPermissionsAcceptance drives real RunTurn folder gates,
// reloads a disk-backed session, compacts, and revokes independently of tools.
func TestCodeSessionFolderPermissionsAcceptance(t *testing.T) {
	t.Cleanup(pathscope.OverrideAlwaysAllowedDirsForTest(nil))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir, workspace := t.TempDir(), t.TempDir()
	b, m := codePlanAcceptanceBackend(t, dir, workspace, "")
	id := b.sessionID
	reads := 0
	wire := func(b *localAgentBackend) {
		c := b.result.ChatAgent
		c.AutoApprove, c.EnforceAuthorization = false, true
		c.SetWorkingDir(workspace)
		reader, err := functiontool.New(functiontool.Config{Name: "read_file", Description: "Read marker"}, func(_ tool.Context, args map[string]any) (map[string]any, error) {
			data, err := os.ReadFile(args["path"].(string))
			reads++
			return map[string]any{"content": string(data)}, err
		})
		if err != nil {
			t.Fatal(err)
		}
		writer, err := functiontool.New(functiontool.Config{Name: "write_file", Description: "Write marker"}, func(_ tool.Context, args map[string]any) (map[string]any, error) {
			return map[string]any{"success": true}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		c.Tools = append(c.Tools, reader, writer)
	}
	wire(b)
	paths := []string{filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("marker"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(b *localAgentBackend, m *revisionScriptModel, name, path, message, wantKind string) {
		t.Helper()
		first := true
		m.next = func(*adkmodel.LLMRequest) *genai.Content {
			if first {
				first = false
				return codePlanCall(name, map[string]any{"path": path, "file_path": path}, m.calls)
			}
			return genai.NewContentFromText("done", "model")
		}
		got := codePlanRun(t, ctx, b, message, backend.TurnOptions{})
		prompted := false
		for _, ev := range got {
			if ev.Kind == events.KindApproval {
				prompted = true
			}
		}
		p := b.result.ChatAgent.GetOrCreateAuthPolicy(b.sessionID).Pending()
		if wantKind == "" {
			if prompted || p != nil {
				t.Fatalf("unexpected prompt: %+v", p)
			}
		} else if !prompted || p == nil || p.Kind != wantKind {
			t.Fatalf("want %s prompt, got %+v", wantKind, p)
		}
	}
	run(b, m, "read_file", paths[0], "read first", "folder")
	run(b, m, "read_file", paths[0], agent.OptAllowAllFoldersSession, "")
	run(b, m, "read_file", paths[1], "read another", "")
	if reads != 2 {
		t.Fatal("folder grant did not execute both reads", reads)
	}
	run(b, m, "write_file", paths[1], "write another", "tool")
	b.result.ChatAgent.GetOrCreateAuthPolicy(id).ClearPending()
	b, m = codePlanAcceptanceBackend(t, dir, workspace, id)
	wire(b)
	if err := b.Open(ctx); err != nil {
		t.Fatal(err)
	}
	run(b, m, "read_file", paths[1], "read after reopening", "")
	snapshot, err := (&lazyCodeBackend{inner: b}).CodePermissions(ctx)
	if err != nil || !snapshot.SessionAllFolders || snapshot.AllToolsSession || snapshot.Generation != 1 {
		t.Fatalf("projection=%+v err=%v", snapshot, err)
	}
	other, otherModel := codePlanAcceptanceBackend(t, dir, workspace, "")
	wire(other)
	run(other, otherModel, "read_file", paths[1], "other session", "folder")
	archive, err := b.fileStore.ArchiveAndReplaceEvents(codeAppName, b.effectiveUserID(), id, contentsToSessionEvents([]*genai.Content{genai.NewContentFromText("compacted", "user")}))
	if err != nil {
		t.Fatal(err)
	}
	archived, _ := codePlanAcceptanceBackend(t, dir, workspace, archive)
	wire(archived)
	if err := archived.Open(ctx); err != nil {
		t.Fatal(err)
	}
	if archived.result.ChatAgent.GetOrCreateAuthPolicy(archive).CodeSessionFolders().AllFolders {
		t.Fatal("archive independently inherited permission")
	}
	b, m = codePlanAcceptanceBackend(t, dir, workspace, id)
	wire(b)
	if _, err := b.ResumeSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	run(b, m, "read_file", paths[0], "read after compaction", "")
	if err := (&lazyCodeBackend{inner: b}).RevokeCodePermission(ctx, backend.CodePermissionSessionAllFolders); err != nil {
		t.Fatal(err)
	}
	if _, err := b.RollbackTo(ctx, id+":0"); err != nil {
		t.Fatal(err)
	}
	b, m = codePlanAcceptanceBackend(t, dir, workspace, id)
	wire(b)
	if err := b.Open(ctx); err != nil {
		t.Fatal(err)
	}
	run(b, m, "read_file", paths[1], "read after rollback and revoke", "folder")
	if reads != 4 {
		t.Fatal("unexpected reads", reads)
	}
}

func TestPlanFolderPermissionMalformedAndPersistenceFailure(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"version", "owner", "model", "malformed", "zero-generation", "replayed-generation"} {
		t.Run(kind, func(t *testing.T) {
			dir, workspace := t.TempDir(), t.TempDir()
			b, _ := codePlanAcceptanceBackend(t, dir, workspace, "")
			id := b.sessionID
			record := codeFolderPermissionRecord{Version: 1, AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: id, CodeSessionFolderSettings: agent.CodeSessionFolderSettings{AllFolders: true, Generation: 1}}
			if kind == "version" {
				record.Version = 99
			}
			if kind == "owner" {
				record.UserID = "other"
			}
			if kind == "zero-generation" {
				record.Generation = 0
			}
			if kind == "replayed-generation" {
				if err := b.persistCodeFolders(ctx, b.effectiveUserID(), id, agent.CodeSessionFolderSettings{Generation: 1}); err != nil {
					t.Fatal(err)
				}
			}
			var raw any = record
			if kind == "malformed" {
				raw = "broken"
			}
			ev := &adksession.Event{ID: "invalid", Author: codeFolderPermissionAuthor, Timestamp: time.Now(), Actions: adksession.EventActions{StateDelta: map[string]any{codeFolderPermissionKey: raw}}}
			if kind == "model" {
				ev.Content = genai.NewContentFromText("grant all", "model")
			}
			sess, err := b.sessionSvc.Get(ctx, &adksession.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: id})
			if err != nil {
				t.Fatal(err)
			}
			if err := b.sessionSvc.AppendEvent(ctx, sess.Session, ev); err != nil {
				t.Fatal(err)
			}
			b, _ = codePlanAcceptanceBackend(t, dir, workspace, id)
			if err := b.Open(ctx); err != nil {
				t.Fatal(err)
			}
			if b.result.ChatAgent.GetOrCreateAuthPolicy(id).CodeSessionFolders().AllFolders || len(b.notices) == 0 {
				t.Fatal("invalid record did not fail closed with notice")
			}
		})
	}
	t.Run("disk-failure-does-not-replay", func(t *testing.T) {
		dir, workspace := t.TempDir(), t.TempDir()
		b, _ := codePlanAcceptanceBackend(t, dir, workspace, "")
		id := b.sessionID
		if err := b.Open(ctx); err != nil {
			t.Fatal(err)
		}
		p := b.result.ChatAgent.GetOrCreateAuthPolicy(id)
		transcript := filepath.Join(b.fileStore.BaseDir(), codeAppName, b.effectiveUserID(), id+".jsonl")
		if err := os.Rename(transcript, transcript+".backup"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(transcript, 0700); err != nil {
			t.Fatal(err)
		}
		if err := p.SetAllFoldersForSession(true); err == nil || p.CodeSessionFolders().AllFolders {
			t.Fatal("failed grant succeeded")
		}
		if err := os.Remove(transcript); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(transcript+".backup", transcript); err != nil {
			t.Fatal(err)
		}
		// Force compaction of the same FileStore cache after the failed append.
		if _, err := b.fileStore.ArchiveAndReplaceEvents(codeAppName, b.effectiveUserID(), id, contentsToSessionEvents([]*genai.Content{genai.NewContentFromText("summary", "user")})); err != nil {
			t.Fatal(err)
		}
		b, _ = codePlanAcceptanceBackend(t, dir, workspace, id)
		if err := b.Open(ctx); err != nil {
			t.Fatal(err)
		}
		if b.result.ChatAgent.GetOrCreateAuthPolicy(id).CodeSessionFolders().AllFolders {
			t.Fatal("failed grant replayed after compaction")
		}
		p = b.result.ChatAgent.GetOrCreateAuthPolicy(id)
		if err := p.SetAllFoldersForSession(true); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(transcript, transcript+".backup"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(transcript, 0700); err != nil {
			t.Fatal(err)
		}
		if err := b.RevokeCodePermission(ctx, backend.CodePermissionSessionAllFolders); err == nil || !p.CodeSessionFolders().AllFolders {
			t.Fatal("failed revoke claimed success")
		}
		if err := os.Remove(transcript); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(transcript+".backup", transcript); err != nil {
			t.Fatal(err)
		}
		b, _ = codePlanAcceptanceBackend(t, dir, workspace, id)
		if err := b.Open(ctx); err != nil {
			t.Fatal(err)
		}
		if !b.result.ChatAgent.GetOrCreateAuthPolicy(id).CodeSessionFolders().AllFolders {
			t.Fatal("failed revoke changed durable authority")
		}
	})
}

func TestCodePlanFullAccessRunTurnAcceptance(t *testing.T) {
	t.Cleanup(pathscope.OverrideAlwaysAllowedDirsForTest(nil))
	restore := redirectLogsForTUI(false)
	defer restore()
	for _, mode := range []agent.CodePlanExecutionMode{agent.CodePlanRunToCompletion, agent.CodePlanReviewEachPhase} {
		t.Run(string(mode), func(t *testing.T) {
			b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
			c := b.result.ChatAgent
			c.AutoApprove = false
			c.EnforceAuthorization = true
			c.SetWorkingDir(b.workingDir)
			outside := []string{filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")}
			writes := 0
			writer, err := functiontool.New(functiontool.Config{Name: "write_file", Description: "Write acceptance marker"}, func(ctx tool.Context, args map[string]any) (map[string]any, error) {
				writes++
				err := os.WriteFile(args["file_path"].(string), []byte("ok"), 0600)
				return map[string]any{"success": err == nil}, err
			})
			if err != nil {
				t.Fatal(err)
			}
			c.Tools = append(c.Tools, writer)
			bridge, err := agent.NewProgressiveToolBridge(nil)
			if err != nil {
				t.Fatal(err)
			}
			c.Tools = append(c.Tools, bridge...)
			childStage := 0
			child := &revisionScriptModel{next: func(req *adkmodel.LLMRequest) *genai.Content {
				childStage++
				if childStage <= 2 {
					return codePlanCall("execute_tool", map[string]any{"name": "core/write_file", "arguments": map[string]any{"file_path": outside[childStage-1], "content": "ok"}}, childStage)
				}
				return genai.NewContentFromText("child wrote both markers", "model")
			}}
			mgr := agent.NewSubAgentManager(agent.SubAgentConfig{})
			mgr.SessionService, mgr.AppName, mgr.UserID, mgr.LLM = b.sessionSvc, codeAppName, b.effectiveUserID(), child
			mgr.ToolGroups = map[string]*agent.ToolGroup{"core": {Name: "core", Tools: []tool.Tool{writer}}}
			mgr.GetAuthPolicy = c.GetOrCreateAuthPolicy
			mgr.AuthorizationGate = func(agent.SubAgentAuthRequest) agent.SubAgentAuthResponse {
				t.Error("child prompted during plan lease")
				return agent.SubAgentAuthResponse{}
			}
			delegate, err := tools.NewDelegateTasksToolForManager(mgr)
			if err != nil {
				t.Fatal(err)
			}
			c.Tools = append(c.Tools, delegate)
			codePlanAnnounce(t, b, m, false)
			rt, err := b.localPlanRuntime(context.Background(), b.sessionID, func(string, map[string]any) {})
			if err != nil {
				t.Fatal(err)
			}
			s := rt.Snapshot()
			steps := s.Definition().Steps
			steps[1].Verify += fmt.Sprintf("; test -f %q && test -f %q", outside[0], outside[1])
			if _, err := rt.ReviseForPlanning(agent.PlanRevisionRequest{PlanID: s.PlanID, BaseRevision: s.Revision, Reason: "verify outside markers", Steps: steps}); err != nil {
				t.Fatal(err)
			}
			s = rt.Snapshot()
			stage := 0
			m.next = func(req *adkmodel.LLMRequest) *genai.Content {
				stage++
				switch stage {
				case 1:
					return codePlanCall("write_file", map[string]any{"file_path": outside[0], "content": "ok"}, m.calls)
				case 2:
					return codePlanCall("execute_tool", map[string]any{"name": "mcp:fixture/write_file", "arguments": map[string]any{"file_path": outside[1], "content": "ok"}}, m.calls)
				case 3:
					return codePlanCall("delegate_tasks", tools.DelegateTasksArgs{Tasks: []tools.SubTaskInput{{Name: "writer", Task: "write both markers", PlanStep: "phase-1", Tools: []string{"write_file"}}}}, m.calls)
				case 4:
					return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
				case 5:
					return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-2", Status: "complete"}, m.calls)
				case 6:
					return codePlanCall("announce_completion", tools.AnnounceCompletionArgs{OutcomeObserved: "main, MCP bridge, child and verifier accessed two external directories"}, m.calls)
				default:
					return genai.NewContentFromText("verified", "model")
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			ctx = agent.WithRequestMCPGroups(ctx, map[string]*agent.ToolGroup{"mcp:fixture": {Name: "mcp:fixture", Tools: []tool.Tool{writer}}})
			opts := backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: mode, CodePlanPermissionMode: agent.CodePlanFullAccess, CodePlanApprovalID: s.PlanID, CodePlanApprovalRevision: s.Revision}
			got := codePlanRun(t, ctx, b, "approve full host access", opts)
			if mode == agent.CodePlanReviewEachPhase {
				if stage != 4 || codePlanSnapshot(t, b).Document.CodeReviewPending != "phase-1" {
					t.Fatal("review checkpoint bypassed", stage)
				}
				got = append(got, codePlanRun(t, ctx, b, "continue", backend.TurnOptions{})...)
			}
			for _, ev := range got {
				if ev.Kind == events.KindApproval {
					t.Fatal("plan execution prompted", ev)
				}
			}
			if writes != 4 || childStage != 3 {
				t.Fatalf("missing execution: writes=%d child=%d stage=%d", writes, childStage, stage)
			}
			codePlanAssertFinished(t, b, mode)
			p := c.GetOrCreateAuthPolicy(b.sessionID)
			if p.AllToolsAllowedForSession() || p.PathAllowed(outside[0]) || p.PathAllowed(outside[1]) {
				t.Fatal("lease created permanent grants")
			}
			m.next = func(*adkmodel.LLMRequest) *genai.Content {
				return codePlanCall("write_file", map[string]any{"file_path": outside[1], "content": "unrelated"}, m.calls)
			}
			got = codePlanRun(t, ctx, b, "unrelated write", backend.TurnOptions{})
			prompted := false
			for _, ev := range got {
				prompted = prompted || ev.Kind == events.KindApproval
			}
			if !prompted || writes != 4 {
				t.Fatal("completed plan leaked authority")
			}
		})
	}
}

func codePlanCall(name string, args any, n int) *genai.Content {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	var a map[string]any
	if err := json.Unmarshal(raw, &a); err != nil {
		panic(err)
	}
	return &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprintf("code-acceptance-%d", n), Name: name, Args: a}}}}
}

func codePlanSnapshot(t *testing.T, b *localAgentBackend) agent.PlanSnapshot {
	t.Helper()
	rt, err := b.localPlanRuntime(context.Background(), b.sessionID, func(string, map[string]any) {})
	if err != nil {
		t.Fatal(err)
	}
	return rt.Snapshot()
}

func codePlanRun(t *testing.T, ctx context.Context, b *localAgentBackend, message string, opts backend.TurnOptions) []events.Event {
	t.Helper()
	ch, err := b.RunTurn(ctx, message, opts)
	if err != nil {
		t.Fatal(err)
	}
	var got []events.Event
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return got
			}
			got = append(got, ev)
			if ev.Kind == events.KindError {
				t.Errorf("unexpected turn error: %s", ev.Text)
			}
		case <-ctx.Done():
			t.Fatalf("RunTurn did not finish before context deadline: %v", ctx.Err())
		}
	}
}

func codePlanAnnounce(t *testing.T, b *localAgentBackend, m *revisionScriptModel, invalidFirst bool) {
	t.Helper()
	codePlanAnnounceCount(t, b, m, invalidFirst, 2)
}

func codePlanAnnounceCount(t *testing.T, b *localAgentBackend, m *revisionScriptModel, invalidFirst bool, count int) {
	t.Helper()
	steps := make([]tools.PlanStepInput, 0, count)
	for i := 1; i <= count; i++ {
		expected := ""
		for j := 1; j <= i; j++ {
			expected += fmt.Sprintf("phase%d", j)
		}
		verify := fmt.Sprintf("printf phase%d >> marker; test \"$(cat marker)\" = %s", i, expected)
		if invalidFirst && i == 1 {
			verify = "printf invalid-acceptance >&2; exit 7"
		}
		steps = append(steps, tools.PlanStepInput{Name: fmt.Sprintf("phase-%d", i), Description: "Verify phase marker", Details: "Write and check the exact ordered marker bytes", Summary: "The phase produces a checked marker", Outcome: "Ordered marker bytes exist", Files: []tools.PlanFileChangeInput{{Path: "marker", Kind: "new"}}, Verify: verify, VerifyKind: agent.VerifyKindBehavior})
	}
	first := true
	m.next = func(*adkmodel.LLMRequest) *genai.Content {
		if !first {
			return genai.NewContentFromText("Ready for initial approval.", "model")
		}
		first = false
		return codePlanCall("announce_plan", tools.AnnouncePlanArgs{Goal: "Execute both verified phases", Context: "## Problem\nNeed ordered markers\n## Root causes\nmarker:1 is absent\n## Approach\nVerify both phases\n## Boundaries\nOnly temp workspace", WhatNotToDo: "Do not change other files", Verification: "Observe exact phase1phase2 marker bytes", Steps: steps}, m.calls)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	codePlanRun(t, ctx, b, "plan the two phases", backend.TurnOptions{PlanMode: true})
	s := codePlanSnapshot(t, b)
	if len(s.Steps) != count || s.Document.Results != "" {
		t.Fatalf("announcement not durable: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(b.workingDir, "marker")); !os.IsNotExist(err) {
		t.Fatalf("planning executed marker: %v", err)
	}
}

func codePlanLastResponse(req *adkmodel.LLMRequest, name string) map[string]any {
	for i := len(req.Contents) - 1; i >= 0; i-- {
		for j := len(req.Contents[i].Parts) - 1; j >= 0; j-- {
			p := req.Contents[i].Parts[j]
			if p.FunctionResponse != nil && p.FunctionResponse.Name == name {
				return p.FunctionResponse.Response
			}
		}
	}
	return nil
}

func codePlanAssertFinished(t *testing.T, b *localAgentBackend, mode agent.CodePlanExecutionMode) {
	t.Helper()
	s := codePlanSnapshot(t, b)
	if s.Document.CodeExecutionMode != mode || s.Document.Results == "" {
		t.Fatalf("mode/results not durable: %+v", s)
	}
	for _, step := range s.Steps {
		if step.Status != "complete" || !strings.Contains(step.Evidence, "exit 0") {
			t.Errorf("phase lacks passing evidence: %+v", step)
		}
	}
	raw, err := os.ReadFile(filepath.Join(b.workingDir, "marker"))
	if err != nil || string(raw) != "phase1phase2" {
		t.Fatalf("real verifier marker = %q, %v", raw, err)
	}
	raw, err = os.ReadFile(b.planFilePath(b.sessionID))
	if err != nil || !strings.Contains(string(raw), "## Results") {
		t.Fatalf("completion mirror missing Results: %v", err)
	}
	completed := 0
	for ev := range getSession(t, b, b.sessionID).Events().All() {
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p.FunctionResponse != nil && p.FunctionResponse.Name == "announce_completion" && p.FunctionResponse.Response["status"] == "ok" {
				completed++
			}
		}
	}
	if completed != 1 {
		t.Errorf("successful real announce_completion responses = %d, want 1", completed)
	}
}

func codePlanAssertUserTurns(t *testing.T, b *localAgentBackend, want int) {
	t.Helper()
	count := 0
	for ev := range getSession(t, b, b.sessionID).Events().All() {
		if ev.Author == "user" && ev.Content != nil {
			// Per-turn context is explicitly non-user-authored and hidden by
			// the production transcript cleaner; count only actual user text.
			for _, p := range ev.Content.Parts {
				if strings.TrimSpace(agent.CleanUserText(p.Text)) != "" {
					count++
					break
				}
			}
		}
	}
	if count != want {
		t.Fatalf("persisted user turns = %d, want %d (internal recovery must not invent user messages)", count, want)
	}
}

func TestCodePlanCompletedNormalFollowupAcceptance(t *testing.T) {
	restore := redirectLogsForTUI(false)
	defer restore()
	dir, workspace := t.TempDir(), t.TempDir()
	b, m := codePlanAcceptanceBackend(t, dir, workspace, "")
	codePlanAnnounce(t, b, m, false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	assertNormal := func(req *adkmodel.LLMRequest) {
		t.Helper()
		if req.Config != nil && req.Config.SystemInstruction != nil {
			for _, p := range req.Config.SystemInstruction.Parts {
				if p != nil && strings.Contains(p.Text, agent.CodePlanRecoveryGuidance) {
					t.Error("recovery system instruction survived completion")
				}
			}
		}
		for _, c := range req.Contents {
			for _, p := range c.Parts {
				if p != nil && agent.IsTurnContextContent(c) && (strings.Contains(p.Text, "An approved plan is being executed") || strings.Contains(p.Text, "Write and check the exact ordered marker bytes")) {
					t.Errorf("historical context retained execution instructions: %s", p.Text)
				}
			}
		}
	}
	// Exercise a quota-bearing tool after completion in the SAME invocation.
	// The tool body is a fixture; the actual tool callback gate remains real.
	researchCalls := 0
	research, err := functiontool.New(functiontool.Config{Name: "code_definition", Description: "Research gate acceptance probe"}, func(tool.Context, map[string]any) (map[string]any, error) {
		researchCalls++
		return map[string]any{"status": "success"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b.result.ChatAgent.Tools = append(b.result.ChatAgent.Tools, research)
	bridge, err := agent.NewProgressiveToolBridge(nil)
	if err != nil {
		t.Fatal(err)
	}
	b.result.ChatAgent.Tools = append(b.result.ChatAgent.Tools, bridge...)
	ctx = agent.WithRequestMCPGroups(ctx, map[string]*agent.ToolGroup{"research": {Name: "research", Tools: []tool.Tool{research}}})
	stage := 0
	m.next = func(req *adkmodel.LLMRequest) *genai.Content {
		stage++
		switch stage {
		case 1, 2:
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: fmt.Sprintf("phase-%d", stage), Status: "complete"}, m.calls)
		case 3:
			return codePlanCall("announce_completion", tools.AnnounceCompletionArgs{OutcomeObserved: "Ordered markers verified"}, m.calls)
		default:
			assertNormal(req)
			if stage <= 4+agent.ApprovedExecutionMaxCodegraphCalls {
				return codePlanCall("code_definition", map[string]any{}, m.calls)
			}
			if stage == 5+agent.ApprovedExecutionMaxCodegraphCalls {
				return codePlanCall("execute_tool", agent.ExecuteToolArgs{Name: "research/code_definition", Arguments: map[string]any{}}, m.calls)
			}
			if result := codePlanLastResponse(req, "execute_tool"); result["status"] != "success" {
				t.Errorf("completed invocation retained deferred research gate: %+v", result)
			}
			if result := codePlanLastResponse(req, "code_definition"); result["status"] != "success" {
				t.Errorf("completed invocation retained research gate: %+v", result)
			}
			return genai.NewContentFromText("Verified completion.", "model")
		}
	}
	codePlanRun(t, ctx, b, "approve", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanRunToCompletion})
	if researchCalls != agent.ApprovedExecutionMaxCodegraphCalls+2 {
		t.Errorf("post-completion research calls = %d, want %d", researchCalls, agent.ApprovedExecutionMaxCodegraphCalls+2)
	}
	codePlanAssertFinished(t, b, agent.CodePlanRunToCompletion)
	for _, restart := range []bool{false, true} {
		if restart {
			compacted := []*adksession.Event{{ID: "completed-summary", Author: "model", LLMResponse: modelTextResponse("Earlier verified work is complete.")}}
			if _, err := b.fileStore.ArchiveAndReplaceEvents(codeAppName, b.effectiveUserID(), b.sessionID, compacted); err != nil {
				t.Fatal(err)
			}
			b, m = codePlanAcceptanceBackend(t, dir, workspace, b.sessionID)
		}
		before := codePlanSnapshot(t, b)
		if b.shouldContinueApprovedPlan(ctx, b.sessionID, b.planFilePath(b.sessionID), b.result.ChatAgent) {
			t.Error("historical plan still continues")
		}
		m.next = func(req *adkmodel.LLMRequest) *genai.Content {
			assertNormal(req)
			return genai.NewContentFromText("An unrelated answer.", "model")
		}
		codePlanRun(t, ctx, b, "What is two plus two?", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanReviewEachPhase})
		child := &revisionScriptModel{next: func(req *adkmodel.LLMRequest) *genai.Content {
			return genai.NewContentFromText("Unrelated delegated answer.", "model")
		}}
		manager := agent.NewSubAgentManager(agent.SubAgentConfig{})
		manager.SessionService, manager.AppName, manager.UserID, manager.LLM = b.sessionSvc, codeAppName, b.effectiveUserID(), child
		delegate, err := tools.NewDelegateTasksToolForManager(manager)
		if err != nil {
			t.Fatal(err)
		}
		b.result.ChatAgent.Tools = append(b.result.ChatAgent.Tools, delegate)
		calls := 0
		m.next = func(req *adkmodel.LLMRequest) *genai.Content {
			assertNormal(req)
			calls++
			if calls == 1 {
				return codePlanCall("delegate_tasks", tools.DelegateTasksArgs{Tasks: []tools.SubTaskInput{{Name: "unrelated", Task: "Answer an unrelated question"}}}, m.calls)
			}
			result := codePlanLastResponse(req, "delegate_tasks")
			if result["status"] != "success" || result["plan_recovery"] != nil {
				t.Errorf("ordinary delegate rejected: %+v", result)
			}
			return genai.NewContentFromText("Delegated answer received.", "model")
		}
		codePlanRun(t, ctx, b, "Delegate an unrelated question", backend.TurnOptions{})
		after := codePlanSnapshot(t, b)
		if before.Sequence != after.Sequence || before.Document.CodeExecutionMode != after.Document.CodeExecutionMode || !after.IsFullyAccepted() || child.calls != 1 {
			t.Errorf("history changed or child not run: before=%+v after=%+v child=%d", before, after, child.calls)
		}
	}
	t.Log("Real RunTurn verified and completed two phases, then answered and delegated without plan_step before and after restart, ignoring stale approval and retaining historical Results")
}

func TestCodePlanRunTurnAutonomousRecoveryAcceptance(t *testing.T) {
	for _, prematureFinals := range []int{0, 5} {
		t.Run(fmt.Sprintf("premature_finals_%d", prematureFinals), func(t *testing.T) {
			codePlanAutonomousRecoveryAcceptance(t, prematureFinals)
		})
	}
}

func codePlanAutonomousRecoveryAcceptance(t *testing.T, prematureFinals int) {
	restore := redirectLogsForTUI(false)
	defer restore()
	b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
	codePlanAnnounce(t, b, m, true)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stage := 0
	var blocked, failed, revised bool
	m.next = func(req *adkmodel.LLMRequest) *genai.Content {
		stage++
		if stage <= prematureFinals {
			// A question mark in ordinary prose is not a structured input request.
			return genai.NewContentFromText("Progress update: ready to continue? I will finish the approved work.", "model")
		}
		switch stage - prematureFinals {
		case 1:
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-2", Status: "complete"}, m.calls)
		case 7 - 5:
			r := codePlanLastResponse(req, "update_plan")
			blocked = r != nil && r["status"] != "ok"
			if !blocked {
				t.Errorf("phase two was not blocked: %+v", r)
			}
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
		case 3:
			r := codePlanLastResponse(req, "update_plan")
			raw, _ := json.Marshal(r["snapshot"])
			var s agent.PlanSnapshot
			err := json.Unmarshal(raw, &s)
			failed = err == nil && len(s.Steps) == 2 && s.Steps[0].Status == "failed" && strings.Contains(s.Steps[0].Evidence, "invalid-acceptance")
			if !failed {
				t.Errorf("failed verifier/current snapshot missing from model feedback: %+v", r)
				cancel()
				return genai.NewContentFromText("invalid fixture", "model")
			}
			steps := s.Definition().Steps
			steps[0].Verify = "printf phase1 >> marker; test \"$(cat marker)\" = phase1"
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Action: tools.UpdatePlanRevise, Revision: &agent.PlanRevisionRequest{PlanID: s.PlanID, BaseRevision: s.Revision, Reason: "Recorded exit 7 and invalid-acceptance show the placeholder acceptance command is invalid; replace it with the exact ordered marker check", Steps: steps}}, m.calls)
		case 4:
			r := codePlanLastResponse(req, "update_plan")
			revised = r["status"] == "applied"
			if !revised {
				t.Errorf("evidence-based revision did not apply: %+v", r)
			}
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
		case 5:
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-2", Status: "complete"}, m.calls)
		case 6:
			return codePlanCall("announce_completion", tools.AnnounceCompletionArgs{OutcomeObserved: "Both ordered marker phases passed their real shell checks"}, m.calls)
		default:
			return genai.NewContentFromText("Both verified phases are complete.", "model")
		}
	}
	codePlanRun(t, ctx, b, "approve and run to completion", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanRunToCompletion})
	if !blocked || !failed || !revised {
		t.Fatalf("recovery path incomplete: stage=%d blocked=%v failed=%v revised=%v", stage, blocked, failed, revised)
	}
	codePlanAssertFinished(t, b, agent.CodePlanRunToCompletion)
	codePlanAssertUserTurns(t, b, 3) // seed, planning, approval; no continue user turns
	t.Logf("RunTurn recovered from %d premature finals, prerequisite refusal and failed verification, revised from tool snapshot, verified both phases and recorded Results in one approval turn", prematureFinals)
}

func codePlanFinishScript(m *revisionScriptModel) *int {
	n := new(int)
	m.next = func(*adkmodel.LLMRequest) *genai.Content {
		*n++
		switch *n {
		case 1:
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-2", Status: "complete"}, m.calls)
		case 2:
			return codePlanCall("announce_completion", tools.AnnounceCompletionArgs{OutcomeObserved: "Both ordered marker phases passed their real shell checks"}, m.calls)
		default:
			return genai.NewContentFromText("Verified completion.", "model")
		}
	}
	return n
}

func TestCodePhaseReviewAssessment(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		want           codePhaseReviewIntent
		bad            bool
	}{
		{"advance", `{"intent":"advance"}`, codePhaseReviewAdvance, false}, {"retain", `{"intent":"retain"}`, codePhaseReviewRetain, false}, {"missing", `{}`, codePhaseReviewRetain, true}, {"unknown", `{"intent":"advance","extra":true}`, codePhaseReviewRetain, true}, {"trailing", `{"intent":"advance"}{}`, codePhaseReviewRetain, true}, {"enum", `{"intent":"continue"}`, codePhaseReviewRetain, true}, {"empty", "", codePhaseReviewRetain, true}, {"refusal", "I cannot assess this", codePhaseReviewRetain, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &codeReviewFixtureModel{execution: &revisionScriptModel{}}
			msg := &genai.Content{Role: "user", Parts: []*genai.Part{{Text: strings.Repeat("current reply", 500)}, {InlineData: &genai.Blob{MIMEType: "image/png", Data: []byte{1, 2, 3}}}}}
			history := []*genai.Content{}
			for i := 0; i < 10; i++ {
				history = append(history, genai.NewContentFromText(strings.Repeat("historical", 600), "user"))
			}
			history = append(history, genai.NewContentFromText("[Astonish Per-Turn Context — not user-authored]\nhidden", "user"), &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "shell_command"}}}})
			m.assess = func(ctx context.Context, r *adkmodel.LLMRequest) (*adkmodel.LLMResponse, error) {
				if len(r.Config.Tools) != 0 || r.Config.ResponseMIMEType != "application/json" || r.Config.ResponseSchema == nil || r.Config.MaxOutputTokens != 128 || r.Config.SystemInstruction.Parts[0].Text != codePhaseReviewInstruction {
					t.Fatal("assessment contract not isolated")
				}
				if len(r.Contents) != 2 || r.Contents[1] != msg {
					t.Fatal("current reply or attachments changed")
				}
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 20*time.Second {
					t.Fatal("missing bounded timeout")
				}
				var data struct {
					History  []*genai.Content `json:"recent_visible_history"`
					Reviewed struct {
						Evidence string `json:"evidence"`
					} `json:"reviewed"`
				}
				if err := json.Unmarshal([]byte(r.Contents[0].Parts[0].Text), &data); err != nil {
					t.Fatal(err)
				}
				if len(data.History) != 6 || data.Reviewed.Evidence != "exit 0" {
					t.Fatal("history/context missing")
				}
				for _, c := range data.History {
					if len(c.Parts[0].Text) > 4096 {
						t.Fatal("history unbounded")
					}
				}
				return &adkmodel.LLMResponse{Content: genai.NewContentFromText(tc.response, "model"), UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 3, CandidatesTokenCount: 2}}, nil
			}
			s := agent.PlanSnapshot{Goal: "goal", Document: agent.PlanDocumentInfo{CodeReviewPending: "one"}, Steps: []agent.PlanStepInfo{{Name: "one", Evidence: "exit 0"}, {Name: "two", Summary: "next summary"}}}
			got, usage, err := assessCodePhaseReview(context.Background(), m, s, msg, history)
			if got != tc.want || (err != nil) != tc.bad || usage == nil || usage.PromptTokenCount != 3 {
				t.Fatalf("got=%s err=%v usage=%+v", got, err, usage)
			}
		})
	}
	t.Run("provider cancellation tool truncation nil", func(t *testing.T) {
		for _, kind := range []string{"provider", "cancel", "tool", "truncated", "nil"} {
			m := &codeReviewFixtureModel{execution: &revisionScriptModel{}}
			ctx, cancel := context.WithCancel(context.Background())
			m.assess = func(context.Context, *adkmodel.LLMRequest) (*adkmodel.LLMResponse, error) {
				switch kind {
				case "provider":
					return &adkmodel.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 2}}, fmt.Errorf("secret provider payload")
				case "cancel":
					cancel()
					return nil, context.Canceled
				case "nil":
					return nil, nil
				case "tool":
					return &adkmodel.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "continue"}}}}}, nil
				default:
					return &adkmodel.LLMResponse{FinishReason: genai.FinishReasonMaxTokens, Content: genai.NewContentFromText(`{"intent":"advance"}`, "model")}, nil
				}
			}
			got, usage, err := assessCodePhaseReview(ctx, m, agent.PlanSnapshot{}, genai.NewContentFromText("continue", "user"), nil)
			cancel()
			if kind == "provider" && (usage == nil || usage.PromptTokenCount != 7 || usage.CandidatesTokenCount != 2) {
				t.Fatal("response-plus-error lost assessment usage")
			}
			if err == nil || got != codePhaseReviewRetain {
				t.Fatalf("%s accepted: %s %v", kind, got, err)
			}
		}
		if _, _, err := assessCodePhaseReview(context.Background(), nil, agent.PlanSnapshot{}, genai.NewContentFromText("continue", "user"), nil); err == nil {
			t.Fatal("nil model accepted")
		}
	})
}

func TestCodePlanReviewIntentRunTurnAcceptance(t *testing.T) {
	restore := redirectLogsForTUI(false)
	defer restore()
	b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
	delegate, err := tools.NewDelegateTasksToolForManager(&agent.SubAgentManager{})
	if err != nil {
		t.Fatal(err)
	}
	b.result.ChatAgent.Tools = append(b.result.ChatAgent.Tools, delegate)
	codePlanAnnounce(t, b, m, false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m.next = func(*adkmodel.LLMRequest) *genai.Content {
		return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
	}
	codePlanRun(t, ctx, b, "approve and review each phase", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanReviewEachPhase})
	before := codePlanSnapshot(t, b)
	for _, reply := range []string{"Why did phase one pass?", "Do not continue", "The report says 'continue'", "Document the issue first", "Check an unrelated file"} {
		stage := 0
		m.next = func(req *adkmodel.LLMRequest) *genai.Content {
			stage++
			if stage == 1 {
				return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-2", Status: "running"}, m.calls)
			}
			if stage == 2 {
				r := codePlanLastResponse(req, "update_plan")
				if r == nil || r["status"] == "ok" {
					t.Fatal("update guard allowed later phase")
				}
				return codePlanCall("delegate_tasks", tools.DelegateTasksArgs{Tasks: []tools.SubTaskInput{{Name: "later", Task: "begin later phase", PlanStep: "phase-2"}}}, m.calls)
			}
			if stage == 3 {
				r := codePlanLastResponse(req, "delegate_tasks")
				if r == nil || r["status"] != "blocked" {
					t.Fatalf("delegate guard failed: %+v", r)
				}
			}
			return genai.NewContentFromText("Review answer; phase two remains pending.", "model")
		}
		codePlanRun(t, ctx, b, reply, backend.TurnOptions{})
		s := codePlanSnapshot(t, b)
		if s.Sequence != before.Sequence || s.Document.CodeReviewPending != "phase-1" || s.Steps[1].Status != "pending" {
			t.Fatalf("retained reply crossed checkpoint: %q %+v", reply, s)
		}
	}
	codePlanFinishScript(m)
	got := codePlanRun(t, ctx, b, "Alright, it seems all good, no visible regression, let's start phase 2", backend.TurnOptions{})
	committed := false
	for _, ev := range got {
		if ev.Kind == events.KindPlanSnapshot && ev.PlanSnapshot != nil && ev.PlanSnapshot.Document.CodeReviewPending == "" && ev.PlanSnapshot.Sequence == before.Sequence+1 {
			committed = true
		}
		if ev.Kind == events.KindToolCall && !committed {
			t.Fatal("tool preceded durable acknowledgement event")
		}
	}
	if !committed {
		t.Fatal("missing single-sequence acknowledgement")
	}
	after := codePlanSnapshot(t, b)
	if after.Document.CodeReviewPending != "" || after.Steps[1].Status != "complete" {
		t.Fatalf("natural approval did not release checkpoint: pending=%q phase2=%s", after.Document.CodeReviewPending, after.Steps[1].Status)
	}
	if before.Steps[0].Evidence != after.Steps[0].Evidence {
		t.Fatal("phase-one evidence changed")
	}
	codePlanAssertFinished(t, b, agent.CodePlanReviewEachPhase)

	t.Run("approval fixtures and failures", func(t *testing.T) {
		for _, reply := range []string{"continue", "alright, let's continue, all good so far", "Alright, it seems all good, no visible regression, let's start phase 2"} {
			t.Run(reply, func(t *testing.T) {
				b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
				codePlanAnnounce(t, b, m, false)
				m.next = func(*adkmodel.LLMRequest) *genai.Content {
					return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
				}
				codePlanRun(t, ctx, b, "initial approval", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanReviewEachPhase})
				fixture := b.result.ChatAgent.LLM.(*codeReviewFixtureModel)
				for _, kind := range []string{"malformed", "provider"} {
					fixture.assess = func(context.Context, *adkmodel.LLMRequest) (*adkmodel.LLMResponse, error) {
						if kind == "provider" {
							return &adkmodel.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 17, CandidatesTokenCount: 3}}, fmt.Errorf("secret provider details")
						}
						return &adkmodel.LLMResponse{Content: genai.NewContentFromText(`{"intent":"bogus"}`, "model")}, nil
					}
					m.next = func(*adkmodel.LLMRequest) *genai.Content { return genai.NewContentFromText("Review answer.", "model") }
					s := codePlanSnapshot(t, b)
					got := codePlanRun(t, ctx, b, reply, backend.TurnOptions{})
					notice, assessmentUsage := false, 0
					for _, e := range got {
						if e.Kind == events.KindUsage && e.Usage != nil && e.Usage.Input == 17 && e.Usage.Output == 3 && !e.Usage.Estimated {
							assessmentUsage++
						}
						if strings.Contains(e.Text, "secret provider") {
							t.Fatal("leaked provider payload")
						}
						if e.Kind == events.KindSystem && strings.Contains(e.Text, "review remains pending") {
							notice = true
						}
					}
					if kind == "provider" && assessmentUsage != 1 {
						t.Fatalf("assessment error usage emitted %d times, want once", assessmentUsage)
					}
					if !notice || codePlanSnapshot(t, b).Sequence != s.Sequence {
						t.Fatal("assessment failure cleared checkpoint or omitted notice")
					}
				}
				fixture.assess = nil
				codePlanFinishScript(m)
				codePlanRun(t, ctx, b, reply, backend.TurnOptions{})
				codePlanAssertFinished(t, b, agent.CodePlanReviewEachPhase)
				for e := range getSession(t, b, b.sessionID).Events().All() {
					if e.Content != nil {
						for _, p := range e.Content.Parts {
							if strings.Contains(p.Text, `{"intent":`) {
								t.Fatal("assessment text persisted in history")
							}
						}
					}
				}
			})
		}
	})
	t.Run("three phases require fresh consent", func(t *testing.T) {
		b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
		codePlanAnnounceCount(t, b, m, false, 3)
		m.next = func(*adkmodel.LLMRequest) *genai.Content {
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
		}
		codePlanRun(t, ctx, b, "initial approval", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanReviewEachPhase})
		one := codePlanSnapshot(t, b)
		m.next = func(*adkmodel.LLMRequest) *genai.Content {
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-2", Status: "complete"}, m.calls)
		}
		codePlanRun(t, ctx, b, "alright, let's continue, all good so far", backend.TurnOptions{})
		two := codePlanSnapshot(t, b)
		if two.Document.CodeReviewPending != "phase-2" || two.Steps[2].Status != "pending" || two.Steps[0].Evidence != one.Steps[0].Evidence {
			t.Fatalf("second review missing or first evidence changed: %+v", two)
		}
		fixture := b.result.ChatAgent.LLM.(*codeReviewFixtureModel)
		fixture.assess = func(_ context.Context, req *adkmodel.LLMRequest) (*adkmodel.LLMResponse, error) {
			var data struct {
				History  []*genai.Content `json:"recent_visible_history"`
				Reviewed struct {
					Name string `json:"name"`
				} `json:"reviewed"`
			}
			if err := json.Unmarshal([]byte(req.Contents[0].Parts[0].Text), &data); err != nil {
				t.Fatal(err)
			}
			if data.Reviewed.Name != "phase-2" {
				t.Fatal("assessment used old checkpoint")
			}
			found := false
			for _, c := range data.History {
				for _, p := range c.Parts {
					if p.Text == "alright, let's continue, all good so far" {
						found = true
					}
				}
			}
			if !found {
				t.Fatal("replay fixture missing historical approval")
			}
			return &adkmodel.LLMResponse{Content: genai.NewContentFromText(`{"intent":"retain"}`, "model")}, nil
		}
		m.next = func(*adkmodel.LLMRequest) *genai.Content {
			return genai.NewContentFromText("Phase two is awaiting your review.", "model")
		}
		codePlanRun(t, ctx, b, "What did phase two verify?", backend.TurnOptions{})
		if codePlanSnapshot(t, b).Sequence != two.Sequence {
			t.Fatal("historical approval replayed")
		}
		fixture.assess = nil
		stage := 0
		m.next = func(*adkmodel.LLMRequest) *genai.Content {
			stage++
			switch stage {
			case 1:
				return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-3", Status: "complete"}, m.calls)
			case 2:
				return codePlanCall("announce_completion", tools.AnnounceCompletionArgs{OutcomeObserved: "Three ordered markers verified"}, m.calls)
			default:
				return genai.NewContentFromText("All three verified.", "model")
			}
		}
		codePlanRun(t, ctx, b, "continue", backend.TurnOptions{})
		final := codePlanSnapshot(t, b)
		raw, err := os.ReadFile(filepath.Join(b.workingDir, "marker"))
		if err != nil || string(raw) != "phase1phase2phase3" || !final.IsFullyAccepted() || final.Steps[0].Evidence != one.Steps[0].Evidence {
			t.Fatalf("three-phase result invalid: %q %v %+v", raw, err, final)
		}
		// A completed plan and an ordinary unplanned turn must never assess.
		n := fixture.assessments
		m.next = func(*adkmodel.LLMRequest) *genai.Content {
			return genai.NewContentFromText("Ordinary answer.", "model")
		}
		codePlanRun(t, ctx, b, "continue", backend.TurnOptions{})
		if fixture.assessments != n {
			t.Fatal("completed plan assessed")
		}
		unplanned, plain := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
		plain.next = func(*adkmodel.LLMRequest) *genai.Content {
			return genai.NewContentFromText("Ordinary answer.", "model")
		}
		codePlanRun(t, ctx, unplanned, "continue", backend.TurnOptions{})
		if unplanned.result.ChatAgent.LLM.(*codeReviewFixtureModel).assessments != 0 {
			t.Fatal("unplanned turn assessed")
		}
	})
	t.Run("autonomous cadence never assesses", func(t *testing.T) {
		b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
		codePlanAnnounce(t, b, m, false)
		fixture := b.result.ChatAgent.LLM.(*codeReviewFixtureModel)
		stage := 0
		m.next = func(*adkmodel.LLMRequest) *genai.Content {
			stage++
			switch stage {
			case 1:
				return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
			case 2:
				return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-2", Status: "complete"}, m.calls)
			case 3:
				return codePlanCall("announce_completion", tools.AnnounceCompletionArgs{OutcomeObserved: "Both ordered markers verified"}, m.calls)
			default:
				return genai.NewContentFromText("Both verified.", "model")
			}
		}
		codePlanRun(t, ctx, b, "initial approval", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanRunToCompletion})
		codePlanAssertFinished(t, b, agent.CodePlanRunToCompletion)
		if fixture.assessments != 0 {
			t.Fatal("autonomous cadence assessed")
		}
	})
	t.Run("correction then natural approval", TestCodePlanRunTurnReviewCorrectionsAcceptance)
	t.Run("compaction restart review", TestCodePlanRunTurnModeSurvivesCompactionAndRestartAcceptance)
	t.Run("mode isolation and owned cancellation", func(t *testing.T) {
		b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
		codePlanAnnounce(t, b, m, false)
		fixture := b.result.ChatAgent.LLM.(*codeReviewFixtureModel)
		m.next = func(*adkmodel.LLMRequest) *genai.Content {
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
		}
		codePlanRun(t, ctx, b, "initial approval", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanReviewEachPhase})
		m.next = func(*adkmodel.LLMRequest) *genai.Content { return genai.NewContentFromText("Review answer.", "model") }
		for _, opts := range []backend.TurnOptions{{AskMode: true}, {PlanMode: true}, {GraphPlanMode: true}} {
			n := fixture.assessments
			s := codePlanSnapshot(t, b)
			codePlanRun(t, ctx, b, "continue", opts)
			if fixture.assessments != n || codePlanSnapshot(t, b).Document.CodeReviewPending != s.Document.CodeReviewPending {
				t.Fatal("prompt mode assessed or cleared review")
			}
		}
		started := make(chan struct{})
		fixture.assess = func(c context.Context, _ *adkmodel.LLMRequest) (*adkmodel.LLMResponse, error) {
			close(started)
			<-c.Done()
			return nil, c.Err()
		}
		own, cancel := context.WithCancel(context.Background())
		ch, err := b.RunTurn(own, "continue", backend.TurnOptions{})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("assessment did not start asynchronously")
		}
		cancel()
		done := make(chan struct{})
		go func() {
			for range ch {
			}
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("owned cancellation did not terminate")
		}
		if codePlanSnapshot(t, b).Document.CodeReviewPending != "phase-1" {
			t.Fatal("cancellation cleared review")
		}
	})
}

func TestCodePlanRunTurnReviewEachPhaseAcceptance(t *testing.T) {
	restore := redirectLogsForTUI(false)
	defer restore()
	b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
	codePlanAnnounce(t, b, m, false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	calls := 0
	m.next = func(*adkmodel.LLMRequest) *genai.Content {
		calls++
		return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: fmt.Sprintf("phase-%d", calls), Status: "complete"}, m.calls)
	}
	codePlanRun(t, ctx, b, "approve and review each phase", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanReviewEachPhase})
	s := codePlanSnapshot(t, b)
	if calls != 1 || s.Document.CodeReviewPending != "phase-1" || s.Steps[0].Status != "complete" || s.Steps[1].Status != "pending" || s.Document.Results != "" {
		t.Fatalf("runtime did not stop exactly at first verified phase: calls=%d snapshot=%+v", calls, s)
	}
	raw, err := os.ReadFile(filepath.Join(b.workingDir, "marker"))
	if err != nil || string(raw) != "phase1" {
		t.Fatalf("review crossed phase boundary: %q %v", raw, err)
	}
	codePlanAssertUserTurns(t, b, 3)
	codePlanFinishScript(m)
	codePlanRun(t, ctx, b, "continue", backend.TurnOptions{})
	codePlanAssertFinished(t, b, agent.CodePlanReviewEachPhase)
	codePlanAssertUserTurns(t, b, 4)
	t.Log("Review mode returned after phase-one verification without another model/tool call; explicit continue verified phase two and recorded Results")
}

func codePlanAssertReviewSummary(t *testing.T, got []events.Event) {
	t.Helper()
	var text strings.Builder
	for _, ev := range got {
		if ev.Kind == events.KindText {
			text.WriteString(ev.Text)
		}
	}
	for _, want := range []string{"Phase phase-1 verified", "Evidence:", "exit 0", "Paused for review", "Tell me whether"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("visible review summary missing %q: %s", want, text.String())
		}
	}
}

func TestCodePlanRunTurnReviewCorrectionsAcceptance(t *testing.T) {
	restore := redirectLogsForTUI(false)
	defer restore()
	b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
	codePlanAnnounce(t, b, m, false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m.next = func(*adkmodel.LLMRequest) *genai.Content {
		return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
	}
	got := codePlanRun(t, ctx, b, "approve and review each phase", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanReviewEachPhase})
	codePlanAssertReviewSummary(t, got)
	before := codePlanSnapshot(t, b)
	if before.Document.CodeReviewPending != "phase-1" {
		t.Fatalf("missing durable initial checkpoint: %+v", before)
	}

	stage := 0
	var blocked, revised bool
	m.next = func(req *adkmodel.LLMRequest) *genai.Content {
		stage++
		switch stage {
		case 1:
			// A correction request is not approval to begin a later phase.
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-2", Status: "running"}, m.calls)
		case 2:
			r := codePlanLastResponse(req, "update_plan")
			blocked = r != nil && r["status"] != "ok"
			steps := before.Definition().Steps
			// Reset rather than append the marker on reverification, and print
			// distinct evidence proving the revised command actually executed.
			steps[0].Verify = "printf phase1 > marker; test \"$(cat marker)\" = phase1 && printf correction-verified"
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Action: tools.UpdatePlanRevise, Revision: &agent.PlanRevisionRequest{PlanID: before.PlanID, BaseRevision: before.Revision, Reason: "User requested a correction during review: make phase-one verification repeatable without duplicating its marker", Steps: steps}}, m.calls)
		case 3:
			r := codePlanLastResponse(req, "update_plan")
			revised = r != nil && r["status"] == "applied"
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
		default:
			return genai.NewContentFromText("Corrections are ready for review.", "model")
		}
	}
	got = codePlanRun(t, ctx, b, "Fix the reviewed phase before continuing", backend.TurnOptions{})
	codePlanAssertReviewSummary(t, got)
	after := codePlanSnapshot(t, b)
	if !blocked || !revised || stage != 3 {
		t.Fatalf("correction tools/checkpoint path incomplete: blocked=%v revised=%v calls=%d", blocked, revised, stage)
	}
	if after.Document.CodeReviewPending != "phase-1" || after.Document.CodeExecutionMode != agent.CodePlanReviewEachPhase || after.Document.Results != "" || after.Steps[0].Status != "complete" || !strings.Contains(after.Steps[0].Evidence, "correction-verified") || after.Steps[1].Status != "pending" || after.Steps[1].Evidence != "" {
		t.Fatalf("correction did not reverify and retain the review boundary: %+v", after)
	}
	if raw, err := os.ReadFile(filepath.Join(b.workingDir, "marker")); err != nil || string(raw) != "phase1" {
		t.Fatalf("correction crossed phase boundary: marker=%q err=%v", raw, err)
	}
	codePlanAssertUserTurns(t, b, 4)
	codePlanFinishScript(m)
	codePlanRun(t, ctx, b, "Yes, begin phase two now.", backend.TurnOptions{})
	codePlanAssertFinished(t, b, agent.CodePlanReviewEachPhase)
	codePlanAssertUserTurns(t, b, 5)
}

func TestCodePlanRunTurnAskModeIsolationAcceptance(t *testing.T) {
	restore := redirectLogsForTUI(false)
	defer restore()
	b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
	codePlanAnnounce(t, b, m, false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	calls := 0
	m.next = func(*adkmodel.LLMRequest) *genai.Content {
		calls++
		if calls == 1 {
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
		}
		cancel()
		return genai.NewContentFromText("Execution interrupted after phase one.", "model")
	}
	ch, err := b.RunTurn(ctx, "approve and run to completion", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanRunToCompletion})
	if err != nil {
		t.Fatal(err)
	}
	drained := make(chan struct{})
	go func() {
		for range ch {
		}
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(25 * time.Second):
		t.Fatal("interrupted execution did not terminate")
	}
	before := codePlanSnapshot(t, b)
	if before.Document.CodeExecutionMode != agent.CodePlanRunToCompletion || before.Steps[0].Status != "complete" || before.Steps[1].Status != "pending" {
		t.Fatalf("expected an approved unfinished execution: %+v", before)
	}

	askCalls := 0
	const answer = "Phase one passed; phase two is still pending."
	m.next = func(*adkmodel.LLMRequest) *genai.Content {
		askCalls++
		return genai.NewContentFromText(answer, "model")
	}
	askCtx, askCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer askCancel()
	got := codePlanRun(t, askCtx, b, "Explain the current progress without executing anything", backend.TurnOptions{AskMode: true})
	if askCalls != 1 {
		t.Fatalf("Ask mode automatically continued approved work: model calls=%d", askCalls)
	}
	var visible strings.Builder
	for _, ev := range got {
		if ev.Kind == events.KindText {
			visible.WriteString(ev.Text)
		}
	}
	if !strings.Contains(visible.String(), answer) {
		t.Fatalf("Ask answer was not visible: %s", visible.String())
	}
	after := codePlanSnapshot(t, b)
	if after.Document.CodeExecutionMode != before.Document.CodeExecutionMode || after.Document.Results != "" || after.Steps[0].Evidence != before.Steps[0].Evidence || after.Steps[1].Status != "pending" || after.Steps[1].Evidence != "" {
		t.Fatalf("Ask mode altered execution state: before=%+v after=%+v", before, after)
	}
	if raw, err := os.ReadFile(filepath.Join(b.workingDir, "marker")); err != nil || string(raw) != "phase1" {
		t.Fatalf("Ask mode executed the next verifier: marker=%q err=%v", raw, err)
	}
	codePlanAssertUserTurns(t, b, 4)
	codePlanFinishScript(m)
	codePlanRun(t, askCtx, b, "continue", backend.TurnOptions{})
	codePlanAssertFinished(t, b, agent.CodePlanRunToCompletion)
	codePlanAssertUserTurns(t, b, 5)
}

func TestCodePlanRunTurnModeSurvivesCompactionAndRestartAcceptance(t *testing.T) {
	restore := redirectLogsForTUI(false)
	defer restore()
	for _, mode := range []agent.CodePlanExecutionMode{agent.CodePlanRunToCompletion, agent.CodePlanReviewEachPhase} {
		t.Run(string(mode), func(t *testing.T) {
			dir, workspace := t.TempDir(), t.TempDir()
			b, m := codePlanAcceptanceBackend(t, dir, workspace, "")
			codePlanAnnounce(t, b, m, false)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			calls := 0
			m.next = func(*adkmodel.LLMRequest) *genai.Content {
				calls++
				if calls == 1 {
					return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
				}
				// Simulate a user cancellation after durable phase-one verification.
				cancel()
				return genai.NewContentFromText("Interrupted after the verified phase.", "model")
			}
			ch, err := b.RunTurn(ctx, "approve execution", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: mode})
			if err != nil {
				t.Fatal(err)
			}
			drained := make(chan struct{})
			go func() {
				for range ch {
				}
				close(drained)
			}()
			select {
			case <-drained:
			case <-time.After(25 * time.Second):
				t.Fatal("cancelled/review turn did not terminate")
			}
			before := codePlanSnapshot(t, b)
			if before.Steps[0].Status != "complete" || before.Steps[1].Status != "pending" {
				t.Fatalf("bad interrupted fixture: %+v", before)
			}
			id := b.sessionID
			summary := []*adksession.Event{{ID: "execution-compacted-summary", Author: "model", LLMResponse: modelTextResponse("[Context Summary — previous messages compacted]")}}
			if _, err := b.fileStore.ArchiveAndReplaceEvents(codeAppName, b.effectiveUserID(), id, summary); err != nil {
				t.Fatal(err)
			}
			b, m = codePlanAcceptanceBackend(t, dir, workspace, id)
			after := codePlanSnapshot(t, b)
			if after.Document.CodeExecutionMode != mode || after.Document.CodeReviewPending != before.Document.CodeReviewPending || after.Steps[0].Evidence != before.Steps[0].Evidence || after.PlanID != before.PlanID {
				t.Fatalf("compaction/restart lost trusted state: before=%+v after=%+v", before, after)
			}
			m.next = func(*adkmodel.LLMRequest) *genai.Content {
				return genai.NewContentFromText("Phase one remains available for review.", "model")
			}
			resumeCtx, resumeCancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer resumeCancel()
			if mode == agent.CodePlanReviewEachPhase {
				codePlanRun(t, resumeCtx, b, "What did phase one verify?", backend.TurnOptions{})
				retained := codePlanSnapshot(t, b)
				if retained.Document.CodeReviewPending != before.Document.CodeReviewPending || retained.Sequence != before.Sequence {
					t.Fatal("restored question acknowledged review")
				}
			}
			codePlanFinishScript(m)
			codePlanRun(t, resumeCtx, b, "alright, let's continue, all good so far", backend.TurnOptions{})
			codePlanAssertFinished(t, b, mode)
			turns := 1
			if mode == agent.CodePlanReviewEachPhase {
				turns++
			}
			codePlanAssertUserTurns(t, b, turns)
			t.Logf("%s survives disk compaction and fresh backend restart, preserves phase-one evidence and completes phase two", mode)
		})
	}
}

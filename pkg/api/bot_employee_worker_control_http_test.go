package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/internal/testutil/botfiles"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEmployeeWorkerControlHTTPAcceptance(t *testing.T) {
	if runIsolatedBotWorkflow(t) {
		return
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, scenario := range []string{"correction", "argument-recovery", "stop", "approval", "watchdog", "stop-known"} {
			t.Run(string(scope)+"/"+scenario, func(t *testing.T) {
				ctx := context.Background()
				dir := t.TempDir()
				_, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
				if err != nil {
					t.Fatal(err)
				}
				botfiles.InstallForTest(t, db)
				defer func() { _ = db.Close() }()
				org := &store.Organization{ID: uuid.NewString(), Slug: "private-chat", Name: "Private", Status: "active"}
				if err = db.Organizations().Create(ctx, org); err != nil {
					t.Fatal(err)
				}
				if err = db.ProvisionOrg(ctx, org.ID, org.Slug); err != nil {
					t.Fatal(err)
				}
				ods, err := db.ForOrg(org.Slug)
				if err != nil {
					t.Fatal(err)
				}
				team := &store.Team{ID: uuid.NewString(), Slug: "team", Name: "Team", SchemaName: "team_team"}
				if err = ods.Teams().CreateTeam(ctx, team); err != nil {
					t.Fatal(err)
				}
				owner := uuid.NewString()
				if err = db.Users().Create(ctx, &store.User{ID: owner, Email: owner + "@example.test", DisplayName: "Owner", Status: "active"}); err != nil {
					t.Fatal(err)
				}
				if err = db.Organizations().AddMember(ctx, owner, org.ID, "member"); err != nil {
					t.Fatal(err)
				}
				if err = ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: owner, TeamID: team.ID, Role: "member"}); err != nil {
					t.Fatal(err)
				}
				principal := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true, Scopes: []string{"chat", "tool:execute"}}
				ctx, err = execution.WithPrincipal(ctx, principal)
				if err != nil {
					t.Fatal(err)
				}
				ctx = store.WithTenantContext(ctx, &store.TenantContext{UserID: owner, OrgSlug: org.Slug, TeamSlug: team.Slug})
				repo := ods.ForTeam(team.Slug).Bots()
				if scope == store.BotScopePersonal {
					repo = ods.ForUser(owner).Bots()
				}
				ctx, err = execution.WithAuthenticationEvidence(ctx, execution.AuthenticationEvidence{Method: principal.Authentication, ExpiresAt: time.Now().Add(time.Hour)})
				if err != nil {
					t.Fatal(err)
				}
				registry := execution.NewBotTurnAuthorizationRegistry(32)
				defer registry.Close()
				ctx = store.WithServices(ctx, &store.Services{Bots: repo, PersonalBots: ods.ForUser(owner).Bots(), Sessions: ods.ForTeam(team.Slug).Sessions(), PersonalSessions: ods.ForUser(owner).Sessions(), BotInteractiveReady: true, BotTurnRegistry: registry})
				router := mux.NewRouter()
				registerBotRoutes(router)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requestCtx, cancel := context.WithCancel(ctx)
					stop := context.AfterFunc(r.Context(), cancel)
					defer stop()
					defer cancel()
					router.ServeHTTP(w, r.WithContext(requestCtx))
				}))
				defer server.Close()
				request := func(method, path, body string, status int) []byte {
					t.Helper()
					q, _ := http.NewRequest(method, server.URL+path+"?scope="+string(scope), strings.NewReader(body))
					q.Header.Set("Content-Type", "application/json")
					r, e := server.Client().Do(q)
					if e != nil {
						t.Fatal(e)
					}
					defer r.Body.Close()
					var raw []byte
					if strings.Contains(path, "/events") && r.StatusCode == http.StatusOK {
						scanner := bufio.NewScanner(r.Body)
						for scanner.Scan() {
							line := scanner.Text()
							raw = append(raw, []byte(line+"\n")...)
							if line == "event: replay_complete" {
								break
							}
						}
						if e := scanner.Err(); e != nil {
							t.Fatal(e)
						}
					} else {
						raw, _ = io.ReadAll(r.Body)
					}
					if r.StatusCode != status {
						t.Fatalf("%s: %d: %s", path, r.StatusCode, raw)
					}
					return raw
				}
				var b store.Bot
				if scope == store.BotScopeTeam {
					request("POST", "/api/studio/bots", `{"name":"Private Employee","idempotency_key":"denied-team"}`, 403)
					v, e := store.NewBotVersionForCreation(ctx, uuid.MustParse(owner))
					if e != nil {
						t.Fatal(e)
					}
					v.Charter = "Take responsibility for the owner's goals and deliver useful, verified outcomes. Perform routine work within your authorized mandate and existing permissions without extra review. Escalate genuine ambiguity or actions outside that scope for clarification or authorization. A request or this charter does not itself grant permission for external side effects."
					seeded, e := repo.Create(ctx, store.BotCreateRequest{Name: "Private Employee", OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: "create"})
					if e != nil {
						t.Fatal(e)
					}
					b = *seeded
				} else if err = json.Unmarshal(request("POST", "/api/studio/bots", `{"name":"Private Employee","idempotency_key":"create"}`, 201), &b); err != nil {
					t.Fatal(err)
				}
				path := "/api/studio/bots/" + b.ID.String() + "/messages"
				body := fmt.Sprintf(`{"version":%d,"instructions":"Inspect the violet signal","idempotency_key":"private"}`, b.Version)
				var admitted, replay store.BotMessageReceipt
				if err = json.Unmarshal(request("POST", path, body, 202), &admitted); err != nil {
					t.Fatal(err)
				}
				_ = json.Unmarshal(request("POST", path, body, 202), &replay)
				if replay.Run.ID != admitted.Run.ID {
					t.Fatal("duplicate admission")
				}
				input, err := repo.(store.BotRuntimeStore).LoadRunInput(ctx, b.ID, admitted.Run.ID)
				if err != nil {
					t.Fatal(err)
				}
				id := execution.BotRunIdentity{BotID: b.ID, RunID: input.Run.ID, Version: b.Version, ActorID: owner, OrgSlug: org.Slug, TeamSlug: team.Slug}
				workerCtx := execution.WithBotRunIdentity(ctx, id)
				workerCtx, runtimeCancel := context.WithTimeout(workerCtx, 5*time.Second)
				defer runtimeCancel()
				lease, err := repo.ClaimRun(workerCtx, store.BotClaimRequest{BotID: b.ID, RunID: input.Run.ID, WorkerID: "private-http", ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				auth, err := registry.Authorizer(id, *input.Run.CallerCeiling, func(c context.Context, p execution.Principal) (execution.Principal, error) { return p, c.Err() })
				if err != nil {
					t.Fatal(err)
				}
				if !input.Run.IsInteractiveChat() {
					t.Fatal("HTTP admission substituted legacy execution")
				}
				input.Run.Lease, input.Run.Status = lease, store.RunRunning
				req := bot.RunRequest{Bot: input.Bot, Version: input.Version, Run: input.Run, Principal: principal, Authorization: auth, Budget: &botChatTestBudget{}, Instructions: input.Instructions, Work: input.Work}
				var reviewed atomic.Bool
				reviewed.Store(true)
				var guardCalls atomic.Int64
				var guard execution.PolicyGuard = employeeHTTPGuard{reviewed: &reviewed, calls: &guardCalls}
				if scenario == "approval" {
					guard = employeeInteractiveUnitGuard{}
				}
				workerCtx = bot.WithApprovalStore(workerCtx, repo)
				workerCtx = agent.WithBotPolicyRuntime(workerCtx, agent.BotPolicyRuntime{Classifier: botChatTestClassifier{}, Guard: guard})

				ss := ods.ForTeam(team.Slug).Sessions()
				if scope == store.BotScopePersonal {
					ss = ods.ForUser(owner).Sessions()
				}
				entered, release := make(chan struct{}), make(chan struct{})
				var constructions, dispatches, clockOffset atomic.Int64
				read, e := functiontool.New(functiontool.Config{Name: "read_file", Description: "Scoped inspection"}, func(c tool.Context, _ map[string]any) (map[string]any, error) {
					if dispatches.Add(1) == 1 {
						close(entered)
					}
					if scenario == "approval" {
						return map[string]any{"content": "PRIVATE_HTTP_EVIDENCE"}, nil
					}
					select {
					case <-release:
					case <-c.Done():
						return nil, c.Err()
					}
					return map[string]any{"content": "PRIVATE_HTTP_EVIDENCE"}, nil
				})
				if e != nil {
					t.Fatal(e)
				}
				var workerLLM model.LLM = NewMockLLM(ToolCallTurn("read_file", map[string]any{"path": "source"}), TextTurn("PRIVATE_HTTP_WORKER"), TextTurn("PRIVATE_HTTP_IMPROVED"))
				if scenario == "stop-known" {
					var modelCalls atomic.Int64
					workerLLM = &agentCheckModel{run: func(c context.Context, q *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
						if modelCalls.Add(1) > 1 {
							return NewMockLLM(TextTurn("PRIVATE_HTTP_IMPROVED")).GenerateContent(c, q, false)
						}
						return func(yield func(*model.LLMResponse, error) bool) { close(entered); <-c.Done(); yield(nil, c.Err()) }
					}}
				}
				parent := &employeeControlHTTPModel{t: t, req: &req, entered: entered, release: release, argumentRecovery: scenario == "argument-recovery", stop: scenario == "stop" || scenario == "stop-known", knownStop: scenario == "stop-known", approval: scenario == "approval", watchdog: scenario == "watchdog", clockOffset: &clockOffset}
				var service *botEmployeeChatService
				factory := func(c context.Context, q bot.RunRequest) (*BotChatResources, error) {
					service = bot.EmployeeWorkerControlServiceFromContext(c).(*botEmployeeChatService)
					if scenario == "watchdog" {
						service.clock = &botEmployeeWorkerClock{Now: func() time.Time { return time.Now().Add(time.Duration(clockOffset.Load())) }, Cadence: time.Millisecond}
					}
					runtime, err := BindBotChatPolicyRuntime(c, agent.BotPolicyRuntime{Classifier: botChatTestClassifier{}, Guard: guard})
					if err != nil {
						return nil, err
					}
					controls, err := agent.NewBotEmployeeWorkerControlTools(&q, func(tc tool.Context) (tool.Context, error) {
						if tc.SessionID() != q.Run.SessionID.String() {
							return nil, store.ErrBotForbidden
						}
						return tc, botWorkBoundary(tc, q)
					})
					if err != nil {
						return nil, err
					}
					resources := &BotChatResources{Authorization: auth, PolicyRuntime: &runtime, Agent: agent.NewChatAgent(parent, controls, nil, ss, &agent.SystemPromptBuilder{}, false, false), SessionService: ss, AppName: studioChatAppName, Transcript: repo.(store.BotTranscriptStore), Work: repo.(store.BotWorkStore), Cleanup: func() {}}
					resources.WorkerFactory = func(c context.Context, w BotEmployeeWorkerRequest) (*BotChatResources, error) {
						if w.Request.Authorization != auth || w.Request.Budget != req.Budget || w.Request.Run.SessionID != req.Run.SessionID {
							t.Error("worker replaced execution authority")
						}
						constructions.Add(1)
						return &BotChatResources{Agent: agent.NewChatAgent(workerLLM, []tool.Tool{read}, nil, w.Sessions, &agent.SystemPromptBuilder{}, false, false), SessionService: w.Sessions, AppName: studioChatAppName, Cleanup: func() {}}, nil
					}
					return resources, nil
				}
				adapter, e := NewBotChatRuntimeAdapter(factory)
				if e != nil {
					t.Fatal(e)
				}
				result, e := adapter.Start(workerCtx, req, func(context.Context, bot.RuntimeEvent) error { return nil })
				if e != nil {
					t.Fatalf("runtime: %v %+v", e, result)
				}
				if scenario == "approval" {
					if result.Status != store.RunWaitingApproval || dispatches.Load() != 0 {
						t.Fatalf("approval executed early: %+v effects=%d", result, dispatches.Load())
					}
					finish := store.BotRunCommit{Lease: lease, Status: result.Status, Checkpoint: result.Checkpoint, Report: result.Report, Usage: result.Usage}
					if err := repo.CommitRun(workerCtx, finish); err != nil {
						t.Fatal(err)
					}
					var approvals struct {
						Approvals []store.BotApproval `json:"approvals"`
					}
					if err := json.Unmarshal(request("GET", "/api/studio/bots/"+b.ID.String()+"/approvals", "", 200), &approvals); err != nil || len(approvals.Approvals) != 1 {
						t.Fatalf("approval HTTP: %+v %v", approvals, err)
					}
					approval := approvals.Approvals[0]
					approvalPath := "/api/studio/bots/" + b.ID.String() + "/approvals/" + approval.ID.String() + "/approve-and-continue"
					request("POST", approvalPath, `{"action_digest":"`+strings.Repeat("0", 64)+`"}`, 409)
					request("POST", approvalPath, `{"action_digest":"`+approval.ActionDigest+`"}`, 202)
					input, err = repo.(store.BotRuntimeStore).LoadRunInput(ctx, b.ID, req.Run.ID)
					if err != nil {
						t.Fatal(err)
					}
					lease, err = repo.ClaimRun(workerCtx, store.BotClaimRequest{BotID: b.ID, RunID: req.Run.ID, WorkerID: "private-http-resume", ExpiresAt: time.Now().Add(time.Minute)})
					if err != nil {
						t.Fatal(err)
					}
					req.Run = input.Run
					req.Run.Lease, req.Run.Status = lease, store.RunRunning
					guard = employeeInteractiveAllowGuard{}
					finalModel := &agentCheckModel{run: func(c context.Context, q *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
						return func(yield func(*model.LLMResponse, error) bool) {
							yield(nil, errors.New("final report interrupted after exact action"))
						}
					}}
					resumeAdapter, err := NewBotChatRuntimeAdapter(func(c context.Context, q bot.RunRequest) (*BotChatResources, error) {
						r, e := factory(c, q)
						if e == nil {
							r.Agent = agent.NewChatAgent(finalModel, nil, nil, ss, &agent.SystemPromptBuilder{}, false, false)
						}
						return r, e
					})
					if err != nil {
						t.Fatal(err)
					}
					resumed, err := resumeAdapter.Resume(workerCtx, req, func(context.Context, bot.RuntimeEvent) error { return nil })
					if err == nil || dispatches.Load() != 1 {
						t.Fatalf("exact resume: %+v %v effects=%d", resumed, err, dispatches.Load())
					}
					if _, err := resumeAdapter.Resume(workerCtx, req, func(context.Context, bot.RuntimeEvent) error { return nil }); err == nil {
						t.Fatal("consumed action replayed")
					}
					for _, state := range service.ledger.Workers {
						if state.Lifecycle != store.BotWorkerCompleted || state.Settlement != store.BotWorkerEffectsKnown {
							t.Fatalf("approval control not settled: %+v", state)
						}
					}
					// Reconstruct A's actual resume transcript, then obtain B through
					// a fresh joined continuation and authenticate its DB replay.
					rows, e := ss.(store.BotTranscriptReader).ReadBotTranscript(workerCtx, req.Run.SessionID, 0, 200)
					if e != nil {
						t.Fatal(e)
					}
					var history []*session.Event
					for _, row := range rows {
						history = append(history, row.Event)
					}
					workerLLM = NewMockLLM(ToolCallTurn("read_file", map[string]any{"path": "second-source"}), TextTurn("PRIVATE_SECOND_WORKER"))
					captureB := &botApprovalCapture{store: repo, req: req}
					ctxB := agent.WithBotPolicyRuntime(execution.WithBotTurnAuthorizer(workerCtx, auth), agent.BotPolicyRuntime{Classifier: botChatTestClassifier{}, Guard: employeeInteractiveUnitGuard{}, Approvals: captureB})
					serviceB := &botEmployeeChatService{req: req, owner: ctxB, resources: service.resources, capture: captureB, workers: map[string]*botEmployeeWorker{}}
					defer serviceB.close()
					if e := serviceB.restore(botConversationAppendEvents{appended: history}); e != nil {
						t.Fatal(e)
					}
					var workerID string
					for id := range serviceB.workers {
						workerID = id
					}
					state := serviceB.ledger.Workers[workerID]
					continued, e := serviceB.Continue(bot.WithEmployeeWorkerInvocation(ctxB, bot.EmployeeWorkerInvocation{FunctionCallID: "second-approval", OriginalRun: &req}), bot.EmployeeWorkerContinueRequest{WorkerID: workerID, ExpectedSequence: state.Sequence, Message: "Inspect a different source"})
					if e != nil {
						t.Fatal(e)
					}
					boundary, e := serviceB.Await(ctxB, bot.EmployeeWorkerAwaitRequest{WorkerID: workerID, ExpectedSequence: continued.Snapshot.Sequence, Condition: bot.EmployeeWorkerWaitBoundary, WaitMillis: 1000})
					if e != nil || boundary.Lifecycle != store.BotWorkerWaitingApproval {
						t.Fatalf("B wait: %+v %v", boundary, e)
					}
					serviceB.joinWorkers()
					waitingB, ok := captureB.checkpoint()
					if !ok {
						t.Fatal("missing B")
					}
					freshB, loadErr := repo.(store.BotWorkStore).LoadWork(workerCtx, lease)
					if loadErr != nil {
						t.Fatal(loadErr)
					}
					waitingB.Report.Work = store.BuildBotWorkProjection(freshB)
					messageB := bot.EmployeeMessageFallback(waitingB.Status, waitingB.Report, nil)
					waitingB.Report.EmployeeMessage = &messageB
					if e := repo.CommitRun(workerCtx, store.BotRunCommit{Lease: lease, Status: waitingB.Status, Checkpoint: waitingB.Checkpoint, Report: waitingB.Report, Usage: waitingB.Usage}); e != nil {
						t.Fatalf("B commit: %v work-validation=%v message=%v report=%+v", e, store.ValidateBotWorkCompletion(freshB, store.BotRunCommit{Lease: lease, Status: waitingB.Status, Report: waitingB.Report}), waitingB.Report.ValidateEmployeeMessage(waitingB.Status, freshB), waitingB.Report)
					}
					approvalB := captureB.approval
					if approvalB.ID == approval.ID || approvalB.ActionDigest == approval.ActionDigest || dispatches.Load() != 1 {
						t.Fatal("B lost distinct exact nonexecution")
					}
					request("POST", "/api/studio/bots/"+b.ID.String()+"/approvals/"+approvalB.ID.String()+"/approve-and-continue", `{"action_digest":"`+approvalB.ActionDigest+`"}`, 202)
					input, e = repo.(store.BotRuntimeStore).LoadRunInput(ctx, b.ID, req.Run.ID)
					if e != nil {
						t.Fatal(e)
					}
					lease, e = repo.ClaimRun(workerCtx, store.BotClaimRequest{BotID: b.ID, RunID: req.Run.ID, WorkerID: "second-resume", ExpiresAt: time.Now().Add(time.Minute)})
					if e != nil {
						t.Fatal(e)
					}
					req.Run = input.Run
					req.Run.Lease, req.Run.Status = lease, store.RunRunning
					finalModel.run = func(c context.Context, q *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
						return NewMockLLM(TextTurn("The exact approved action completed.")).GenerateContent(c, q, false)
					}
					resumedB, e := resumeAdapter.Resume(workerCtx, req, func(context.Context, bot.RuntimeEvent) error { return nil })
					if e != nil || resumedB.Status != store.RunSucceeded || dispatches.Load() != 2 {
						t.Fatalf("B exact resume: %+v %v effects=%d", resumedB, e, dispatches.Load())
					}
					if _, e := resumeAdapter.Resume(workerCtx, req, func(context.Context, bot.RuntimeEvent) error { return nil }); e == nil {
						t.Fatal("B consumed replay")
					}
					home := request("GET", "/api/studio/bots/"+b.ID.String()+"/sessions/"+b.HomeSessionID.String()+"/events", "", 200)
					for _, private := range []string{"PRIVATE_HTTP_EVIDENCE", "PRIVATE_HTTP_WORKER", store.BotPrivateWorkerControlKey} {
						if strings.Contains(string(home), private) {
							t.Fatalf("approval private leak: %s", private)
						}
					}
					return
				}
				expectedCalls := int64(9)
				if scenario == "argument-recovery" {
					expectedCalls = 4
					if result.Status != store.RunSucceeded {
						t.Fatalf("corrected call not accepted: %+v", result)
					}
					if err := repo.CommitRun(workerCtx, store.BotRunCommit{Lease: lease, Status: result.Status, Checkpoint: result.Checkpoint, Report: result.Report, Usage: result.Usage}); err != nil {
						t.Fatal(err)
					}
					persisted, err := repo.GetRun(ctx, b.ID, req.Run.ID)
					if err != nil || persisted.Status != store.RunSucceeded {
						t.Fatalf("atomic status lost: %+v %v", persisted, err)
					}
				}
				if scenario == "stop" {
					expectedCalls = 8 // Unknown effects retain the mandatory review path.
				}
				expectedDispatches := int64(1)
				if scenario == "stop-known" {
					expectedDispatches = 0
					expectedCalls = 8
				}
				if parent.calls.Load() != expectedCalls || constructions.Load() != 1 || dispatches.Load() != expectedDispatches {
					t.Fatalf("unbounded dispatch parent=%d constructors=%d tools=%d", parent.calls.Load(), constructions.Load(), dispatches.Load())
				}
				rows, e := ss.(store.BotTranscriptReader).ReadBotTranscript(workerCtx, req.Run.SessionID, 0, 100)
				if e != nil {
					t.Fatal(e)
				}
				ledger := store.BotWorkerControlLedger{}
				count := 0
				for _, row := range rows {
					envelope, present, err := store.DecodeBotPrivateWorkerControl(row.Event)
					if err != nil {
						t.Fatal(err)
					}
					if present {
						count++
						ledger, err = store.ReduceBotWorkerControlLedger(ledger, envelope, store.BotWorkerControlGuard{AssignmentOpen: true, Authorized: true, CurrentFence: envelope.Fence, Joined: true})
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				minimumEvents := 7
				if scenario == "argument-recovery" {
					minimumEvents = 3
				}
				if scenario == "stop" {
					minimumEvents = 4
				}
				if count < minimumEvents || len(ledger.Workers) != 1 {
					t.Fatalf("missing durable ledger %+v events=%d", ledger, count)
				}
				// Reconstruct the service from the production SQLite transcript. A stopped
				// unresolved operation stays fenced; restart cannot mint replay authority.
				var restoredEvents []*session.Event
				for _, row := range rows {
					restoredEvents = append(restoredEvents, row.Event)
				}
				restored := &botEmployeeChatService{req: req, owner: workerCtx, resources: service.resources, workers: map[string]*botEmployeeWorker{}}
				if err := restored.restore(botConversationAppendEvents{appended: restoredEvents}); err != nil {
					t.Fatal(err)
				}
				for workerID, state := range restored.ledger.Workers {
					if scenario == "stop" && (state.Lifecycle != store.BotWorkerFenced || state.Settlement != store.BotWorkerEffectsUnknown) {
						t.Fatalf("restart lost fence: %+v", state)
					}
					if scenario == "stop" {
						_, err := restored.Continue(bot.WithEmployeeWorkerInvocation(workerCtx, bot.EmployeeWorkerInvocation{FunctionCallID: "restart-replay", OriginalRun: &req}), bot.EmployeeWorkerContinueRequest{WorkerID: workerID, ExpectedSequence: state.Sequence, Message: "Replay"})
						if !errors.Is(err, store.ErrBotConflict) {
							t.Fatalf("restart allowed replay: %v", err)
						}
					}
				}
				home := request("GET", "/api/studio/bots/"+b.ID.String()+"/sessions/"+b.HomeSessionID.String()+"/events", "", 200)
				for _, private := range []string{"PRIVATE_HTTP_EVIDENCE", "PRIVATE_HTTP_WORKER", "PRIVATE_HTTP_IMPROVED", store.BotPrivateWorkerControlKey} {
					if strings.Contains(string(home), private) {
						t.Fatalf("private worker leaked to Home: %s", private)
					}
				}
				if e = service.finalizationErrorLocked(); e != nil {
					t.Fatal(e)
				}
			})
		}
	}
}

type employeeControlHTTPModel struct {
	t                *testing.T
	req              *bot.RunRequest
	entered, release chan struct{}
	argumentRecovery bool
	recoveryWorker   string
	recoverySequence int64
	stop             bool
	knownStop        bool
	approval         bool
	watchdog         bool
	clockOffset      *atomic.Int64
	stallSequence    int64
	calls            atomic.Int64
}

func (m *employeeControlHTTPModel) Name() string { return "employee-control-http" }
func (m *employeeControlHTTPModel) GenerateContent(ctx context.Context, request *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if m.knownStop && request.Config != nil && request.Config.SystemInstruction != nil {
			for _, part := range request.Config.SystemInstruction.Parts {
				if strings.Contains(part.Text, "BOT_WORK_REVIEW_V1") {
					reviewer := &employeeHTTPModel{t: m.t}
					for response, err := range reviewer.GenerateContent(ctx, request, false) {
						if !yield(response, err) {
							return
						}
					}
					return
				}
			}
		}
		step := m.calls.Add(1)
		var receipt bot.EmployeeWorkerControlReceipt
		var snapshot bot.EmployeeWorkerSnapshot
		found := false
		for i := len(request.Contents) - 1; i >= 0 && !found; i-- {
			for _, part := range request.Contents[i].Parts {
				if part.FunctionResponse == nil {
					continue
				}
				raw, _ := json.Marshal(part.FunctionResponse.Response)
				if part.FunctionResponse.Response["error"] != nil {
					m.t.Logf("control step %d %s: %s", step, part.FunctionResponse.Name, raw)
				}
				switch part.FunctionResponse.Name {
				case "employee_worker_start", "employee_worker_steer", "employee_worker_continue", "employee_worker_stop":
					_ = json.Unmarshal(raw, &receipt)
					snapshot = receipt.Snapshot
				default:
					_ = json.Unmarshal(raw, &snapshot)
				}
				found = true
			}
		}
		call := func(name string, args map[string]any) { yield(turnToResponse(ToolCallTurn(name, args)), nil) }
		if m.argumentRecovery {
			switch step {
			case 1:
				call("employee_worker_start", map[string]any{"message": "Inspect private source"})
			case 2:
				select {
				case <-m.entered:
				case <-ctx.Done():
					yield(nil, ctx.Err())
					return
				}
				m.recoveryWorker, m.recoverySequence = snapshot.WorkerID, snapshot.Sequence
				if m.recoveryWorker == "" {
					m.t.Fatal("missing live worker handle")
				}
				call("employee_worker_await", map[string]any{"worker_id": m.recoveryWorker, "expected_sequence": m.recoverySequence, "condition": "terminal", "wait_millis": 120000})
			case 3:
				last := request.Contents[len(request.Contents)-1]
				feedback := false
				for _, part := range last.Parts {
					if part.FunctionResponse != nil && part.FunctionResponse.Response["error"] != nil {
						feedback = true
					}
				}
				if !feedback {
					m.t.Error("missing corrective feedback")
				}
				close(m.release)
				call("employee_worker_await", map[string]any{"worker_id": m.recoveryWorker, "expected_sequence": m.recoverySequence, "condition": "terminal", "wait_millis": 1000})
			case 4:
				if snapshot.WorkerID != m.recoveryWorker || snapshot.Lifecycle != store.BotWorkerCompleted || snapshot.Result == nil {
					m.t.Errorf("corrected await lost worker: %+v", snapshot)
				}
				yield(turnToResponse(TextTurn("The scoped source was inspected.")), nil)
			default:
				m.t.Error("post-final parent dispatch")
				yield(nil, store.ErrBotConflict)
			}
			return
		}
		switch step {
		case 1:
			call("employee_worker_start", map[string]any{"message": "Inspect private source"})
		case 2:
			if snapshot.WorkerID == "" || snapshot.Result != nil {
				m.t.Errorf("missing early handle: %+v", snapshot)
				yield(nil, store.ErrBotInvalid)
				return
			}
			if m.approval {
				call("employee_worker_await", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence, "condition": string(bot.EmployeeWorkerWaitBoundary), "wait_millis": 1000})
				return
			}
			select {
			case <-m.entered:
			case <-time.After(2 * time.Second):
				m.t.Error("worker never entered scoped tool")
				yield(nil, store.ErrBotConflict)
				return
			}
			call("employee_worker_observe", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": int64(0)})
		case 3, 4:
			if m.watchdog {
				if step == 3 {
					m.clockOffset.Store(int64(2 * time.Minute))
					m.stallSequence = snapshot.Sequence
				} else if snapshot.Sequence != m.stallSequence+1 {
					m.t.Errorf("missing coalesced stall: %+v cursor=%d", snapshot, m.stallSequence)
				}
				call("employee_worker_await", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 2})
				return
			}
			if m.approval {
				if snapshot.Lifecycle != store.BotWorkerWaitingApproval {
					m.t.Errorf("missing approval boundary: %+v", snapshot)
				}
				yield(turnToResponse(TextTurn("The exact private action awaits authorization.")), nil)
				return
			}
			call("employee_worker_observe", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": int64(0)})
		case 5:
			if m.watchdog && snapshot.Sequence != m.stallSequence+1 {
				m.t.Errorf("unchanged intervention repeated: %+v", snapshot)
			}
			if m.stop {
				call("employee_worker_stop", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence})
				return
			}
			call("employee_worker_steer", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence, "message": "Check the actual evidence, not worker prose"})
		case 6:
			if m.stop {
				if m.knownStop {
					if snapshot.Lifecycle != store.BotWorkerStopped || snapshot.Settlement != store.BotWorkerEffectsKnown {
						m.t.Errorf("stop did not join known effects: %+v", snapshot)
					}
					call("employee_worker_continue", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence, "message": "Choose another method using retained history"})
					return
				}
				if snapshot.Lifecycle != store.BotWorkerFenced || snapshot.Settlement != store.BotWorkerEffectsUnknown {
					m.t.Errorf("late result did not fence unresolved effect: %+v", snapshot)
				}
				call("employee_worker_await", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence - 1, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 1000})
				return
			}
			if receipt.Applied {
				m.t.Error("steering applied before joined boundary")
			}
			close(m.release)
			call("employee_worker_await", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 1000})
		case 7:
			if m.knownStop {
				call("employee_worker_await", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 1000})
				return
			}
			if m.stop {
				yield(turnToResponse(TextTurn("The worker was stopped and joined. Its unresolved operation is fenced and must not be replayed.")), nil)
				return
			}
			if snapshot.Result == nil || snapshot.Result.PrivateText != "PRIVATE_HTTP_WORKER" {
				m.t.Errorf("missing joined result: %+v", snapshot)
				yield(nil, store.ErrBotConflict)
				return
			}
			call("employee_worker_continue", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence, "message": "Improve the retained result"})
		case 8:
			if m.knownStop {
				if snapshot.Lifecycle != store.BotWorkerCompleted || snapshot.Result == nil || snapshot.Result.PrivateText != "PRIVATE_HTTP_IMPROVED" {
					m.t.Errorf("known stop continuation: %+v", snapshot)
				}
				yield(turnToResponse(TextTurn("The safely stopped worker used a different method and completed.")), nil)
				return
			}
			call("employee_worker_await", map[string]any{"worker_id": snapshot.WorkerID, "expected_sequence": snapshot.Sequence, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 1000})
		case 9:
			if m.knownStop {
				yield(turnToResponse(TextTurn("The safely stopped worker used a different method and completed.")), nil)
				return
			}
			if snapshot.Result == nil || snapshot.Result.PrivateText != "PRIVATE_HTTP_IMPROVED" {
				m.t.Errorf("missing retained correction: %+v", snapshot)
				yield(nil, store.ErrBotConflict)
				return
			}
			yield(turnToResponse(TextTurn("The scoped source was inspected and the result improved.")), nil)
		default:
			m.t.Error("unexpected extra parent dispatch")
			yield(nil, store.ErrBotConflict)
		}
	}
}

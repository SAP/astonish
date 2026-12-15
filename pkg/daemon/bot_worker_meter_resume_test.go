package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/SAP/astonish/internal/testutil/botfiles"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
)

type durabilityCostPool struct {
	workerTestPool
	mu     sync.Mutex
	active map[string]store.BotExecutorIdentity
}

func (p *durabilityCostPool) BindBotRunExecutor(_ string, r store.BotExecutorReservation, commit sandbox.BotExecutorCommit) error {
	_, err := commit(func() (*store.BotExecutorIdentity, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		i := store.BotExecutorIdentity{Reservation: r, Backend: r.Home.Backend, DeploymentLocator: "controlled", ResourceName: r.CanonicalSessionID, ResourceID: r.Generation.String()}
		p.active[i.ResourceID] = i
		return &i, nil
	})
	return err
}
func (p *durabilityCostPool) ReleaseBotRunExecutor(i store.BotExecutorIdentity) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, i.ResourceID)
	return nil
}
func (p *durabilityCostPool) verify(_ context.Context, i store.BotExecutorIdentity) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.active[i.ResourceID]; ok {
		return store.ErrBotConflict
	}
	return nil
}

type durabilityCostBackend struct {
	*knowledgeHTTPBackend
	pool *durabilityCostPool
}

func (b *durabilityCostBackend) PrepareBotRunExecutor(_ context.Context, r store.BotExecutorReservation, commit sandbox.BotExecutorCommit) (*store.BotExecutorIdentity, error) {
	var out *store.BotExecutorIdentity
	err := b.pool.BindBotRunExecutor("", r, func(work func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
		var err error
		out, err = commit(work)
		return out, err
	})
	return out, err
}
func (b *durabilityCostBackend) RevokeBotRunExecutor(_ context.Context, i store.BotExecutorIdentity) error {
	return b.pool.ReleaseBotRunExecutor(i)
}
func (b *durabilityCostBackend) VerifyBotRunExecutor(c context.Context, i store.BotExecutorIdentity) error {
	return b.pool.verify(c, i)
}

type durabilityCostRuntime struct {
	bot.Runtime
	t        *testing.T
	repo     store.BotStore
	selected model.LLM
	resume   bool
	now      func() time.Time
}

func (r *durabilityCostRuntime) Cancel(context.Context, store.BotLease) error { return nil }
func (r *durabilityCostRuntime) Start(ctx context.Context, q bot.RunRequest, _ bot.EventSink) (bot.RunResult, error) {
	if err := q.Budget.ReserveTool(ctx, "free-read"); err != nil {
		return bot.RunResult{}, err
	}
	llm, err := provider.NewBudgetLLM(r.selected, q.Budget, botModelBudgetOptions(r.selected, provider.BudgetLLMOptions{EstimateInput: func(context.Context, *model.LLMRequest) (int64, error) { return 100, nil }}))
	if err != nil {
		return bot.RunResult{}, err
	}
	for _, err := range llm.GenerateContent(ctx, &model.LLMRequest{}, false) {
		if err != nil {
			return bot.RunResult{}, err
		}
	}
	usage := q.Budget.(interface{ Usage() store.BotUsage }).Usage()
	binding := store.BotProgressBinding{BotID: q.Bot.ID, RunID: q.Run.ID, SessionID: q.Run.SessionID, Version: q.Run.Version, Task: q.Run.Task, WorkRevision: q.Work.Revision}
	state, err := q.ProgressStore.CheckpointProgress(ctx, store.BotProgressCheckpointRequest{Mutation: store.BotProgressMutation{Lease: q.Run.Lease, Binding: binding}, State: store.BotProgressState{SchemaVersion: 1, Phase: store.BotProgressSuspended, Checkpoint: &store.BotProgressCheckpoint{Kind: store.BotProgressCheckpointV1, SchemaVersion: 1, Binding: binding, Revision: 1, TurnID: uuid.New(), ContextRef: "private:cost", ContextDigest: strings.Repeat("a", 64), NextEligibleAt: r.now().Add(time.Second), Usage: usage}}})
	return bot.RunResult{Status: store.RunQueued, ProgressCheckpoint: state, Usage: usage}, err
}
func (r *durabilityCostRuntime) Resume(ctx context.Context, q bot.RunRequest, _ bot.EventSink) (bot.RunResult, error) {
	r.t.Log("cost runtime resumed")
	if !r.resume {
		return bot.RunResult{}, store.ErrBotUnsupported
	}
	binding := store.BotProgressBinding{BotID: q.Bot.ID, RunID: q.Run.ID, SessionID: q.Run.SessionID, Version: q.Run.Version, Task: q.Run.Task, WorkRevision: q.Work.Revision}
	if _, err := q.ProgressStore.ContinueProgress(ctx, store.BotProgressContinueRequest{Mutation: store.BotProgressMutation{Lease: q.Run.Lease, Binding: binding, ExpectedRevision: q.Progress.Checkpoint.Revision}, CheckpointRevision: q.Progress.Checkpoint.Revision, Reason: store.BotProgressReasonRecovery}); err != nil {
		return bot.RunResult{}, fmt.Errorf("continue cost: %w", err)
	}
	if err := q.Budget.ReserveTool(ctx, "continuation-free-read"); err != nil {
		return bot.RunResult{}, err
	}
	llm, err := provider.NewBudgetLLM(r.selected, q.Budget, botModelBudgetOptions(r.selected, provider.BudgetLLMOptions{EstimateInput: func(context.Context, *model.LLMRequest) (int64, error) { return 100, nil }}))
	if err != nil {
		return bot.RunResult{}, err
	}
	for _, err := range llm.GenerateContent(ctx, &model.LLMRequest{}, false) {
		if err != nil {
			return bot.RunResult{}, err
		}
	}
	return bot.RunResult{Status: store.RunSucceeded, Report: reviewedRecoveryReply(r.t, r.repo, ctx, q.Run.Lease, "review ready")}, nil
}

// Controlled compute/model; started daemon worker and real loopback HTTP/SQLite.
func TestBotCostDeliveryDurabilityHTTP(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprintf("unknown=%v", unknown), func(t *testing.T) {
			clock := newFakeClock(time.Now().UTC())
			db, owner := setupChannelResolverFixture(t, "cost-durable", "team", "telegram", "123")
			org, err := db.ForOrg("cost-durable")
			if err != nil {
				t.Fatal(err)
			}
			repo := org.ForUser(owner).Bots()
			auth, _ := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: "cost-durable", TeamSlug: "team", Authenticated: true})
			// Reviewed progress configuration needs the same trusted operator
			// ceiling as production; a saved policy is not its own authority.
			auth = store.WithBotMandateAdmission(auth, func(ctx context.Context, ref store.BotMandateRef) (store.BotMandatePolicy, error) {
				policy, err := authorizedHTTPPolicy(ctx, ref)
				policy.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
				return policy, err
			})
			pool := &durabilityCostPool{active: make(map[string]store.BotExecutorIdentity)}
			home := &durabilityCostBackend{knowledgeHTTPBackend: &knowledgeHTTPBackend{fileFirstHTTPBackend: fileFirstHTTPBackend{setupHomeFilesBackend: setupHomeFilesBackend{documentsRoot: t.TempDir()}}, root: t.TempDir()}, pool: pool}
			if err = db.(*entstore.Store).InstallBotContentHomeBackend(home); err != nil {
				t.Fatal(err)
			}
			selected := &botGenerationModel{LLM: &generationCaptureModel{}, price: botDecimalModelPrice("0.000001", "0.000002")}
			if unknown {
				selected.price = nil
			}
			newWorker := func() *BotWorker {
				w, e := NewBotWorker(BotWorkerConfig{Backend: db, Sandbox: home, Pool: pool, WorkerID: "cost-worker", PollInterval: 20 * time.Millisecond, ResolveModel: func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
					return selected, nil
				}, Prepare: func(context.Context, bot.RunRequest, *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
					return nil, store.ErrBotUnsupported
				}})
				if e != nil {
					t.Fatal(e)
				}
				w.runtime = botMeteredRuntime{Runtime: &durabilityCostRuntime{t: t, repo: repo, selected: selected, resume: true, now: clock.Now}}
				return w
			}
			w := newWorker()
			defer func() { w.Stop() }()
			db.(store.BotActivationInstaller).SetBotActivationReadiness(func(context.Context, store.Bot, store.BotVersion) error { return nil })
			v := store.DefaultBotVersion()
			v.Charter = "Observe cost"
			v.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
			b, err := repo.Create(auth, store.BotCreateRequest{Name: "Cost", OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: "cost"})
			if err != nil {
				t.Fatal(err)
			}
			b, err = w.provisionHome(auth, repo, b.ID, b.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if err = org.ForUser(owner).SetSessionPin(auth, b.HomeSessionID.String(), "controlled", "model"); err != nil {
				t.Fatal(err)
			}
			links, err := db.UserChannels().ListByUser(auth, owner)
			if err != nil || len(links) != 1 {
				t.Fatal("verified destination", err)
			}
			target := store.BotChannelBinding{ID: uuid.MustParse(links[0].ID), Channel: "telegram", ChatID: "123"}
			b, err = repo.Pause(auth, store.BotLifecycleRequest{BotID: b.ID, ActorID: b.OwnerID, ExpectedRevision: b.Revision, Reason: "Review delivery"})
			if err != nil {
				t.Fatal(err)
			}
			b, err = repo.(store.BotConfigurationStore).ConfigureReviewed(auth, store.BotConfigurationRequest{BotID: b.ID, ExpectedRevision: b.Revision, ExpectedVersion: b.Version, Reviewed: true, Reason: "Approved verified owner destination", Autonomy: v.Autonomy, Budget: v.Budget, Delivery: store.DeliveryPolicy{Notify: store.NotifyAlways, Bindings: []store.BotChannelBinding{target}}})
			if err != nil {
				t.Fatal(err)
			}
			b, err = repo.Resume(auth, store.BotLifecycleRequest{BotID: b.ID, ActorID: b.OwnerID, ExpectedRevision: b.Revision, Reason: "Resume reviewed bot"})
			if err != nil {
				t.Fatal(err)
			}
			svc := &store.Services{Bots: repo, PersonalBots: repo}
			router := mux.NewRouter()
			router.HandleFunc("/bots/{botID}/runs", api.BotRunsHandler)
			server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				c := store.WithServices(store.WithTenantContext(auth, &store.TenantContext{UserID: owner, OrgSlug: "cost-durable", TeamSlug: "team"}), svc)
				router.ServeHTTP(rw, r.WithContext(c))
			}))
			defer server.Close()
			read := func() store.BotRun {
				t.Helper()
				resp, e := server.Client().Get(server.URL + "/bots/" + b.ID.String() + "/runs?scope=personal")
				if e != nil {
					t.Fatal(e)
				}
				defer resp.Body.Close()
				var value struct {
					Runs []store.BotRun `json:"runs"`
				}
				if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&value) != nil || len(value.Runs) != 1 {
					t.Fatal("invalid HTTP run response", resp.StatusCode)
				}
				return value.Runs[0]
			}
			run, err := repo.RequestRun(auth, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, Instructions: "Observe cost", IdempotencyKey: "cost-run"})
			if err != nil {
				t.Fatal(err)
			}
			w.Start(t.Context())
			efficiencyWait(t, "cost checkpoint", func() bool {
				r, e := repo.GetRun(auth, b.ID, run.ID)
				return e == nil && r.Progress != nil && r.Status == store.RunQueued
			})
			w.Stop()
			checkpoint := read()
			// The controlled executor is joined before persistence is reopened. Use
			// the real fenced revocation/confirmation APIs, not a policy bypass.
			executors := repo.(store.BotRunExecutorStore)
			internal, e := execution.WithPrincipal(auth, execution.Principal{Kind: execution.PrincipalKindService, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, ClientID: "cost-worker", OrgSlug: "cost-durable", TeamSlug: "team", Scopes: []string{store.BotCleanupScope}, Authenticated: true})
			if e != nil {
				t.Fatal(e)
			}
			control, e := executors.BeginBotRunExecutorRevocation(internal, b.ID, run.ID, checkpoint.Lease.Fence)
			if e != nil {
				t.Fatal(e)
			}
			if control.Identity == nil {
				t.Fatal("missing controlled executor identity")
			}
			if e = pool.ReleaseBotRunExecutor(*control.Identity); e != nil {
				t.Fatal(e)
			}
			if e = executors.ConfirmBotRunExecutorQuiesced(store.WithBotExecutorQuiescenceVerifier(internal, pool.verify), *control.Identity); e != nil {
				t.Fatal(e)
			}
			if checkpoint.Usage.ToolCalls != 1 || checkpoint.Usage.InputTokens != 100 || checkpoint.Usage.OutputTokens != 5000 || (checkpoint.Usage.CostMicros == nil) != unknown || checkpoint.Usage.CostMicros != nil && *checkpoint.Usage.CostMicros != 10100 {
				t.Fatalf("checkpoint cost: %+v", checkpoint.Usage)
			}
			// Close every SQLite handle and reopen the same durable directory.
			rows, err := db.PlatformDB().QueryContext(auth, "PRAGMA database_list")
			if err != nil {
				t.Fatal(err)
			}
			var seq int
			var databaseName, databasePath string
			if !rows.Next() || rows.Scan(&seq, &databaseName, &databasePath) != nil {
				t.Fatal("SQLite path unavailable")
			}
			rows.Close()
			if err = db.(*entstore.Store).Close(); err != nil {
				t.Fatal(err)
			}
			unlock := lockDaemonFixtureProvisioning(t)
			_, reopened, err := entstore.NewPlatformServices(auth, entstore.Config{DSN: "file:" + databasePath, DataDir: filepath.Dir(databasePath)})
			if err != nil {
				unlock()
				t.Fatal(err)
			}
			botfiles.InstallForTest(t, reopened)
			db = reopened
			if err = reopened.InstallBotContentHomeBackend(home); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reopened.Close() })
			org, err = db.ForOrg("cost-durable")
			if err != nil {
				unlock()
				t.Fatal(err)
			}
			repo = org.ForUser(owner).Bots()
			svc.Bots = repo
			svc.PersonalBots = repo
			org.ForTeam("team")
			unlock()
			w = newWorker()
			w.Start(t.Context())
			efficiencyWait(t, "reopened cost continuation", func() bool {
				r, e := repo.GetRun(auth, b.ID, run.ID)
				return e == nil && r.Status == store.RunSucceeded
			})
			w.Stop()
			final := read()
			if final.Status != store.RunSucceeded || final.Usage.ToolCalls != 2 || final.Usage.InputTokens != 200 || final.Usage.OutputTokens != 10000 || (final.Usage.CostMicros == nil) != unknown || final.Usage.CostMicros != nil && *final.Usage.CostMicros != 20200 {
				t.Fatalf("restarted cost: %+v", final)
			}
			publications := repo.(store.BotPublicationStore)
			p, err := publications.PublishReport(auth, store.BotPublicationRequest{BotID: b.ID, RunID: run.ID})
			if err != nil || len(p.Notifications) != 1 {
				t.Fatalf("publication %+v %v", p, err)
			}
			original := p.Notifications[0]
			notifier := &durabilityNotifier{}
			// A real platform-directory outage leaves scoped application SQL open.
			if err = db.PlatformDB().Close(); err != nil {
				t.Fatal(err)
			}
			publisher := &bot.Publisher{Store: publications, Notifier: notifier}
			if _, err = publisher.Publish(auth, b.ID, run.ID); err == nil || notifier.calls != 0 {
				t.Fatalf("outage sent: calls=%d err=%v", notifier.calls, err)
			}
			reopened.Close()
			unlock = lockDaemonFixtureProvisioning(t)
			_, recovered, err := entstore.NewPlatformServices(auth, entstore.Config{DSN: "file:" + databasePath, DataDir: filepath.Dir(databasePath)})
			if err != nil {
				unlock()
				t.Fatal(err)
			}
			botfiles.InstallForTest(t, recovered)
			t.Cleanup(func() { recovered.Close() })
			if err = recovered.InstallBotContentHomeBackend(home); err != nil {
				unlock()
				t.Fatal(err)
			}
			org, err = recovered.ForOrg("cost-durable")
			if err != nil {
				unlock()
				t.Fatal(err)
			}
			repo = org.ForUser(owner).Bots()
			unlock()
			svc.Bots, svc.PersonalBots = repo, repo
			publisher.Store = repo.(store.BotPublicationStore)
			p, err = publisher.Store.PublishReport(auth, store.BotPublicationRequest{BotID: b.ID, RunID: run.ID})
			if err != nil || p.Notifications[0] != original {
				t.Fatalf("outage consumed pending: %+v %v", p, err)
			}
			for range 2 {
				p, err = publisher.Publish(auth, b.ID, run.ID)
				if err != nil || notifier.calls != 1 || p.Notifications[0].State != store.BotNotificationDelivered {
					t.Fatalf("recovery send calls=%d publication=%+v err=%v", notifier.calls, p, err)
				}
			}
			if got := read(); got.Usage.CostMicros == nil != unknown {
				t.Fatal("delivery changed accounting")
			}
		})
	}
}

type durabilityNotifier struct{ calls int }

func (n *durabilityNotifier) Send(_ context.Context, _ bot.NotificationRequest) (bot.NotificationReceipt, error) {
	n.calls++
	return bot.NotificationReceipt{ProviderID: "controlled-receipt"}, nil
}

type lifecycleMeterRuntime struct{ bot.Runtime }

func (lifecycleMeterRuntime) Resume(ctx context.Context, q bot.RunRequest, _ bot.EventSink) (bot.RunResult, error) {
	if err := q.Budget.ReserveTool(ctx, "read"); err != nil {
		return bot.RunResult{}, err
	}
	// A per-attempt runtime result must not replace the shared cumulative ledger.
	return bot.RunResult{Status: store.RunSucceeded, Usage: store.BotUsage{ToolCalls: 1}}, nil
}

func TestBotWorkerRecordedZeroExcludesOwnerWait(t *testing.T) {
	now := time.Now()
	started := now.Add(-24 * time.Hour)
	in := store.BotRunInput{Version: store.DefaultBotVersion(), Run: store.BotRun{StartedAt: &started, RuntimeAccountingRecorded: true, Lease: store.BotLease{Fence: 1}, Usage: store.BotUsage{InputTokens: 17}}}
	budget, err := botRunBudget(in, now)
	if err != nil {
		t.Fatal(err)
	}
	if !budget.Deadline().IsZero() || budget.Usage().InputTokens != 17 {
		t.Fatal("production accounting added a deadline or reset usage")
	}
	in.Run.RuntimeAccountingRecorded = false
	legacy, err := botRunBudget(in, now)
	if err != nil || legacy.Check(context.Background()) != nil || !legacy.Deadline().IsZero() || legacy.Usage().RuntimeNanos < int64(24*time.Hour) {
		t.Fatal("legacy accounting was lost or enforced as an execution cap")
	}
}

func TestBotWorkerMeteredResumeReturnsCumulativeCommitUsage(t *testing.T) {
	cost := int64(12)
	usage := store.BotUsage{ToolCalls: 3, InputTokens: 8, OutputTokens: 2, CostMicros: &cost, RuntimeNanos: int64(time.Second)}
	in := store.BotRunInput{Version: store.DefaultBotVersion(), Run: store.BotRun{Usage: usage, Lease: store.BotLease{Fence: 2}}}
	budget, err := botRunBudget(in, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r := botMeteredRuntime{Runtime: lifecycleMeterRuntime{}}
	result, err := r.Resume(context.Background(), bot.RunRequest{Run: in.Run, Budget: budget}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := result.Usage
	if got.ToolCalls != 4 || got.InputTokens != 8 || got.OutputTokens != 2 || got.CostMicros == nil || *got.CostMicros != cost || got.RuntimeNanos < usage.RuntimeNanos {
		t.Fatalf("commit received per-attempt usage rather than cumulative ledger: %+v", got)
	}
}

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// This journey provisions two Bots; each saved binding must remain recoverable
// after provisioning the other, rather than sharing a last-provisioned locator.
type efficiencyHTTPBackend struct {
	knowledgeHTTPBackend
	mu        sync.Mutex
	homes     map[sandbox.BotHomeBinding]bool
	executors *durabilityCostPool
}

func (b *efficiencyHTTPBackend) EnsureBotHome(c context.Context, scope sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	h, err := b.setupHomeBackend.EnsureBotHome(c, scope)
	if err == nil {
		b.mu.Lock()
		b.homes[*h] = true
		b.mu.Unlock()
	}
	return h, err
}
func (b *efficiencyHTTPBackend) RecoverBotHome(c context.Context, h *sandbox.BotHomeBinding) error {
	if err := c.Err(); err != nil {
		return err
	}
	if h == nil || h.Validate() != nil {
		return store.ErrBotInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.homes[*h] {
		return store.ErrBotNotFound
	}
	return nil
}
func (b *efficiencyHTTPBackend) PutBotContent(c context.Context, h *sandbox.BotHomeBinding, k store.BotContentKind, size int64, body io.Reader, revision int64, guard func(func() error) error) (*store.BotContentRef, error) {
	if err := b.RecoverBotHome(c, h); err != nil {
		return nil, err
	}
	return (&selectedHTTPBackend{fileFirstHTTPBackend: b.fileFirstHTTPBackend, exact: *h}).PutBotContent(c, h, k, size, body, revision, guard)
}

func (b *efficiencyHTTPBackend) PrepareBotRunExecutor(c context.Context, r store.BotExecutorReservation, commit sandbox.BotExecutorCommit) (*store.BotExecutorIdentity, error) {
	h, err := sandbox.BotExecutorHome(r)
	if err != nil {
		return nil, err
	}
	if err := b.RecoverBotHome(c, h); err != nil {
		return nil, err
	}
	return (&durabilityCostBackend{pool: b.executors}).PrepareBotRunExecutor(c, r, commit)
}
func (b *efficiencyHTTPBackend) RevokeBotRunExecutor(c context.Context, i store.BotExecutorIdentity) error {
	return (&durabilityCostBackend{pool: b.executors}).RevokeBotRunExecutor(c, i)
}
func (b *efficiencyHTTPBackend) VerifyBotRunExecutor(c context.Context, i store.BotExecutorIdentity) error {
	return (&durabilityCostBackend{pool: b.executors}).VerifyBotRunExecutor(c, i)
}

type efficiencyBarrierModel struct {
	entered, release chan struct{}
	calls            atomic.Int64
}

func (*efficiencyBarrierModel) Name() string { return "controlled" }
func (m *efficiencyBarrierModel) GenerateContent(ctx context.Context, q *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if m.calls.Add(1) == 1 {
			close(m.entered)
			select {
			case <-ctx.Done():
				yield(nil, ctx.Err())
				return
			case <-m.release:
			}
		}
		yield(&model.LLMResponse{Content: genai.NewContentFromText(`{"schema_version":1,"kind":"changes","reason":"Owner correction","proposals":[{"kind":"preference","path":"preferences/format.md","content":"# Format\nUse compact bullets.\n"}]}`, "model"), UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 100, CandidatesTokenCount: 50}}, nil)
	}
}

type efficiencyRuntime struct {
	bot.Runtime
	t     *testing.T
	repo  store.BotStore
	calls atomic.Int64
}

func (r *efficiencyRuntime) Start(ctx context.Context, q bot.RunRequest, _ bot.EventSink) (bot.RunResult, error) {
	r.calls.Add(1)
	return bot.RunResult{Status: store.RunSucceeded, Report: reviewedRecoveryReply(r.t, r.repo, ctx, q.Run.Lease, "No tools needed")}, nil
}
func (*efficiencyRuntime) Cancel(context.Context, store.BotLease) error { return nil }
func efficiencyWait(t *testing.T, label string, check func() bool) {
	t.Helper()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if check() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal(label)
		case <-tick.C:
		}
	}
}

// Loopback registered HTTP routes, distinct personal/team SQLite stores, a started
// worker and a cancellable provider barrier prove maintenance does not join learning.
func TestBotEfficiencyHTTPAcceptance(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			clock := newFakeClock(time.Now().UTC())
			defer entstore.SetBotRepositoryClockForTest(clock.Now)()
			db, owner := setupChannelResolverFixture(t, "efficiency", "team", "telegram", "linked")
			org, err := db.ForOrg("efficiency")
			if err != nil {
				t.Fatal(err)
			}
			repo, ss := org.ForTeam("team").Bots(), org.ForTeam("team").Sessions()
			pin := org.ForTeam("team").SetSessionPin
			if scope == store.BotScopePersonal {
				repo, ss = org.ForUser(owner).Bots(), org.ForUser(owner).Sessions()
				pin = org.ForUser(owner).SetSessionPin
			}
			auth, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: "efficiency", TeamSlug: "team", Authenticated: true})
			if err != nil {
				t.Fatal(err)
			}
			auth = store.WithTenantContext(auth, &store.TenantContext{OrgSlug: "efficiency", TeamSlug: "team", UserID: owner})
			home := &efficiencyHTTPBackend{knowledgeHTTPBackend: knowledgeHTTPBackend{fileFirstHTTPBackend: fileFirstHTTPBackend{setupHomeFilesBackend: setupHomeFilesBackend{documentsRoot: t.TempDir()}}, root: t.TempDir()}, homes: make(map[sandbox.BotHomeBinding]bool), executors: &durabilityCostPool{active: make(map[string]store.BotExecutorIdentity)}}
			if err := db.(*entstore.Store).InstallBotContentHomeBackend(home); err != nil {
				t.Fatal(err)
			}
			llm := &efficiencyBarrierModel{entered: make(chan struct{}), release: make(chan struct{})}
			w, err := NewBotWorker(BotWorkerConfig{Backend: db, Sandbox: home, Pool: home.executors, WorkerID: "efficiency-worker", Now: clock.Now, PollInterval: 20 * time.Millisecond, ContextWindow: 8192, ModelOptions: provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: true}, ResolveModel: func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
				return llm, nil
			}, Prepare: func(context.Context, bot.RunRequest, *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
				return nil, store.ErrBotUnsupported
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer w.Stop()
			redactor := credentials.NewRedactor()
			redactor.AddSecret("controlled", "bounded-secret-value-0123456789")
			w.config.KnowledgeRedactor = func(context.Context, execution.Principal, store.BotScope) (*credentials.Redactor, error) {
				return redactor, nil
			}
			db.(interface {
				SetBotActivationReadiness(store.BotActivationReadiness)
			}).SetBotActivationReadiness(func(context.Context, store.Bot, store.BotVersion) error { return nil })
			create := func(key string) *store.Bot {
				t.Helper()
				v := store.DefaultBotVersion()
				v.Charter = "Retain preferences"
				v.Budget.MaxTokens = nil
				b, e := repo.Create(auth, store.BotCreateRequest{Name: key, OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: key})
				if e != nil {
					t.Fatal(e)
				}
				b, e = w.provisionHome(auth, repo, b.ID, b.Revision)
				if e != nil {
					t.Fatal(e)
				}
				if e = pin(auth, b.HomeSessionID.String(), "controlled", "model"); e != nil {
					t.Fatal(e)
				}
				return b
			}
			b := create("learner")
			other := create("maintenance")
			for n := range 100 {
				row := knowledgeSelectionEvent(int64(n), uuid.NewString(), "old", "", genai.NewPartFromText(strings.Repeat("historical ", 400)))
				if err = ss.AppendFleetEvent(auth, b.HomeSessionID.String(), row.Event); err != nil {
					t.Fatal(err)
				}
			}
			svc := &store.Services{Bots: repo, Sessions: ss}
			if scope == store.BotScopePersonal {
				svc.PersonalBots = repo
				svc.PersonalSessions = ss
			}
			router := mux.NewRouter()
			api.RegisterRoutes(router, svc, db, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					p, _ := execution.PrincipalFromContext(auth)
					c, e := execution.WithPrincipal(r.Context(), p)
					if e != nil {
						rw.WriteHeader(500)
						return
					}
					c = store.WithTenantContext(c, &store.TenantContext{OrgSlug: "efficiency", TeamSlug: "team", UserID: owner})
					next.ServeHTTP(rw, r.WithContext(store.WithServices(c, svc)))
				})
			})
			server := httptest.NewServer(router)
			defer server.Close()
			journal := repo.(store.BotKnowledgeExtractionStore)
			commit := func(message string, huge bool) *store.BotKnowledgeExtraction {
				t.Helper()
				body, _ := json.Marshal(map[string]any{"version": b.Version, "instructions": message, "idempotency_key": uuid.NewString()})
				resp, e := server.Client().Post(server.URL+"/api/studio/bots/"+b.ID.String()+"/messages?scope="+string(scope), "application/json", bytes.NewReader(body))
				if e != nil {
					t.Fatal(e)
				}
				raw, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 202 {
					t.Fatalf("admit %d %s", resp.StatusCode, raw)
				}
				var receipt store.BotMessageReceipt
				if e = json.Unmarshal(raw, &receipt); e != nil {
					t.Fatal(e)
				}
				c := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: b.ID, RunID: receipt.Run.ID, Version: b.Version, ActorID: owner, OrgSlug: "efficiency", TeamSlug: "team"})
				lease, e := repo.ClaimRun(c, store.BotClaimRequest{BotID: b.ID, RunID: receipt.Run.ID, WorkerID: w.config.WorkerID, ExpiresAt: time.Now().Add(time.Minute)})
				if e != nil {
					t.Fatal(e)
				}
				if huge {
					row := knowledgeSelectionEvent(1, "huge", "current", "", &genai.Part{FunctionCall: &genai.FunctionCall{ID: "huge", Name: "read", Args: map[string]any{"data": strings.Repeat("x", knowledgeCurrentBytes+1)}}})
					if e = ss.AppendFleetEvent(auth, receipt.Run.SessionID.String(), row.Event); e != nil {
						t.Fatal(e)
					}
				}
				c = w.knowledgeCommitContext(c, repo, ss)
				if e = repo.CommitRun(c, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: reviewedRecoveryReply(t, repo, c, lease, "No tools needed")}); e != nil {
					t.Fatal(e)
				}
				rows, e := repo.ListActivity(auth, b.ID, 0, 200)
				if e != nil {
					t.Fatal(e)
				}
				for _, a := range rows {
					if a.RunID == nil || *a.RunID != receipt.Run.ID {
						continue
					}
					var env struct {
						Source *store.BotKnowledgeExtractionSource `json:"knowledge_source"`
					}
					_ = json.Unmarshal(a.Payload, &env)
					if env.Source != nil {
						r, e := journal.ReadBotKnowledgeExtraction(auth, *env.Source)
						if e != nil {
							t.Fatal(e)
						}
						return r
					}
				}
				t.Fatal("missing journal")
				return nil
			}
			pending := commit("Use compact bullets", false)
			raw, _ := json.Marshal(pending.Input)
			if pending.State != store.BotKnowledgeExtractionPending || len(raw) > store.BotKnowledgeExtractionMaxInputBytes || !pending.Input.Selection.RecentHome.OmittedBefore {
				t.Fatalf("unbounded correction: state=%s reason=%s bytes=%d selection=%+v", pending.State, pending.HoldReason, len(raw), pending.Input.Selection)
			}
			for _, tc := range []struct {
				message, reason string
				huge            bool
			}{{"Use headings", "incomplete_source", true}, {"bounded-secret-value-0123456789", "credential_source", false}} {
				held := commit(tc.message, tc.huge)
				if held.State != store.BotKnowledgeExtractionHeld || held.HoldReason != tc.reason {
					t.Fatal("unsafe evidence not Held", held)
				}
			}
			// A foreign live predecessor must fence accelerated admission even before Start.
			foreign, err := repo.RequestRun(auth, store.BotRunRequest{BotID: other.ID, Version: other.Version, Trigger: store.TriggerManual, Instructions: "Observe", IdempotencyKey: "foreign"})
			if err != nil {
				t.Fatal(err)
			}
			fc := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: other.ID, RunID: foreign.ID, Version: other.Version, ActorID: owner, OrgSlug: "efficiency", TeamSlug: "team"})
			lease, err := repo.ClaimRun(fc, store.BotClaimRequest{BotID: other.ID, RunID: foreign.ID, WorkerID: "foreign-worker", ExpiresAt: time.Now().Add(10 * time.Second)})
			if err != nil {
				t.Fatal(err)
			}
			// The simulated foreign worker must submit a trusted immutable executor
			// before its lease expires; alias absence cannot prove its teardown.
			reservation, err := repo.(store.BotRunExecutorStore).ReserveBotRunExecutor(fc, lease, other.Home)
			if err != nil {
				t.Fatal(err)
			}
			if err := home.executors.BindBotRunExecutor(other.HomeSessionID.String(), *reservation, func(work func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
				return repo.(store.BotRunExecutorStore).WithBotRunExecutorCommit(fc, *reservation, work)
			}); err != nil {
				t.Fatal(err)
			}
			queued, err := repo.RequestRun(auth, store.BotRunRequest{BotID: other.ID, Version: other.Version, Trigger: store.TriggerManual, Instructions: "Observe", IdempotencyKey: "queued"})
			if err != nil {
				t.Fatal(err)
			}
			hint := botDispatchHint{key: botDispatchKey{other.ID, queued.ID}, scope: scope, route: BotSchedulerScope{"efficiency", "team", owner}, lane: dispatchLane(*queued)}
			if err = w.executeHint(auth, hint); err != store.ErrBotConflict {
				t.Fatal("live predecessor bypassed", err)
			}
			// Keep the predecessor live until the learner is actually blocked.
			rt := &efficiencyRuntime{t: t, repo: repo}
			w.runtime = rt
			w.Start(t.Context())
			select {
			case <-llm.entered:
			case <-time.After(15 * time.Second):
				t.Fatal("learner never entered")
			}
			clock.AdvancePast(lease.ExpiresAt)
			// Admit a real saved cron occurrence while the independent learner is blocked.
			cronBot := create("cron-maintenance")
			tid := uuid.New()
			triggers := repo.(store.BotTriggerStore)
			cronBot, err = triggers.ChangeTrigger(auth, store.BotTriggerChange{BotID: cronBot.ID, TriggerID: tid, ExpectedRevision: cronBot.Revision, Action: store.BotTriggerSave, Reason: "routine", Definition: store.TriggerSpec{Kind: store.TriggerCron, Instructions: "Observe", Cron: "* * * * *", Timezone: "UTC"}})
			if err != nil {
				t.Fatal(err)
			}
			cronBot, err = triggers.ChangeTrigger(auth, store.BotTriggerChange{BotID: cronBot.ID, TriggerID: tid, ExpectedRevision: cronBot.Revision, Action: store.BotTriggerEnable, Reason: "routine"})
			if err != nil {
				t.Fatal(err)
			}
			jobs := org.ForTeam("team").ScheduledJobs()
			if scope == store.BotScopePersonal {
				jobs = org.ForUser(owner).ScheduledJobs()
			}
			job := jobs.List(auth)[0]
			due := clock.Now().Add(-time.Second)
			job.NextRun = &due
			if err = jobs.Update(auth, job); err != nil {
				t.Fatal(err)
			}
			identity := fmt.Sprintf("%s/%d/%s/%s", cronBot.ID, cronBot.Version, tid, due.UTC().Format(time.RFC3339Nano))
			admitted, err := repo.(store.BotScheduledRunStore).AdmitScheduledRun(auth, store.BotScheduledOccurrence{JobID: job.ID, BotID: cronBot.ID, Version: cronBot.Version, TriggerID: tid, OccurrenceAt: due, IdempotencyKey: fmt.Sprintf("bot-schedule-v1:%x", sha256.Sum256([]byte(identity)))})
			if err != nil {
				t.Fatal(err)
			}
			efficiencyWait(t, "cron result blocked by learning", func() bool {
				r, e := repo.GetRun(auth, cronBot.ID, admitted.Run.ID)
				return e == nil && r.Status == store.RunSucceeded && r.Report.Summary == "No tools needed"
			})
			efficiencyWait(t, "foreign lease recovery blocked by learning", func() bool {
				r, e := repo.GetRun(auth, other.ID, foreign.ID)
				return e == nil && r.Status == store.RunInterrupted
			})
			root, err := repo.Get(auth, other.ID)
			if err != nil {
				t.Fatal(err)
			}
			teardown := store.BotCleanupRequest{Kind: store.BotCleanupRunTeardown, BotID: other.ID, RunID: foreign.ID, RunFence: lease.Fence, Fence: lease.Fence + 1, ExpectedRevision: root.Revision, Home: root.Home}
			verified := false
			cleanupCtx, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindService, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, ClientID: "efficiency-cleanup", OrgSlug: "efficiency", TeamSlug: "team", Scopes: []string{store.BotCleanupScope}, Authenticated: true})
			if err != nil {
				t.Fatal(err)
			}
			cleanupCtx = store.WithBotCleanupVerifier(cleanupCtx, func(_ context.Context, got store.BotCleanupRequest) error {
				if got != teardown {
					return store.ErrBotForbidden
				}
				verified = true
				return nil
			})
			if err = repo.(store.BotCleanupStore).ConfirmCleanup(cleanupCtx, teardown); err != nil || !verified {
				t.Fatalf("foreign recovery teardown: %v verified=%t", err, verified)
			}
			efficiencyWait(t, "unrelated run blocked by learning", func() bool {
				r, e := repo.GetRun(auth, other.ID, queued.ID)
				return e == nil && r.Status == store.RunSucceeded
			})
			record, err := journal.ReadBotKnowledgeExtraction(auth, pending.Input.Source)
			if err != nil || record.State != store.BotKnowledgeExtractionExtracting {
				t.Fatal("barrier did not block extraction", err)
			}
			close(llm.release)
			efficiencyWait(t, "learning did not commit", func() bool {
				r, e := journal.ReadBotKnowledgeExtraction(auth, pending.Input.Source)
				return e == nil && r.State == store.BotKnowledgeExtractionCommitted
			})
			w.Stop()
			data, err := os.ReadFile(filepath.Join(home.root, "preferences", "format.md"))
			if err != nil || string(data) != "# Format\nUse compact bullets.\n" {
				t.Fatal("retained correction missing", err)
			}
			if llm.calls.Load() != 1 || rt.calls.Load() != 2 {
				t.Fatalf("replay: learner=%d execution=%d", llm.calls.Load(), rt.calls.Load())
			}
			if err = db.Organizations().RemoveMember(auth, owner, func() string {
				o, e := db.Organizations().GetBySlug(auth, "efficiency")
				if e != nil {
					t.Fatal(e)
				}
				return o.ID
			}()); err != nil {
				t.Fatal(err)
			}
			if e, _, _ := w.executeLearningHint(t.Context(), learningHint(auth, *b)); e == nil {
				t.Fatal("stale hint retained revoked membership")
			}
			if llm.calls.Load() != 1 {
				t.Fatal("revoked hint generated")
			}
			t.Logf("scope=%s learner_calls=%d unrelated_run=succeeded", scope, llm.calls.Load())
		})
	}
	// Separate reopened SQLite harness checks older Pending, Prepared without a
	// second generation, and expired Extracting -> Held through registered HTTP.
	t.Run("durable-restart", TestBotKnowledgePendingReopenHTTP)
}

var _ = entstore.BotStageLearningExtraction

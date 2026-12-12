package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/internal/testutil/botfiles"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/config"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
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

// No history capability is forwarded: recovery must use the durable candidate API.
type pendingNoActivityStore struct {
	store.BotStore
	store.BotKnowledgeExtractionStore
	store.BotKnowledgeExtractionPendingStore
	candidateErr error
	scans        int
}

func (s *pendingNoActivityStore) ListActivity(context.Context, store.BotID, int64, int) ([]store.BotActivity, error) {
	return nil, errors.New("unexpected activity replay")
}
func (s *pendingNoActivityStore) ListBotPublicationActivity(context.Context, store.BotID, int64, int) ([]store.BotActivity, error) {
	return nil, errors.New("unexpected report replay")
}
func (s *pendingNoActivityStore) ListPendingBotKnowledgeExtractions(c context.Context, id store.BotID, q store.BotKnowledgeExtractionPendingQuery) ([]store.BotKnowledgeExtraction, error) {
	s.scans++
	if s.candidateErr != nil {
		return nil, s.candidateErr
	}
	return s.BotKnowledgeExtractionPendingStore.ListPendingBotKnowledgeExtractions(c, id, q)
}

// This retained-file harness supplies publication/readback under the real journal
// transaction barrier. It does not claim a physical sandbox or remount.
type pendingHTTPHome struct {
	*regressionHomeBackend
	files map[string]string
}

func (h *pendingHTTPHome) RecoverBotHome(c context.Context, b *sandbox.BotHomeBinding) error {
	_, err := h.StatBotHomeFile(c, b, "MEMORY.md")
	return err
}

func (h *pendingHTTPHome) SnapshotBotKnowledge(_ context.Context, b *sandbox.BotHomeBinding) ([]store.BotKnowledgeFileSummary, error) {
	var files []store.BotKnowledgeFileSummary
	for key, content := range h.files {
		if !strings.HasPrefix(key, b.Scope.BotID+"/") {
			continue
		}
		files = append(files, store.BotKnowledgeFileSummary{Path: strings.TrimPrefix(key, b.Scope.BotID+"/"), Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte(content)}).Digest(), Summary: content})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}
func (h *pendingHTTPHome) PublishBotKnowledge(c context.Context, b *sandbox.BotHomeBinding, l store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction, check func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
	if e := check(c); e != nil {
		return nil, e
	}
	reads := []store.BotKnowledgeFileReadback{}
	staged := make(map[string]string, len(h.files))
	for key, value := range h.files {
		staged[key] = value
	}
	for _, p := range r.Decision.Proposals {
		key := b.Scope.BotID + "/" + p.Path
		old, exists := h.files[key]
		digest := ""
		if exists {
			digest = (sandbox.BotHomeWorkspaceFile{Data: []byte(old)}).Digest()
		}
		if digest != p.ExpectedDigest {
			return nil, store.ErrBotConflict
		}
		staged[key] = p.Content
		reads = append(reads, store.BotKnowledgeFileReadback{Path: p.Path, Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte(p.Content)}).Digest()})
	}
	if err := check(c); err != nil {
		return nil, err
	}
	h.files = staged
	return reads, nil
}
func (h *pendingHTTPHome) VerifyBotKnowledge(c context.Context, b *sandbox.BotHomeBinding, l store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction, reads []store.BotKnowledgeFileReadback) error {
	expected := []store.BotKnowledgeFileReadback{}
	for _, p := range r.Decision.Proposals {
		content := h.files[b.Scope.BotID+"/"+p.Path]
		if content != p.Content {
			return store.ErrBotConflict
		}
		expected = append(expected, store.BotKnowledgeFileReadback{Path: p.Path, Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte(content)}).Digest()})
	}
	if !reflect.DeepEqual(expected, reads) {
		return store.ErrBotConflict
	}
	return nil
}

// The scripted answering provider derives its answer from actual shared Chat
// context and exercises exact-head readonly retrieval, never memory_save.
type recallAnswerModel struct {
	context            string
	calls, memorySaves int
	retrievalDigest    string
	retrievalCalls     int
	retrievalResponse  string
	paged              bool
	pages              int
	reconstructed      string
	seen               map[string]bool
}

func (*recallAnswerModel) Name() string { return "controlled" }
func (m *recallAnswerModel) GenerateContent(c context.Context, q *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	if response, ok := workerWorkAssessment(q, nil); ok {
		return response
	}
	raw, _ := json.Marshal(q)
	if m.context == "" {
		m.context = string(raw)
	}
	m.calls++
	for _, content := range q.Contents {
		for _, p := range content.Parts {
			if p.FunctionCall != nil && p.FunctionCall.Name == "memory_save" {
				m.memorySaves++
			}
		}
	}
	if m.paged {
		args := map[string]any{"path": "preferences/currency.md", "digest": m.retrievalDigest, "paged": true}
		more := m.calls == 1
		if m.seen == nil {
			m.seen = map[string]bool{}
		}
		for _, content := range q.Contents {
			for _, part := range content.Parts {
				if part.FunctionResponse == nil || part.FunctionResponse.Name != "bot_knowledge_get" {
					continue
				}
				raw, _ := json.Marshal(part.FunctionResponse.Response)
				if m.seen[string(raw)] {
					continue
				}
				m.seen[string(raw)] = true
				if len(raw) > store.BotKnowledgeRecallMaxGetBytes {
					return func(y func(*model.LLMResponse, error) bool) { y(nil, errors.New("oversized page")) }
				}
				var envelope struct {
					Result store.BotKnowledgeRecallPage `json:"result"`
				}
				if err := json.Unmarshal(raw, &envelope); err != nil {
					continue
				}
				m.pages++
				m.reconstructed += envelope.Result.Content
				more = !envelope.Result.Complete
				if more {
					encoded, _ := json.Marshal(envelope.Result.Next)
					var next map[string]any
					_ = json.Unmarshal(encoded, &next)
					args["cursor"] = next
				}
			}
		}
		if more {
			return func(y func(*model.LLMResponse, error) bool) {
				y(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprintf("page-%d", m.calls), Name: "bot_knowledge_get", Args: args}}}}, TurnComplete: true}, nil)
			}
		}
		m.retrievalCalls = m.pages
		return func(y func(*model.LLMResponse, error) bool) {
			y(&model.LLMResponse{Content: genai.NewContentFromText("Your preferred currency is EUR.", "model"), TurnComplete: true}, nil)
		}
	}
	if m.calls == 1 {
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "recall-get", Name: "bot_knowledge_get", Args: map[string]any{"path": "preferences/currency.md", "digest": m.retrievalDigest}}}}}, TurnComplete: true}, nil)
		}
	}
	for _, content := range q.Contents {
		for _, part := range content.Parts {
			if part.FunctionResponse != nil && part.FunctionResponse.Name == "bot_knowledge_get" {
				data, _ := json.Marshal(part.FunctionResponse.Response)
				m.retrievalResponse = string(data)
				if strings.Contains(string(data), "Prefer EUR, not USD") && strings.Contains(string(data), m.retrievalDigest) {
					m.retrievalCalls++
				}
			}
		}
	}
	answer := "Unknown currency"
	if strings.Contains(m.context, "Prefer EUR, not USD") && m.retrievalCalls > 0 {
		answer = "Your preferred currency is EUR."
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{Content: genai.NewContentFromText(answer, "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3, TotalTokenCount: 10}}, nil)
	}
}

type recallAnswerGuard struct{}

func (recallAnswerGuard) Authorize(ctx context.Context, action execution.ActionDescriptor) (execution.PolicyDecision, error) {
	return execution.EvaluateRunPolicy(ctx, action, time.Now()), nil
}

type recallAnswerClassifier struct{}

func (recallAnswerClassifier) DescribeAction(_ context.Context, name string, args json.RawMessage) (execution.ActionDescriptor, error) {
	if name == "bot_knowledge_get" || name == "bot_knowledge_search" {
		return execution.ActionDescriptor{Tool: name, Arguments: args, Effect: execution.EffectRead, ConstraintsVerified: true}, nil
	}
	return execution.ActionDescriptor{}, store.ErrBotForbidden
}

func TestBotKnowledgeRecallReopenedChatWithoutMemorySave(t *testing.T) {
	testBotKnowledgeReopenedChat(t, false)
}
func TestBotKnowledgePagedRecallReopenedChat(t *testing.T) { testBotKnowledgeReopenedChat(t, true) }
func testBotKnowledgeReopenedChat(t *testing.T, paged bool) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			c := t.Context()
			dir := t.TempDir()
			cfg := entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir}
			_, db, err := entstore.NewPlatformServices(c, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { db.Close() }()
			// Retained test memory models private content across Store reopen only.
			privateFiles := botfiles.NewMemoryState()
			org := &store.Organization{ID: uuid.NewString(), Slug: "recall", Name: "Recall", Status: "active"}
			if err = db.Organizations().Create(c, org); err != nil {
				t.Fatal(err)
			}
			if err = db.ProvisionOrg(c, org.ID, org.Slug); err != nil {
				t.Fatal(err)
			}
			ods, err := db.ForOrg(org.Slug)
			if err != nil {
				t.Fatal(err)
			}
			team := &store.Team{ID: uuid.NewString(), Slug: "team", Name: "Team", SchemaName: "team_team"}
			if err = ods.Teams().CreateTeam(c, team); err != nil {
				t.Fatal(err)
			}
			owner := uuid.New()
			if err = db.Users().Create(c, &store.User{ID: owner.String(), Email: owner.String() + "@test.invalid", DisplayName: "Owner", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			if err = db.Organizations().AddMember(c, owner.String(), org.ID, "member"); err != nil {
				t.Fatal(err)
			}
			if err = ods.Teams().AddMember(c, &store.TeamMembership{UserID: owner.String(), TeamID: team.ID, Role: "member"}); err != nil {
				t.Fatal(err)
			}
			home := &pendingHTTPHome{regressionHomeBackend: newRegressionHomeBackend(t), files: map[string]string{}}
			if err = botfiles.NewMemory(t, privateFiles).Install(db); err != nil {
				t.Fatal(err)
			}
			if err = db.InstallBotContentHomeBackend(home); err != nil {
				t.Fatal(err)
			}
			answer := &recallAnswerModel{paged: paged}
			pool := &titleSkillPool{}
			makeWorker := func() *BotWorker {
				w, e := NewBotWorker(BotWorkerConfig{Backend: db, Sandbox: home, Pool: pool, WorkerID: "recall-worker", ContextWindow: 32768, ModelOptions: provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: true}, ResolveModel: func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
					return answer, nil
				}, Prepare: func(_ context.Context, _ bot.RunRequest, s *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
					return &launcher.BotChatSafeResources{ChatConfig: &config.AppConfig{}, Catalog: &launcher.ChatCatalogResources{Pool: pool}, WorkspaceDir: "/workspace", PolicyRuntime: agent.BotPolicyRuntime{Guard: recallAnswerGuard{}, Classifier: botUnknownClassifier{}}, VerifyIsolation: func(context.Context) error { return nil }, Cleanup: func() {}}, nil
				}})
				if e != nil {
					t.Fatal(e)
				}
				return w
			}
			w := makeWorker()
			auth, _, err := w.authenticateOwner(c, BotSchedulerScope{org.Slug, team.Slug, owner.String()})
			if err != nil {
				t.Fatal(err)
			}
			repo := ods.ForTeam(team.Slug).Bots()
			ss := ods.ForTeam(team.Slug).Sessions()
			if scope == store.BotScopePersonal {
				repo = ods.ForUser(owner.String()).Bots()
				ss = ods.ForUser(owner.String()).Sessions()
			}
			v := store.DefaultBotVersion()
			v.Charter = "Remember owner preferences"
			b, err := repo.Create(auth, store.BotCreateRequest{Name: "Recall", OwnerID: owner, Version: v, IdempotencyKey: "recall"})
			if err != nil {
				t.Fatal(err)
			}
			b, err = w.provisionHome(auth, repo, b.ID, b.Revision)
			if err != nil {
				t.Fatal(err)
			}
			pin := ods.ForTeam(team.Slug).SetSessionPin
			if scope == store.BotScopePersonal {
				pin = ods.ForUser(owner.String()).SetSessionPin
			}
			if err = pin(auth, b.HomeSessionID.String(), "controlled", "model"); err != nil {
				t.Fatal(err)
			}
			run, err := repo.RequestRun(auth, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, Instructions: "Correction: prefer EUR, not USD", IdempotencyKey: "correction"})
			if err != nil {
				t.Fatal(err)
			}
			worker := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: b.ID, RunID: run.ID, Version: b.Version, ActorID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug})
			lease, err := repo.ClaimRun(worker, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: w.config.WorkerID, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			worker = w.knowledgeCommitContext(worker, repo, ss)
			report := reviewedRecoveryReply(t, repo, worker, lease, "No tools needed")
			if err = repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: report}); err != nil {
				t.Fatal(err)
			}
			rows, err := repo.(store.BotKnowledgeExtractionPendingStore).ListPendingBotKnowledgeExtractions(auth, b.ID, store.BotKnowledgeExtractionPendingQuery{Now: time.Now(), WorkerID: w.config.WorkerID})
			if err != nil || len(rows) != 1 {
				t.Fatalf("pending: %v %v", rows, err)
			}
			journal := repo.(store.BotKnowledgeExtractionStore)
			l, err := journal.ClaimBotKnowledgeExtraction(auth, rows[0].Input.Source, w.config.WorkerID, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			begun, started, err := journal.BeginBotKnowledgeExtraction(auth, l, rows[0].Revision)
			if err != nil || !started {
				t.Fatalf("begin %v", err)
			}
			decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "Owner correction", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalPreference, Path: "preferences/currency.md", Content: "# Currency\nPrefer EUR, not USD."}}}
			if paged {
				decision.Proposals[0].Content += strings.Repeat("\nUnicode € 中 {quoted} \"\\\t", 1200)
			}
			prepared, err := journal.TransitionBotKnowledgeExtraction(auth, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionPrepared, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)})
			if err != nil {
				t.Fatal(err)
			}
			answer.retrievalDigest = (sandbox.BotHomeWorkspaceFile{Data: []byte(decision.Proposals[0].Content)}).Digest()
			workspace := launcher.BotKnowledgeWorkspace{Backend: home, Bots: repo}
			if err = workspace.PublishCommitted(auth, l, *prepared); err != nil {
				t.Fatal(err)
			}
			committed, err := journal.ReadBotKnowledgeExtraction(auth, rows[0].Input.Source)
			if err != nil || committed.State != store.BotKnowledgeExtractionCommitted {
				t.Fatalf("commit %v %v", committed, err)
			}
			retention := repo.(store.BotKnowledgeRetentionStore)
			metadata, err := retention.ReadBotKnowledgeRetention(auth, b.ID)
			if err != nil || len(metadata.Entries) != 1 || metadata.Entries[0].Identity.ExtractionID != committed.ID || metadata.Entries[0].Protection[0] != store.BotKnowledgeProtectionPreference {
				t.Fatal("default retained preference identity/protection", err)
			}
			metadata.Entries[0].Protection = append(metadata.Entries[0].Protection, store.BotKnowledgeProtectionPinned)
			metadata.Revision++
			if err := retention.SetBotKnowledgeRetention(auth, b.ID, metadata.Revision-1, *metadata); err != nil {
				t.Fatal(err)
			}
			if committed.PublicationPlan != nil {
				t.Fatal("normal learning enabled rotation")
			}
			db.Close()
			_, db, err = entstore.NewPlatformServices(c, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err = botfiles.NewMemory(t, privateFiles).Install(db); err != nil {
				t.Fatal(err)
			}
			if err = db.InstallBotContentHomeBackend(home); err != nil {
				t.Fatal(err)
			}
			ods, err = db.ForOrg(org.Slug)
			if err != nil {
				t.Fatal(err)
			}
			repo = ods.ForTeam(team.Slug).Bots()
			if scope == store.BotScopePersonal {
				repo = ods.ForUser(owner.String()).Bots()
			}
			w = makeWorker()
			auth, _, err = w.authenticateOwner(c, BotSchedulerScope{org.Slug, team.Slug, owner.String()})
			if err != nil {
				t.Fatal(err)
			}
			b, err = repo.Get(auth, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			reopenedMetadata, err := repo.(store.BotKnowledgeRetentionStore).ReadBotKnowledgeRetention(auth, b.ID)
			if err != nil || !reflect.DeepEqual(*metadata, *reopenedMetadata) {
				t.Fatal("retention changed on reopen", err)
			}
			reopenedLesson, err := repo.(store.BotKnowledgeExtractionStore).ReadBotKnowledgeExtraction(auth, rows[0].Input.Source)
			if err != nil || reopenedLesson.DecisionDigest != committed.DecisionDigest || store.BotKnowledgeDigest(reopenedLesson.Input) != store.BotKnowledgeDigest(committed.Input) || reopenedLesson.PublicationPlan != nil {
				t.Fatal("retention rewrote committed lesson", err)
			}
			// Ask a fresh ordinary turn after reopen; neither the question nor prior answer
			// contains EUR, so only the committed knowledge projection supplies it.
			run, err = repo.RequestRun(auth, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, Instructions: "What currency should you use?", IdempotencyKey: "answer"})
			if err != nil {
				t.Fatal(err)
			}
			identity := execution.BotRunIdentity{BotID: b.ID, RunID: run.ID, Version: b.Version, ActorID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug}
			worker = execution.WithBotRunIdentity(auth, identity)
			_, err = repo.ClaimRun(worker, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: w.config.WorkerID, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			run, err = repo.GetRun(worker, b.ID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			version, err := repo.GetVersion(worker, b.ID, b.Version)
			if err != nil {
				t.Fatal(err)
			}
			policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomySupervised, AllowedTools: []string{"bot_knowledge_get", "bot_knowledge_search"}})
			if err != nil {
				t.Fatal(err)
			}
			// Match the daemon's accounting-only model wrapper; legacy capped
			// meters reject its zero-valued (non-estimated) reservation.
			budget, err := bot.NewRunAccounting(version.Budget, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			principal, _ := execution.PrincipalFromContext(auth)
			req := bot.RunRequest{Bot: *b, Version: *version, Run: *run, Principal: principal, Policy: policy, Budget: budget, Instructions: "What currency should you use?"}
			auth = agent.WithBotPolicyRuntime(auth, agent.BotPolicyRuntime{Guard: recallAnswerGuard{}, Classifier: recallAnswerClassifier{}})
			result, err := w.runtime.Start(auth, req, func(context.Context, bot.RuntimeEvent) error { return nil })
			if err != nil {
				var failure *bot.RunError
				if errors.As(err, &failure) {
					cause := failure.Cause
					for depth := 0; cause != nil && depth < 10; depth++ {
						t.Logf("runtime cause[%d] (%T): %v", depth, cause, cause)
						var nested *bot.RunError
						if errors.As(cause, &nested) && nested.Cause != nil {
							cause = nested.Cause
						} else {
							cause = errors.Unwrap(cause)
						}
					}
					t.Fatalf("%v cause=%v retrievals=%d response=%s", err, failure.Cause, answer.retrievalCalls, answer.retrievalResponse)
				}
				t.Fatalf("%v retrievals=%d response=%s", err, answer.retrievalCalls, answer.retrievalResponse)
			}
			expectedTools := 1
			if paged {
				expectedTools = answer.pages
				if answer.pages < 2 || answer.reconstructed != agent.EscapeCurlyPlaceholders(decision.Proposals[0].Content) {
					t.Fatalf("incomplete paged recall: pages=%d reconstructed=%d", answer.pages, len(answer.reconstructed))
				}
			}
			used, err := repo.(store.BotKnowledgeRetentionStore).ReadBotKnowledgeRetention(auth, b.ID)
			if err != nil || len(used.Entries) != 1 || used.Entries[0].SuccessfulUses != 1 || used.Entries[0].LastUsedSequence < 1 {
				t.Fatalf("actual reopened retrieval accounting: %+v %v", used, err)
			}
			// Reopen SQL after the successful tool callback, not merely before recall.
			db.Close()
			_, db, err = entstore.NewPlatformServices(c, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err = botfiles.NewMemory(t, privateFiles).Install(db); err != nil {
				t.Fatal(err)
			}
			if err = db.InstallBotContentHomeBackend(home); err != nil {
				t.Fatal(err)
			}
			ods, err = db.ForOrg(org.Slug)
			if err != nil {
				t.Fatal(err)
			}
			repo = ods.ForTeam(team.Slug).Bots()
			if scope == store.BotScopePersonal {
				repo = ods.ForUser(owner.String()).Bots()
			}
			persisted, err := repo.(store.BotKnowledgeRetentionStore).ReadBotKnowledgeRetention(auth, b.ID)
			if err != nil || !reflect.DeepEqual(used, persisted) {
				t.Fatal("actual accounting did not survive reopen", err)
			}
			file := store.BotKnowledgeRecallFile{Path: used.Entries[0].Identity.Path, Digest: used.Entries[0].Identity.Digest, ExtractionID: used.Entries[0].Identity.ExtractionID, Revision: used.Entries[0].Identity.Revision}
			if err := entstore.RecordBotKnowledgeRetrieval(worker, repo, run.Lease, file); err != nil {
				t.Fatal(err)
			}
			again, err := repo.(store.BotKnowledgeRetentionStore).ReadBotKnowledgeRetention(auth, b.ID)
			if err != nil || !reflect.DeepEqual(used, again) {
				t.Fatal("duplicate callback changed durable counters", err)
			}
			if (result.Status != store.RunSucceeded && result.Status != store.RunPartial) || result.Usage.ToolCalls != int64(expectedTools) || answer.retrievalCalls == 0 || !strings.Contains(result.Report.Summary, "EUR") || (!paged && !strings.Contains(answer.context, "Prefer EUR, not USD")) || answer.calls == 0 || answer.memorySaves != 0 {
				t.Fatalf("result=%+v calls=%d memory_save=%d context=%s", result, answer.calls, answer.memorySaves, answer.context)
			}
		})
	}
}

// rotationHTTPReopenFixture keeps the explicit SQLite configuration so acceptance
// closes every scoped connection and opens a fresh store, not just a new worker.
func rotationHTTPReopenFixture(t *testing.T) (store.PlatformBackend, string, func() store.PlatformBackend) {
	t.Helper()
	unlock := lockDaemonFixtureProvisioning(t)
	defer unlock()
	dir := t.TempDir()
	cfg := entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir}
	_, db, err := entstore.NewPlatformServices(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// The reopened SQLite store gets a fresh endpoint over the same test memory.
	privateFiles := botfiles.NewMemoryState()
	if err = botfiles.NewMemory(t, privateFiles).Install(db); err != nil {
		t.Fatal(err)
	}
	owner := uuid.NewString()
	org := &store.Organization{ID: uuid.NewString(), Slug: "knowledge-http", Name: "Rotation", Status: "active"}
	if err := db.Users().Create(t.Context(), &store.User{ID: owner, Email: owner + "@test.invalid", DisplayName: "Owner", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Organizations().Create(t.Context(), org); err != nil {
		t.Fatal(err)
	}
	if err := db.Organizations().AddMember(t.Context(), owner, org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.ProvisionOrg(t.Context(), org.ID, org.Slug); err != nil {
		t.Fatal(err)
	}
	ods, err := db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Slug: "team", Name: "Team", SchemaName: "team_team"}
	if err := ods.Teams().CreateTeam(t.Context(), team); err != nil {
		t.Fatal(err)
	}
	if err := ods.Teams().AddMember(t.Context(), &store.TeamMembership{UserID: owner, TeamID: team.ID, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	reopen := func() store.PlatformBackend {
		t.Helper()
		db.Close()
		_, db, err = entstore.NewPlatformServices(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err = botfiles.NewMemory(t, privateFiles).Install(db); err != nil {
			t.Fatal(err)
		}
		return db
	}
	return db, owner, reopen
}

func TestBotKnowledgePendingReopenHTTP(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			c := t.Context()
			dir := t.TempDir()
			cfg := entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir}
			_, db, e := entstore.NewPlatformServices(c, cfg)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { db.Close() }()
			// Retained test memory models private content across Store reopen only.
			privateFiles := botfiles.NewMemoryState()
			org := &store.Organization{ID: uuid.NewString(), Slug: "pending", Name: "Pending", Status: "active"}
			if e = db.Organizations().Create(c, org); e != nil {
				t.Fatal(e)
			}
			if e = db.ProvisionOrg(c, org.ID, org.Slug); e != nil {
				t.Fatal(e)
			}
			ods, e := db.ForOrg(org.Slug)
			if e != nil {
				t.Fatal(e)
			}
			team := &store.Team{ID: uuid.NewString(), Slug: "team", Name: "Team", SchemaName: "team_team"}
			if e = ods.Teams().CreateTeam(c, team); e != nil {
				t.Fatal(e)
			}
			owner := uuid.New()
			if e = db.Users().Create(c, &store.User{ID: owner.String(), Email: owner.String() + "@test.invalid", DisplayName: "Owner", Status: "active"}); e != nil {
				t.Fatal(e)
			}
			if e = db.Organizations().AddMember(c, owner.String(), org.ID, "member"); e != nil {
				t.Fatal(e)
			}
			if e = ods.Teams().AddMember(c, &store.TeamMembership{UserID: owner.String(), TeamID: team.ID, Role: "member"}); e != nil {
				t.Fatal(e)
			}
			home := &pendingHTTPHome{regressionHomeBackend: newRegressionHomeBackend(t), files: map[string]string{}}
			if e = botfiles.NewMemory(t, privateFiles).Install(db); e != nil {
				t.Fatal(e)
			}
			if e = db.InstallBotContentHomeBackend(home); e != nil {
				t.Fatal(e)
			}
			llm := &knowledgeAdapterModel{response: &model.LLMResponse{Content: genai.NewContentFromText(`{"schema_version":1,"kind":"no_change","reason":"Already known"}`, "model")}}
			makeWorker := func() *BotWorker {
				t.Helper()
				w, e := NewBotWorker(BotWorkerConfig{Backend: db, Sandbox: home, Pool: workerTestPool{}, WorkerID: "pending-worker", ContextWindow: 8192, ModelOptions: provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: true}, ResolveModel: func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
					return llm, nil
				}, Prepare: func(context.Context, bot.RunRequest, *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
					return nil, store.ErrBotUnsupported
				}})
				if e != nil {
					t.Fatal(e)
				}
				return w
			}
			w := makeWorker()
			auth, _, e := w.authenticateOwner(c, BotSchedulerScope{org.Slug, team.Slug, owner.String()})
			if e != nil {
				t.Fatal(e)
			}
			repo := ods.ForTeam(team.Slug).Bots()
			ss := ods.ForTeam(team.Slug).Sessions()
			if scope == store.BotScopePersonal {
				repo = ods.ForUser(owner.String()).Bots()
				ss = ods.ForUser(owner.String()).Sessions()
			}
			v := store.DefaultBotVersion()
			v.Charter = "Retain corrections"
			b, e := repo.Create(auth, store.BotCreateRequest{Name: "Pending", OwnerID: owner, Version: v, IdempotencyKey: "create"})
			if e != nil {
				t.Fatal(e)
			}
			b, e = w.provisionHome(auth, repo, b.ID, b.Revision)
			if e != nil {
				t.Fatal(e)
			}
			pin := ods.ForTeam(team.Slug).SetSessionPin
			if scope == store.BotScopePersonal {
				pin = ods.ForUser(owner.String()).SetSessionPin
			}
			if e = pin(auth, b.HomeSessionID.String(), "controlled", "model"); e != nil {
				t.Fatal(e)
			}
			journal := repo.(store.BotKnowledgeExtractionStore)
			sources := []store.BotKnowledgeExtractionSource{}
			for _, kind := range []string{"uncertain", "prepared", "pending"} {
				run, e := repo.RequestRun(auth, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, Instructions: "Use headings", IdempotencyKey: kind})
				if e != nil {
					t.Fatal(e)
				}
				worker := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: b.ID, RunID: run.ID, Version: b.Version, ActorID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug})
				lease, e := repo.ClaimRun(worker, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: w.config.WorkerID, ExpiresAt: time.Now().Add(time.Minute)})
				if e != nil {
					t.Fatal(e)
				}
				worker = w.knowledgeCommitContext(worker, repo, ss)
				report := reviewedRecoveryReply(t, repo, worker, lease, "No tools needed")
				if e = repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: report}); e != nil {
					t.Fatal(e)
				}
				rows, e := repo.(store.BotKnowledgeExtractionPendingStore).ListPendingBotKnowledgeExtractions(auth, b.ID, store.BotKnowledgeExtractionPendingQuery{Now: time.Now(), WorkerID: w.config.WorkerID})
				if e != nil {
					t.Fatal(e)
				}
				var record *store.BotKnowledgeExtraction
				for i := range rows {
					if rows[i].Input.Source.RunID == run.ID {
						record = &rows[i]
					}
				}
				if record == nil {
					t.Fatal("commit did not atomically insert Pending")
				}
				sources = append(sources, record.Input.Source)
				if kind != "pending" {
					ttl := 100 * time.Millisecond
					if kind == "prepared" {
						ttl = time.Minute
					}
					l, e := journal.ClaimBotKnowledgeExtraction(auth, record.Input.Source, "old-worker", ttl)
					if e != nil {
						t.Fatal(e)
					}
					begun, started, e := journal.BeginBotKnowledgeExtraction(auth, l, record.Revision)
					if e != nil || !started {
						t.Fatal("begin", e)
					}
					if kind == "uncertain" {
						time.Sleep(150 * time.Millisecond)
						if _, err := journal.ClaimBotKnowledgeExtraction(auth, record.Input.Source, "recovery-worker", time.Minute); !errors.Is(err, store.ErrBotConflict) {
							t.Fatalf("uncertainty settlement: %v", err)
						}
					}
					if kind == "prepared" {
						decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "Owner correction", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalPreference, Path: "preferences/headings.md", Content: "# Preference\nUse headings."}}}
						if _, e = journal.TransitionBotKnowledgeExtraction(auth, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionPrepared, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}); e != nil {
							t.Fatal(e)
						}
						// Same-worker Prepared is immediately actionable even with a live lease.
						w.config.WorkerID = "old-worker"
					}
				}
			}
			time.Sleep(150 * time.Millisecond)
			// Exercise the registered public activity route before and after SQLite reopen.
			history := func() {
				t.Helper()
				svc := &store.Services{Bots: repo, PersonalBots: repo}
				router := mux.NewRouter()
				api.RegisterRoutes(router, svc, db, func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
						principal, _ := execution.PrincipalFromContext(auth)
						requestCtx, err := execution.WithPrincipal(r.Context(), principal)
						if err != nil {
							t.Error(err)
							rw.WriteHeader(500)
							return
						}
						requestCtx = store.WithTenantContext(requestCtx, &store.TenantContext{UserID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug})
						next.ServeHTTP(rw, r.WithContext(store.WithServices(requestCtx, svc)))
					})
				})
				server := httptest.NewServer(router)
				defer server.Close()
				response, e := server.Client().Get(server.URL + "/api/studio/bots/" + b.ID.String() + "/activity?scope=" + string(scope) + "&limit=200")
				if e != nil {
					t.Fatal(e)
				}
				raw, _ := io.ReadAll(response.Body)
				response.Body.Close()
				if response.StatusCode != 200 {
					t.Fatalf("history %d %s", response.StatusCode, raw)
				}
				var body struct {
					Activity []store.BotActivity `json:"activity"`
				}
				if e = json.Unmarshal(raw, &body); e != nil {
					t.Fatal(e)
				}
				// Each assignment retains its source intent and atomic Home receipt.
				// Only the intent owns a knowledge extraction identity.
				sourceRuns := make(map[uuid.UUID]bool)
				publicationRuns := make(map[uuid.UUID]bool)
				for _, a := range body.Activity {
					if a.Kind != store.BotActivityReport {
						continue
					}
					var envelope struct {
						Source *store.BotKnowledgeExtractionSource `json:"knowledge_source"`
					}
					if e = json.Unmarshal(a.Payload, &envelope); e != nil {
						t.Fatal(e)
					}
					if envelope.Source != nil {
						if a.RunID == nil || envelope.Source.RunID != *a.RunID || envelope.Source.Sequence != a.Sequence || sourceRuns[*a.RunID] {
							t.Fatalf("invalid or duplicate knowledge source: %+v", a)
						}
						sourceRuns[*a.RunID] = true
						continue
					}
					var publication store.BotPublication
					if e = json.Unmarshal(a.Payload, &publication); e != nil {
						t.Fatal(e)
					}
					if a.RunID == nil || publication.RunID != *a.RunID || publication.BotID != b.ID || publication.EventID != store.BotPublicationEventID(publication.RunID, publication.ReportSequence) || publicationRuns[publication.RunID] {
						t.Fatalf("invalid or duplicate Home receipt: %+v", a)
					}
					publicationRuns[publication.RunID] = true
				}
				if len(sourceRuns) != 3 || len(publicationRuns) != 3 {
					t.Fatalf("knowledge sources=%d Home receipts=%d", len(sourceRuns), len(publicationRuns))
				}
				for _, source := range sources {
					if !sourceRuns[source.RunID] || !publicationRuns[source.RunID] {
						t.Fatalf("missing source or receipt for run %s", source.RunID)
					}
				}
			}
			history()
			retentionBefore, e := repo.(store.BotKnowledgeRetentionStore).ReadBotKnowledgeRetention(auth, b.ID)
			if e != nil {
				t.Fatal(e)
			}
			retentionBefore.Revision++
			if e = repo.(store.BotKnowledgeRetentionStore).SetBotKnowledgeRetention(auth, b.ID, retentionBefore.Revision-1, *retentionBefore); e != nil {
				t.Fatal(e)
			}
			db.Close()
			_, db, e = entstore.NewPlatformServices(c, cfg)
			if e != nil {
				t.Fatal(e)
			}
			if e = botfiles.NewMemory(t, privateFiles).Install(db); e != nil {
				t.Fatal(e)
			}
			if e = db.InstallBotContentHomeBackend(home); e != nil {
				t.Fatal(e)
			}
			ods, e = db.ForOrg(org.Slug)
			if e != nil {
				t.Fatal(e)
			}
			repo = ods.ForTeam(team.Slug).Bots()
			ss = ods.ForTeam(team.Slug).Sessions()
			if scope == store.BotScopePersonal {
				repo = ods.ForUser(owner.String()).Bots()
				ss = ods.ForUser(owner.String()).Sessions()
			}
			w = makeWorker()
			w.config.WorkerID = "old-worker"
			auth, _, e = w.authenticateOwner(c, BotSchedulerScope{org.Slug, team.Slug, owner.String()})
			if e != nil {
				t.Fatal(e)
			}
			history()
			retentionAfter, e := repo.(store.BotKnowledgeRetentionStore).ReadBotKnowledgeRetention(auth, b.ID)
			if e != nil || !reflect.DeepEqual(*retentionBefore, *retentionAfter) {
				t.Fatal("HTTP journey retention persistence", e)
			}
			live := &pendingNoActivityStore{BotStore: repo, BotKnowledgeExtractionStore: repo.(store.BotKnowledgeExtractionStore), BotKnowledgeExtractionPendingStore: repo.(store.BotKnowledgeExtractionPendingStore)}
			candidates, e := repo.(store.BotKnowledgeExtractionPendingStore).ListPendingBotKnowledgeExtractions(auth, b.ID, store.BotKnowledgeExtractionPendingQuery{Now: time.Now(), WorkerID: w.config.WorkerID})
			if e != nil || len(candidates) != 2 {
				t.Fatalf("reopened actionable journals: %+v %v", candidates, e)
			}
			activityStages := 0
			auth = store.WithBotActivityProfiler(auth, func(store.BotActivityTiming) { activityStages++ })
			// Production publication/accounting helpers require the concrete repository;
			// its activity profiler proves recovery never hydrates report history.
			if e = w.reconcileKnowledge(auth, repo, ss, *b); e != nil {
				t.Fatal(e)
			}
			for i, state := range []store.BotKnowledgeExtractionState{store.BotKnowledgeExtractionHeld, store.BotKnowledgeExtractionCommitted, store.BotKnowledgeExtractionNoChange} {
				record, e := live.ReadBotKnowledgeExtraction(auth, sources[i])
				if e != nil || record.State != state {
					t.Fatalf("record %d expected %s: %+v %v", i, state, record, e)
				}
				if i == 0 && record.HoldReason != "model_uncertain" {
					t.Fatal("uncertain replay")
				}
			}
			if llm.calls != 1 || activityStages != 0 || home.files[b.ID.String()+"/preferences/headings.md"] != "# Preference\nUse headings." {
				t.Fatalf("calls=%d scans=%d files=%v", llm.calls, live.scans, home.files)
			}
			live.candidateErr = store.ErrBotInvalid
			if e = w.reconcileKnowledge(auth, live, ss, *b); !errors.Is(e, store.ErrBotInvalid) {
				t.Fatal("optimized error fallback", e)
			}
		})
	}
}

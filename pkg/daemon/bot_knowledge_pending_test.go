package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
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

func (h *pendingHTTPHome) SnapshotBotKnowledge(context.Context, *sandbox.BotHomeBinding) ([]store.BotKnowledgeFileSummary, error) {
	return nil, nil
}
func (h *pendingHTTPHome) PublishBotKnowledge(c context.Context, b *sandbox.BotHomeBinding, l store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction, check func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
	if e := check(c); e != nil {
		return nil, e
	}
	reads := []store.BotKnowledgeFileReadback{}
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
		h.files[key] = p.Content
		reads = append(reads, store.BotKnowledgeFileReadback{Path: p.Path, Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte(p.Content)}).Digest()})
	}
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
			for _, kind := range []string{"pending", "prepared", "uncertain"} {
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
				count := 0
				for _, a := range body.Activity {
					if a.Kind == store.BotActivityReport {
						count++
					}
				}
				if count != 3 {
					t.Fatalf("reports %d", count)
				}
			}
			history()
			db.Close()
			_, db, e = entstore.NewPlatformServices(c, cfg)
			if e != nil {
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
			live := &pendingNoActivityStore{BotStore: repo, BotKnowledgeExtractionStore: repo.(store.BotKnowledgeExtractionStore), BotKnowledgeExtractionPendingStore: repo.(store.BotKnowledgeExtractionPendingStore)}
			candidates, e := repo.(store.BotKnowledgeExtractionPendingStore).ListPendingBotKnowledgeExtractions(auth, b.ID, store.BotKnowledgeExtractionPendingQuery{Now: time.Now(), WorkerID: w.config.WorkerID})
			if e != nil || len(candidates) != 3 {
				t.Fatalf("reopened actionable journals: %+v %v", candidates, e)
			}
			activityStages := 0
			auth = store.WithBotActivityProfiler(auth, func(store.BotActivityTiming) { activityStages++ })
			// Production publication/accounting helpers require the concrete repository;
			// its activity profiler proves recovery never hydrates report history.
			if e = w.reconcileKnowledge(auth, repo, ss, *b); e != nil {
				t.Fatal(e)
			}
			for i, state := range []store.BotKnowledgeExtractionState{store.BotKnowledgeExtractionNoChange, store.BotKnowledgeExtractionCommitted, store.BotKnowledgeExtractionHeld} {
				record, e := live.ReadBotKnowledgeExtraction(auth, sources[i])
				if e != nil || record.State != state {
					t.Fatalf("record %d expected %s: %+v %v", i, state, record, e)
				}
				if i == 2 && record.HoldReason != "model_uncertain" {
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

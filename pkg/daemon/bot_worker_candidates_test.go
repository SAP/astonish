package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

type workerCandidateProbe struct {
	store.BotStore
	kind    store.BotRunCandidateKind
	err     error
	history int
}

func (p *workerCandidateProbe) ListBotRunCandidates(_ context.Context, _ store.BotID, q store.BotRunCandidateQuery) ([]store.BotRun, error) {
	p.kind = q.Kind
	return nil, p.err
}
func (p *workerCandidateProbe) ListRuns(context.Context, store.BotID, store.BotPage) ([]store.BotRun, error) {
	p.history++
	return nil, nil
}
func TestBotWorkerCandidateOptimizedErrorsNeverReplayHistory(t *testing.T) {
	failure := errors.New("candidate unavailable")
	p := &workerCandidateProbe{err: failure}
	w := &BotWorker{}
	for _, kind := range []store.BotRunCandidateKind{store.BotRunCandidateDispatch, store.BotRunCandidatePoll, store.BotRunCandidateMaintenance, store.BotRunCandidatePredecessors} {
		if _, err := w.runCandidates(t.Context(), p, uuid.New(), kind, store.BotPage{Limit: 200}); !errors.Is(err, failure) || p.kind != kind || p.history != 0 {
			t.Fatal("optimized error fell back", err)
		}
	}
}

// This composed loopback HTTP/SQLite harness exercises the real cancellation
// handler and the worker's trusted physical verifier, not a mock cancellation API.
func TestBotWorkerCandidateTeardownHTTP(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	_, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	org := &store.Organization{ID: uuid.NewString(), Slug: "candidates", Name: "Candidates", Status: "active"}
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
	owner := uuid.New()
	if err = db.Users().Create(ctx, &store.User{ID: owner.String(), Email: owner.String() + "@test.invalid", DisplayName: "Owner", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err = db.Organizations().AddMember(ctx, owner.String(), org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err = ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: owner.String(), TeamID: team.ID, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	auth, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, Subject: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	backend := newRegressionHomeBackend(t)
	if err = db.InstallBotContentHomeBackend(backend); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo := ods.ForTeam(team.Slug).Bots()
			if scope == store.BotScopePersonal {
				repo = ods.ForUser(owner.String()).Bots()
			}
			worker := &BotWorker{config: BotWorkerConfig{WorkerID: "candidate-http", Backend: db, Sandbox: backend, Pool: workerTestPool{}}}
			version := store.DefaultBotVersion()
			version.Charter = "Observe candidate teardown"
			b, err := repo.Create(auth, store.BotCreateRequest{Name: "Candidates", OwnerID: owner, Version: version, IdempotencyKey: string(scope)})
			if err != nil {
				t.Fatal(err)
			}
			b, err = worker.provisionHome(auth, repo, b.ID, b.Revision)
			if err != nil {
				t.Fatal(err)
			}
			run, err := repo.RequestRun(auth, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, Instructions: "Observe", IdempotencyKey: "run"})
			if err != nil {
				t.Fatal(err)
			}
			executionCtx := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: b.ID, RunID: run.ID, Version: b.Version, ActorID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug})
			if _, err = repo.ClaimRun(executionCtx, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: "candidate-http", ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
				t.Fatal(err)
			}
			svc := &store.Services{Bots: repo, PersonalBots: repo}
			requestCtx := store.WithServices(store.WithTenantContext(auth, &store.TenantContext{UserID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug}), svc)
			router := mux.NewRouter()
			router.HandleFunc("/bots/{botID}/runs/{runID}/cancel", api.BotCancelRunHandler)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r.WithContext(requestCtx)) }))
			defer server.Close()
			resp, err := server.Client().Post(server.URL+"/bots/"+b.ID.String()+"/runs/"+run.ID.String()+"/cancel?scope="+string(scope), "application/json", nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusAccepted {
				t.Fatalf("cancel %d %s", resp.StatusCode, raw)
			}
			scan := func() []store.BotRun {
				t.Helper()
				out, err := repo.(store.BotRunCandidateStore).ListBotRunCandidates(auth, b.ID, store.BotRunCandidateQuery{Kind: store.BotRunCandidateMaintenance, Now: time.Now()})
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			if len(scan()) != 1 {
				t.Fatal("cancel alone removed candidate")
			}
			physical := &cancellationReceiptBackend{Backend: backend, err: errors.New("physical descendants still alive")}
			worker.config.Sandbox = physical
			if err = worker.confirmCancelledRun(auth, repo, b.ID, run.ID); err == nil {
				t.Fatal("cancel mistaken for teardown")
			}
			if len(scan()) != 1 {
				t.Fatal("failed physical verifier lost candidate")
			}
			physical.err = nil
			if err = worker.confirmCancelledRun(auth, repo, b.ID, run.ID); err != nil {
				t.Fatal(err)
			}
			if physical.session != run.SessionID.String() {
				t.Fatal("wrong physical session")
			}
			if len(scan()) != 0 {
				t.Fatal("verified history remained candidate")
			}
			history, err := repo.ListRuns(auth, b.ID, store.BotPage{})
			if err != nil || len(history) != 1 || history[0].Status != store.RunInterrupted {
				t.Fatal("history not retained", err)
			}
		})
	}
}

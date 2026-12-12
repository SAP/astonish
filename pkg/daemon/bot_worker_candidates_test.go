package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/internal/testutil/botfiles"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

type executorReceiptBackend struct {
	sandbox.Backend
	identity, revoked store.BotExecutorIdentity
	live              bool
}

func (b *executorReceiptBackend) PrepareBotRunExecutor(context.Context, store.BotExecutorReservation, sandbox.BotExecutorCommit) (*store.BotExecutorIdentity, error) {
	return nil, store.ErrBotUnsupported
}
func (b *executorReceiptBackend) RevokeBotRunExecutor(_ context.Context, identity store.BotExecutorIdentity) error {
	b.revoked = identity
	return nil
}
func (b *executorReceiptBackend) VerifyBotRunExecutor(_ context.Context, identity store.BotExecutorIdentity) error {
	if identity != b.identity || b.live {
		return errors.New("immutable executor still live")
	}
	return nil
}
func (b *executorReceiptBackend) VerifySessionDestroyed(context.Context, string) error { return nil }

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
	testBotExecutorIdentityHTTP(t, false, false)
}

func TestBotExecutorIdentityHTTP(t *testing.T) {
	testBotExecutorIdentityHTTP(t, true, false)
}

func TestBotWorkerMaintainTerminalExecutorAfterRestart(t *testing.T) {
	testBotExecutorIdentityHTTP(t, true, true)
}

func testBotExecutorIdentityHTTP(t *testing.T, executorIdentity, maintenance bool) {
	ctx := t.Context()
	dir := t.TempDir()
	_, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	privateContent := botfiles.NewMemory(t, botfiles.NewMemoryState())
	if err = privateContent.Install(db); err != nil {
		t.Fatal(err)
	}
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
		scenarios := []string{"bound"}
		if executorIdentity {
			scenarios = []string{"bound", "ambiguous", "legacy", "completed", "failed", "reserved", "rollback", "restore"}
		}
		if maintenance {
			scenarios = []string{"completed", "failed"}
		}
		for _, scenario := range scenarios {
			t.Run(string(scope)+"/"+scenario, func(t *testing.T) {
				repo := ods.ForTeam(team.Slug).Bots()
				if scope == store.BotScopePersonal {
					repo = ods.ForUser(owner.String()).Bots()
				}
				worker := &BotWorker{config: BotWorkerConfig{WorkerID: "candidate-http", Backend: db, Sandbox: backend, Pool: workerTestPool{}}}
				version := store.DefaultBotVersion()
				version.Charter = "Observe candidate teardown"
				b, err := repo.Create(auth, store.BotCreateRequest{Name: "Candidates", OwnerID: owner, Version: version, IdempotencyKey: string(scope) + scenario})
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
				lease, err := repo.ClaimRun(executionCtx, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: "candidate-http", ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				var physicalExecutor *executorReceiptBackend
				if executorIdentity && scenario != "legacy" {
					executors := repo.(store.BotRunExecutorStore)
					reservation, err := executors.ReserveBotRunExecutor(executionCtx, lease, b.Home)
					if err != nil {
						t.Fatal(err)
					}
					identity := store.BotExecutorIdentity{Reservation: *reservation, Backend: b.Home.Backend, DeploymentLocator: "controlled", ResourceName: reservation.CanonicalSessionID, ResourceID: uuid.NewString()}
					if scenario == "rollback" {
						scopePath := filepath.Join(dir, "orgs", org.Slug, "teams", team.Slug+".db")
						if scope == store.BotScopePersonal {
							scopePath = filepath.Join(dir, "orgs", org.Slug, "personal", owner.String()+".db")
						}
						faultDB, e := sql.Open("sqlite", scopePath)
						if e != nil {
							t.Fatal(e)
						}
						defer faultDB.Close()
						trigger := fmt.Sprintf(`CREATE TRIGGER executor_identity_rollback BEFORE UPDATE OF data ON bot_runs WHEN json_extract(json_extract(NEW.data, '$.bot_record_v2'), '$.control.executors."%d".State') = 'bound' BEGIN SELECT RAISE(ABORT, 'identity recording rollback'); END`, lease.Fence)
						if _, e = faultDB.ExecContext(ctx, trigger); e != nil {
							t.Fatal(e)
						}
						called := false
						_, err = executors.WithBotRunExecutorCommit(executionCtx, *reservation, func() (*store.BotExecutorIdentity, error) { called = true; return &identity, nil })
						if err == nil || !called {
							t.Fatal("identity rollback not exercised", err)
						}
						if _, e = faultDB.ExecContext(ctx, `DROP TRIGGER executor_identity_rollback`); e != nil {
							t.Fatal(e)
						}
						control, e := executors.GetBotRunExecutor(auth, b.ID, run.ID, lease.Fence)
						if e != nil || control.State != store.BotExecutorSubmitted || control.Identity != nil {
							t.Fatal("rollback lost durable submission", e)
						}
					} else if scenario == "ambiguous" {
						_, err = executors.WithBotRunExecutorCommit(executionCtx, *reservation, func() (*store.BotExecutorIdentity, error) { return nil, errors.New("create acknowledgement lost") })
						if err == nil {
							t.Fatal("ambiguous create accepted")
						}
					} else if scenario != "reserved" {
						if _, err = executors.WithBotRunExecutorCommit(executionCtx, *reservation, func() (*store.BotExecutorIdentity, error) { return &identity, nil }); err != nil {
							t.Fatal(err)
						}
					}
					physicalExecutor = &executorReceiptBackend{Backend: backend, identity: identity, live: true}
					worker.config.Sandbox = physicalExecutor
					// This journey binds its immutable executor directly, not through
					// workerTestPool's controlled-worker deployment. Revoke through
					// the backend whose exact identity the verifier observes.
					worker.config.Pool = nil
				}
				if executorIdentity && scenario == "legacy" {
					worker.config.Sandbox = &executorReceiptBackend{Backend: backend, live: true}
				}
				if scenario == "completed" || scenario == "failed" {
					status := store.RunPartial
					if scenario == "failed" {
						status = store.RunFailed
					}
					work, err := repo.(store.BotWorkStore).LoadWork(executionCtx, lease)
					if err != nil {
						t.Fatal(err)
					}
					report := store.BotReport{Summary: "done", Work: store.BuildBotWorkProjection(work)}
					message := bot.EmployeeMessageFallback(status, report, nil)
					report.EmployeeMessage = &message
					// Public checkpoint bytes are runtime content, not executor
					// controls. Attempt to smuggle teardown and replacement identity
					// through a real fenced commit before worker cleanup.
					forgery, e := json.Marshal(map[string]any{"executor_control_version": 1, "executors": map[string]any{}, "teardown_confirmed_fence": lease.Fence})
					if e != nil {
						t.Fatal(e)
					}
					if err = repo.CommitRun(executionCtx, store.BotRunCommit{Lease: lease, Status: status, Report: report, Checkpoint: forgery}); err != nil {
						t.Fatal(err)
					}
					next, err := repo.RequestRun(auth, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, Instructions: "next", IdempotencyKey: "next"})
					if err != nil {
						t.Fatal(err)
					}
					nextCtx := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: b.ID, RunID: next.ID, Version: b.Version, ActorID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug})
					_, err = repo.ClaimRun(nextCtx, store.BotClaimRequest{BotID: b.ID, RunID: next.ID, WorkerID: "candidate-http", ExpiresAt: time.Now().Add(time.Minute)})
					if !errors.Is(err, store.ErrBotConflict) {
						t.Fatalf("live terminal executor admitted successor: %v", err)
					}
					if err = worker.confirmCancelledRun(auth, repo, b.ID, run.ID); err == nil {
						t.Fatal("terminal live executor certified")
					}
					physicalExecutor.live = false
					if maintenance {
						worker = &BotWorker{config: BotWorkerConfig{WorkerID: "restarted-terminal", Backend: db, Sandbox: physicalExecutor, PollInterval: 10 * time.Millisecond}}
						// Exercise started maintenance, never explicit Poll/maintainBot.
						worker.Start(ctx)
						deadline := time.Now().Add(5 * time.Second)
						for {
							control, e := repo.(store.BotRunExecutorStore).GetBotRunExecutor(auth, b.ID, run.ID, lease.Fence)
							if e != nil {
								worker.Stop()
								t.Fatal(e)
							}
							if control.State == store.BotExecutorQuiesced {
								break
							}
							if time.Now().After(deadline) {
								worker.Stop()
								t.Fatal("started restart maintenance did not settle terminal executor")
							}
							time.Sleep(10 * time.Millisecond)
						}
						worker.Stop()
					} else if err = worker.confirmCancelledRun(auth, repo, b.ID, run.ID); err != nil {
						t.Fatal("terminal cleanup", err)
					}
					nextLease, err := repo.ClaimRun(nextCtx, store.BotClaimRequest{BotID: b.ID, RunID: next.ID, WorkerID: "candidate-http", ExpiresAt: time.Now().Add(time.Minute)})
					if err != nil {
						t.Fatal("proven terminal predecessor blocked successor", err)
					}
					if _, err = repo.(store.BotRunExecutorStore).ReserveBotRunExecutor(nextCtx, nextLease, b.Home); err != nil {
						t.Fatal("fresh successor reservation", err)
					}
					if _, err = repo.ClaimRun(executionCtx, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: "candidate-http", ExpiresAt: time.Now().Add(time.Minute)}); !errors.Is(err, store.ErrBotConflict) {
						t.Fatal("terminal attempt replayed after physical cleanup", err)
					}
					control, err := repo.(store.BotRunExecutorStore).GetBotRunExecutor(auth, b.ID, run.ID, lease.Fence)
					if err != nil || control.State != store.BotExecutorQuiesced || control.Identity == nil || *control.Identity != physicalExecutor.identity {
						t.Fatal("terminal cleanup did not preserve immutable receipt", err)
					}
					historical, err := repo.GetRun(auth, b.ID, run.ID)
					if err != nil || historical.Status != status || !bytes.Equal(historical.Checkpoint, forgery) {
						t.Fatal("terminal outcome or runtime content changed", err)
					}
					return
				}
				svc := &store.Services{Bots: repo, PersonalBots: repo}
				requestCtx := store.WithServices(store.WithTenantContext(auth, &store.TenantContext{UserID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug}), svc)
				router := mux.NewRouter()
				router.HandleFunc("/bots/{botID}/runs/{runID}/cancel", api.BotCancelRunHandler)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r.WithContext(requestCtx)) }))
				defer server.Close()
				resp, err := server.Client().Post(server.URL+"/bots/"+b.ID.String()+"/runs/"+run.ID.String()+"/cancel?scope="+string(scope), "application/json", strings.NewReader(`{"executor_control_version":1,"executors":{},"teardown_confirmed_fence":999,"Run":{"Lease":{"Fence":999}}}`))
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusAccepted {
					t.Fatalf("cancel %d %s", resp.StatusCode, raw)
				}
				if scenario == "restore" {
					// Model the durable imported control, preserving the source
					// locator. Full backup import is covered by store restore tests;
					// this HTTP journey exercises restart recovery of its held state.
					path := filepath.Join(dir, "orgs", org.Slug, "teams", team.Slug+".db")
					if scope == store.BotScopePersonal {
						path = filepath.Join(dir, "orgs", org.Slug, "personal", owner.String()+".db")
					}
					importDB, e := sql.Open("sqlite", path)
					if e != nil {
						t.Fatal(e)
					}
					var data map[string]any
					var raw string
					if e = importDB.QueryRowContext(ctx, `SELECT data FROM bot_runs WHERE id=?`, run.ID.String()).Scan(&raw); e != nil {
						t.Fatal(e)
					}
					if e = json.Unmarshal([]byte(raw), &data); e != nil {
						t.Fatal(e)
					}
					var record map[string]any
					if e = json.Unmarshal([]byte(data["bot_record_v2"].(string)), &record); e != nil {
						t.Fatal(e)
					}
					control := record["control"].(map[string]any)
					control["teardown_confirmed_fence"] = 0
					for _, value := range control["executors"].(map[string]any) {
						value.(map[string]any)["State"] = string(store.BotExecutorRestoredHeld)
					}
					body, e := json.Marshal(record)
					if e != nil {
						t.Fatal(e)
					}
					data["bot_record_v2"] = string(body)
					body, e = json.Marshal(data)
					if e != nil {
						t.Fatal(e)
					}
					_, e = importDB.ExecContext(ctx, `UPDATE bot_runs SET data=?,worker_id='',lease_expires_at=NULL WHERE id=?`, string(body), run.ID.String())
					_ = importDB.Close()
					if e != nil {
						t.Fatal(e)
					}
				}
				if executorIdentity {
					// Reopen SQL and reconstruct the scoped repository before recovery.
					if err = db.Close(); err != nil {
						t.Fatal(err)
					}
					_, db, err = entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
					if err != nil {
						t.Fatal(err)
					}
					if err = privateContent.Install(db); err != nil {
						t.Fatal(err)
					}
					if err = db.InstallBotContentHomeBackend(backend); err != nil {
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
					worker.config.Backend = db
				}
				if executorIdentity && scenario != "legacy" {
					control, e := repo.(store.BotRunExecutorStore).GetBotRunExecutor(auth, b.ID, run.ID, lease.Fence)
					wantState := store.BotExecutorRevoking
					if scenario == "restore" {
						wantState = store.BotExecutorRestoredHeld
					}
					if e != nil || control.Reservation != physicalExecutor.identity.Reservation || control.State != wantState {
						t.Fatal("HTTP body forgery replaced immutable controls", e)
					}
					if scenario == "bound" && (control.Identity == nil || *control.Identity != physicalExecutor.identity) {
						t.Fatal("HTTP body forgery replaced physical identity")
					}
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
				if executorIdentity && scenario != "bound" {
					if err = worker.confirmCancelledRun(auth, repo, b.ID, run.ID); err == nil {
						t.Fatal("unattested execution certified")
					}
					if len(scan()) != 1 {
						t.Fatal("unattested predecessor lost")
					}
					next, err := repo.RequestRun(auth, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, Instructions: "successor", IdempotencyKey: "unattested-successor"})
					if err != nil {
						t.Fatal(err)
					}
					nextCtx := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: b.ID, RunID: next.ID, Version: b.Version, ActorID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug})
					if _, err = repo.ClaimRun(nextCtx, store.BotClaimRequest{BotID: b.ID, RunID: next.ID, WorkerID: "candidate-http", ExpiresAt: time.Now().Add(time.Minute)}); !errors.Is(err, store.ErrBotConflict) {
						t.Fatal("unattested executor admitted successor", err)
					}
					if scenario == "restore" && physicalExecutor.revoked != (store.BotExecutorIdentity{}) {
						t.Fatal("restore transferred source deletion authority")
					}
					if scenario == "ambiguous" || scenario == "rollback" {
						control, err := repo.(store.BotRunExecutorStore).GetBotRunExecutor(auth, b.ID, run.ID, lease.Fence)
						if err != nil || control.State != store.BotExecutorRevoking || control.Identity != nil {
							t.Fatal("ambiguous exclusion not durable", err)
						}
					}
					return
				}
				if executorIdentity {
					if err = worker.confirmCancelledRun(auth, repo, b.ID, run.ID); err == nil {
						t.Fatal("absent alias certified live canonical executor")
					}
					if len(scan()) != 1 {
						t.Fatal("live executor lost candidate")
					}
					old := physicalExecutor.identity.Reservation
					called := false
					if _, err = repo.(store.BotRunExecutorStore).WithBotRunExecutorCommit(executionCtx, old, func() (*store.BotExecutorIdentity, error) { called = true; return &physicalExecutor.identity, nil }); err == nil || called {
						t.Fatal("delayed preparation escaped durable revocation")
					}
					physicalExecutor.live = false
					if err = worker.confirmCancelledRun(auth, repo, b.ID, run.ID); err != nil {
						t.Fatal(err)
					}
					if physicalExecutor.revoked != physicalExecutor.identity {
						t.Fatal("revocation did not use immutable identity")
					}
					if len(scan()) != 0 {
						t.Fatal("quiescent executor remained candidate")
					}
					if _, err = repo.ClaimRun(executionCtx, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: "candidate-http", ExpiresAt: time.Now().Add(time.Minute)}); !errors.Is(err, store.ErrBotConflict) {
						t.Fatal("same-run newer fence replayed interrupted attempt", err)
					}
					next, err := repo.RequestRun(auth, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, Instructions: "successor", IdempotencyKey: "successor"})
					if err != nil {
						t.Fatal(err)
					}
					nextCtx := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: b.ID, RunID: next.ID, Version: b.Version, ActorID: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug})
					nextLease, err := repo.ClaimRun(nextCtx, store.BotClaimRequest{BotID: b.ID, RunID: next.ID, WorkerID: "candidate-http", ExpiresAt: time.Now().Add(time.Minute)})
					if err != nil {
						t.Fatal(err)
					}
					executors := repo.(store.BotRunExecutorStore)
					nextReservation, err := executors.ReserveBotRunExecutor(nextCtx, nextLease, b.Home)
					if err != nil {
						t.Fatal(err)
					}
					successor := store.BotExecutorIdentity{Reservation: *nextReservation, Backend: b.Home.Backend, DeploymentLocator: "controlled", ResourceName: nextReservation.CanonicalSessionID, ResourceID: uuid.NewString()}
					if successor.ResourceName != physicalExecutor.identity.ResourceName || successor.ResourceID == physicalExecutor.identity.ResourceID {
						t.Fatal("canonical replacement was not immutable")
					}
					if _, err = executors.WithBotRunExecutorCommit(nextCtx, *nextReservation, func() (*store.BotExecutorIdentity, error) { return &successor, nil }); err != nil {
						t.Fatal(err)
					}
					if err = worker.confirmCancelledRun(auth, repo, b.ID, run.ID); err != nil {
						t.Fatal("stale-root exact receipt", err)
					}
					if physicalExecutor.revoked != physicalExecutor.identity {
						t.Fatal("old cleanup targeted successor")
					}
					current, err := executors.GetBotRunExecutor(auth, b.ID, next.ID, nextLease.Fence)
					if err != nil || current.State != store.BotExecutorBound || *current.Identity != successor {
						t.Fatal("successor control overwritten", err)
					}
					return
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
				err = worker.confirmCancelledRun(auth, repo, b.ID, run.ID)
				if !executorIdentity {
					// Version-zero records have no immutable executor identity, so only
					// the exact generic cleanup verifier can release their predecessor
					// barrier. A successful proof must persist the candidate marker.
					if err != nil || physical.session != run.SessionID.String() || len(scan()) != 0 {
						t.Fatal("exact version-zero teardown did not release candidate", err)
					}
					return
				}
				if err != nil {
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
}

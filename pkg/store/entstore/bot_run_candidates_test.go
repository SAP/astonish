package entstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	personalent "github.com/SAP/astonish/ent/personal"
	personalrun "github.com/SAP/astonish/ent/personal/botrun"
	teament "github.com/SAP/astonish/ent/team"
	teamrun "github.com/SAP/astonish/ent/team/botrun"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBotRunCandidatesTrustedRestoreDestination(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, lease, home := executorFixture(t, scope)
			_, err := r.ReserveBotRunExecutor(worker, lease, home)
			if err != nil {
				t.Fatal(err)
			}
			db := r.db.(botExecutorDB)
			rec, old, err := db.readExecutorRecord(owner, lease.BotID, lease.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if err = holdRestoredBotExecutors(&rec.Control); err != nil {
				t.Fatal(err)
			}
			target := home
			target.StorageKey = "fresh-target"
			target.Revision++
			a := botRestoredHomeAdmission{Version: 1, Source: home, Target: target}
			rec.Control.RestoredExecutorAdmissions = map[int64]botRestoredHomeAdmission{lease.Fence: a}
			saved, err := r.db.ReadRun(owner, lease.BotID, lease.RunID)
			if err != nil {
				t.Fatal(err)
			}
			saved.Run.Status = store.RunSucceeded
			rec.Control.Status = store.RunSucceeded
			saved.RestoredExecutorAdmissions = rec.Control.RestoredExecutorAdmissions
			saved.Executors = rec.Control.Executors
			encoded, err := (&botContentCodec{RuntimeScope: func(context.Context, store.BotID) (store.BotContentScope, error) { return rec.Scope, nil }}).encodeRun(owner, *saved)
			if err != nil {
				t.Fatal(err)
			}
			if err = db.saveExecutorRecord(owner, lease.BotID, lease.RunID, old, rec); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(target)
			var homeMap map[string]any
			json.Unmarshal(raw, &homeMap)
			metadata := map[string]any{botRestoredHomeAdmissionKey: a, "restore_reconciliation_required": true}
			switch d := r.db.(type) {
			case personalBotDB:
				err = d.client.BotRun.UpdateOneID(lease.RunID).SetStatus("succeeded").SetData(encoded).Exec(owner)
				if err == nil {
					err = d.client.Bot.UpdateOneID(lease.BotID).SetHomeBinding(homeMap).SetData(metadata).Exec(owner)
				}
			case teamBotDB:
				err = d.client.BotRun.UpdateOneID(lease.RunID).SetStatus("succeeded").SetData(encoded).Exec(owner)
				if err == nil {
					err = d.client.Bot.UpdateOneID(lease.BotID).SetHomeBinding(homeMap).SetData(metadata).Exec(owner)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range []store.BotRunCandidateKind{store.BotRunCandidateMaintenance, store.BotRunCandidatePredecessors} {
				if got := candidates(t, r, owner, lease.BotID, kind, time.Now()); len(got) != 0 {
					t.Fatalf("trusted destination selected source cleanup: %s %+v", kind, got)
				}
			}
			if err = db.executorPredecessors(owner, lease.BotID, uuid.New(), lease.Fence+1, target); err != nil {
				t.Fatal("trusted destination blocked", err)
			}
			// An admitted source must not hide a second uncertain live executor.
			liveFence := lease.Fence + 1
			live := saved.Executors[lease.Fence]
			live.State = store.BotExecutorSubmitted
			live.Reservation.Fence = liveFence
			live.Reservation.Home = target
			live.Reservation.Generation = uuid.New()
			saved.Executors[liveFence] = live
			mixed, err := (&botContentCodec{RuntimeScope: func(context.Context, store.BotID) (store.BotContentScope, error) { return rec.Scope, nil }}).encodeRun(owner, *saved)
			if err != nil {
				t.Fatal(err)
			}
			switch d := r.db.(type) {
			case personalBotDB:
				err = d.client.BotRun.UpdateOneID(lease.RunID).SetData(mixed).Exec(owner)
			case teamBotDB:
				err = d.client.BotRun.UpdateOneID(lease.RunID).SetData(mixed).Exec(owner)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := candidates(t, r, owner, lease.BotID, store.BotRunCandidateMaintenance, time.Now()); len(got) != 1 {
				t.Fatal("admitted source hid uncertain live executor", got)
			}
			delete(saved.Executors, liveFence)
			switch d := r.db.(type) {
			case personalBotDB:
				err = d.client.BotRun.UpdateOneID(lease.RunID).SetData(encoded).Exec(owner)
			case teamBotDB:
				err = d.client.BotRun.UpdateOneID(lease.RunID).SetData(encoded).Exec(owner)
			}
			if err != nil {
				t.Fatal(err)
			}
			// Changing current Home invalidates both SQL candidate exemption and root admission.
			target.Revision++
			raw, _ = json.Marshal(target)
			json.Unmarshal(raw, &homeMap)
			switch d := r.db.(type) {
			case personalBotDB:
				err = d.client.Bot.UpdateOneID(lease.BotID).SetHomeBinding(homeMap).Exec(owner)
			case teamBotDB:
				err = d.client.Bot.UpdateOneID(lease.BotID).SetHomeBinding(homeMap).Exec(owner)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := candidates(t, r, owner, lease.BotID, store.BotRunCandidateMaintenance, time.Now()); len(got) != 1 {
				t.Fatal("stale admission excluded uncertainty", got)
			}
			if err = db.executorPredecessors(owner, lease.BotID, uuid.New(), lease.Fence+1, target); err == nil {
				t.Fatal("stale root admission trusted")
			}
		})
	}
}

func candidateFixtureRun(t *testing.T, repo *botRepository, ctx context.Context, base *store.BotRun, status store.RunStatus, expiry time.Time, confirmed bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	run := *base
	run.ID = id
	run.SessionID = uuid.New()
	run.Status = status
	run.IdempotencyKey = id.String()
	run.Lease = store.BotLease{BotID: run.BotID, RunID: id, Fence: 7, WorkerID: "foreign", ExpiresAt: expiry}
	saved := botStoredRun{Run: run, RequestHash: id.String()}
	if confirmed {
		saved.TeardownConfirmedFence = 7
	}
	if err := repo.db.InsertRun(ctx, saved, uuid.New()); err != nil {
		t.Fatal(err)
	}
	switch d := repo.db.(type) {
	case personalBotDB:
		u := d.client.BotRun.UpdateOneID(id).SetStatus(personalrun.Status(status)).SetFence(7).SetWorkerID("foreign")
		if !expiry.IsZero() {
			u.SetLeaseExpiresAt(expiry)
		}
		if err := u.Exec(ctx); err != nil {
			t.Fatal(err)
		}
	case teamBotDB:
		u := d.client.BotRun.UpdateOneID(id).SetStatus(teamrun.Status(status)).SetFence(7).SetWorkerID("foreign")
		if !expiry.IsZero() {
			u.SetLeaseExpiresAt(expiry)
		}
		if err := u.Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return id
}
func candidates(t *testing.T, repo *botRepository, ctx context.Context, id uuid.UUID, kind store.BotRunCandidateKind, now time.Time) []store.BotRun {
	t.Helper()
	out, err := repo.ListBotRunCandidates(ctx, id, store.BotRunCandidateQuery{Kind: kind, Now: now, Page: store.BotPage{Limit: 200}})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func TestBotRunCandidatesPersonalTeamPredicates(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, _, base, _, now := botRunFixture(t, scope)
			ids := map[string]uuid.UUID{}
			for _, c := range []struct {
				name      string
				status    store.RunStatus
				expiry    time.Time
				confirmed bool
			}{
				{"queued", store.RunQueued, time.Time{}, false}, {"waiting", store.RunWaitingApproval, time.Time{}, false},
				{"expired", store.RunRunning, now.Add(-time.Minute), false}, {"zero", store.RunRunning, time.Time{}, false},
				{"live", store.RunRunning, now.Add(time.Hour), false}, {"interrupted", store.RunInterrupted, time.Time{}, false},
				{"confirmed", store.RunInterrupted, time.Time{}, true}, {"completed", store.RunSucceeded, time.Time{}, false},
			} {
				ids[c.name] = candidateFixtureRun(t, repo, ctx, base, c.status, c.expiry, c.confirmed)
			}
			for _, tc := range []struct {
				kind    store.BotRunCandidateKind
				names   []string
				initial bool
			}{
				{store.BotRunCandidateDispatch, []string{"queued"}, false},
				{store.BotRunCandidatePoll, []string{"queued", "waiting", "expired", "zero", "interrupted"}, false},
				{store.BotRunCandidateMaintenance, []string{"expired", "zero", "interrupted"}, false},
				{store.BotRunCandidatePredecessors, []string{"expired", "zero", "live", "interrupted"}, true},
			} {
				out := candidates(t, repo, ctx, base.BotID, tc.kind, *now)
				want := map[uuid.UUID]bool{}
				for _, name := range tc.names {
					want[ids[name]] = true
				}
				if tc.initial {
					want[base.ID] = true
				}
				if len(out) != len(want) {
					t.Fatalf("%s got %d want %d", tc.kind, len(out), len(want))
				}
				for _, r := range out {
					if !want[r.ID] {
						t.Fatalf("%s unexpected %s", tc.kind, r.ID)
					}
				}
			}
			history, err := repo.ListRuns(ctx, base.BotID, store.BotPage{Limit: 200})
			if err != nil || len(history) != 9 {
				t.Fatalf("history %d %v", len(history), err)
			}
			for _, q := range []store.BotRunCandidateQuery{{Kind: "bad", Now: *now}, {Kind: store.BotRunCandidatePoll}, {Kind: store.BotRunCandidatePoll, Now: *now, Page: store.BotPage{Limit: 201}}, {Kind: store.BotRunCandidatePoll, Now: *now, Page: store.BotPage{After: "bad"}}} {
				if _, err := repo.ListBotRunCandidates(ctx, base.BotID, q); !errors.Is(err, store.ErrBotInvalid) {
					t.Fatal("invalid query", err)
				}
			}
		})
	}
}
func TestBotRunCandidatesPaginationBeforeHydration(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, _, base, _, now := botRunFixture(t, scope)
			for i := 0; i < 211; i++ {
				candidateFixtureRun(t, repo, ctx, base, store.RunQueued, time.Time{}, false)
			}
			excluded := candidateFixtureRun(t, repo, ctx, base, store.RunSucceeded, time.Time{}, false)
			switch d := repo.db.(type) {
			case personalBotDB:
				if err := d.client.BotRun.UpdateOneID(excluded).SetData(map[string]any{"corrupt": true}).Exec(ctx); err != nil {
					t.Fatal(err)
				}
			case teamBotDB:
				if err := d.client.BotRun.UpdateOneID(excluded).SetData(map[string]any{"corrupt": true}).Exec(ctx); err != nil {
					t.Fatal(err)
				}
			}
			seen := map[uuid.UUID]bool{}
			page := store.BotPage{Limit: 73}
			for {
				out, err := repo.ListBotRunCandidates(ctx, base.BotID, store.BotRunCandidateQuery{Kind: store.BotRunCandidateDispatch, Now: *now, Page: page})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range out {
					if seen[r.ID] {
						t.Fatal("duplicate cursor")
					}
					seen[r.ID] = true
				}
				if len(out) < page.Limit {
					break
				}
				page.After = out[len(out)-1].ID.String()
			}
			if len(seen) != 211 {
				t.Fatal(len(seen))
			}
			if _, err := repo.GetRun(ctx, base.BotID, excluded); err == nil {
				t.Fatal("public history silently skipped corruption")
			}
			switch d := repo.db.(type) {
			case personalBotDB:
				if err := d.client.BotRun.UpdateOneID(base.ID).SetStatus(personalrun.StatusQueued).SetData(map[string]any{"corrupt": true}).Exec(ctx); err != nil {
					t.Fatal(err)
				}
			case teamBotDB:
				if err := d.client.BotRun.UpdateOneID(base.ID).SetStatus(teamrun.StatusQueued).SetData(map[string]any{"corrupt": true}).Exec(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := repo.ListBotRunCandidates(ctx, base.BotID, store.BotRunCandidateQuery{Kind: store.BotRunCandidateDispatch, Now: *now, Page: store.BotPage{Limit: 200, After: "00000000-0000-0000-0000-000000000000"}}); err == nil {
				// Ensure the selected corrupt row is included regardless of UUID page placement.
				_, err = repo.db.(botRunCandidateDB).ReadRunCandidates(ctx, base.BotID, store.BotRunCandidateDispatch, *now, 300, uuid.Nil)
				if err == nil {
					t.Fatal("selected corrupt metadata accepted")
				}
			}
		})
	}
}
func TestBotRunCandidatesHistoryScale(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			for _, history := range []int{100, 10000} {
				t.Run(fmt.Sprint(history), func(t *testing.T) {
					// Keep the raw SQLite handle for one INSERT ... SELECT fixture copy,
					// rather than executing thousands of admitted Bot turns.
					raw, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "history.db"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { raw.Close() })
					raw.SetMaxOpenConns(1)
					if _, err := raw.Exec("PRAGMA foreign_keys=ON"); err != nil {
						t.Fatal(err)
					}
					driver := entsql.OpenDB(dialect.SQLite, raw)
					owner := uuid.New()
					ctx, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
					if err != nil {
						t.Fatal(err)
					}
					now := time.Now().UTC().Truncate(time.Millisecond)
					repo := &botRepository{auth: botRepositoryAuth{orgSlug: "org", teamSlug: "team", userID: owner.String(), scope: scope, check: func(context.Context, string) (string, error) { return "member", nil }}, now: func() time.Time { return now }}
					// Observe rows entering runtime hydration, not elapsed time or SQL
					// scan work. Every returned candidate must subsequently decode.
					var hydrationRows int
					observe := ent.InterceptFunc(func(next ent.Querier) ent.Querier {
						return ent.QuerierFunc(func(c context.Context, q ent.Query) (ent.Value, error) {
							v, err := next.Query(c, q)
							switch rows := v.(type) {
							case []*personalent.BotRun:
								hydrationRows += len(rows)
							case []*teament.BotRun:
								hydrationRows += len(rows)
							}
							return v, err
						})
					})
					content := newScopedBotContentCodec(t.TempDir(), "org", "team")
					if scope == store.BotScopePersonal {
						client := personalent.NewClient(personalent.Driver(driver))
						t.Cleanup(func() { client.Close() })
						if err := client.Schema.Create(ctx); err != nil {
							t.Fatal(err)
						}
						client.BotRun.Intercept(observe)
						repo.db = personalBotDB{client: client, content: content}
					} else {
						client := teament.NewClient(teament.Driver(driver))
						t.Cleanup(func() { client.Close() })
						if err := client.Schema.Create(ctx); err != nil {
							t.Fatal(err)
						}
						client.BotRun.Intercept(observe)
						repo.db = teamBotDB{client: client, content: content}
					}
					version := store.DefaultBotVersion()
					version.Charter = "Observe history candidates"
					b, err := repo.Create(ctx, store.BotCreateRequest{Name: "History scale", OwnerID: owner, Version: version, IdempotencyKey: "history"})
					if err != nil {
						t.Fatal(err)
					}
					base := &store.BotRun{BotID: b.ID, Version: 1, Trigger: store.TriggerManual, CreatedAt: now}
					queued := candidateFixtureRun(t, repo, ctx, base, store.RunQueued, time.Time{}, false)
					expired := candidateFixtureRun(t, repo, ctx, base, store.RunRunning, now.Add(-time.Minute), false)
					interrupted := candidateFixtureRun(t, repo, ctx, base, store.RunInterrupted, time.Time{}, false)
					terminal := candidateFixtureRun(t, repo, ctx, base, store.RunSucceeded, time.Time{}, false)
					other, err := repo.Create(ctx, store.BotCreateRequest{Name: "Other Bot", OwnerID: owner, Version: version, IdempotencyKey: "other"})
					if err != nil {
						t.Fatal(err)
					}
					otherBase := *base
					otherBase.BotID = other.ID
					candidateFixtureRun(t, repo, ctx, &otherBase, store.RunQueued, time.Time{}, false)
					candidateFixtureRun(t, repo, ctx, &otherBase, store.RunInterrupted, time.Time{}, false)
					// Valid outer JSON and private control, deliberately malformed runtime
					// body. No candidate kind may attempt to decode these terminal rows.
					var data map[string]any
					switch d := repo.db.(type) {
					case personalBotDB:
						row, err := d.client.BotRun.Get(ctx, terminal)
						if err != nil {
							t.Fatal(err)
						}
						data = row.Data
					case teamBotDB:
						row, err := d.client.BotRun.Get(ctx, terminal)
						if err != nil {
							t.Fatal(err)
						}
						data = row.Data
					}
					var record botRunRecord
					if err := decodeBotRecord(data, &record); err != nil {
						t.Fatal(err)
					}
					record.botRuntimeInline = runtimeInline([]byte("malformed terminal runtime body"))
					data, err = encodeRuntimeRecord(record)
					if err != nil {
						t.Fatal(err)
					}
					encoded, err := json.Marshal(data)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := raw.ExecContext(ctx, "UPDATE bot_runs SET data = ? WHERE id = ?", string(encoded), terminal.String()); err != nil {
						t.Fatal(err)
					}
					if _, err := raw.ExecContext(ctx, `WITH RECURSIVE history(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM history WHERE n < ?)
INSERT INTO bot_runs (id, bot_id, version, session_id, idempotency_key, request_hash, status, fence, worker_id, lease_expires_at, data, created_at, updated_at)
SELECT printf('00000000-0000-0000-0000-%012d', n), bot_id, version, printf('10000000-0000-0000-0000-%012d', n), 'history-' || n, request_hash, status, fence, worker_id, lease_expires_at, data, created_at, updated_at FROM bot_runs, history WHERE id = ?`, history-1, terminal.String()); err != nil {
						t.Fatal(err)
					}
					var total int
					if err := raw.QueryRowContext(ctx, "SELECT count(*) FROM bot_runs WHERE bot_id = ? AND status = ?", b.ID.String(), string(store.RunSucceeded)).Scan(&total); err != nil || total != history {
						t.Fatalf("terminal rows=%d want=%d err=%v", total, history, err)
					}
					for _, tc := range []struct {
						kind store.BotRunCandidateKind
						ids  []uuid.UUID
					}{
						{store.BotRunCandidateDispatch, []uuid.UUID{queued}},
						{store.BotRunCandidatePoll, []uuid.UUID{queued, expired, interrupted}},
						{store.BotRunCandidateMaintenance, []uuid.UUID{expired, interrupted}},
						{store.BotRunCandidatePredecessors, []uuid.UUID{expired, interrupted}},
					} {
						hydrationRows = 0
						out := candidates(t, repo, ctx, b.ID, tc.kind, now)
						want := map[uuid.UUID]bool{}
						for _, id := range tc.ids {
							want[id] = true
						}
						if len(out) != len(want) || hydrationRows != len(want) {
							t.Fatalf("%s candidates=%d hydration_rows=%d want=%d", tc.kind, len(out), hydrationRows, len(want))
						}
						for _, run := range out {
							if !want[run.ID] || run.BotID != b.ID || run.Version != 1 {
								t.Fatalf("%s wrong scoped candidate: %+v", tc.kind, run)
							}
							delete(want, run.ID)
						}
						if len(want) != 0 {
							t.Fatalf("%s missing candidates: %v", tc.kind, want)
						}
						t.Logf("scope=%s terminal_history=%d kind=%s candidates=%d hydration_rows=%d", scope, history, tc.kind, len(out), hydrationRows)
					}
					if _, err := repo.GetRun(ctx, b.ID, terminal); err == nil {
						t.Fatal("public history accepted malformed terminal body")
					}
					wrong, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "other", TeamSlug: "team", Authenticated: true})
					if err != nil {
						t.Fatal(err)
					}
					hydrationRows = 0
					if _, err := repo.ListBotRunCandidates(wrong, b.ID, store.BotRunCandidateQuery{Kind: store.BotRunCandidatePoll, Now: now}); !errors.Is(err, store.ErrBotForbidden) || hydrationRows != 0 {
						t.Fatalf("foreign scope err=%v hydration_rows=%d", err, hydrationRows)
					}
				})
			}
		})
	}
}

func teardownFixture(t *testing.T, scope store.BotScope) (*botRepository, context.Context, store.BotRunTeardownConfirmation, *time.Time) {
	t.Helper()
	repo, ctx, _, run, lease, now := botRunFixture(t, scope)
	// Historical teardown confirmation requires an already quiesced immutable
	// control; this fixture tests the independent exact-session receipt gate,
	// not permission to synthesize executor proof from a legacy alias.
	installExecutorReceiptFixture(t, repo, ctx, lease, store.BotHomeBinding{})
	*now = now.Add(2 * time.Minute)
	if err := repo.RecoverRun(ctx, lease); err != nil {
		t.Fatal(err)
	}
	return repo, ctx, store.BotRunTeardownConfirmation{BotID: run.BotID, RunID: run.ID, SessionID: run.SessionID, RunFence: lease.Fence}, now
}
func TestBotRunTeardownConfirmationRequiresPhysicalVerifier(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, owner, q, now := teardownFixture(t, scope)
			verify := func(context.Context, store.BotRunTeardownConfirmation) error { return nil }
			for name, ctx := range map[string]context.Context{"owner": store.WithBotRunTeardownVerifier(owner, verify), "missing": cleanupRuntimeContext(t, nil)} {
				if err := repo.ConfirmBotRunTeardown(ctx, q); !errors.Is(err, store.ErrBotForbidden) {
					t.Fatal(name, err)
				}
			}
			failure := errors.New("still alive")
			runtime := store.WithBotRunTeardownVerifier(cleanupRuntimeContext(t, nil), func(context.Context, store.BotRunTeardownConfirmation) error { return failure })
			if err := repo.ConfirmBotRunTeardown(runtime, q); !errors.Is(err, failure) {
				t.Fatal(err)
			}
			if len(candidates(t, repo, owner, q.BotID, store.BotRunCandidateMaintenance, *now)) != 1 {
				t.Fatal("verification error lost candidate")
			}
			runtime = store.WithBotRunTeardownVerifier(runtime, verify)
			for name, change := range map[string]func(*execution.Principal){"org": func(p *execution.Principal) { p.OrgSlug = "other" }, "team": func(p *execution.Principal) { p.TeamSlug = "other" }, "scope": func(p *execution.Principal) { p.Scopes = nil }} {
				p, _ := execution.PrincipalFromContext(runtime)
				change(&p)
				wrong, err := execution.WithPrincipal(runtime, p)
				if err != nil {
					t.Fatal(err)
				}
				if err = repo.ConfirmBotRunTeardown(wrong, q); !errors.Is(err, store.ErrBotForbidden) {
					t.Fatal(name, err)
				}
			}
			if scope == store.BotScopePersonal {
				original := repo.auth.userID
				repo.auth.userID = uuid.NewString()
				if err := repo.ConfirmBotRunTeardown(runtime, q); !errors.Is(err, store.ErrBotForbidden) {
					t.Fatal("wrong owner scope", err)
				}
				repo.auth.userID = original
			}
			for _, change := range []func(*store.BotRunTeardownConfirmation){func(q *store.BotRunTeardownConfirmation) { q.SessionID = uuid.New() }, func(q *store.BotRunTeardownConfirmation) { q.RunFence++ }, func(q *store.BotRunTeardownConfirmation) { q.BotID = uuid.New() }} {
				wrong := q
				change(&wrong)
				if err := repo.ConfirmBotRunTeardown(runtime, wrong); err == nil {
					t.Fatal("wrong binding accepted")
				}
			}
		})
	}
}
func TestBotRunTeardownConfirmationStaleRootExactFence(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, owner, q, now := teardownFixture(t, scope)
			switch d := repo.db.(type) {
			case personalBotDB:
				if err := d.client.Bot.UpdateOneID(q.BotID).AddFence(10).Exec(owner); err != nil {
					t.Fatal(err)
				}
			case teamBotDB:
				if err := d.client.Bot.UpdateOneID(q.BotID).AddFence(10).Exec(owner); err != nil {
					t.Fatal(err)
				}
			}
			root, _ := repo.db.GetBot(owner, q.BotID)
			runtime := store.WithBotRunTeardownVerifier(cleanupRuntimeContext(t, nil), func(_ context.Context, got store.BotRunTeardownConfirmation) error {
				if got != q {
					t.Fatal("wrong proof")
				}
				return nil
			})
			if err := repo.ConfirmBotRunTeardown(runtime, q); err != nil {
				t.Fatal(err)
			}
			if len(candidates(t, repo, owner, q.BotID, store.BotRunCandidateMaintenance, *now)) != 0 {
				t.Fatal("confirmed history selected")
			}
			after, _ := repo.db.GetBot(owner, q.BotID)
			if !reflect.DeepEqual(root, after) {
				t.Fatal("root rewritten")
			}
			saved, err := repo.GetRun(owner, q.BotID, q.RunID)
			if err != nil || saved.Status != store.RunInterrupted {
				t.Fatal("history changed", err)
			}
			if err := repo.ConfirmBotRunTeardown(runtime, q); err != nil {
				t.Fatal("replay", err)
			}
			switch d := repo.db.(type) {
			case personalBotDB:
				row, err := d.client.BotRun.Get(owner, q.RunID)
				if err != nil {
					t.Fatal(err)
				}
				var record botRunRecord
				if err = decodeBotRecord(row.Data, &record); err != nil {
					t.Fatal(err)
				}
				record.Inline = []byte("corrupt excluded body")
				data, _ := encodeRuntimeRecord(record)
				if err = d.client.BotRun.UpdateOneID(q.RunID).SetData(data).Exec(owner); err != nil {
					t.Fatal(err)
				}
			case teamBotDB:
				row, err := d.client.BotRun.Get(owner, q.RunID)
				if err != nil {
					t.Fatal(err)
				}
				var record botRunRecord
				if err = decodeBotRecord(row.Data, &record); err != nil {
					t.Fatal(err)
				}
				record.Inline = []byte("corrupt excluded body")
				data, _ := encodeRuntimeRecord(record)
				if err = d.client.BotRun.UpdateOneID(q.RunID).SetData(data).Exec(owner); err != nil {
					t.Fatal(err)
				}
			}
			if len(candidates(t, repo, owner, q.BotID, store.BotRunCandidatePredecessors, *now)) != 0 {
				t.Fatal("confirmed corrupt body hydrated")
			}
			if _, err := repo.GetRun(owner, q.BotID, q.RunID); err == nil {
				t.Fatal("public history stopped validating body")
			}
		})
	}
}

func TestBotRunCandidatesLivePredecessor(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, owner, _, run, _, now := botRunFixture(t, scope)
			if len(candidates(t, repo, owner, run.BotID, store.BotRunCandidateMaintenance, *now)) != 0 {
				t.Fatal("live run treated as expired")
			}
			if out := candidates(t, repo, owner, run.BotID, store.BotRunCandidatePredecessors, *now); len(out) != 1 || out[0].Lease.WorkerID != "worker" {
				t.Fatal("live foreign predecessor hidden")
			}
		})
	}
}
func TestBotRunCandidatesConfirmedInterruptedHistory(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, owner, _, run, lease, now := botRunFixture(t, scope)
			_, q := cleanupDeleteFixture(t, repo, owner, run, lease)
			if err := repo.ConfirmCleanup(cleanupRuntimeContext(t, func(context.Context, store.BotCleanupRequest) error { return nil }), q); err != nil {
				t.Fatal(err)
			}
			if len(candidates(t, repo, owner, run.BotID, store.BotRunCandidatePredecessors, *now)) != 0 {
				t.Fatal("receipt did not mark run")
			}
			// Simulate an older on-disk receipt with no per-run marker. Replay migrates
			// only the exact historical run without a second callback or root mutation.
			switch d := repo.db.(type) {
			case personalBotDB:
				row, _ := d.client.BotRun.Get(owner, run.ID)
				var record botRunRecord
				if err := decodeBotRecord(row.Data, &record); err != nil {
					t.Fatal(err)
				}
				record.Control.TeardownConfirmedFence = 0
				data, _ := encodeRuntimeRecord(record)
				if err := d.client.BotRun.UpdateOneID(run.ID).SetData(data).Exec(owner); err != nil {
					t.Fatal(err)
				}
			case teamBotDB:
				row, _ := d.client.BotRun.Get(owner, run.ID)
				var record botRunRecord
				if err := decodeBotRecord(row.Data, &record); err != nil {
					t.Fatal(err)
				}
				record.Control.TeardownConfirmedFence = 0
				data, _ := encodeRuntimeRecord(record)
				if err := d.client.BotRun.UpdateOneID(run.ID).SetData(data).Exec(owner); err != nil {
					t.Fatal(err)
				}
			}
			if len(candidates(t, repo, owner, run.BotID, store.BotRunCandidatePredecessors, *now)) != 1 {
				t.Fatal("legacy absent marker not selected")
			}
			if err := repo.ConfirmCleanup(cleanupRuntimeContext(t, func(context.Context, store.BotCleanupRequest) error { t.Fatal("receipt replay reverified"); return nil }), q); err != nil {
				t.Fatal(err)
			}
			if len(candidates(t, repo, owner, run.BotID, store.BotRunCandidatePredecessors, *now)) != 0 {
				t.Fatal("receipt replay did not mark run")
			}
			history, err := repo.ListRuns(owner, run.BotID, store.BotPage{})
			if err != nil || len(history) != 1 {
				t.Fatal("history removed", err)
			}
		})
	}
}
func TestBotRunTeardownConfirmationFenceRace(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, owner, q, now := teardownFixture(t, scope)
			runtime := store.WithBotRunTeardownVerifier(cleanupRuntimeContext(t, nil), func(context.Context, store.BotRunTeardownConfirmation) error {
				switch d := repo.db.(type) {
				case personalBotDB:
					return d.client.BotRun.UpdateOneID(q.RunID).AddFence(1).Exec(owner)
				case teamBotDB:
					return d.client.BotRun.UpdateOneID(q.RunID).AddFence(1).Exec(owner)
				}
				return nil
			})
			if err := repo.ConfirmBotRunTeardown(runtime, q); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("changed fence accepted", err)
			}
			if len(candidates(t, repo, owner, q.BotID, store.BotRunCandidateMaintenance, *now)) != 1 {
				t.Fatal("racing fence lost candidate")
			}
		})
	}
}

type teardownRollbackDB struct {
	botDB
	botRunTeardownDB
}

func (d teardownRollbackDB) SaveRunTeardown(ctx context.Context, q store.BotRunTeardownConfirmation) error {
	if err := d.botRunTeardownDB.SaveRunTeardown(ctx, q); err != nil {
		return err
	}
	return errors.New("injected rollback")
}

type teardownRollbackTx struct{ botDB }

func (d teardownRollbackTx) Transaction(ctx context.Context, fn func(botDB) error) error {
	return d.botDB.Transaction(ctx, func(tx botDB) error { return fn(teardownRollbackDB{tx, tx.(botRunTeardownDB)}) })
}
func TestBotRunTeardownConfirmationRollback(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, owner, q, now := teardownFixture(t, scope)
			original := repo.db
			repo.db = teardownRollbackTx{original}
			runtime := store.WithBotRunTeardownVerifier(cleanupRuntimeContext(t, nil), func(context.Context, store.BotRunTeardownConfirmation) error { return nil })
			if err := repo.ConfirmBotRunTeardown(runtime, q); err == nil {
				t.Fatal("rollback missing")
			}
			repo.db = original
			if len(candidates(t, repo, owner, q.BotID, store.BotRunCandidateMaintenance, *now)) != 1 {
				t.Fatal("rollback lost candidate")
			}
		})
	}
}

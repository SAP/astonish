package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/internal/testutil/botfiles"
	"io"
	"io/fs"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

// copyClosedScheduleFixture copies only a CLOSED, production-created authority
// and retained Home between test-owned temporary roots. It never edits SQL, run
// pins, receipts, grants or expiries. Rows share the same real HTTP/private-worker/
// source-commit snapshot; each row then executes its own durable boundary APIs.
func copyClosedScheduleFixture(t *testing.T, from, to string) {
	t.Helper()
	if err := copyClosedScheduleFixtureFiles(from, to); err != nil {
		t.Fatal(err)
	}
}

func copyClosedScheduleFixtureFiles(from, to string) error {
	source, err := os.OpenRoot(from)
	if err != nil {
		return err
	}
	defer source.Close()
	destination, err := os.OpenRoot(to)
	if err != nil {
		return err
	}
	defer destination.Close()
	return fs.WalkDir(source.FS(), ".", func(rel string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return destination.MkdirAll(rel, 0700)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("fixture contains non-regular file: %s", rel)
		}
		// Resolve both reads and writes within their open roots, not a path
		// checked by WalkDir before a potentially different filesystem lookup.
		data, err := source.ReadFile(rel)
		if err != nil {
			return err
		}
		return destination.WriteFile(rel, data, 0600)
	})
}

func TestCopyClosedScheduleFixtureFiles(t *testing.T) {
	t.Run("exact_bytes", func(t *testing.T) {
		from, to := t.TempDir(), t.TempDir()
		root, err := os.OpenRoot(from)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := root.MkdirAll("nested", 0700); err != nil {
			t.Fatal(err)
		}
		want := []byte("immutable snapshot\x00\xff")
		if err := root.WriteFile("nested/record", want, 0600); err != nil {
			t.Fatal(err)
		}
		if err := copyClosedScheduleFixtureFiles(from, to); err != nil {
			t.Fatal(err)
		}
		copyRoot, err := os.OpenRoot(to)
		if err != nil {
			t.Fatal(err)
		}
		defer copyRoot.Close()
		got, err := copyRoot.ReadFile("nested/record")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("copy changed snapshot bytes", err)
		}
		info, err := copyRoot.Stat("nested/record")
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("copy file permissions", err)
		}
	})
	t.Run("reject_source_link", func(t *testing.T) {
		from, to, outside := t.TempDir(), t.TempDir(), t.TempDir()
		if err := os.Symlink(outside, filepath.Join(from, "escape")); err != nil {
			t.Fatal(err)
		}
		if err := copyClosedScheduleFixtureFiles(from, to); err == nil {
			t.Fatal("fixture accepted a symlink")
		}
	})
	t.Run("reject_destination_escape", func(t *testing.T) {
		from, to, outside := t.TempDir(), t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(from, "record"), []byte("snapshot"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "record"), filepath.Join(to, "record")); err != nil {
			t.Fatal(err)
		}
		if err := copyClosedScheduleFixtureFiles(from, to); err == nil {
			t.Fatal("fixture wrote through a destination escape")
		}
		if _, err := os.Stat(filepath.Join(outside, "record")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("copy touched outside destination", err)
		}
	})
}

type scheduleCrashContract struct{ boundary, mutation string }

// Coverage map (both personal and team):
//   - crash_before_coordinate: pending operation, no scheduler job or presentation.
//   - crash_applied_before_presentation: applied receipt, no presentation; reopen expired.
//   - crash_schedule_committed: exact receipt-bound claim, no paid turn.
//   - crash_presentation_started: real paid reservation; explicit final retry cannot replay.
//   - crash_presentation_settled: real paid settlement, no final publication.
//
// Changed-job rows cross the second and third boundaries with next-run advancement
// and owner disable/version edits; live readback conflicts but historical receipts survive.
// Every row checks original four-second authority, source/quota/paid-turn preservation,
// artifact-only publication idempotency and retained HTTP download after input deletion.
// The real HTTP seed covers admission/private capture/source commit; the separate
// TestEmployeeSynchronousScheduleHTTPAcceptance/crash_private_capture journey covers
// interruption before source commit. Recovery has no generating model or caller registry.
func testAuthorizedScheduleCrashContracts(t *testing.T, parent context.Context, seed entstore.Config, seedHome *regressionHomeBackend, seedClock *fakeClock, workerConfig BotWorkerConfig, scope store.BotScope, owner uuid.UUID, orgSlug, teamSlug string, b *store.Bot, source *store.BotRun, pending store.BotOperation, changed bool, artifactBody string) {
	t.Helper()
	cases := []scheduleCrashContract{{boundary: "crash_before_coordinate"}, {boundary: "crash_applied_before_presentation"}, {boundary: "crash_schedule_committed"}, {boundary: "crash_presentation_started"}, {boundary: "crash_presentation_settled"}}
	if changed {
		cases = nil
		for _, boundary := range []string{"crash_applied_before_presentation", "crash_schedule_committed"} {
			for _, mutation := range []string{"next_run_advanced", "owner_disabled_updated"} {
				cases = append(cases, scheduleCrashContract{boundary, mutation})
			}
		}
	}
	seedEpoch := seedClock.Now()
	// Each row copies the seed SQL/Home fixture; give it a matching private
	// Bot content copy too (#684 moved Bot content into the file service).
	seedFiles := botfiles.StateForTest(t)
	for _, tc := range cases {
		name := tc.boundary
		if tc.mutation != "" {
			name += "/" + tc.mutation
		}
		t.Run(name, func(t *testing.T) {
			botfiles.UseStateForTest(t, seedFiles.Clone())
			ctx, finish := authorizedScheduleHTTPStage(t, parent, "durable boundary and recovery")
			defer finish()
			// Freeze observation time during copy/open and deliberate boundaries;
			// wall-clock setup latency must not consume the original mandate.
			// Only this row's recovery steps advance time; the real HTTP seed
			// and its persisted issuance/expiry remain unchanged.
			var rowTime atomic.Value
			rowTime.Store(seedEpoch)
			now := func() time.Time { return rowTime.Load().(time.Time) }
			restore := entstore.SetBotRepositoryClockForTest(now)
			defer restore()
			dir := t.TempDir()
			copyClosedScheduleFixture(t, seed.DataDir, dir)
			home := newRegressionHomeBackend(t)
			copyClosedScheduleFixture(t, seedHome.documentsRoot, home.documentsRoot)
			cfg := entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir}
			var db *entstore.Store
			var repo store.BotStore
			var sessions store.SessionStore
			var jobs store.SchedulerStore
			var worker *BotWorker
			modelCalls := 0
			open := func() {
				t.Helper()
				var err error
				_, db, err = entstore.NewPlatformServices(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				botfiles.InstallForTest(t, db)
				if err = db.InstallBotContentHomeBackend(home); err != nil {
					t.Fatal(err)
				}
				org, err := db.ForOrg(orgSlug)
				if err != nil {
					t.Fatal(err)
				}
				repo, sessions, jobs = org.ForTeam(teamSlug).Bots(), org.ForTeam(teamSlug).Sessions(), org.ForTeam(teamSlug).ScheduledJobs()
				if scope == store.BotScopePersonal {
					repo, sessions, jobs = org.ForUser(owner.String()).Bots(), org.ForUser(owner.String()).Sessions(), org.ForUser(owner.String()).ScheduledJobs()
				}
				wc := workerConfig
				wc.Backend, wc.Sandbox, wc.TurnRegistry, wc.Now = db, home, nil, now
				wc.ObserveExecution = nil
				wc.MandatePolicy = func(c context.Context, ref store.BotMandateRef) (store.BotMandatePolicy, error) {
					p, err := newProductionBotMandatePolicy(db, &config.AppConfig{})(c, ref)
					p.TTL = 4 * time.Second // Same original issuance policy; never used to reissue.
					return p, err
				}
				wc.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
					// Readiness may resolve the original pin; any generation is forbidden.
					return &scheduleCrashNoReplayModel{t: t, calls: &modelCalls}, nil
				}
				worker, err = NewBotWorker(wc)
				if err != nil {
					t.Fatal(err)
				}
				worker.schedulerReady.Store(true)
			}
			open()
			defer func() { worker.Stop(); db.Close() }()
			runtime, err := worker.AuthorizedOperations(repo)
			if err != nil {
				t.Fatal(err)
			}
			coordinate := func() ([]store.BotOperation, error) {
				return runtime.(interface {
					CoordinateEmployeeSchedules(context.Context, store.BotMandateRef, uuid.UUID) ([]store.BotOperation, error)
				}).CoordinateEmployeeSchedules(ctx, *source.MandateRef, source.ID)
			}
			readOperation := func() *store.BotOperation {
				t.Helper()
				op, err := runtime.ReadAuthorizedOperation(ctx, *source.MandateRef, pending.ID)
				if err != nil {
					t.Fatal(err)
				}
				return op
			}
			initial, err := repo.GetRun(ctx, b.ID, source.ID)
			if err != nil || !reflect.DeepEqual(initial, source) || !reflect.DeepEqual(*readOperation(), pending) || len(jobs.List(ctx)) != 0 {
				t.Fatal("snapshot did not preserve exact real source", err)
			}
			initialEvents, err := sessions.ReadTranscriptEvents(ctx, "astonish", owner.String(), b.HomeSessionID.String())
			if err != nil {
				t.Fatal(err)
			}
			initialModelEvents := map[string]bool{}
			for _, event := range initialEvents {
				if event.Content != nil && event.Content.Role == "model" {
					initialModelEvents[event.ID] = true
				}
			}
			mandateRuntime, err := entstore.NewBotMandateRuntime(repo, worker.config.MandatePolicy)
			if err != nil {
				t.Fatal(err)
			}
			original, err := mandateRuntime.ReadBotMandate(ctx, *source.MandateRef)
			if err != nil || original.Mandate.ExpiresAt.Sub(original.Provenance.RecordedAt) != 4*time.Second || original.Validate(now()) != nil {
				t.Fatal("original authority changed", err)
			}
			quotaBefore := scheduleCrashQuota(t, ctx, repo, b.ID, source.ID)
			if quotaBefore[0] != 1 || quotaBefore[1] != 1 || quotaBefore[2] < 1 || quotaBefore[3] < 1 {
				t.Fatal("real committed source lacks charged and released admission", quotaBefore)
			}
			claim := store.BotEmployeePresentationRequest{BotID: b.ID, RunID: source.ID, ClaimToken: "employee-final:" + source.ID.String()}
			var beforePresentation *store.BotEmployeePresentation
			if tc.boundary != "crash_before_coordinate" {
				ops, err := coordinate()
				if err != nil || len(ops) != 1 || ops[0].Status != store.BotOperationApplied || ops[0].Receipt == nil || ops[0].Receipt.Schedule == nil {
					t.Fatal("real schedule application failed", ops, err)
				}
			}
			presentationStore := repo.(store.BotEmployeePresentationStore)
			if tc.boundary == "crash_applied_before_presentation" || tc.boundary == "crash_before_coordinate" {
				if _, err := presentationStore.ReadEmployeePresentation(ctx, claim); err == nil {
					t.Fatal("presentation existed before boundary", err)
				}
			} else {
				beforePresentation, err = repo.(store.BotEmployeePresentationPreparer).PrepareEmployeePresentation(ctx, claim)
				if err != nil {
					t.Fatal(err)
				}
				beforePresentation, err = presentationStore.ClaimEmployeePresentation(ctx, store.BotEmployeePresentationClaim{BotEmployeePresentationRequest: claim, ExpectedReportSequence: beforePresentation.ReportSequence, ExpectedReportDigest: beforePresentation.ReportDigest})
				if err != nil {
					t.Fatal(err)
				}
				if tc.boundary == "crash_presentation_started" || tc.boundary == "crash_presentation_settled" {
					beforePresentation, err = presentationStore.ReserveEmployeePresentationModel(ctx, store.BotEmployeePresentationModelReservation{BotEmployeePresentationRequest: claim, TurnID: "paid-final", DispatchToken: "employee-final-dispatch:" + source.ID.String(), Reserved: store.BotUsage{InputTokens: 100, OutputTokens: 100}})
					if err != nil || len(beforePresentation.Turns) != 1 || beforePresentation.Turns[0].State != store.BotEmployeeModelTurnStarted {
						t.Fatal("real paid reservation missing", err)
					}
					if tc.boundary == "crash_presentation_settled" {
						beforePresentation, err = presentationStore.SettleEmployeePresentationModel(ctx, store.BotEmployeePresentationModelSettlement{BotEmployeePresentationRequest: claim, TurnID: "paid-final", DispatchToken: beforePresentation.DispatchToken, Usage: store.BotUsage{InputTokens: 17, OutputTokens: 9}})
						if err != nil || beforePresentation.Turns[0].State != store.BotEmployeeModelTurnSettled {
							t.Fatal("real paid settlement missing", err)
						}
					}
				}
			}
			historical := readOperation()
			var changedJob *store.ScheduledJob
			if tc.mutation != "" {
				job := jobs.Get(ctx, historical.Receipt.Schedule.ScheduleID.String())
				if job == nil || job.NextRun == nil {
					t.Fatal("no committed scheduler job")
				}
				if tc.mutation == "next_run_advanced" {
					next := job.NextRun.Add(24 * time.Hour)
					job.NextRun = &next
				} else {
					job.Enabled = false
					job.Payload.BotVersion++
				}
				if err := jobs.Update(ctx, job); err != nil {
					t.Fatal(err)
				}
				changedJob = jobs.Get(ctx, job.ID)
				if ops, err := coordinate(); !errors.Is(err, store.ErrBotConflict) || len(ops) != 0 {
					t.Fatal("mutable mismatch did not fail independent readback", ops, err)
				}
			}
			if beforePresentation != nil {
				assertScheduleCrashPresentation(t, b, source, historical, beforePresentation)
			}
			worker.Stop()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			open() // Genuine boundary reopen: no original caller registry is retained.
			runtime, err = worker.AuthorizedOperations(repo)
			if err != nil {
				t.Fatal(err)
			}
			if tc.boundary == "crash_applied_before_presentation" {
				rowTime.Store(original.Mandate.ExpiresAt)
			}
			poll := func() {
				t.Helper()
				if err := worker.Poll(ctx); err != nil && !errors.Is(err, store.ErrBotConflict) {
					t.Fatal("production recovery Poll", err)
				}
			}
			poll()
			recovered, err := presentationStoreFor(repo).ReadEmployeePresentation(ctx, claim)
			if err != nil {
				t.Fatal(err)
			}
			if beforePresentation == nil {
				beforePresentation = recovered
				if len(recovered.Turns) != 0 || len(recovered.Operations) != 1 {
					t.Fatal("coordinator recovery did not prepare exact source")
				}
			} else if !reflect.DeepEqual(recovered, beforePresentation) {
				t.Fatal("restart replaced immutable presentation", recovered, beforePresentation)
			}
			assertScheduleCrashPresentation(t, b, source, readOperation(), recovered)
			if tc.boundary == "crash_before_coordinate" {
				historical = readOperation() // Recovery applies the one previously pending operation.
			}
			if tc.boundary == "crash_presentation_started" {
				_ = worker.completeEmployeeSchedule(ctx, repo, b.ID, source.ID)
				if modelCalls != 0 {
					t.Fatal("unsettled paid final redispatched")
				}
			}
			rowTime.Store(original.Mandate.ExpiresAt)
			poll()
			after, err := repo.GetRun(ctx, b.ID, source.ID)
			if err != nil || !reflect.DeepEqual(after, source) || len(jobs.List(ctx)) != 1 || modelCalls != 0 || scheduleCrashQuota(t, ctx, repo, b.ID, source.ID) != quotaBefore {
				t.Fatal("recovery rewrote source/usage/quota/authority or replayed model", err)
			}
			mandateRuntime, err = entstore.NewBotMandateRuntime(repo, worker.config.MandatePolicy)
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := mandateRuntime.ReadBotMandate(ctx, *source.MandateRef)
			if err != nil || !reflect.DeepEqual(reopened, original) {
				t.Fatal("recovery renewed original expiry/limits", err)
			}
			p, err := presentationStoreFor(repo).ReadEmployeePresentation(ctx, claim)
			if err != nil || p.State != store.BotEmployeePresentationUnavailable || !reflect.DeepEqual(p.Turns, beforePresentation.Turns) || p.Usage != beforePresentation.Usage || p.ReportDigest != beforePresentation.ReportDigest || !reflect.DeepEqual(p.Operations, beforePresentation.Operations) || !p.Deadline.Equal(beforePresentation.Deadline) || !p.AuthorityExpiresAt.Equal(beforePresentation.AuthorityExpiresAt) {
				t.Fatal("expiry lost immutable claim/turn/accounting evidence", err)
			}
			if !reflect.DeepEqual(readOperation(), historical) {
				t.Fatal("expiry rewrote historical applied operation")
			}
			if tc.mutation != "" && !reflect.DeepEqual(jobs.Get(ctx, changedJob.ID), changedJob) {
				t.Fatal("expiry rewrote historical operation or changed job")
			}
			publication, err := repo.(store.BotPublicationReader).ReadBotPublication(ctx, b.ID, source.ID, source.StateSequence)
			if err != nil || publication == nil || publication.EmployeeSpeech || publication.Text != "" || len(publication.Artifacts) != 1 || !reflect.DeepEqual(publication.Artifacts, source.Report.Artifacts) {
				t.Fatal("expiry lost verified artifact or invented speech", publication, err)
			}
			artifact := publication.Artifacts[0]
			if artifact.ContentRef == nil || artifact.ContentRef.Validate() != nil || artifact.ContentRef.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(artifactBody))) {
				t.Fatal("immutable snapshot receipt missing")
			}
			if err := os.Remove(filepath.Join(home.documentsRoot, b.ID.String(), artifact.RelativePath)); err != nil {
				t.Fatal(err)
			}
			services := &store.Services{Bots: repo, PersonalBots: repo, Sessions: sessions, PersonalSessions: sessions}
			services.BotFilesFactory = func(c context.Context, s *store.Services, requested store.BotScope) (store.BotFiles, error) {
				return productionBotFiles(c, home, s, requested)
			}
			router := mux.NewRouter()
			router.HandleFunc("/bots/{botID}/runs/{runID}/reports/{reportSequence}/artifacts/{artifactID}/download", api.BotFileDownloadHandler)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				router.ServeHTTP(w, r.WithContext(store.WithServices(store.WithTenantContext(ctx, &store.TenantContext{UserID: owner.String(), OrgSlug: orgSlug, TeamSlug: teamSlug}), services)))
			}))
			defer server.Close()
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/bots/%s/runs/%s/reports/%d/artifacts/%s/download?scope=%s", server.URL, b.ID, source.ID, publication.ReportSequence, artifact.ID, scope), nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			bytes, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil || response.StatusCode != http.StatusOK || string(bytes) != artifactBody {
				t.Fatalf("retained HTTP download: %d %q %v", response.StatusCode, bytes, err)
			}
			again, err := repo.(store.BotPublicationStore).PublishReport(ctx, store.BotPublicationRequest{BotID: b.ID, RunID: source.ID})
			if err != nil || !reflect.DeepEqual(publication, again) {
				t.Fatal("publication retry changed immutable receipt", err)
			}
			activity, err := repo.ListActivity(ctx, b.ID, 0, 200)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, a := range activity {
				var receipt store.BotPublication
				if json.Unmarshal(a.Payload, &receipt) == nil && receipt.EventID == publication.EventID {
					count++
				}
			}
			if count != 1 {
				t.Fatal("duplicate terminal publication", count)
			}
			events, err := sessions.ReadTranscriptEvents(ctx, "astonish", owner.String(), b.HomeSessionID.String())
			if err != nil {
				t.Fatal(err)
			}
			for _, event := range events {
				if event.Content == nil || event.Content.Role != "model" || initialModelEvents[event.ID] {
					continue
				}
				// Artifact-only projection uses a model-role event with no prose.
				// Neutral product status and immutable file delivery are not speech.
				for _, part := range event.Content.Parts {
					if part != nil && (part.Text != "" || part.Thought) {
						t.Fatal("crash fabricated assistant Home speech")
					}
				}
			}
			t.Logf("exact source and operation retained; boundary=%s mutation=%s model generations=%d", tc.boundary, tc.mutation, modelCalls)
		})
	}
}

// testAuthorizedScheduleOriginalExpiry keeps the HTTP-issued authority and real
// running lease intact. Only observation time changes; no row edits or reissuance
// are permitted. The supervisor deadline's cancellation is delivered explicitly,
// as in the former model callback, after durable verification rejects the expiry.
func testAuthorizedScheduleOriginalExpiry(t *testing.T, parent context.Context, seed entstore.Config, seedHome *regressionHomeBackend, seedObservation time.Time, workerConfig BotWorkerConfig, scope store.BotScope, owner uuid.UUID, orgSlug, teamSlug string, b *store.Bot, source *store.BotRun, pending store.BotOperation) {
	t.Helper()
	seedFiles := botfiles.StateForTest(t)
	t.Run("original_expiry", func(t *testing.T) {
		botfiles.UseStateForTest(t, seedFiles.Clone())
		ctx, finish := authorizedScheduleHTTPStage(t, parent, "original expiry durable denial and recovery")
		defer finish()
		var rowTime atomic.Value
		// Use the immutable HTTP issuance epoch, not a post-setup wall reading.
		// Fixture copying and SQL reopen cannot spend the original authority TTL.
		rowTime.Store(seedObservation)
		now := func() time.Time { return rowTime.Load().(time.Time) }
		restore := entstore.SetBotRepositoryClockForTest(now)
		defer restore()
		dir := t.TempDir()
		copyClosedScheduleFixture(t, seed.DataDir, dir)
		home := newRegressionHomeBackend(t)
		copyClosedScheduleFixture(t, seedHome.documentsRoot, home.documentsRoot)
		cfg := entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir}
		var db *entstore.Store
		var repo store.BotStore
		var sessions store.SessionStore
		var jobs store.SchedulerStore
		var worker *BotWorker
		modelCalls := 0
		open := func() {
			t.Helper()
			var err error
			_, db, err = entstore.NewPlatformServices(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			botfiles.InstallForTest(t, db)
			if err = db.InstallBotContentHomeBackend(home); err != nil {
				t.Fatal(err)
			}
			org, err := db.ForOrg(orgSlug)
			if err != nil {
				t.Fatal(err)
			}
			repo, sessions, jobs = org.ForTeam(teamSlug).Bots(), org.ForTeam(teamSlug).Sessions(), org.ForTeam(teamSlug).ScheduledJobs()
			if scope == store.BotScopePersonal {
				repo, sessions, jobs = org.ForUser(owner.String()).Bots(), org.ForUser(owner.String()).Sessions(), org.ForUser(owner.String()).ScheduledJobs()
			}
			wc := workerConfig
			wc.Backend, wc.Sandbox, wc.TurnRegistry, wc.Now, wc.ObserveExecution = db, home, nil, now, nil
			wc.MandatePolicy = func(c context.Context, ref store.BotMandateRef) (store.BotMandatePolicy, error) {
				p, err := newProductionBotMandatePolicy(db, &config.AppConfig{})(c, ref)
				p.TTL = 4 * time.Second
				return p, err
			}
			wc.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
				return &scheduleCrashNoReplayModel{t: t, calls: &modelCalls}, nil
			}
			worker, err = NewBotWorker(wc)
			if err != nil {
				t.Fatal(err)
			}
			worker.schedulerReady.Store(true)
		}
		open()
		defer func() { worker.Stop(); db.Close() }()
		ref := *source.MandateRef
		mandates, err := entstore.NewBotMandateRuntime(repo, worker.config.MandatePolicy)
		if err != nil {
			t.Fatal(err)
		}
		original, err := mandates.ReadBotMandate(ctx, ref)
		if err != nil || original.Mandate.ExpiresAt.Sub(original.Provenance.RecordedAt) != 4*time.Second || !seedObservation.Equal(original.Provenance.RecordedAt.Add(time.Millisecond)) || original.Validate(now()) != nil {
			t.Fatal("original authority or issuance observation changed", err)
		}
		if _, err = mandates.VerifyBotMandate(ctx, ref, original.Mandate.Purpose); err != nil {
			t.Fatal("seed authority not live after setup", err)
		}
		initial, err := repo.GetRun(ctx, b.ID, source.ID)
		if err != nil || !reflect.DeepEqual(initial, source) || !original.Mandate.ExpiresAt.Before(initial.Lease.ExpiresAt) {
			t.Fatal("seed lost exact running lease or expiry ordering", err)
		}
		quota := scheduleCrashQuota(t, ctx, repo, b.ID, source.ID)
		// Since #684 Bot model dispatch is accounting-only (docs/architecture/
		// bots.md "Bot model usage is accounting-only"): no estimated token hold
		// exists and the controlled model reports no usage, so tokens may be zero.
		// The daily-run reservation and real tool charge remain required.
		if quota[0] != 1 || quota[2] < 1 || quota[3] < 0 {
			t.Fatal("seed lacks real charged capture", quota)
		}
		events, err := sessions.ReadTranscriptEvents(ctx, "astonish", owner.String(), b.HomeSessionID.String())
		if err != nil {
			t.Fatal(err)
		}
		rowTime.Store(original.Mandate.ExpiresAt)
		if _, err = mandates.VerifyBotMandate(ctx, ref, original.Mandate.Purpose); !errors.Is(err, store.ErrBotForbidden) {
			t.Fatal("expired original mandate accepted", err)
		}
		commitCtx, cancel := context.WithCancel(execution.WithBotRunIdentity(ctx, execution.BotRunIdentity{BotID: b.ID, RunID: source.ID, Version: source.Version, ActorID: owner.String(), OrgSlug: orgSlug, TeamSlug: teamSlug}))
		cancel() // Deliver the supervisor's authority deadline, not a new grant.
		if err = repo.CommitRun(commitCtx, store.BotRunCommit{Lease: initial.Lease, Status: store.RunFailed, Report: store.BotReport{Summary: "Authority expired before source commit."}, Usage: initial.Usage}); err == nil {
			t.Fatal("expired deadline committed source")
		}
		denied, err := repo.GetRun(ctx, b.ID, source.ID)
		if err != nil || !reflect.DeepEqual(denied, initial) || len(jobs.List(ctx)) != 0 {
			t.Fatal("denial changed source or activated schedule", err)
		}
		recoverer := repo.(interface {
			RecoverRun(context.Context, store.BotLease) error
		})
		if err = recoverer.RecoverRun(ctx, denied.Lease); !errors.Is(err, store.ErrBotConflict) {
			t.Fatal("premature recovery accepted live authoritative lease", err)
		}
		worker.Stop()
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		open() // No caller registry survives SQL reopen.
		rowTime.Store(denied.Lease.ExpiresAt)
		if err = repo.(interface {
			RecoverRun(context.Context, store.BotLease) error
		}).RecoverRun(ctx, denied.Lease); err != nil {
			t.Fatal("expired recovery", err)
		}
		if err = worker.Poll(ctx); err != nil {
			t.Fatal("restart recovery Poll", err)
		}
		after, err := repo.GetRun(ctx, b.ID, source.ID)
		if err != nil || after.Status != store.RunInterrupted || !after.Lease.ExpiresAt.IsZero() || after.MandateRef == nil || *after.MandateRef != ref || after.Usage != initial.Usage || modelCalls != 0 || len(jobs.List(ctx)) != 0 || scheduleCrashQuota(t, ctx, repo, b.ID, source.ID) != quota {
			t.Fatal("recovery renewed authority/usage or replayed work", err)
		}
		mandates, err = entstore.NewBotMandateRuntime(repo, worker.config.MandatePolicy)
		if err != nil {
			t.Fatal(err)
		}
		reopened, err := mandates.ReadBotMandate(ctx, ref)
		if err != nil || !reflect.DeepEqual(reopened, original) {
			t.Fatal("recovery changed original mandate", err)
		}
		runtime, err := worker.AuthorizedOperations(repo)
		if err != nil {
			t.Fatal(err)
		}
		op, err := runtime.ReadAuthorizedOperation(ctx, ref, pending.ID)
		if err != nil || op.Status != store.BotOperationCancelled || op.Receipt == nil || op.Receipt.Schedule != nil || op.Receipt.Reason != "authority_or_snapshot_invalid" || op.ID != pending.ID || op.MandateRef != pending.MandateRef || op.IdempotencyKey != pending.IdempotencyKey || !reflect.DeepEqual(op.Provenance, pending.Provenance) || !reflect.DeepEqual(op.Payload, pending.Payload) {
			t.Fatal("recovery lost captured source or fabricated applied receipt", err)
		}
		claim := store.BotEmployeePresentationRequest{BotID: b.ID, RunID: source.ID, ClaimToken: "employee-final:" + source.ID.String()}
		if _, err = presentationStoreFor(repo).ReadEmployeePresentation(ctx, claim); err == nil {
			t.Fatal("denied commit acquired final presentation")
		}
		afterEvents, err := sessions.ReadTranscriptEvents(ctx, "astonish", owner.String(), b.HomeSessionID.String())
		if err != nil {
			t.Fatal(err)
		}
		initialIDs := map[string]bool{}
		for _, event := range events {
			initialIDs[event.ID] = true
		}
		for _, event := range afterEvents {
			if initialIDs[event.ID] || event.Content == nil || event.Content.Role != "model" {
				continue
			}
			for _, part := range event.Content.Parts {
				if part != nil && (part.Text != "" || part.Thought) {
					t.Fatalf("denial or recovery published Home speech: %+v", part)
				}
			}
		}
		t.Log("same HTTP-issued mandate denied commit; premature recovery conflicted; expired SQL recovery interrupted without schedule, final, replay or accounting changes")
	})
}

// Simulate the old wall-progressing setup without sleeps or authority edits.
func TestEmployeeOriginalAuthorityExpiryFrozenClockNegativeControl(t *testing.T) {
	epoch := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	var frozen atomic.Value
	frozen.Store(epoch)
	now := func() time.Time { return frozen.Load().(time.Time) }
	mandate := execution.BotMandate{
		Ref:     execution.BotMandateRef{ID: uuid.New(), BotID: uuid.New(), OrgSlug: "org", TeamSlug: "team", OwnerID: "owner", Revision: 1},
		Purpose: execution.BotMandatePurposeTask, ExpiresAt: epoch.Add(2 * time.Second),
		Scopes:      []string{string(execution.CapabilityChat)},
		Constraints: []execution.BotActionResourceConstraint{{Action: execution.CapabilityChat, Resources: []string{"bot:self"}}},
		Limits:      execution.BotMandateLimits{MinScheduleIntervalSeconds: 60, MaxSchedules: 1, MaxDailyRuns: 1, MaxConcurrentRuns: 1},
	}
	original := mandate.Clone()
	wallAfterSetup := epoch.Add(3 * time.Second)
	if err := mandate.Validate(wallAfterSetup); err == nil {
		t.Fatal("negative control failed: wall-progressing setup must consume the two-second TTL")
	}
	for i := 0; i < 100; i++ {
		if !now().Equal(epoch) || mandate.Validate(now()) != nil {
			t.Fatal("setup reads consumed frozen original authority")
		}
	}
	frozen.Store(mandate.ExpiresAt.Add(-time.Nanosecond))
	if err := mandate.Validate(now()); err != nil {
		t.Fatal("authority rejected before its exact original expiry", err)
	}
	frozen.Store(mandate.ExpiresAt)
	if err := mandate.Validate(now()); err == nil {
		t.Fatal("authority accepted at its exact original expiry")
	}
	if !reflect.DeepEqual(mandate, original) {
		t.Fatal("observation changed original authority")
	}
}

type scheduleCrashNoReplayModel struct {
	workerTestModel
	t     *testing.T
	calls *int
}

func (m *scheduleCrashNoReplayModel) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		*m.calls++
		m.t.Error("crash recovery redispatched a model")
		yield(nil, errors.New("no model replay permitted"))
	}
}

func presentationStoreFor(repo store.BotStore) store.BotEmployeePresentationStore {
	return repo.(store.BotEmployeePresentationStore)
}

func assertScheduleCrashPresentation(t *testing.T, b *store.Bot, source *store.BotRun, op *store.BotOperation, p *store.BotEmployeePresentation) {
	t.Helper()
	// Recovery may prepare an unclaimed pending presentation, or expire it before
	// a claim exists. A claimed presentation must retain the exact server token.
	wantClaim := "employee-final:" + source.ID.String()
	if p.State == store.BotEmployeePresentationPending || p.State == store.BotEmployeePresentationUnavailable && p.ClaimToken == "" {
		wantClaim = ""
	}
	raw, err := json.Marshal(op)
	if err != nil || p.ClaimToken != wantClaim || p.RunID != source.ID || len(p.Operations) != 1 || p.Operations[0].OperationID != op.ID || p.Operations[0].Revision != op.Revision || p.Operations[0].ReceiptDigest != fmt.Sprintf("%x", sha256.Sum256(raw)) || p.ReportDigest != source.Report.EmployeeMessageSourceDigest(source.Status) || p.SourceSessionID != source.SessionID || p.HomeSessionID != b.HomeSessionID || p.UserEventID != source.UserEventID || p.Provider != source.Provider || p.Model != source.Model {
		t.Fatal("presentation not bound to exact receipt/source/model", err)
	}
}

func scheduleCrashQuota(t *testing.T, ctx context.Context, repo store.BotStore, botID, runID uuid.UUID) [4]int64 {
	t.Helper()
	activity, err := repo.ListActivity(ctx, botID, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var result [4]int64
	for _, a := range activity {
		var q struct {
			RunID         string                         `json:"run_id"`
			Action        *authorizedScheduleQuotaAction `json:"action"`
			Tools, Tokens int64
		}
		if json.Unmarshal(a.Payload, &q) != nil || q.RunID != runID.String() || q.Action == nil {
			continue
		}
		if *q.Action == authorizedScheduleQuotaReserve {
			result[0]++
		}
		if *q.Action == authorizedScheduleQuotaRelease {
			result[1]++
		}
		result[2] += q.Tools
		result[3] += q.Tokens
	}
	return result
}

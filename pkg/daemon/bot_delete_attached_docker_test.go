package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/sandbox"
	_ "github.com/SAP/astonish/pkg/sandbox/docker"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
)

func (f *executorDockerAcceptance) physicalTerminal(key string) (*store.BotRun, store.BotExecutorIdentity) {
	f.t.Helper()
	r, err := f.repo.RequestRun(f.ctx, store.BotRunRequest{BotID: f.bot.ID, Version: f.bot.Version, Trigger: store.TriggerManual, Instructions: "Physical fixture", IdempotencyKey: key})
	if err != nil {
		f.t.Fatal(err)
	}
	c := execution.WithBotRunIdentity(f.ctx, execution.BotRunIdentity{BotID: f.bot.ID, RunID: r.ID, Version: f.bot.Version, ActorID: f.owner, OrgSlug: f.org, TeamSlug: "team"})
	lease, err := f.repo.ClaimRun(c, store.BotClaimRequest{BotID: f.bot.ID, RunID: r.ID, WorkerID: f.worker.config.WorkerID, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		f.t.Fatal(err)
	}
	executors := f.repo.(store.BotRunExecutorStore)
	reservation, err := executors.ReserveBotRunExecutor(c, lease, f.bot.Home)
	if err != nil {
		f.t.Fatal(err)
	}
	physical := f.backend.(sandbox.BotRunExecutorBackend)
	identity, err := physical.PrepareBotRunExecutor(sandbox.WithBotExecutorSessionSpec(c, sandbox.SessionSpec{SessionID: f.bot.HomeSessionID.String(), Type: sandbox.SessionTypeChat, TemplateID: sandbox.BaseTemplateID}), *reservation, func(create func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
		return executors.WithBotRunExecutorCommit(c, *reservation, create)
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.backend.(sandbox.BotRunExecutorReadinessBackend).WaitBotRunExecutorReady(c, *identity); err != nil {
		f.t.Fatal(err)
	}
	result, err := f.backend.Exec(c, f.bot.HomeSessionID.String(), sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", "printf executor-proof > /root/executor-proof"}})
	if err != nil || result == nil || result.ExitCode != 0 {
		f.t.Fatalf("physical execution: %+v %v", result, err)
	}
	work, err := f.repo.(store.BotWorkStore).LoadWork(c, lease)
	if err != nil {
		f.t.Fatal(err)
	}
	report := store.BotReport{Summary: "physical terminal", Work: store.BuildBotWorkProjection(work)}
	message := bot.EmployeeMessageFallback(store.RunPartial, report, nil)
	report.EmployeeMessage = &message
	if err := f.repo.CommitRun(c, store.BotRunCommit{Lease: lease, Status: store.RunPartial, Report: report}); err != nil {
		f.t.Fatal(err)
	}
	r, err = f.repo.GetRun(f.ctx, f.bot.ID, r.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return r, *identity
}

func TestBotTerminalMaintenanceDockerAcceptance(t *testing.T) {
	f := newExecutorDockerAcceptance(t)
	r, identity := f.physicalTerminal("physical-terminal")
	f.worker.Stop()
	// Reconstruct the controller without pool caches; immutable ID is durable SQL.
	restarted, err := NewBotWorker(BotWorkerConfig{ObserveExecution: productionBotExecutionObserver, KnowledgeSafety: botKnowledgeSafety, KnowledgeRedactor: productionKnowledgeRedactor(f.db, &config.AppConfig{}), MandatePolicy: newProductionBotMandatePolicy(f.db, &config.AppConfig{}), TurnRegistry: execution.NewBotTurnAuthorizationRegistry(32), Backend: f.db, Sandbox: f.backend, Pool: f.pool, WorkerID: "restarted-physical", PollInterval: 20 * time.Millisecond, ModelOptions: f.worker.config.ModelOptions, ResolveModel: f.worker.config.ResolveModel, Prepare: f.worker.config.Prepare})
	if err != nil {
		t.Fatal(err)
	}
	restarted.config.Pool = nil
	restarted.Start(f.ctx)
	defer restarted.Stop()
	deadline := time.Now().Add(45 * time.Second)
	for {
		c, err := f.repo.(store.BotRunExecutorStore).GetBotRunExecutor(f.ctx, f.bot.ID, r.ID, r.Lease.Fence)
		if err != nil {
			t.Fatal(err)
		}
		if c.State == store.BotExecutorQuiesced {
			if c.Identity == nil || *c.Identity != identity {
				t.Fatal("immutable identity lost")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("started maintenance did not clean physical terminal executor")
		}
		time.Sleep(20 * time.Millisecond)
	}
	restarted.Stop()
	if err := f.backend.(sandbox.BotRunExecutorBackend).VerifyBotRunExecutor(f.ctx, identity); err != nil {
		t.Fatal(err)
	}
	assertPhysicalHomeDetached(t, f.ctx, f.bot.Home.StorageKey)
	successor, err := NewBotWorker(BotWorkerConfig{ObserveExecution: productionBotExecutionObserver, KnowledgeSafety: botKnowledgeSafety, KnowledgeRedactor: productionKnowledgeRedactor(f.db, &config.AppConfig{}), MandatePolicy: newProductionBotMandatePolicy(f.db, &config.AppConfig{}), TurnRegistry: execution.NewBotTurnAuthorizationRegistry(32), Backend: f.db, Sandbox: f.backend, Pool: f.pool, WorkerID: "successor-physical", ModelOptions: f.worker.config.ModelOptions, ResolveModel: f.worker.config.ResolveModel, Prepare: f.worker.config.Prepare})
	if err != nil {
		t.Fatal(err)
	}
	defer successor.Stop()
	f.worker = successor
	f.runModelOnly("successor-after-restart")
	assertPhysicalHomeDetached(t, f.ctx, f.bot.Home.StorageKey)
}

func TestBotRestoreQuiescedDockerAcceptance(t *testing.T) {
	f := newExecutorDockerAcceptance(t)
	r, identity := f.physicalTerminal("quiesced-source")
	if err := f.worker.confirmCancelledRun(f.ctx, f.repo, f.bot.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.backend.(sandbox.BotRunExecutorBackend).VerifyBotRunExecutor(f.ctx, identity); err != nil {
		t.Fatal(err)
	}
	current, err := f.repo.Get(f.ctx, f.bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Pause(f.ctx, store.BotLifecycleRequest{BotID: f.bot.ID, ActorID: current.OwnerID, ExpectedRevision: current.Revision, Reason: "quiesce source before backup"}); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(f.root, "backup")
	if err := f.db.ExportPlatformBackup(f.ctx, archive, entstore.PlatformBackupExportOptions{FileBackend: func(context.Context) (entstore.BotBackupBackend, error) {
		return f.backend.(entstore.BotBackupBackend), nil
	}}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	_, target, err := entstore.NewPlatformServices(f.ctx, entstore.Config{DSN: filepath.Join(root, "platform.db"), DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	targetLocal, err := sandbox.NewLocalSessionStore(filepath.Join(root, "registry"))
	if err != nil {
		t.Fatal(err)
	}
	image, layers := physicalDockerFixtureImage(t, f.ctx)
	targetBackend, err := sandbox.NewBackend(sandbox.BackendFactoryConfig{Kind: sandbox.BackendKindDocker, Sessions: sandbox.NewSessionRegistryFromStore(targetLocal), Docker: sandbox.DockerRuntimeConfig{SandboxImage: image, LayersDir: layers, UppersDir: filepath.Join(root, "uppers"), OverlayMode: "fuse"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.RestorePlatformBackup(f.ctx, archive, entstore.PlatformRestoreOptions{FileBackend: func(context.Context) (entstore.BotRestoreBackend, error) {
		return targetBackend.(entstore.BotRestoreBackend), nil
	}}); err != nil {
		t.Fatal(err)
	}
	pool := sandbox.NewBackendPool(targetBackend, sandbox.ResourceLimits{})
	defer pool.Cleanup()
	w, release, err := newProductionBotWorker(target, &config.AppConfig{}, &launcher.ChatCatalogResources{Backend: targetBackend, Pool: pool}, execution.NewBotTurnAuthorizationRegistry(32))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer w.Stop()
	ods, err := target.ForOrg(f.org)
	if err != nil {
		t.Fatal(err)
	}
	repo := ods.ForUser(f.owner).Bots()
	restored, err := repo.Get(f.ctx, f.bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Status != store.BotPaused || restored.Home.StorageKey == f.bot.Home.StorageKey {
		t.Fatal("restore did not select paused fresh target")
	}
	old, err := repo.(store.BotRunExecutorStore).GetBotRunExecutor(f.ctx, f.bot.ID, r.ID, r.Lease.Fence)
	if err != nil || old.State != store.BotExecutorRestoredHeld || old.Identity == nil || *old.Identity != identity {
		t.Fatalf("source history changed: %+v %v", old, err)
	}
	w.config.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return &allModeModelOnlyScript{inner: mediateDaemonModel(&workerTestModel{})}, nil
	}
	w.config.ModelOptions = f.worker.config.ModelOptions
	restored, err = repo.Resume(f.ctx, store.BotLifecycleRequest{BotID: restored.ID, ActorID: restored.OwnerID, ExpectedRevision: restored.Revision, Reason: "explicit restored execution"})
	if err != nil {
		t.Fatal(err)
	}
	destination := &executorDockerAcceptance{t: t, ctx: f.ctx, root: root, org: f.org, owner: f.owner, db: target, backend: targetBackend, pool: pool, worker: w, repo: repo, bot: restored}
	fresh, freshIdentity := destination.physicalTerminal("new-destination-execution")
	if freshIdentity.Reservation.Home != restored.Home || freshIdentity.ResourceID == identity.ResourceID {
		t.Fatal("destination reused source generation")
	}
	if err := w.confirmCancelledRun(f.ctx, repo, restored.ID, fresh.ID); err != nil {
		t.Fatal(err)
	}
	source, err := f.repo.Get(f.ctx, f.bot.ID)
	if err != nil || source.Home != f.bot.Home {
		t.Fatal("source Home altered", err)
	}
	if _, err := exec.CommandContext(f.ctx, "docker", "volume", "inspect", f.bot.Home.StorageKey).CombinedOutput(); err != nil {
		t.Fatal("source Home deleted", err)
	}
	assertPhysicalHomeDetached(t, f.ctx, f.bot.Home.StorageKey)
	assertPhysicalHomeDetached(t, f.ctx, restored.Home.StorageKey)
	for _, retained := range []struct {
		backend sandbox.Backend
		home    string
	}{{f.backend, f.bot.Home.StorageKey}, {targetBackend, restored.Home.StorageKey}} {
		binding := &sandbox.BotHomeBinding{Backend: sandbox.BackendKindDocker, Ref: retained.home, Scope: sandbox.BotHomeScope{OrgID: f.org, TeamID: "team", UserID: f.owner, BotID: restored.ID.String()}}
		stream, err := retained.backend.(sandbox.BotHomeFilesBackend).OpenBotHomeFile(f.ctx, binding, "executor-proof", store.BotFileRange{})
		if err != nil {
			t.Fatal(err)
		}
		data, readErr := io.ReadAll(stream)
		closeErr := stream.Close()
		if readErr != nil || closeErr != nil || string(data) != "executor-proof" {
			t.Fatalf("source/restored retained proof changed: %q read=%v close=%v", data, readErr, closeErr)
		}
		assertPhysicalHomeDetached(t, f.ctx, retained.home)
	}
	h := &sandbox.BotHomeBinding{Backend: sandbox.BackendKindDocker, Ref: restored.Home.StorageKey, Scope: sandbox.BotHomeScope{OrgID: f.org, TeamID: "team", UserID: f.owner, BotID: restored.ID.String()}}
	if err := targetBackend.(sandbox.BotHomeSessionCleanupBackend).ReconcileBotHomeSessions(f.ctx, h, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := targetBackend.(sandbox.BotHomeDeleteBackend).DeleteBotHome(f.ctx, h); err != nil {
		t.Fatal(err)
	}
}

// Physical lifecycle acceptance, not a mocked Docker command test. All writable
// storage and IDs are disposable. Existing template layers are mounted read-only.
func TestBotPermanentDeleteAttachedDockerAcceptance(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	image, layers := physicalDockerFixtureImage(t, ctx)
	command := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", wd)
	root := t.TempDir()
	open := func() (sandbox.Backend, *sandbox.SessionRegistry) {
		t.Helper()
		st, err := sandbox.NewLocalSessionStore(filepath.Join(root, "registry"))
		if err != nil {
			t.Fatal(err)
		}
		reg := sandbox.NewSessionRegistryFromStore(st)
		b, err := sandbox.NewBackend(sandbox.BackendFactoryConfig{Kind: sandbox.BackendKindDocker, Sessions: reg, Docker: sandbox.DockerRuntimeConfig{SandboxImage: image, LayersDir: layers, UppersDir: filepath.Join(root, "uppers"), OverlayMode: "fuse"}})
		if err != nil {
			t.Fatal(err)
		}
		return b, reg
	}
	backend, _ := open()
	org, team, owner := "delete-"+uuid.NewString(), "acceptance", uuid.NewString()
	svc, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(root, "platform.db"), DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	organization := &store.Organization{ID: uuid.NewString(), Slug: org, Name: "Disposable", Status: "active"}
	if err := db.Organizations().Create(ctx, organization); err != nil {
		t.Fatal(err)
	}
	if err := db.ProvisionOrg(ctx, organization.ID, org); err != nil {
		t.Fatal(err)
	}
	ods, err := db.ForOrg(org)
	if err != nil {
		t.Fatal(err)
	}
	group := &store.Team{ID: uuid.NewString(), Slug: team, Name: "Disposable", SchemaName: "team_acceptance"}
	if err := ods.Teams().CreateTeam(ctx, group); err != nil {
		t.Fatal(err)
	}
	if err := db.Users().Create(ctx, &store.User{ID: owner, Email: owner + "@test.invalid", DisplayName: "Disposable", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Organizations().AddMember(ctx, owner, organization.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: owner, TeamID: group.ID, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	ownerCtx, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org, TeamSlug: team, Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	repo := ods.ForUser(owner).Bots()
	pool := sandbox.NewBackendPool(backend, sandbox.ResourceLimits{})
	t.Cleanup(pool.Cleanup)
	w := &BotWorker{config: BotWorkerConfig{Backend: db, Sandbox: backend, Pool: pool, WorkerID: "delete-integrated"}}
	svc.BotHomeSetup = w.provisionHome
	router := mux.NewRouter()
	api.RegisterRoutes(router, svc, db, entstore.TenantMiddleware(db))
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(rw, r.WithContext(store.WithTenantContext(ownerCtx, &store.TenantContext{OrgSlug: org, TeamSlug: team, UserID: owner})))
	}))
	defer server.Close()
	request := func(method, path, body string, status int) store.Bot {
		t.Helper()
		r, e := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		r.Header.Set("Content-Type", "application/json")
		response, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("%s %s: got %d want %d", method, path, response.StatusCode, status)
		}
		var result store.Bot
		if status == 200 || status == 201 {
			if e := json.NewDecoder(response.Body).Decode(&result); e != nil {
				t.Fatal(e)
			}
		}
		return result
	}
	b := request("POST", "/api/studio/bots?scope=personal", `{"name":"Attached disposable","idempotency_key":"attached","definition":{"charter":"Stay idle"}}`, 201)
	path := "/api/studio/bots/" + b.ID.String()
	b = request("POST", path+"/home?scope=personal", `{"expected_revision":1}`, 200)
	scope := sandbox.BotHomeScope{OrgID: org, TeamID: team, UserID: owner, BotID: b.ID.String()}
	home := &sandbox.BotHomeBinding{Scope: scope, Backend: sandbox.BackendKind(b.Home.Backend), Ref: b.Home.StorageKey}
	rows, err := sql.Open("sqlite", filepath.Join(root, "orgs", org, "personal", owner+".db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	execSQL := func(query string, args ...any) {
		t.Helper()
		if _, e := rows.ExecContext(ctx, query, args...); e != nil {
			t.Fatal(e)
		}
	}
	job, sentinel, task := uuid.NewString(), uuid.NewString(), uuid.NewString()
	execSQL(`INSERT INTO scheduled_jobs(id,name,schedule,mode,payload,status) VALUES (?,'owned','* * * * *','bot_trigger',?,'active')`, job, fmt.Sprintf(`{"bot_id":%q}`, b.ID))
	execSQL(`INSERT INTO scheduled_jobs(id,name,schedule,mode,payload,status) VALUES (?,'sentinel','* * * * *','routine','{}','active')`, sentinel)
	execSQL(`INSERT INTO bot_tasks(id,bot_id,key,home_path,title) VALUES (?,?,'proof','tasks/proof','Proof')`, task, b.ID.String())
	execSQL(`INSERT INTO bot_task_revisions(id,bot_id,task_id,revision,digest,size_bytes,authority_constraint_ref,data) VALUES (?,?,?,1,'proof',5,'fixture','{}')`, uuid.NewString(), b.ID.String(), task)
	execSQL(`INSERT INTO session_events(session_id,event_data) VALUES (?,?)`, b.HomeSessionID.String(), `{"content":"owned history"}`)
	private := "astonish-bot-workspace-" + scope.Key()
	id := b.HomeSessionID.String()
	foreignName := "astonish-delete-foreign-" + uuid.NewString()
	var container, overlay, foreign, network string
	// Only remove names/IDs allocated by this fixture. No pruning or production
	// registry access. Report cleanup failures rather than hiding failed acceptance.
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 45*time.Second)
		defer stop()
		remove := func(args ...string) {
			out, e := exec.CommandContext(cleanup, "docker", args...).CombinedOutput()
			if e != nil && !strings.Contains(strings.ToLower(string(out)), "no such") {
				t.Errorf("cleanup docker %v: %v: %s", args, e, out)
			}
		}
		if foreign != "" {
			remove("rm", "-f", foreign)
		}
		if container != "" {
			remove("rm", "-f", container)
		}
		for _, volume := range []string{overlay, private, home.Ref} {
			if volume != "" {
				remove("volume", "rm", volume)
			}
		}
		if network != "" {
			remove("network", "rm", network)
		}
	})
	// Use a small explicit benchmark-range subnet: Docker Desktop may have
	// exhausted its default /16 pools. Never prune or reuse an existing network.
	network = command("network", "inspect", "--format", "{{.Id}}", "astonish-org-"+org)
	command("volume", "create", "--driver=local", "--label=astonish.bot-home.scope="+scope.Key(), "--label=astonish.bot-home.version=workspace-1", private)
	session, err := backend.CreateSession(ctx, sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, UserID: scope.UserID, OrgSlug: org, TeamSlug: team, TemplateID: sandbox.BaseTemplateID, BotHome: home})
	if err != nil {
		t.Fatal(err)
	}
	container = session.BackendRef
	overlay = command("inspect", "--format", `{{range .Mounts}}{{if eq .Destination "/var/astonish/overlay"}}{{.Name}}{{end}}{{end}}`, container)
	if err := backend.WaitForSessionReady(ctx, id); err != nil {
		t.Fatal(err)
	}
	result, err := backend.Exec(ctx, id, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", "printf owned > /root/delete-acceptance; printf overlay > /tmp/delete-acceptance"}})
	if err != nil || result == nil || result.ExitCode != 0 {
		t.Fatalf("write Home/overlay: %+v %v", result, err)
	}
	if command("inspect", "--format", "{{.State.Running}}", container) != "true" {
		t.Fatal("owned container not running")
	}
	if err := backend.(sandbox.BotHomeDeleteBackend).DeleteBotHome(ctx, home); err == nil {
		t.Fatal("raw delete detached a running session")
	}
	// A foreign attachment with a forged scope label is never a deletion grant.
	foreign = command("container", "run", "--detach", "--pull=never", "--network=none", "--name="+foreignName, "--label=astonish.bot-home.scope="+scope.Key(), "--mount=type=volume,source="+home.Ref+",target=/foreign,volume-nocopy", "--entrypoint=/bin/sleep", image, "infinity")
	request("POST", path+"/permanent-delete?scope=personal", fmt.Sprintf(`{"expected_revision":%d,"confirm":true}`, b.Revision), 202)
	request("GET", path+"?scope=personal", "", http.StatusGone)
	request("GET", path+"/permanent-delete?scope=personal", "", http.StatusAccepted)
	deleted, err := repo.Get(ownerCtx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.reconcileRetention(ownerCtx, repo, *deleted); err == nil {
		t.Fatal("foreign attachment accepted")
	}
	if err := repo.(store.BotPermanentDeleteStore).PurgeDeleted(ownerCtx, b.ID, deleted.Revision); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("failed cleanup became purgeable: %v", err)
	}
	if command("inspect", "--format", "{{.State.Running}}", foreign) != "true" || command("inspect", "--format", "{{.State.Running}}", container) != "true" {
		t.Fatal("foreign preflight altered containers")
	}
	command("rm", "-f", foreign)
	foreign = ""
	// Restart both controller and durable registry; no pool/session cache survives.
	backend, reg := open()
	restarted := &BotWorker{config: w.config}
	restarted.config.Sandbox = backend
	if err := restarted.pollStore(ownerCtx, repo, nil); err != nil {
		t.Fatal(err)
	}
	request("GET", path+"?scope=personal", "", http.StatusNotFound)
	for _, query := range []string{
		"SELECT count(*) FROM bots WHERE id=?",
		"SELECT count(*) FROM bot_tasks WHERE bot_id=?",
		"SELECT count(*) FROM bot_task_revisions WHERE bot_id=?",
		"SELECT count(*) FROM sessions WHERE bot_id=?",
	} {
		var n int
		if e := rows.QueryRowContext(ctx, query, b.ID.String()).Scan(&n); e != nil || n != 0 {
			t.Fatalf("owned rows remain %s: %d %v", query, n, e)
		}
	}
	var n int
	if e := rows.QueryRowContext(ctx, "SELECT count(*) FROM session_events WHERE session_id=?", b.HomeSessionID.String()).Scan(&n); e != nil || n != 0 {
		t.Fatalf("history remains: %d %v", n, e)
	}
	if e := rows.QueryRowContext(ctx, "SELECT count(*) FROM scheduled_jobs WHERE id=?", job).Scan(&n); e != nil || n != 0 {
		t.Fatalf("owned job remains: %d %v", n, e)
	}
	if e := rows.QueryRowContext(ctx, "SELECT count(*) FROM scheduled_jobs WHERE id=? AND status='active' AND payload='{}'", sentinel).Scan(&n); e != nil || n != 1 {
		t.Fatalf("sentinel changed: %d %v", n, e)
	}
	for _, name := range []string{container, overlay, private, home.Ref} {
		kind := "volume"
		if name == container {
			kind = "container"
		}
		out, e := exec.CommandContext(ctx, "docker", kind, "inspect", name).CombinedOutput()
		if e == nil || !strings.Contains(strings.ToLower(string(out)), "no such") {
			t.Fatalf("%s still present/absence unverified: %v %s", name, e, out)
		}
	}
	if rec, e := reg.GetSession(id); e != nil || rec != nil {
		t.Fatalf("registry remains: %+v %v", rec, e)
	}
	if _, e := os.Stat(filepath.Join(root, "uppers", id)); !os.IsNotExist(e) {
		t.Fatalf("private upper remains: %v", e)
	}
	if err := backend.(sandbox.BotHomeSessionCleanupBackend).ReconcileBotHomeSessions(ctx, home, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("retry reconciliation: %v", err)
	}
	if err := backend.(sandbox.BotHomeDeleteBackend).DeleteBotHome(ctx, home); err != nil {
		t.Fatalf("retry deletion: %v", err)
	}
	// Simulate a prior cleanup losing Home first but leaving its private workspace.
	command("volume", "create", "--driver=local", "--label=astonish.bot-home.scope="+scope.Key(), "--label=astonish.bot-home.version=workspace-1", private)
	if err := backend.(sandbox.BotHomeDeleteBackend).DeleteBotHome(ctx, home); err != nil {
		t.Fatalf("missing Home/private workspace retry: %v", err)
	}
	if out, err := exec.CommandContext(ctx, "docker", "volume", "inspect", private).CombinedOutput(); err == nil || !strings.Contains(strings.ToLower(string(out)), "no such") {
		t.Fatalf("private workspace remains after missing Home retry: %v %s", err, out)
	}
	t.Logf("physical Docker acceptance: owned running session %s, overlay %s, private workspace and Home absent; forged attachment preserved until fixture teardown; fresh registry and worker completed receipt", id, overlay)
}

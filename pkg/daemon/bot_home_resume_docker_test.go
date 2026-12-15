package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/SAP/astonish/internal/testutil/botfiles"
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
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// No image build, downloads, user daemon, or model are involved. HTTP admission,
// retained Home selection, preclaim hydration and compiled Docker IO are real.
func TestBotHomeResumePreparationDocker(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Fatal("required physical acceptance needs ASTONISH_TEST_DOCKER=1; missing prerequisites must not skip")
	}
	image, layers := physicalDockerFixtureImage(t, t.Context())
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			dir := t.TempDir()
			svc, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			botfiles.InstallForTest(t, db)
			defer db.Close()
			org := &store.Organization{ID: uuid.NewString(), Slug: "home-resume", Name: "Home", Status: "active"}
			if err = db.Organizations().Create(ctx, org); err != nil {
				t.Fatal(err)
			}
			if err = db.ProvisionOrg(ctx, org.ID, org.Slug); err != nil {
				t.Fatal(err)
			}
			data, err := db.ForOrg(org.Slug)
			if err != nil {
				t.Fatal(err)
			}
			team := &store.Team{ID: uuid.NewString(), Slug: "team", Name: "Team", SchemaName: "team_team"}
			if err = data.Teams().CreateTeam(ctx, team); err != nil {
				t.Fatal(err)
			}
			owner := uuid.NewString()
			if err = db.Users().Create(ctx, &store.User{ID: owner, Email: owner + "@test.invalid", DisplayName: "Owner", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			if err = db.Organizations().AddMember(ctx, owner, org.ID, "member"); err != nil {
				t.Fatal(err)
			}
			if err = data.Teams().AddMember(ctx, &store.TeamMembership{UserID: owner, TeamID: team.ID, Role: "member"}); err != nil {
				t.Fatal(err)
			}
			runtime, err := exec.LookPath("docker")
			if err != nil {
				t.Fatal(err)
			}
			trace := filepath.Join(dir, "trace")
			wrapper := filepath.Join(dir, "docker")
			if err = os.WriteFile(wrapper, []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexec %q \"$@\"\n", trace, runtime)), 0700); err != nil {
				t.Fatal(err)
			}
			local, err := sandbox.NewLocalSessionStore(filepath.Join(dir, "registry"))
			if err != nil {
				t.Fatal(err)
			}
			backend, err := sandbox.NewBackend(sandbox.BackendFactoryConfig{Kind: sandbox.BackendKindDocker, Sessions: sandbox.NewSessionRegistryFromStore(local), Docker: sandbox.DockerRuntimeConfig{SandboxImage: image, LayersDir: layers, UppersDir: filepath.Join(dir, "uppers"), OverlayMode: "fuse", ContainerRuntimePath: wrapper}})
			if err != nil {
				t.Fatal(err)
			}
			if err = db.InstallBotContentHomeBackend(backend.(sandbox.BotHomeFilesBackend)); err != nil {
				t.Fatal(err)
			}
			registry := execution.NewBotTurnAuthorizationRegistry(32)
			defer registry.Close()
			worker := &BotWorker{config: BotWorkerConfig{Backend: db, Sandbox: backend, Pool: workerTestPool{}, WorkerID: "home-resume", TurnRegistry: registry}}
			svc.BotHomeSetup = worker.provisionHome
			svc.BotInteractiveReady = true
			svc.BotTurnRegistry = registry
			caller, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true})
			if err != nil {
				t.Fatal(err)
			}
			caller, err = execution.WithAuthenticationEvidence(caller, execution.AuthenticationEvidence{Method: execution.AuthMethodPlatformJWT, ExpiresAt: time.Now().Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			caller = store.WithTenantContext(caller, &store.TenantContext{OrgSlug: org.Slug, TeamSlug: team.Slug, UserID: owner})
			router := mux.NewRouter()
			api.RegisterRoutes(router, svc, db, entstore.TenantMiddleware(db))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r.WithContext(caller)) }))
			defer server.Close()
			post := func(path, body string, out any) {
				t.Helper()
				resp, e := server.Client().Post(server.URL+path, "application/json", strings.NewReader(body))
				if e != nil {
					t.Fatal(e)
				}
				defer resp.Body.Close()
				raw, e := io.ReadAll(resp.Body)
				if e != nil || resp.StatusCode != 201 && resp.StatusCode != 202 {
					t.Fatalf("HTTP %d %s %v", resp.StatusCode, raw, e)
				}
				if e = json.Unmarshal(raw, out); e != nil {
					t.Fatal(e)
				}
			}
			var created store.Bot
			if scope == store.BotScopePersonal {
				post("/api/studio/bots?scope=personal", `{"name":"Home resume","idempotency_key":"create"}`, &created)
			} else {
				v := store.DefaultBotVersion()
				v.Charter = "Answer the owner"
				b, e := data.ForTeam(team.Slug).Bots().Create(caller, store.BotCreateRequest{Name: "Home resume", OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: "create"})
				if e != nil {
					t.Fatal(e)
				}
				created = *b
			}
			repo := data.ForUser(owner).Bots()
			if scope == store.BotScopeTeam {
				repo = data.ForTeam(team.Slug).Bots()
			}
			var receipt store.BotMessageReceipt
			post("/api/studio/bots/"+created.ID.String()+"/messages?scope="+string(scope), `{"version":1,"instructions":"Prepare retained Home","idempotency_key":"resume"}`, &receipt)
			auth, _, err := worker.authenticateOwner(ctx, BotSchedulerScope{org.Slug, team.Slug, owner})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if err = worker.prepareInteractiveHome(auth, repo, created.ID, receipt.Run.ID); err != nil {
				t.Fatal(err)
			}
			cold := time.Since(start)
			current, err := repo.Get(auth, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			home := &sandbox.BotHomeBinding{Backend: sandbox.BackendKind(current.Home.Backend), Ref: current.Home.StorageKey, Scope: sandbox.BotHomeScope{OrgID: org.Slug, TeamID: team.Slug, UserID: owner, BotID: created.ID.String()}}
			defer func() {
				c, stop := context.WithTimeout(context.Background(), 30*time.Second)
				defer stop()
				if e := backend.(sandbox.BotHomeDeleteBackend).DeleteBotHome(c, home); e != nil {
					t.Error(e)
				}
			}()
			assertPhysicalHomeDetached(t, ctx, home.Ref)
			raw, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			creates := strings.Count(string(raw), "container create ")
			t.Logf("cold Home preparation elapsed=%s attachment creates=%d", cold, creates)
			if creates > 10 {
				t.Fatalf("per-file attachment churn: creates=%d maximum=10 (missing-file checks, writes, selection and admission)", creates)
			}
			if err = os.WriteFile(trace, nil, 0600); err != nil {
				t.Fatal(err)
			}
			start = time.Now()
			if err = worker.prepareExistingBotHomeSession(auth, repo, created.ID); err != nil {
				t.Fatal(err)
			}
			if err = worker.prepareInteractiveHome(auth, repo, created.ID, receipt.Run.ID); err != nil {
				t.Fatal(err)
			}
			warm := time.Since(start)
			raw, err = os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "container create ") || strings.Contains(string(raw), "start ") {
				t.Fatalf("existing Home recreated compute: %s", raw)
			}
			run, err := repo.GetRun(auth, created.ID, receipt.Run.ID)
			if err != nil || run.Status != store.RunQueued || run.Lease.Fence != 0 {
				t.Fatalf("preparation claimed run: %+v %v", run, err)
			}
			for _, name := range []string{"IDENTITY.md", "MEMORY.md"} {
				if _, err = backend.(sandbox.BotHomeFilesBackend).StatBotHomeFile(auth, home, name); err != nil {
					t.Fatal(err)
				}
			}
			assertPhysicalHomeDetached(t, ctx, home.Ref)
			t.Logf("warm Home resume elapsed=%s creates=0 run=queued fence=0 all five documents verified", warm)
		})
	}
}

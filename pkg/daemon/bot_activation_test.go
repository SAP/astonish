package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/scheduler"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
)

// The persisted-home resolver requires the daemon-installed immutable-content
// capability even though activation itself only recovers the registered home.
// Embedding the test seam satisfies that runtime capability without exercising
// file operations in this readiness-only test.
type activationHomeBackend struct {
	sandbox.Backend
	sandbox.BotHomeFilesBackend
}

func (activationHomeBackend) EnsureBotHome(_ context.Context, s sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	return &sandbox.BotHomeBinding{Scope: s, Backend: "controlled", Ref: "registered-home"}, nil
}

func (activationHomeBackend) RecoverBotHome(ctx context.Context, h *sandbox.BotHomeBinding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if h == nil || h.Backend != "controlled" || h.Ref != "registered-home" {
		return store.ErrBotNotFound
	}
	return nil
}

func TestBotActivationConfiguredRuntime(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			_, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			org := &store.Organization{ID: uuid.NewString(), Slug: "activation", Name: "Activation", Status: "active"}
			if err := db.Organizations().Create(ctx, org); err != nil {
				t.Fatal(err)
			}
			if err := db.ProvisionOrg(ctx, org.ID, org.Slug); err != nil {
				t.Fatal(err)
			}
			ods, err := db.ForOrg(org.Slug)
			if err != nil {
				t.Fatal(err)
			}
			team := &store.Team{ID: uuid.NewString(), Slug: "team", Name: "Team", SchemaName: "team_team"}
			if err := ods.Teams().CreateTeam(ctx, team); err != nil {
				t.Fatal(err)
			}
			owner := uuid.New()
			if err := db.Users().Create(ctx, &store.User{ID: owner.String(), Email: owner.String() + "@test.invalid", DisplayName: "Owner", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			if err := db.Organizations().AddMember(ctx, owner.String(), org.ID, "member"); err != nil {
				t.Fatal(err)
			}
			if err := ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: owner.String(), TeamID: team.ID, Role: "member"}); err != nil {
				t.Fatal(err)
			}
			auth, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true})
			if err != nil {
				t.Fatal(err)
			}
			repo := ods.ForTeam(team.Slug).Bots()
			pin := ods.ForTeam(team.Slug).SetSessionPin
			if scope == store.BotScopePersonal {
				repo = ods.ForUser(owner.String()).Bots()
				pin = ods.ForUser(owner.String()).SetSessionPin
			}
			v := store.DefaultBotVersion()
			v.Charter = "Require explicit reviewed activation"
			installDaemonPrivateContentFixture(t, db)
			b, err := repo.Create(auth, store.BotCreateRequest{Name: "Activation", OwnerID: owner, Version: v, IdempotencyKey: "activation"})
			if err != nil {
				t.Fatal(err)
			}
			versionForReadiness, err := repo.GetVersion(auth, b.ID, b.Version)
			if err != nil {
				t.Fatal(err)
			}
			if b.Status != store.BotActive {
				t.Fatal("creation must be Active without worker")
			}
			llm := &workerTestModel{}
			homeBackend := &activationHomeBackend{BotHomeFilesBackend: newRegressionHomeBackend(t)}
			if err := db.InstallBotContentHomeBackend(homeBackend); err != nil {
				t.Fatal(err)
			}
			w, err := NewBotWorker(BotWorkerConfig{Backend: db, Sandbox: homeBackend, Pool: workerTestPool{}, WorkerID: "activation-worker", ContextWindow: 8192, ModelOptions: provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: true}, ResolveModel: func(_ context.Context, p execution.Principal, s store.BotScope, n, m string) (model.LLM, error) {
				if p.Subject != owner.String() || s != scope || n != "controlled" || m != "model" {
					return nil, store.ErrBotForbidden
				}
				return llm, nil
			}, Prepare: func(context.Context, bot.RunRequest, *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
				t.Fatal("activation started execution")
				return nil, store.ErrBotUnsupported
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer w.Stop()
			if err := w.activationReady(auth, *b, *versionForReadiness); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatalf("missing home: %v", err)
			}
			registry, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindService, ClientID: "registry", Authentication: execution.AuthMethod("internal"), Surface: execution.SurfaceCode, OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true, Scopes: []string{entstore.BotHomeRegistrationScope}})
			if err != nil {
				t.Fatal(err)
			}
			home := store.BotHomeBinding{ID: uuid.New(), BotID: b.ID, Scope: scope, Backend: "controlled", StorageKey: "registered-home", Revision: 1}
			if err := entstore.RegisterBotHomeBinding(registry, repo, entstore.BotHomeRegistration{BotID: b.ID, ExpectedRevision: b.Revision, Home: home}, func(context.Context, entstore.BotHomeRegistration) error { return nil }); err != nil {
				t.Fatal(err)
			}
			b, err = repo.Get(auth, b.ID)
			if err != nil {
				t.Fatal(err)
			}

			if err := w.activationReady(auth, *b, *versionForReadiness); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatalf("missing pin: %v", err)
			}
			// Activation and execution must inherit the same owner-scoped defaults
			// without writing an implicit home pin or activating the draft.
			if err := db.PlatformSettings().Save(auth, &store.PlatformSettings{DefaultProvider: "controlled", DefaultModel: "model"}); err != nil {
				t.Fatal(err)
			}
			versionForReadiness, err = repo.GetVersion(auth, b.ID, b.Version)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.activationReady(auth, *b, *versionForReadiness); err != nil {
				t.Fatalf("inherited activation readiness: %v", err)
			}
			principal, _ := execution.PrincipalFromContext(auth)
			loaded, err := w.loadScope(auth, bot.RunRequest{Bot: *b, Principal: principal})
			if err != nil {
				t.Fatal(err)
			}
			selected, err := loaded.Models.Resolve(auth, b.HomeSessionID)
			loaded.Cleanup()
			if err != nil || selected.Provider != "controlled" || selected.Model != "model" {
				t.Fatalf("inherited worker model: %+v %v", selected, err)
			}
			current, err := repo.Get(auth, b.ID)
			if err != nil || current.Status != store.BotActive {
				t.Fatalf("readiness activated draft: %+v %v", current, err)
			}
			if err := pin(auth, b.HomeSessionID.String(), "controlled", "model"); err != nil {
				t.Fatal(err)
			}
			active := b
			if llm.calls != 0 {
				t.Fatal("activation called model")
			}
			version, err := repo.GetVersion(auth, b.ID, b.Version)
			if err != nil {
				t.Fatal(err)
			}
			version.Triggers = []store.TriggerSpec{{Enabled: true, Kind: store.TriggerCron}}
			if err := w.activationReady(auth, *active, *version); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatalf("missing scheduler: %v", err)
			}
			callbacks := w.SchedulerCallbacks()
			ConfigureBotScheduler(nil, nil, callbacks)
			if w.schedulerReady.Load() {
				t.Fatal("nil executor marked ready")
			}
			executor := &scheduler.Executor{}
			ConfigureBotScheduler(executor, nil, callbacks)
			if executor.BotTrigger == nil || !w.schedulerReady.Load() {
				t.Fatal("scheduler installation missing")
			}
			// Production scheduling leaves ModelOptions at its zero value. Exercise
			// the real owner/repository/home/model readiness path, not a prewrapped
			// budget model that would hide missing output normalization.
			for _, tc := range []struct {
				name    string
				options provider.BudgetLLMOptions
			}{
				{name: "production-default-output"},
				{name: "explicit-provider-native-output", options: provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: false}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					original := w.config.ModelOptions
					w.config.ModelOptions = tc.options
					defer func() { w.config.ModelOptions = original }()
					if err := w.activationReady(auth, *active, *version); err != nil {
						t.Fatalf("configured activation readiness: %v", err)
					}
					candidate := *version
					candidate.Version = active.Version + 1
					if err := w.scheduleCandidateReady(auth, *active, candidate); err != nil {
						t.Fatalf("configured schedule readiness: %v", err)
					}
					options := botModelBudgetOptions(llm, tc.options)
					if options.MaxOutputTokens <= 0 {
						t.Fatal("readiness output bound must remain finite and positive")
					}
					if tc.options.MaxOutputTokens > 0 && (options.MaxOutputTokens != tc.options.MaxOutputTokens || options.SupportsOutputLimit) {
						t.Fatalf("explicit provider-native output changed: %+v", options)
					}
					// Historic execution caps must not reject readiness, even if
					// they would be invalid for the compatibility budget constructor.
					negative := int64(-1)
					candidate.Budget.MaxRuntimeSeconds = 0
					candidate.Budget.MaxTokens = &negative
					candidate.Budget.MaxToolCalls = &negative
					candidate.Budget.MaxModelCostMicros = &negative
					if err := w.scheduleCandidateReady(auth, *active, candidate); err != nil {
						t.Fatalf("historic execution caps rejected schedule readiness: %v", err)
					}
					if llm.calls != 0 {
						t.Fatal("readiness invoked provider generation")
					}
				})
			}
			if err := w.activationReady(auth, *active, *version); err != nil {
				t.Fatalf("configured scheduler: %v", err)
			}
			w.Stop()
			if err := w.activationReady(auth, *active, *version); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatalf("stopped worker: %v", err)
			}
		})
	}
}

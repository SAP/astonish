package launcher

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"time"
)

type botLayerHomeBackend struct{ homeManagerBackend }

func (b botLayerHomeBackend) BindBotHomeSession(*sandbox.BotHomeBinding, string) error { return nil }

type botLayerHomePool struct {
	homeManagerPool
	acquired     bool
	template     string
	chain        []string
	alias, owner string
}

func (p *botLayerHomePool) SetSessionScope(string, string, string)    {}
func (p *botLayerHomePool) GetOrCreate(string) sandbox.ToolNodeClient { p.acquired = true; return nil }
func (p *botLayerHomePool) GetOrCreateWithTemplate(_ string, tpl string) sandbox.ToolNodeClient {
	p.acquired = true
	p.template = tpl
	return nil
}
func (p *botLayerHomePool) GetOrCreateWithImage(_ string, tpl string, chain []string, _ string) sandbox.ToolNodeClient {
	p.acquired = true
	p.template = tpl
	p.chain = append([]string(nil), chain...)
	return nil
}
func (p *botLayerHomePool) Alias(alias, owner string) { p.alias, p.owner = alias, owner }

func TestBotHomeManagerFirstAcquisitionOrderedLayers(t *testing.T) {
	for _, chain := range [][]string{{"@base"}, {"@base", "platform"}, {"@base", "platform", "team"}, {"@base", "platform", "parent", "team"}} {
		t.Run(chain[len(chain)-1], func(t *testing.T) {
			owner, id, rid, canonical := uuid.New(), uuid.New(), uuid.New(), uuid.New()
			ctx, _ := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
			ctx = store.WithSandboxTemplate(ctx, "team-team")
			ctx = store.WithSandboxLayerChain(ctx, chain)
			home := store.BotHomeBinding{ID: uuid.New(), BotID: id, Scope: store.BotScopeTeam, Backend: "docker", StorageKey: "opaque", Revision: 1}
			lease := store.BotLease{BotID: id, RunID: rid, Fence: 2, WorkerID: "worker", ExpiresAt: time.Now().Add(time.Minute)}
			repo := homeManagerStore{b: store.Bot{ID: id, OwnerID: owner, Scope: store.BotScopeTeam, Home: home, HomeSessionID: canonical}, r: store.BotRun{ID: rid, BotID: id, SessionID: uuid.New(), Status: store.RunRunning, Lease: lease}}
			pool := &botLayerHomePool{}
			backend := botLayerHomeBackend{homeManagerBackend{binding: sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: owner.String(), BotID: id.String()}, Backend: "docker", Ref: "opaque"}}}
			m := &BotHomeManager{Backend: backend, Pool: pool, Bots: repo, resolveBinding: resolveManagerTestBinding}
			resolved := false
			m.ResolveSandbox = func(context.Context, string) (BotSandboxRecipe, error) {
				if pool.acquired {
					t.Fatal("recipe resolved after acquisition")
				}
				resolved = true
				return BotSandboxRecipe{Template: "team-team", LayerChain: chain}, nil
			}
			if err := m.BindRun(ctx, bot.HomeRunBinding{Template: "team-team", Home: home, PhysicalSessionID: repo.r.SessionID, Lease: lease}); err != nil {
				t.Fatal(err)
			}
			if !resolved || !reflect.DeepEqual(pool.chain, chain) || pool.template != "team-team" {
				t.Fatalf("first acquisition discarded recipe: template=%q chain=%v want %v", pool.template, pool.chain, chain)
			}
			failure := errors.New("strict template outage")
			pool.acquired = false
			m.ResolveSandbox = func(context.Context, string) (BotSandboxRecipe, error) { return BotSandboxRecipe{}, failure }
			if err := m.BindRun(ctx, bot.HomeRunBinding{Template: "team-team", Home: home, PhysicalSessionID: repo.r.SessionID, Lease: lease}); !errors.Is(err, failure) || pool.acquired {
				t.Fatalf("outage allocated client: %v", err)
			}
			if pool.owner != canonical.String() || pool.alias != repo.r.SessionID.String() {
				t.Fatal("canonical Home alias changed")
			}
		})
	}
}

type botRecipeTemplateStore struct {
	store.SandboxTemplateStore
	chain []string
}

func (s botRecipeTemplateStore) GetBaseTopLayerID(context.Context) (string, error) {
	return s.chain[1], nil
}
func (s botRecipeTemplateStore) GetBySlug(_ context.Context, scope store.SandboxTemplateScope, owner, slug string) (*store.SandboxTemplate, error) {
	if scope == store.SandboxTemplateScopeGlobal && slug == "base" {
		return &store.SandboxTemplate{ID: "base"}, nil
	}
	return nil, nil
}
func TestBotSharedRuntimeFirstAcquisitionOrderedLayers(t *testing.T) {
	f := newBotFactoryFixture(t)
	f.services.Settings = studioLayerSettings{template: "ignored-viewer"}
	res, err := f.constructWorker(t)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Cleanup()
	wired := botFactoryModelForTest(t, res.Agent.LLM)
	backend := &productionCapabilityBackend{}
	pool := &studioLayerPool{productionCapabilityPool: productionCapabilityPool{backend: backend, client: &emailRecordingClient{backend: backend}}}
	chain := []string{"@base", "platform"}
	safe := &BotChatSafeResources{ChatConfig: &config.AppConfig{}, SandboxTemplates: botRecipeTemplateStore{chain: chain}, Catalog: &ChatCatalogResources{Backend: backend, Pool: pool}, WorkspaceDir: "/isolated"}
	in := &botChatDependencies{scope: &BotChatScope{Services: f.services, Sessions: f.sessions}, safe: safe, binding: wired.binding, llm: wired, contextWindow: 8192}
	runtime, err := newBotScopedChatRuntime(f.ctx, &ChatFactoryConfig{}, in)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Cleanup()
	if !pool.acquired || !reflect.DeepEqual(pool.chain, chain) || pool.template != "@base" {
		t.Fatalf("shared first acquisition: template=%q chain=%v", pool.template, pool.chain)
	}
}

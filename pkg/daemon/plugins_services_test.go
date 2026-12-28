package daemon

import (
	"context"
	"log"
	"testing"

	"github.com/SAP/astonish/pkg/scheduler"
	"github.com/SAP/astonish/pkg/store"
)

func newPluginServicesScheduler(t *testing.T) (*MultiTenantScheduler, store.OrgDataStore, store.TeamDataStore, store.PersonalDataStore, string) {
	t.Helper()
	backend, userID := setupChannelResolverFixture(t, "plugorg", "plugteam", "telegram", "tg-plugins")
	orgStore, err := backend.ForOrg("plugorg")
	if err != nil {
		t.Fatalf("ForOrg: %v", err)
	}
	teamStore := orgStore.ForTeam("plugteam")
	if teamStore == nil {
		t.Fatal("ForTeam: unavailable")
	}
	personalStore := orgStore.ForUser(userID)
	if personalStore == nil {
		t.Fatal("ForUser: unavailable")
	}
	mts := NewMultiTenantScheduler(backend, &scheduler.Executor{}, nil, log.Default())
	return mts, orgStore, teamStore, personalStore, userID
}

func TestPersonalExecContextHasPluginStores(t *testing.T) {
	mts, orgStore, teamStore, personalStore, userID := newPluginServicesScheduler(t)
	ctx := context.Background()

	for name, ts := range map[string]store.TeamDataStore{"with team": teamStore, "without team": nil} {
		t.Run(name, func(t *testing.T) {
			execCtx := mts.buildPersonalExecContext(ctx, orgStore, ts, personalStore, userID)
			svc := store.FromContext(execCtx)
			if svc == nil {
				t.Fatal("personal exec context has no Services")
			}
			if svc.PlatformPlugins == nil {
				t.Error("PlatformPlugins is nil")
			}
			if svc.OrgPlugins == nil {
				t.Error("OrgPlugins is nil")
			}
			if svc.OrgPluginOverrides == nil {
				t.Error("OrgPluginOverrides is nil")
			}
			if svc.PlatformPluginOAuthClients == nil {
				t.Error("PlatformPluginOAuthClients is nil")
			}
			if svc.OrgPluginOAuthClients == nil {
				t.Error("OrgPluginOAuthClients is nil")
			}
			if svc.PluginEnablements == nil {
				t.Fatal("PluginEnablements is nil")
			}
			// The enablement store is bound to the job owner.
			if err := svc.PluginEnablements.Save(ctx, &store.PluginEnablement{
				PluginKey: "a@m", Scope: store.PluginScopePlatform, Enabled: true,
			}); err != nil {
				t.Fatalf("Save: %v", err)
			}
			got, err := personalStore.(store.PersonalPluginProvider).PluginEnablements().Get(ctx, "a@m")
			if err != nil || got == nil || !got.Enabled {
				t.Fatalf("owner enablement = %+v, %v; want enabled", got, err)
			}
		})
	}

	// Channel runtimes of a linked user get the same stores.
	resolver := &channelPlatformResolver{backend: mts.backend}
	chCtx, _, _, err := resolver.ResolveChannelUser(ctx, "telegram", "tg-plugins")
	if err != nil {
		t.Fatalf("ResolveChannelUser: %v", err)
	}
	svc := store.FromContext(chCtx)
	if svc == nil || svc.PlatformPlugins == nil || svc.OrgPlugins == nil ||
		svc.OrgPluginOverrides == nil || svc.PluginEnablements == nil ||
		svc.PlatformPluginOAuthClients == nil || svc.OrgPluginOAuthClients == nil {
		t.Fatalf("channel Services missing plugin stores: %+v", svc)
	}
}

func TestTeamExecContextHasNoPluginEnablements(t *testing.T) {
	mts, orgStore, teamStore, _, _ := newPluginServicesScheduler(t)
	execCtx := mts.buildTeamExecContext(context.Background(), orgStore, teamStore)
	if svc := store.FromContext(execCtx); svc != nil && svc.PluginEnablements != nil {
		t.Fatal("team exec context must not carry per-user plugin enablements")
	}
}

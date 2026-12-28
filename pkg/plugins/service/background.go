package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/SAP/astonish/pkg/store"
)

// BackgroundSyncInitialDelay is the wait before the first background sync.
var BackgroundSyncInitialDelay = 2 * time.Minute

// StartBackgroundSync runs SyncAll after BackgroundSyncInitialDelay and then
// every interval until ctx is done.
func StartBackgroundSync(ctx context.Context, backend store.PlatformBackend, syncer *Syncer, interval time.Duration) {
	if backend == nil || syncer == nil {
		return
	}
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	go func() {
		t := time.NewTimer(BackgroundSyncInitialDelay)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			SyncAll(ctx, backend, syncer)
			t.Reset(interval)
		}
	}()
}

// PlatformToken resolves the GitHub token of a platform marketplace.
func PlatformToken(backend store.PlatformBackend, mp *store.PluginMarketplace) string {
	if backend == nil || mp == nil || mp.TokenSecret == "" {
		return ""
	}
	if get := backend.SecretGetter(); get != nil {
		return get(mp.TokenSecret)
	}
	return ""
}

// SyncAll syncs every enabled platform marketplace, then every enabled org
// marketplace of every organization. Errors are logged; SyncMarketplace
// persists them to last_error.
func SyncAll(ctx context.Context, backend store.PlatformBackend, syncer *Syncer) {
	if plat := store.PlatformPluginsFrom(backend); plat != nil {
		syncCatalog(ctx, plat, syncer, store.PluginScopePlatform, "", func(mp *store.PluginMarketplace) string {
			return PlatformToken(backend, mp)
		})
	}
	orgs, err := backend.Organizations().List(ctx)
	if err != nil {
		slog.Warn("plugins: background sync: list organizations", "error", err)
		return
	}
	for _, org := range orgs {
		if ctx.Err() != nil {
			return
		}
		ods, err := backend.ForOrg(org.Slug)
		if err != nil {
			slog.Warn("plugins: background sync: open org", "org", org.Slug, "error", err)
			continue
		}
		cat, _ := store.OrgPluginStoresFrom(ods)
		if cat == nil {
			continue
		}
		syncCatalog(ctx, cat, syncer, store.PluginScopeOrg, org.Slug, nil)
	}
}

func syncCatalog(ctx context.Context, cat store.PluginCatalogStore, syncer *Syncer, scope store.PluginScope, tenant string, token func(*store.PluginMarketplace) string) {
	mps, err := cat.ListMarketplaces(ctx)
	if err != nil {
		slog.Warn("plugins: background sync: list marketplaces", "scope", scope, "tenant", tenant, "error", err)
		return
	}
	for i := range mps {
		mp := mps[i]
		if !mp.Enabled {
			continue
		}
		opts := SyncOptions{Scope: scope, Tenant: tenant}
		if token != nil {
			opts.Token = token(&mp)
		}
		sctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		res, err := syncer.SyncMarketplace(sctx, cat, &mp, opts)
		cancel()
		if err != nil {
			slog.Warn("plugins: background sync failed", "scope", scope, "tenant", tenant, "marketplace", mp.Name, "error", err)
			continue
		}
		slog.Info("plugins: background sync", "scope", scope, "tenant", tenant, "marketplace", mp.Name,
			"sha", res.SHA, "added", res.Added, "updated", res.Updated, "pending", res.PendingReview, "removed", res.Removed, "invalid", res.Invalid)
	}
}

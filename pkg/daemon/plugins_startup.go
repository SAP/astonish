package daemon

import (
	"context"
	"time"

	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/store"
)

// pluginBackgroundSyncInterval is the period of the plugin marketplace sync.
const pluginBackgroundSyncInterval = 24 * time.Hour

// seedPluginBuiltins inserts the built-in plugin marketplaces (disabled)
// into the platform catalog. Backends without a plugin catalog are skipped.
func seedPluginBuiltins(ctx context.Context, backend any) error {
	cat := store.PlatformPluginsFrom(backend)
	if cat == nil {
		return nil
	}
	return service.SeedBuiltins(ctx, cat)
}

// startPluginBackgroundSync starts the daily marketplace sync for backend.
func startPluginBackgroundSync(ctx context.Context, backend store.PlatformBackend, logger interface{ Printf(string, ...any) }) {
	if backend == nil || store.PlatformPluginsFrom(backend) == nil {
		return
	}
	service.StartBackgroundSync(ctx, backend, service.NewSyncer(), pluginBackgroundSyncInterval)
	if logger != nil {
		logger.Printf("Plugins: background marketplace sync every %s", pluginBackgroundSyncInterval)
	}
}

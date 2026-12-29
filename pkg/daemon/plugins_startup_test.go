package daemon

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

func TestPluginBuiltinsSeededDisabled(t *testing.T) {
	tmp := t.TempDir()
	ctx := context.Background()
	_, es, err := entstore.NewPlatformServices(ctx, entstore.Config{
		DSN:     "file:" + filepath.Join(tmp, "platform.db"),
		DataDir: tmp,
	})
	if err != nil {
		t.Fatalf("NewPlatformServices: %v", err)
	}
	t.Cleanup(func() { es.Close() })
	if err := es.MigrateAllSchemas(ctx); err != nil {
		t.Fatalf("MigrateAllSchemas: %v", err)
	}

	if err := seedPluginBuiltins(ctx, es); err != nil {
		t.Fatalf("seed: %v", err)
	}
	cat := store.PlatformPluginsFrom(es)
	if cat == nil {
		t.Fatal("entstore does not provide a platform plugin catalog")
	}
	mps, err := cat.ListMarketplaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, b := range service.BuiltinMarketplaces() {
		want[b.Name] = true
	}
	if len(mps) != len(want) {
		t.Fatalf("marketplaces = %d, want %d", len(mps), len(want))
	}
	for _, m := range mps {
		if !want[m.Name] || !m.Builtin || m.Enabled {
			t.Errorf("%s: builtin=%v enabled=%v; want builtin, disabled", m.Name, m.Builtin, m.Enabled)
		}
	}

	// Idempotent: an admin's enablement survives a restart (re-seed).
	m, _ := cat.GetMarketplace(ctx, "openai-curated")
	m.Enabled = true
	if err := cat.SaveMarketplace(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := seedPluginBuiltins(ctx, es); err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	m, _ = cat.GetMarketplace(ctx, "openai-curated")
	if m == nil || !m.Enabled {
		t.Fatalf("re-seed modified existing row: %+v", m)
	}
	if mps, _ = cat.ListMarketplaces(ctx); len(mps) != len(want) {
		t.Fatalf("re-seed duplicated rows: %d", len(mps))
	}

	// Backends without a plugin catalog are skipped.
	if err := seedPluginBuiltins(ctx, struct{}{}); err != nil {
		t.Fatalf("seed on non-provider: %v", err)
	}
}

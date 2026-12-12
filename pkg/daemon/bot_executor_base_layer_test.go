package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// configureExecutorDockerBaseLayer selects an already-installed configured-base
// delta in the isolated fixture database only. It never writes layer contents or
// changes the template selected by the Bot; an unset selection preserves @base.
func configureExecutorDockerBaseLayer(ctx context.Context, db store.PlatformBackend, layers, layerID string) error {
	if layerID == "" {
		return nil
	}
	if !filepath.IsAbs(layers) || filepath.Clean(layers) != layers || len(layerID) != 64 || strings.Trim(layerID, "0123456789abcdef") != "" {
		return fmt.Errorf("ASTONISH_BOT_HOME_TEST_BASE_LAYER requires a SHA-256 layer ID and exact absolute layers path")
	}
	path := filepath.Join(layers, layerID)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return fmt.Errorf("configured base layer must exist at exact path %q: %v", path, err)
	}
	if info, err := os.Stat(filepath.Join(path, "rootfs")); err != nil || !info.IsDir() {
		return fmt.Errorf("configured base layer rootfs directory required at %q: %v", path, err)
	}
	parent := sandbox.BaseTemplateID
	if err := db.SandboxLayers().PutLayer(ctx, &store.SandboxLayer{LayerID: layerID, ParentLayer: &parent, CephFSPath: path, RefCount: 1}); err != nil {
		return fmt.Errorf("register fixture configured base layer: %w", err)
	}
	if err := db.SandboxTemplates().SetBaseConfig(ctx, layerID, nil, ""); err != nil {
		return fmt.Errorf("select fixture configured base layer: %w", err)
	}
	return nil
}

func TestExecutorDockerBaseLayerSelection(t *testing.T) {
	if err := configureExecutorDockerBaseLayer(t.Context(), nil, "", ""); err != nil {
		t.Fatalf("unset selection changed default: %v", err)
	}
	layers, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 64)
	for _, tc := range []struct{ name, layers, id string }{
		{"relative", "relative", id},
		{"traversal", layers, "../" + id},
		{"invalid hash", layers, strings.Repeat("z", 64)},
		{"missing", layers, id},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := configureExecutorDockerBaseLayer(t.Context(), nil, tc.layers, tc.id); err == nil {
				t.Fatal("invalid selection accepted")
			}
		})
	}
	path := filepath.Join(layers, id)
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}
	if err := configureExecutorDockerBaseLayer(t.Context(), nil, layers, id); err == nil {
		t.Fatal("missing rootfs accepted")
	}
	if err := os.Mkdir(filepath.Join(path, "rootfs"), 0755); err != nil {
		t.Fatal(err)
	}
	db, _ := setupChannelResolverFixture(t, "base-selection", "team", "telegram", "base-selection")
	before, err := db.SandboxTemplates().GetBaseTopLayerID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := configureExecutorDockerBaseLayer(t.Context(), db, layers, ""); err != nil {
		t.Fatal(err)
	}
	unchanged, err := db.SandboxTemplates().GetBaseTopLayerID(t.Context())
	if err != nil || unchanged != before {
		t.Fatalf("default changed: %q => %q: %v", before, unchanged, err)
	}
	if err := configureExecutorDockerBaseLayer(t.Context(), db, layers, id); err != nil {
		t.Fatal(err)
	}
	got, err := db.SandboxTemplates().GetBaseTopLayerID(t.Context())
	if err != nil || got != id {
		t.Fatalf("selected top layer = %q: %v", got, err)
	}
	layer, err := db.SandboxLayers().GetLayer(t.Context(), id)
	if err != nil || layer == nil || layer.CephFSPath != path || layer.ParentLayer == nil || *layer.ParentLayer != sandbox.BaseTemplateID {
		t.Fatalf("registered layer = %+v: %v", layer, err)
	}
}

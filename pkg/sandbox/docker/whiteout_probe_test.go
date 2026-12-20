package docker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
)

func stubWhiteoutProbe(t *testing.T, err error) *int {
	t.Helper()
	calls := 0
	orig := probeWhiteout
	probeWhiteout = func(string) error { calls++; return err }
	t.Cleanup(func() { probeWhiteout = orig })
	return &calls
}

func TestApplyDefaultsSandboxDirEnv(t *testing.T) {
	t.Setenv(EnvSandboxDir, "/x/astonish")
	c := Config{}
	c.applyDefaults()
	if c.LayersDir != "/x/astonish/layers" || c.UppersDir != "/x/astonish/uppers" {
		t.Fatalf("absolute env: %q %q", c.LayersDir, c.UppersDir)
	}

	c = Config{LayersDir: "/explicit/layers"}
	c.applyDefaults()
	if c.LayersDir != "/explicit/layers" || c.UppersDir != "/x/astonish/uppers" {
		t.Fatalf("explicit wins: %q %q", c.LayersDir, c.UppersDir)
	}

	t.Setenv(EnvSandboxDir, "relative/dir")
	c = Config{}
	c.applyDefaults()
	if strings.HasPrefix(c.LayersDir, "relative") || strings.Contains(c.LayersDir, "relative/dir") {
		t.Fatalf("relative env must be ignored: %q", c.LayersDir)
	}

	t.Setenv(EnvSandboxDir, "")
	c = Config{}
	c.applyDefaults()
	if cfg, err := os.UserConfigDir(); err == nil && c.LayersDir != filepath.Join(cfg, "astonish", "sandbox", "layers") {
		t.Fatalf("default unchanged: %q", c.LayersDir)
	}
}

func TestWhiteoutProbeRealDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "layers")
	if err := probeWhiteout(dir); err != nil {
		t.Fatalf("probe on a regular dir: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("probe left files: %v", entries)
	}
}

func TestCheckLayersWhiteoutsFailsNamed(t *testing.T) {
	calls := stubWhiteoutProbe(t, syscall.EINVAL)
	db := &DockerBackend{cfg: Config{LayersDir: "/sandbox-overlay/layers"}}
	err := db.checkLayersWhiteouts()
	if err == nil {
		t.Fatal("want error")
	}
	for _, want := range []string{".wh.", "/sandbox-overlay/layers", "ASTONISH_SANDBOX_DIR", "/astonish/session-data/astonish"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("message missing %q: %v", want, err)
		}
	}
	_ = db.checkLayersWhiteouts()
	if *calls != 1 {
		t.Fatalf("probe must be cached, called %d times", *calls)
	}
}

// Seed, build and snapshot stop before any docker invocation when the
// layers dir cannot hold whiteouts.
func TestBuildTemplateStopsOnWhiteoutProbe(t *testing.T) {
	stubWhiteoutProbe(t, syscall.EINVAL)
	script, log := fakeRuntime(t, "exit 0")
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: script, LayersDir: t.TempDir(), UppersDir: t.TempDir()}}
	ctx := context.Background()

	if _, err := db.BuildTemplate(ctx, sandbox.TemplateBuildSpec{TemplateID: "t", Steps: []string{"true"}}); err == nil || !strings.Contains(err.Error(), EnvSandboxDir) {
		t.Fatalf("BuildTemplate: %v", err)
	}
	if err := db.SeedBaseLayerFromImage(ctx); err == nil || !strings.Contains(err.Error(), EnvSandboxDir) {
		t.Fatalf("SeedBaseLayerFromImage: %v", err)
	}
	if _, err := db.SnapshotSession(ctx, "s", sandbox.SnapshotOptions{}); err == nil || !strings.Contains(err.Error(), EnvSandboxDir) {
		t.Fatalf("SnapshotSession: %v", err)
	}
	if raw, _ := os.ReadFile(log); len(raw) != 0 { // #nosec G304 -- test temp file
		t.Fatalf("docker must not be invoked, got:\n%s", raw)
	}
}

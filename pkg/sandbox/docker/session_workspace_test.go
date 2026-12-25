package docker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
)

func TestSessionReadinessManagedUsesExactSupervisorNotWorkload(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	boot := uuid.New()
	hello, _ := json.Marshal(sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameOK, BootID: boot})
	binary := writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
 [ "$1" = exec ] && [ "$2" = "$PHYSICAL" ] && [ "$3" = /usr/local/bin/astonish-host ] && [ "$4" = run-supervisor ] && [ "$5" = hello ] || exit 1
 printf '%s\n' "$HELLO"`)
	t.Setenv("DOCKER_TEST_LOG", log)
	t.Setenv("PHYSICAL", strings.Repeat("a", 64))
	t.Setenv("HELLO", string(hello))
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: binary}}
	id := uuid.NewString()
	r := &dockerComputeRun{physicalID: strings.Repeat("a", 64), boot: boot}
	dockerComputeRuns.Store(sessionEnvKey{db, id}, r)
	t.Cleanup(func() { dockerComputeRuns.Delete(sessionEnvKey{db, id}) })
	if !db.overlayReady(t.Context(), id) {
		t.Fatal("protected readiness requires no workload dispatch token")
	}
	r.boot = uuid.New()
	if db.overlayReady(t.Context(), id) {
		t.Fatal("different supervisor boot accepted")
	}
	r.boot = boot
	r.destroyed = true
	if db.overlayReady(t.Context(), id) {
		t.Fatal("destroyed compute accepted")
	}
}

func TestSessionReadinessLegacyKeepsOverlayWrapper(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	binary := writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
 [ "$1" = exec ] && [ "$2" = -i ] && [ "$4" = /usr/local/bin/astonish-shell ] && [ "$5" = /bin/sh ] || exit 1
 exit "${PROBE_EXIT:-0}"`)
	t.Setenv("DOCKER_TEST_LOG", log)
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: binary, UppersDir: t.TempDir()}}
	if !db.overlayReady(t.Context(), "legacy") {
		t.Fatal("released overlay wrapper no longer works")
	}
	t.Setenv("PROBE_EXIT", "1")
	if db.overlayReady(t.Context(), "legacy") {
		t.Fatal("failed overlay wrapper accepted as ready")
	}
}

func TestSessionWorkspaceTemplateCapturesUpperNotManagedFiles(t *testing.T) {
	root := t.TempDir()
	upper := filepath.Join(root, "upper")
	public := filepath.Join(root, "public")
	for _, dir := range []string{upper, public} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(upper, "installed.txt"), []byte("package"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "managed.txt"), []byte("private-to-session"), 0644); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "log")
	binary := writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
 [ "$1" = exec ] && [ "$3" = tar ] && [ "$5" = -C ] && [ "$6" = /var/astonish/overlay/upper ] || exit 1
 exec tar -C "$CAPTURE_UPPER" -cf - .`)
	t.Setenv("DOCKER_TEST_LOG", log)
	t.Setenv("CAPTURE_UPPER", upper)
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: binary, LayersDir: filepath.Join(root, "layers")}}
	artifact, err := db.SaveSessionAsTemplate(t.Context(), "session")
	if err != nil {
		t.Fatal(err)
	}
	captured := filepath.Join(db.cfg.LayersDir, artifact.LayerID, "rootfs")
	if _, err := os.Stat(filepath.Join(captured, "installed.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(captured, "managed.txt")); !os.IsNotExist(err) {
		t.Fatal("managed bytes captured")
	}
}

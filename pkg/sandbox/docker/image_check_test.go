package docker

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/version"
)

func imageCheckBackend(t *testing.T, script string) (*DockerBackend, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "log")
	binary := writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
`+script)
	t.Setenv("DOCKER_TEST_LOG", log)
	return &DockerBackend{networkRegistry: map[string]bool{}, cfg: Config{ContainerRuntimePath: binary, LayersDir: t.TempDir(), UppersDir: t.TempDir(), SandboxImage: sandbox.SandboxImageRepository + ":latest"}}, log
}

func TestCheckLaunchImageMissingFailsWithFixAndNeverPulls(t *testing.T) {
	db, log := imageCheckBackend(t, `[ "$1" = image ] && { echo 'Error: No such image: x' >&2; exit 1; }; exit 0`)
	err := db.checkLaunchImage(t.Context(), db.cfg.SandboxImage, true)
	var ie *sandbox.SandboxImageError
	if !errors.As(err, &ie) || !errors.Is(err, sandbox.ErrSandboxImageUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "not available locally") || !strings.Contains(err.Error(), "make docker-sandbox-base") {
		t.Fatalf("message lacks reason/fix: %v", err)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "pull") {
		t.Fatalf("launch check pulled:\n%s", b)
	}
}

func TestCheckLaunchImageRejectsPreSupervisorImageForManagedCompute(t *testing.T) {
	db, _ := imageCheckBackend(t, `[ "$1" = image ] && { echo '{"org.opencontainers.image.title":"astonish-sandbox-base"}'; exit 0; }; exit 0`)
	err := db.checkLaunchImage(t.Context(), db.cfg.SandboxImage, true)
	if !errors.Is(err, sandbox.ErrSandboxImageUnavailable) || !strings.Contains(err.Error(), "outdated") {
		t.Fatalf("stale image accepted for managed compute: %v", err)
	}
	// Legacy (unmanaged) launches only need the image to exist.
	if err := db.checkLaunchImage(t.Context(), db.cfg.SandboxImage, false); err != nil {
		t.Fatalf("unmanaged launch refused: %v", err)
	}
}

func TestCheckLaunchImageAcceptsSupervisorImage(t *testing.T) {
	db, _ := imageCheckBackend(t, `[ "$1" = image ] && { echo '{"`+sandbox.SandboxImageSupervisorLabel+`":"1"}'; exit 0; }; exit 0`)
	if err := db.checkLaunchImage(t.Context(), db.cfg.SandboxImage, true); err != nil {
		t.Fatal(err)
	}
}

func TestDockerRunArgsNeverPull(t *testing.T) {
	db := &DockerBackend{cfg: Config{LayersDir: "/l", UppersDir: "/u", SandboxImage: "img"}}
	args := db.dockerRunArgs(sandbox.SessionSpec{SessionID: "s1"}, "astonish-session-s1", "@base", "/u/s1")
	found := false
	for _, a := range args {
		if a == "--pull=never" {
			found = true
		}
	}
	if !found {
		t.Fatalf("session launch may pull: %v", args)
	}
	assertWrapperSafeCLI(t, args, "img")
}

func TestSeedBaseLayerRefusesToPullFloatingTag(t *testing.T) {
	db, log := imageCheckBackend(t, `[ "$1" = image ] && { echo 'Error: No such image' >&2; exit 1; }; exit 0`)
	err := db.SeedBaseLayerFromImage(t.Context())
	if !errors.Is(err, sandbox.ErrSandboxImageUnavailable) {
		t.Fatalf("seed err = %v", err)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "pull") {
		t.Fatalf("seed pulled a floating tag:\n%s", b)
	}
}

func TestSeedBaseLayerUsesLocalImageWithoutPull(t *testing.T) {
	db, log := imageCheckBackend(t, `case "$1" in image) echo sha256:abc; exit 0;; export) exit 0;; esac; exit 0`)
	_ = db.SeedBaseLayerFromImage(t.Context())
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "pull ") {
		t.Fatalf("seed pulled although the image is local:\n%s", b)
	}
}

func withReleaseVersion(t *testing.T, v string) {
	t.Helper()
	saved := version.Version
	t.Cleanup(func() { version.Version = saved })
	version.Version = v
}

// After an install or upgrade the release-pinned image is pulled on first
// use; the launch itself still never pulls.
func TestCheckLaunchImagePullsReleaseImage(t *testing.T) {
	withReleaseVersion(t, "v9.9.9")
	state := filepath.Join(t.TempDir(), "pulled")
	db, log := imageCheckBackend(t, `case "$1" in
image) [ -f '`+state+`' ] && { echo '{"`+sandbox.SandboxImageSupervisorLabel+`":"1"}'; exit 0; }; echo 'Error: No such image: x' >&2; exit 1;;
pull) touch '`+state+`'; exit 0;;
esac; exit 0`)
	db.cfg.SandboxImage = sandbox.SandboxImageRepository + ":v9.9.9"
	if err := db.checkLaunchImage(t.Context(), db.cfg.SandboxImage, true); err != nil {
		t.Fatalf("release image not pulled: %v", err)
	}
	b, _ := os.ReadFile(log)
	if strings.Count(string(b), "pull "+db.cfg.SandboxImage) != 1 {
		t.Fatalf("want exactly one pull of the release image:\n%s", b)
	}
}

func TestCheckLaunchImageReleasePullFailureNamesFix(t *testing.T) {
	withReleaseVersion(t, "v9.9.9")
	db, _ := imageCheckBackend(t, `case "$1" in
image) echo 'Error: No such image: x' >&2; exit 1;;
pull) echo 'network unreachable' >&2; exit 1;;
esac; exit 0`)
	db.cfg.SandboxImage = sandbox.SandboxImageRepository + ":v9.9.9"
	err := db.checkLaunchImage(t.Context(), db.cfg.SandboxImage, true)
	if !errors.Is(err, sandbox.ErrSandboxImageUnavailable) || !strings.Contains(err.Error(), "could not be pulled") || !strings.Contains(err.Error(), "docker pull") {
		t.Fatalf("err = %v", err)
	}
}

// A different tag than this release's (an older release, :latest, custom)
// is never pulled at launch.
func TestCheckLaunchImageNeverPullsOtherTags(t *testing.T) {
	withReleaseVersion(t, "v9.9.9")
	db, log := imageCheckBackend(t, `[ "$1" = image ] && { echo 'Error: No such image: x' >&2; exit 1; }; exit 0`)
	for _, img := range []string{sandbox.SandboxImageRepository + ":v9.9.8", sandbox.SandboxImageRepository + ":latest", "example.com/custom:v9.9.9"} {
		if err := db.checkLaunchImage(t.Context(), img, true); !errors.Is(err, sandbox.ErrSandboxImageUnavailable) {
			t.Fatalf("%s: err = %v", img, err)
		}
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "pull") {
		t.Fatalf("pulled a non-release tag:\n%s", b)
	}
}

package sandbox

import (
	"errors"
	"fmt"
	"strings"

	"github.com/SAP/astonish/pkg/version"
)

// SandboxImageRepository is the published sandbox-base image repository.
const SandboxImageRepository = "ghcr.io/sap/astonish-sandbox-base"

// SandboxImageSupervisorLabel marks sandbox images whose entrypoint starts the
// protected run supervisor that managed compute (Chat turns, Bots) waits for.
// docker/sandbox-base/Dockerfile sets it; images built FROM it inherit it.
const SandboxImageSupervisorLabel = "io.astonish.sandbox.supervisor"

// ErrSandboxImageUnavailable means the configured sandbox image is missing
// locally or does not match this daemon. Sessions never pull or substitute an
// image at launch; the operator rebuilds or pulls the exact image.
var ErrSandboxImageUnavailable = errors.New("sandbox image unavailable")

// SandboxImageError explains which image is unusable and how to fix it.
type SandboxImageError struct {
	Image  string
	Reason string
	Fix    string
}

func (e *SandboxImageError) Error() string {
	msg := fmt.Sprintf("sandbox image %s %s", e.Image, e.Reason)
	if e.Fix != "" {
		msg += "; " + e.Fix
	}
	return msg
}

func (e *SandboxImageError) Is(target error) bool { return target == ErrSandboxImageUnavailable }

// ReleaseVersion returns the daemon's release tag (e.g. "v3.10.0") or ""
// for development builds.
func ReleaseVersion() string {
	v := strings.TrimSpace(version.GetVersion())
	if v == "" || v == "dev" || !strings.HasPrefix(v, "v") {
		return ""
	}
	return v
}

// DefaultSandboxImage is the sandbox image a daemon uses when none is
// configured: the image published with this exact release, never a floating
// tag. Development builds use the locally built image
// (`make docker-sandbox-base` tags it :latest and :dev); it is never pulled.
func DefaultSandboxImage() string {
	if v := ReleaseVersion(); v != "" {
		return SandboxImageRepository + ":" + v
	}
	return SandboxImageRepository + ":latest"
}

// SandboxImageFix is the operator action that provides the default image.
func SandboxImageFix(image string) string {
	if v := ReleaseVersion(); v != "" && image == SandboxImageRepository+":"+v {
		return "run `docker pull " + image + "` (or `astonish sandbox init`)"
	}
	if image == SandboxImageRepository+":latest" || image == SandboxImageRepository+":dev" {
		return "build it from this checkout with `make docker-sandbox-base`"
	}
	return "build or pull exactly that image, or set ASTONISH_SANDBOX_IMAGE / sandbox.docker.sandbox_image"
}

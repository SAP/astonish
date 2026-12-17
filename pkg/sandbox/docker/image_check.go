package docker

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/SAP/astonish/pkg/sandbox"
)

// checkLaunchImage fails fast, with the fix, when the session image is not
// present locally or (for managed compute) predates the protected run
// supervisor. Launches never pull, so without this a missing image would be
// a Docker error and a stale one a 30s supervisor-readiness timeout.
func (db *DockerBackend) checkLaunchImage(ctx context.Context, image string, managed bool) error {
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "image", "inspect", "--format", "{{json .Config.Labels}}", image)
	if err != nil {
		if isDockerNotFoundError(err) || strings.Contains(strings.ToLower(err.Error()), "no such image") {
			return &sandbox.SandboxImageError{Image: image, Reason: "is not available locally (sessions never pull images)", Fix: sandbox.SandboxImageFix(image)}
		}
		return err
	}
	if !managed {
		return nil
	}
	var labels map[string]string
	_ = json.Unmarshal([]byte(strings.TrimSpace(string(out))), &labels)
	if labels[sandbox.SandboxImageSupervisorLabel] == "" {
		return &sandbox.SandboxImageError{Image: image, Reason: "is outdated: it does not start the protected run supervisor this Astonish version requires", Fix: sandbox.SandboxImageFix(image)}
	}
	return nil
}

// localImagePresent reports whether image exists in the local image store.
func (db *DockerBackend) localImagePresent(ctx context.Context, image string) bool {
	_, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "image", "inspect", "--format", "{{.Id}}", image)
	return err == nil
}

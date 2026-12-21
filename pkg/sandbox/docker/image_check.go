package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
)

// checkLaunchImage fails fast, with the fix, when the session image is not
// present locally or (for managed compute) predates the protected run
// supervisor. The container itself always runs with --pull=never. A missing
// image is pulled here only when it is the image pinned to this release
// (ghcr.io/sap/astonish-sandbox-base:<version>), so an upgrade works without
// a manual pull while floating or custom tags are never fetched or replaced.
func (db *DockerBackend) checkLaunchImage(ctx context.Context, image string, managed bool) error {
	out, err := db.inspectLaunchImage(ctx, image)
	if err != nil && isImageNotFound(err) && sandboxImagePullable(image) {
		// The image published with this exact release is the one image a
		// launch may fetch: it cannot substitute a different version.
		if perr := db.pullReleaseImage(ctx, image); perr != nil {
			return &sandbox.SandboxImageError{Image: image, Reason: "is not available locally and could not be pulled (" + strings.TrimSpace(perr.Error()) + ")", Fix: sandbox.SandboxImageFix(image)}
		}
		out, err = db.inspectLaunchImage(ctx, image)
	}
	if err != nil {
		if isImageNotFound(err) {
			return &sandbox.SandboxImageError{Image: image, Reason: "is not available locally (sessions pull only the image of this release)", Fix: sandbox.SandboxImageFix(image)}
		}
		return err
	}
	if !managed {
		return nil
	}
	var labels map[string]string
	if raw := strings.TrimSpace(string(out)); raw != "" && raw != "null" {
		if err := json.Unmarshal([]byte(raw), &labels); err != nil {
			return fmt.Errorf("sandbox/docker: cannot read labels of sandbox image %s: %w", image, err)
		}
	}
	if labels[sandbox.SandboxImageSupervisorLabel] == "" {
		return &sandbox.SandboxImageError{Image: image, Reason: "is outdated: it does not start the protected run supervisor this Astonish version requires", Fix: sandbox.SandboxImageFix(image)}
	}
	return nil
}

// isImageNotFound recognizes a missing image across Docker
// ("No such image"), Podman ("image not known") and generic not-found errors.
func isImageNotFound(err error) bool {
	msg := strings.ToLower(err.Error())
	return isDockerNotFoundError(err) || strings.Contains(msg, "no such image") || strings.Contains(msg, "image not known")
}

// localImagePresent reports whether image exists in the local image store.
func (db *DockerBackend) localImagePresent(ctx context.Context, image string) bool {
	_, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "image", "inspect", "--format", "{{.Id}}", image)
	return err == nil
}

func (db *DockerBackend) inspectLaunchImage(ctx context.Context, image string) ([]byte, error) {
	return runDocker(ctx, db.cfg.ContainerRuntimePath, "image", "inspect", "--format", "{{json .Config.Labels}}", image)
}

// releaseImagePullTimeout bounds one pull of the release image (~1 GB
// compressed). The pull runs detached from the session start that triggered
// it, so a waiter giving up does not abort a pull others still need.
const releaseImagePullTimeout = 30 * time.Minute

var (
	releaseImagePullMu sync.Mutex
	releaseImagePulls  = map[string]*releaseImagePull{}
)

type releaseImagePull struct {
	done chan struct{}
	err  error
}

// pullReleaseImage pulls image (already checked by sandboxImagePullable),
// sharing one pull between concurrent session starts.
func (db *DockerBackend) pullReleaseImage(ctx context.Context, image string) error {
	releaseImagePullMu.Lock()
	p, ok := releaseImagePulls[image]
	if !ok {
		p = &releaseImagePull{done: make(chan struct{})}
		releaseImagePulls[image] = p
		go func() {
			pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseImagePullTimeout)
			defer cancel()
			slog.Info("sandbox/docker: pulling the sandbox image of this release (first use after install or upgrade)", "image", image)
			if _, err := runDocker(pctx, db.cfg.ContainerRuntimePath, "pull", image); err != nil {
				p.err = fmt.Errorf("docker pull %s: %w", image, err)
				slog.Warn("sandbox/docker: pull sandbox image failed", "image", image, "error", err)
			} else {
				slog.Info("sandbox/docker: sandbox image pulled", "image", image)
			}
			releaseImagePullMu.Lock()
			delete(releaseImagePulls, image)
			releaseImagePullMu.Unlock()
			close(p.done)
		}()
	}
	releaseImagePullMu.Unlock()
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
		return fmt.Errorf("still pulling %s (about 1 GB on first use); try again shortly: %w", image, ctx.Err())
	}
}

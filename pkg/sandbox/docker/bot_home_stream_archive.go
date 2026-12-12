package docker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/SAP/astonish/pkg/sandbox"
)

var _ sandbox.BotHomeStreamArchiveBackend = (*DockerBackend)(nil)

// Run the callback exactly once and do not let a barrier swallow operation errors.
func archiveBarrier(ctx context.Context, b *sandbox.BotHomeBinding, barrier sandbox.BotHomeArchiveBarrier, op func(context.Context) error) error {
	if barrier == nil || validateBotHomeReference(b) != nil {
		return sandbox.ErrBotHomeUnsupported
	}
	var mu sync.Mutex
	closed := false
	calls := 0
	var operationErr error
	err := barrier(ctx, b.Clone(), func(c context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return errors.New("archive barrier callback escaped scope")
		}
		calls++
		if calls != 1 {
			operationErr = errors.Join(operationErr, errors.New("archive barrier repeated operation"))
			return operationErr
		}
		if c == nil {
			operationErr = errors.New("archive barrier context missing")
			return operationErr
		}
		if e := ctx.Err(); e != nil {
			operationErr = e
			return e
		}
		operationErr = errors.Join(op(c), c.Err())
		return operationErr
	})
	mu.Lock()
	defer mu.Unlock()
	closed = true
	if calls != 1 {
		return errors.Join(err, operationErr, errors.New("archive barrier must execute exactly once"))
	}
	return errors.Join(err, operationErr, ctx.Err())
}
func (db *DockerBackend) archiveDetached(ctx context.Context, b *sandbox.BotHomeBinding, own string) error {
	return db.archiveAttachments(ctx, b, own, "")
}

// archiveStoppedTarget is called only with archive admission held. It pins an
// explicitly bound session and its persisted recipe, not merely familiar labels.
// StartSession takes the same admission lock before resuming stopped compute.
func (db *DockerBackend) archiveStoppedTarget(ctx context.Context, b *sandbox.BotHomeBinding) (string, error) {
	value, ok := db.botFileSessions.Load(*b)
	if !ok {
		return "", nil
	}
	id := value.(string)
	raw, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{json .}}", containerName(id))
	if err != nil {
		if isDockerNotFoundError(err) {
			return "", nil
		}
		return "", err
	}
	meta, err := db.readSessionMetadata(id)
	if err != nil {
		return "", err
	}
	if meta == nil || !meta.BotHome.Equal(b) {
		return "", errors.New("archive session recipe mismatch")
	}
	var target struct {
		ID    string `json:"Id"`
		State struct {
			Status                      string
			Running, Paused, Restarting bool
		}
		Config struct{ Labels map[string]string }
	}
	if json.Unmarshal(raw, &target) != nil || target.ID == "" || target.State.Status != "exited" || target.State.Running || target.State.Paused || target.State.Restarting || target.Config.Labels["astonish.session_id"] != id {
		return "", errors.New("archive requires stopped trusted session")
	}
	if err := db.validateBotFileMount(ctx, id, b); err != nil {
		return "", err
	}
	return target.ID, nil
}

// A pinned stopped attachment is permitted only for export under admission.
// Restore and standalone detached checks keep the stricter empty-target rule.
func (db *DockerBackend) archiveAttachments(ctx context.Context, b *sandbox.BotHomeBinding, own, stopped string) error {
	for _, volume := range []string{b.Ref, workspaceVolume(b)} {
		raw, e := runDocker(ctx, db.cfg.ContainerRuntimePath, "ps", "-a", "--format={{.Names}}", "--filter=volume="+volume)
		if e != nil {
			return e
		}
		for _, name := range strings.Fields(string(raw)) {
			if name != own {
				if volume == workspaceVolume(b) && strings.HasPrefix(name, "astonish-home-admission-") && db.validateAdmissionHelper(ctx, b, name, true) == nil {
					continue
				}
				if stopped != "" {
					if bound, ok := db.botFileSessions.Load(*b); ok && name == containerName(bound.(string)) {
						current, err := db.archiveStoppedTarget(ctx, b)
						if err != nil || current != stopped {
							return errors.Join(err, errors.New("archive stopped target changed"))
						}
						continue
					}
				}
				return errors.New("archive requires detached Home and private storage")
			}
		}
	}
	return nil
}

func (db *DockerBackend) ExportBotHomeArchive(ctx context.Context, h *sandbox.BotHomeBinding, out io.Writer, barrier sandbox.BotHomeArchiveBarrier) (*sandbox.BotHomeArchiveManifest, error) {
	return db.botStorage.ExportArchive(ctx, h, out, barrier)
}
func (db *DockerBackend) RestoreBotHomeArchive(ctx context.Context, h *sandbox.BotHomeBinding, m *sandbox.BotHomeArchiveManifest, in io.Reader, barrier sandbox.BotHomeArchiveBarrier) error {
	return db.botStorage.RestoreArchive(ctx, h, m, in, barrier)
}

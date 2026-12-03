package docker

import (
	"context"
	"fmt"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"strings"
)

func (db *DockerBackend) validateExecutorIdentity(i store.BotExecutorIdentity) error {
	if _, err := sandbox.BotExecutorHome(i.Reservation); err != nil {
		return err
	}
	if i.Backend != string(sandbox.BackendKindDocker) || i.DeploymentLocator != db.executorDeployment() || i.ResourceName != containerName(i.Reservation.CanonicalSessionID) || len(i.ResourceID) != 64 || strings.Trim(i.ResourceID, "0123456789abcdef") != "" {
		return store.ErrBotConflict
	}
	return nil
}

// ID absence is proof for this object even if its canonical name was replaced.
func (db *DockerBackend) VerifyBotRunExecutor(ctx context.Context, i store.BotExecutorIdentity) error {
	if err := db.validateExecutorIdentity(i); err != nil {
		return err
	}
	_, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", i.ResourceID)
	if err != nil && isDockerNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("sandbox/docker: executor still exists")
}

func (db *DockerBackend) RevokeBotRunExecutor(ctx context.Context, i store.BotExecutorIdentity) error {
	if err := db.validateExecutorIdentity(i); err != nil {
		return err
	}
	unlock, err := db.lockSession(ctx, i.Reservation.CanonicalSessionID)
	if err != nil {
		return err
	}
	defer unlock()
	_, err = runDocker(ctx, db.cfg.ContainerRuntimePath, "container", "rm", "--force", i.ResourceID)
	if err != nil && !isDockerNotFoundError(err) {
		return err
	}
	return db.VerifyBotRunExecutor(ctx, i)
}

// VerifySessionDestroyed requires Docker's explicit not-found response. Neither
// a missing registry row nor an unknown/stopped container state proves teardown.
func (db *DockerBackend) VerifySessionDestroyed(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return fmt.Errorf("sandbox/docker: session required")
	}
	_, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", containerName(sessionID))
	if err != nil && isDockerNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("sandbox/docker: session still exists")
}

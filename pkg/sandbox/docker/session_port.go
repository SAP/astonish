package docker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os/exec"
	"strconv"
	"strings"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
)

var (
	_ sandbox.SessionPortDialer     = (*DockerBackend)(nil)
	_ sandbox.SessionServiceBackend = (*DockerBackend)(nil)
)

// managedPhysical returns the verified physical container and supervisor boot
// of a managed session. Unmanaged sessions report ErrComputeContainmentUnsupported
// so callers keep their legacy path; a torn-down incarnation is refused.
func (db *DockerBackend) managedPhysical(ctx context.Context, id string) (string, uuid.UUID, error) {
	r := db.computeRun(id)
	if r == nil {
		return "", uuid.Nil, sandbox.ErrComputeContainmentUnsupported
	}
	r.mu.Lock()
	physical, boot, gone := r.physicalID, r.boot, r.destroyed || r.stopped
	r.mu.Unlock()
	if gone || physical == "" || boot == uuid.Nil {
		return "", uuid.Nil, errors.New("sandbox/docker: managed compute is not running")
	}
	if err := db.verifyComputePhysical(ctx, &dockerComputeRun{physicalID: physical}); err != nil {
		return "", uuid.Nil, err
	}
	return physical, boot, nil
}

// DialSessionPortTrusted connects to 127.0.0.1:port inside a managed session
// through the immutable outer binary. It needs no run token, so the shared
// browser view and exposed ports work between turns.
func (db *DockerBackend) DialSessionPortTrusted(ctx context.Context, id string, port int) (net.Conn, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("sandbox/docker: invalid port %d", port)
	}
	physical, _, err := db.managedPhysical(ctx, id)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, db.cfg.ContainerRuntimePath, "exec", "-i", physical, supervisorBinary, "run-supervisor", "port-relay", "--port="+strconv.Itoa(port))
	// Relay diagnostics must never enter the byte stream: a dial error
	// parsed as HTTP is exactly the corruption this relay replaces.
	stream, err := newExecStream(ctx, cmd, &relayStderr{id: id, port: port}, false)
	if err != nil {
		return nil, err
	}
	return sandbox.NewExecStreamConn(stream, id, port), nil
}

// relayStderr logs port-relay diagnostics (bounded) instead of streaming them.
type relayStderr struct {
	id   string
	port int
	n    int
}

func (w *relayStderr) Write(p []byte) (int, error) {
	if w.n < 4096 {
		if msg := strings.TrimSpace(string(p)); msg != "" {
			slog.Warn("session port relay", "component", "sandbox", "session", w.id, "port", w.port, "message", msg)
		}
		w.n += len(p)
	}
	return len(p), nil
}

func (db *DockerBackend) sessionServiceArgs(physical string, boot uuid.UUID, op string, svc sandbox.SessionServiceID, vp sandbox.Viewport) []string {
	return []string{"exec", physical, supervisorBinary, "run-supervisor", op, "--socket", supervisorSocket, "--boot-id", boot.String(), "--service=" + string(svc), "--width", strconv.Itoa(vp.W), "--height", strconv.Itoa(vp.H)}
}

// StartSessionService starts the fixed session service (the browser) in the
// supervisor's session cgroup. It outlives run termination.
func (db *DockerBackend) StartSessionService(ctx context.Context, id string, svc sandbox.SessionServiceID, vp sandbox.Viewport) error {
	physical, boot, err := db.managedPhysical(ctx, id)
	if err != nil {
		return err
	}
	_, err = runDocker(ctx, db.cfg.ContainerRuntimePath, db.sessionServiceArgs(physical, boot, sandbox.RunSupervisorServiceStart, svc, vp)...)
	return err
}

// StopSessionService kills the session service and joins it.
func (db *DockerBackend) StopSessionService(ctx context.Context, id string, svc sandbox.SessionServiceID) error {
	physical, boot, err := db.managedPhysical(ctx, id)
	if err != nil {
		return err
	}
	_, err = runDocker(ctx, db.cfg.ContainerRuntimePath, db.sessionServiceArgs(physical, boot, sandbox.RunSupervisorServiceStop, svc, sandbox.Viewport{})...)
	return err
}

// SessionServiceStatus reports whether the session service is running.
func (db *DockerBackend) SessionServiceStatus(ctx context.Context, id string, svc sandbox.SessionServiceID) (sandbox.SessionServiceState, error) {
	physical, boot, err := db.managedPhysical(ctx, id)
	if err != nil {
		return "", err
	}
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, db.sessionServiceArgs(physical, boot, sandbox.RunSupervisorServiceStatus, svc, sandbox.Viewport{})...)
	if err != nil {
		return "", err
	}
	return parseSessionServiceState(string(out))
}

func parseSessionServiceState(out string) (sandbox.SessionServiceState, error) {
	switch s := sandbox.SessionServiceState(strings.TrimSpace(out)); s {
	case sandbox.SessionServiceRunning, sandbox.SessionServiceStopped:
		return s, nil
	default:
		return "", fmt.Errorf("sandbox: unexpected session service state %q", strings.TrimSpace(out))
	}
}

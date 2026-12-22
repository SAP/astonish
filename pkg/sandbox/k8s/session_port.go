package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/SAP/astonish/pkg/sandbox"
	"k8s.io/client-go/tools/remotecommand"
)

var (
	_ sandbox.SessionPortDialer     = (*K8sBackend)(nil)
	_ sandbox.SessionServiceBackend = (*K8sBackend)(nil)
)

const trustedHostBinary = "/usr/local/bin/astonish-host"

// managedPod returns the exact live pod of a managed session. Unmanaged
// sessions report ErrComputeContainmentUnsupported for the legacy path.
func (b *K8sBackend) managedPod(ctx context.Context, id string) (*k8sComputeRun, string, error) {
	r := b.computeRun(id)
	if r == nil {
		return nil, "", sandbox.ErrComputeContainmentUnsupported
	}
	if r.removed {
		return nil, "", errors.New("sandbox/k8s: managed compute is not running")
	}
	p, err := b.exactComputePod(ctx, r)
	if err != nil {
		return nil, "", err
	}
	return r, p.Name, nil
}

// DialSessionPortTrusted connects to 127.0.0.1:port in the exact managed pod
// through the immutable outer binary (no chroot, no overlay binary, no run
// token). Callers authorize the port.
func (b *K8sBackend) DialSessionPortTrusted(ctx context.Context, id string, port int) (net.Conn, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("sandbox/k8s: invalid port %d", port)
	}
	_, pod, err := b.managedPod(ctx, id)
	if err != nil {
		return nil, err
	}
	stream, err := b.execStreamInPod(ctx, pod, []string{trustedHostBinary, "run-supervisor", "port-relay", "--port=" + strconv.Itoa(port)})
	if err != nil {
		return nil, err
	}
	return sandbox.NewExecStreamConn(stream, id, port), nil
}

func sessionServiceCommand(r *k8sComputeRun, op string, svc sandbox.SessionServiceID, vp sandbox.Viewport) []string {
	return []string{trustedHostBinary, "run-supervisor", op, "--boot-id=" + r.boot.String(), "--service=" + string(svc), "--width=" + strconv.Itoa(vp.W), "--height=" + strconv.Itoa(vp.H)}
}

func (b *K8sBackend) sessionServiceExec(ctx context.Context, id, op string, svc sandbox.SessionServiceID, vp sandbox.Viewport) (string, error) {
	r, pod, err := b.managedPod(ctx, id)
	if err != nil {
		return "", err
	}
	res, err := b.execInPod(context.WithValue(ctx, computeRunDispatchKey{}, true), pod, sandbox.ExecSpec{Command: sessionServiceCommand(r, op, svc, vp)})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("sandbox/k8s: supervisor %s rejected: %s", op, strings.TrimSpace(string(res.Stderr)))
	}
	return string(res.Stdout), nil
}

// StartSessionService starts the fixed browser session service. Unmanaged
// sessions (Code Cloud) have no run supervisor: the browser runs detached
// in the overlay, as on Docker.
func (b *K8sBackend) StartSessionService(ctx context.Context, id string, svc sandbox.SessionServiceID, vp sandbox.Viewport) error {
	if b.computeRun(id) == nil {
		return b.startUnmanagedBrowser(ctx, id, svc, vp)
	}
	_, err := b.sessionServiceExec(ctx, id, sandbox.RunSupervisorServiceStart, svc, vp)
	return err
}

// StopSessionService kills and joins the session service.
func (b *K8sBackend) StopSessionService(ctx context.Context, id string, svc sandbox.SessionServiceID) error {
	if b.computeRun(id) == nil {
		return b.stopUnmanagedBrowser(ctx, id, svc)
	}
	_, err := b.sessionServiceExec(ctx, id, sandbox.RunSupervisorServiceStop, svc, sandbox.Viewport{})
	return err
}

// SessionServiceStatus reports whether the session service is running.
func (b *K8sBackend) SessionServiceStatus(ctx context.Context, id string, svc sandbox.SessionServiceID) (sandbox.SessionServiceState, error) {
	if b.computeRun(id) == nil {
		return b.unmanagedBrowserStatus(ctx, id, svc)
	}
	out, err := b.sessionServiceExec(ctx, id, sandbox.RunSupervisorServiceStatus, svc, sandbox.Viewport{})
	if err != nil {
		return "", err
	}
	switch s := sandbox.SessionServiceState(strings.TrimSpace(out)); s {
	case sandbox.SessionServiceRunning, sandbox.SessionServiceStopped:
		return s, nil
	default:
		return "", fmt.Errorf("sandbox/k8s: unexpected session service state %q", strings.TrimSpace(out))
	}
}

// execStreamInPod streams a fixed trusted argv in the pod's outer container
// (not chrooted into the overlay), without a run scope.
func (b *K8sBackend) execStreamInPod(ctx context.Context, pod string, argv []string) (sandbox.ExecStream, error) {
	method, u, err := b.buildExecURL(pod, argv, false, true, true, false)
	if err != nil {
		return nil, err
	}
	execr, err := b.execExecutorFactory(b.restConfig, method, u)
	if err != nil {
		return nil, err
	}
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	streamCtx, cancel := context.WithCancel(ctx)
	stream := &k8sExecStream{stdinW: stdinW, stdoutR: stdoutR, cancel: cancel, done: make(chan struct{}), resizeCh: make(chan remotecommand.TerminalSize, 4)}
	stopDone := make(chan struct{})
	stopPipes := context.AfterFunc(streamCtx, func() {
		defer close(stopDone)
		_ = stdinR.CloseWithError(streamCtx.Err())
		_ = stdoutW.CloseWithError(streamCtx.Err())
	})
	go func() {
		defer close(stream.done)
		defer cancel()
		defer func() {
			if !stopPipes() {
				<-stopDone
			}
		}()
		defer stdoutW.Close()
		defer stdinR.Close()
		err := execr.StreamWithContext(streamCtx, remotecommand.StreamOptions{Stdin: stdinR, Stdout: stdoutW, Tty: false})
		code, decodeErr := decodeExitError(err)
		stream.mu.Lock()
		stream.exitCode, stream.exitErr = code, decodeErr
		stream.mu.Unlock()
	}()
	return stream, nil
}

func (b *K8sBackend) unmanagedBrowserExec(ctx context.Context, id, script string) (string, int, error) {
	if b.computeRun(id) != nil {
		return "", -1, errors.New("sandbox/k8s: managed session")
	}
	state, err := b.SessionState(ctx, id)
	if err != nil {
		return "", -1, err
	}
	if state != sandbox.SessionStateRunning {
		return "", -1, fmt.Errorf("sandbox/k8s: session %s is %s", id, state)
	}
	res, err := b.Exec(ctx, id, sandbox.ExecSpec{Command: []string{"sh", "-c", script}})
	if err != nil {
		return "", -1, err
	}
	return string(res.Stdout) + string(res.Stderr), res.ExitCode, nil
}

func (b *K8sBackend) startUnmanagedBrowser(ctx context.Context, id string, svc sandbox.SessionServiceID, vp sandbox.Viewport) error {
	if svc != sandbox.SessionServiceBrowser {
		return fmt.Errorf("sandbox/k8s: unknown session service %q", svc)
	}
	out, code, err := b.unmanagedBrowserExec(ctx, id, sandbox.UnmanagedBrowserStartScript(vp))
	if err != nil {
		return fmt.Errorf("sandbox/k8s: start browser: %w", err)
	}
	if code != 0 || !strings.Contains(out, sandbox.UnmanagedBrowserReadyMarker) {
		return fmt.Errorf("sandbox/k8s: start browser (exit %d): %s", code, truncate(out, 2048))
	}
	return nil
}

func (b *K8sBackend) stopUnmanagedBrowser(ctx context.Context, id string, svc sandbox.SessionServiceID) error {
	if svc != sandbox.SessionServiceBrowser {
		return fmt.Errorf("sandbox/k8s: unknown session service %q", svc)
	}
	if state, err := b.SessionState(ctx, id); err == nil && state != sandbox.SessionStateRunning {
		return nil
	}
	_, _, err := b.unmanagedBrowserExec(ctx, id, sandbox.UnmanagedBrowserStopScript)
	return err
}

func (b *K8sBackend) unmanagedBrowserStatus(ctx context.Context, id string, svc sandbox.SessionServiceID) (sandbox.SessionServiceState, error) {
	if svc != sandbox.SessionServiceBrowser {
		return "", fmt.Errorf("sandbox/k8s: unknown session service %q", svc)
	}
	if state, err := b.SessionState(ctx, id); err == nil && state != sandbox.SessionStateRunning {
		return sandbox.SessionServiceStopped, nil
	}
	out, _, err := b.unmanagedBrowserExec(ctx, id, sandbox.UnmanagedBrowserCountScript)
	if err != nil {
		return "", err
	}
	if n, _ := strconv.Atoi(strings.TrimSpace(out)); n >= 2 {
		return sandbox.SessionServiceRunning, nil
	}
	return sandbox.SessionServiceStopped, nil
}

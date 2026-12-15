//go:build linux

package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/sys/unix"
)

// sessionServiceCgroup is the reserved cgroup name for the browser service.
// Run cgroups are named by epoch number, so they can never collide with it.
const sessionServiceCgroup = "service-browser"

// supervisorService is the single session-scoped process group. It lives in
// its own cgroup next to (never inside) run cgroups, so run termination
// (cgroup.kill on the run) cannot reach it, and it never sees a run grant.
type supervisorService struct {
	path  string
	fd    *os.File
	grant string
	done  chan struct{}
	log   *serviceLog
	pid1  int // trusted namespace worker (host PID); never signalled directly
}

const (
	serviceGraceTimeout = 8 * time.Second
	serviceReadyMarker  = "DONE: browser ready"
	serviceReadyTimeout = 120 * time.Second
	serviceLogLimit     = 1 << 20
)

// serviceScriptOverride replaces the fixed browser script in tests only.
var serviceScriptOverride string

func sessionServiceScript(vp Viewport) string {
	if serviceScriptOverride != "" {
		return serviceScriptOverride
	}
	return BackendBrowserLaunchScript(vp.W, vp.H)
}

func (s *RunSupervisor) validateService(req RunSupervisorRequest) error {
	if req.BootID != s.boot {
		return errors.New("sandbox: stale supervisor boot")
	}
	if req.Service != SessionServiceBrowser {
		return errors.New("sandbox: unknown session service")
	}
	// The service runs only its fixed script; callers supply no authority.
	if len(req.Argv) != 0 || len(req.Env) != 0 || len(req.SecretFiles) != 0 || len(req.AuthorityIDs) != 0 || req.TTY {
		return errors.New("sandbox: session service accepts no command, environment or grant")
	}
	if req.Workdir != "" && req.Workdir != "/" {
		return errors.New("sandbox: session service accepts no working directory")
	}
	if req.Viewport.W < 0 || req.Viewport.H < 0 || req.Viewport.W > 16384 || req.Viewport.H > 16384 {
		return errors.New("sandbox: invalid session service viewport")
	}
	return nil
}

func serviceAlive(svc *supervisorService) bool {
	if svc == nil {
		return false
	}
	select {
	case <-svc.done:
		return false
	default:
		return true
	}
}

// StartService starts the fixed browser service in its own cgroup and returns
// once it reports ready. An already-running service is left as is.
func (s *RunSupervisor) StartService(ctx context.Context, req RunSupervisorRequest) error {
	if err := s.validateService(req); err != nil {
		return err
	}
	s.svcMu.Lock()
	defer s.svcMu.Unlock()
	if serviceAlive(s.service) {
		return nil
	}
	if s.service != nil {
		// A dead service still owns its cgroup; clear it before restarting.
		if err := s.stopServiceLocked(ctx); err != nil {
			return err
		}
	}
	svc, err := s.startServiceLocked(req)
	if err != nil {
		return err
	}
	s.service = svc
	ready, cancel := context.WithTimeout(ctx, serviceReadyTimeout)
	defer cancel()
	if err := svc.log.waitReady(ready, svc.done); err != nil {
		tail := svc.log.tail(2048)
		stopCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		_ = s.stopServiceLocked(stopCtx)
		return fmt.Errorf("sandbox: session browser did not become ready: %w\n%s", err, tail)
	}
	return nil
}

func (s *RunSupervisor) startServiceLocked(req RunSupervisorRequest) (_ *supervisorService, err error) {
	p := filepath.Join(s.config.CgroupRoot, sessionServiceCgroup)
	if err := os.Mkdir(p, 0700); err != nil {
		return nil, fmt.Errorf("%w: create service cgroup: %v", ErrRunSupervisorUnsupported, err)
	}
	svc := &supervisorService{path: p, done: make(chan struct{})}
	defer func() {
		if err != nil {
			if svc.fd != nil {
				svc.fd.Close()
			}
			if svc.grant != "" {
				_ = os.Remove(svc.grant)
			}
			_ = os.Remove(p)
		}
	}()
	if svc.fd, err = os.Open(p); err != nil {
		return nil, err
	}
	if _, err = os.Stat(filepath.Join(p, "cgroup.kill")); err != nil {
		return nil, fmt.Errorf("%w: cgroup.kill required", ErrRunSupervisorUnsupported)
	}
	// An empty, service-private directory stands in for the run grant mount.
	if svc.grant, err = os.MkdirTemp(filepath.Dir(s.config.Socket), "service-"); err != nil {
		return nil, err
	}
	if err = os.Chown(svc.grant, int(s.config.UID), int(s.config.GID)); err != nil {
		return nil, err
	}
	logPath := filepath.Join(filepath.Dir(s.config.Socket), sessionServiceCgroup+".log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	svc.log = newServiceLog(logFile)
	payload, err := json.Marshal(supervisorWorkerPayload{
		Root: s.config.RootFS, UID: s.config.UID, GID: s.config.GID,
		Argv:    []string{"/bin/sh", "-c", sessionServiceScript(req.Viewport)},
		Env:     []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root"},
		Workdir: "/", Grant: svc.grant,
	})
	if err != nil {
		logFile.Close()
		return nil, err
	}
	if err = startServiceWorker(s.config.WorkerBinary, svc, payload); err != nil {
		logFile.Close()
		return nil, err
	}
	return svc, nil
}

// startServiceWorker uses the same isolated worker entry point as runs, with
// atomic cgroup attachment at clone time and no fallback.
func startServiceWorker(binary string, svc *supervisorService, payload []byte) error {
	payloadRead, payloadWrite, err := os.Pipe()
	if err != nil {
		return err
	}
	statusRead, statusWrite, err := os.Pipe()
	if err != nil {
		payloadRead.Close()
		payloadWrite.Close()
		return err
	}
	controlRead, controlWrite, err := os.Pipe()
	if err != nil {
		payloadRead.Close()
		payloadWrite.Close()
		statusRead.Close()
		statusWrite.Close()
		return err
	}
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	cmd := exec.Command(binary, "run-supervisor", runSupervisorWorker)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.Stdin = devNull
	cmd.Stdout = svc.log
	cmd.Stderr = svc.log
	cmd.ExtraFiles = []*os.File{payloadRead, statusWrite, controlRead}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWIPC | unix.CLONE_NEWUTS, UseCgroupFD: true, CgroupFD: int(svc.fd.Fd())}
	err = cmd.Start()
	payloadRead.Close()
	statusWrite.Close()
	controlRead.Close()
	devNull.Close()
	if err != nil {
		payloadWrite.Close()
		statusRead.Close()
		controlWrite.Close()
		return fmt.Errorf("%w: isolated service clone: %v", ErrRunSupervisorUnsupported, err)
	}
	svc.pid1 = cmd.Process.Pid
	go func() { defer payloadWrite.Close(); _, _ = payloadWrite.Write(payload) }()
	// The worker reports the script's exit on the status pipe and then keeps
	// reaping as PID 1. A status report therefore means the service ended.
	exited := make(chan struct{})
	go func() {
		defer statusRead.Close()
		var code int
		if json.NewDecoder(statusRead).Decode(&code) == nil {
			close(exited)
			return
		}
		<-svc.done
	}()
	go func() {
		select {
		case <-exited:
		case <-svc.done:
			return
		}
		// The fixed script ended (it never exits while healthy): kill the
		// namespace so status reports stopped and the next start is clean.
		_ = os.WriteFile(filepath.Join(svc.path, "cgroup.kill"), []byte("1"), 0600)
	}()
	go func() {
		_ = cmd.Wait()
		controlWrite.Close()
		svc.log.close()
		close(svc.done)
	}()
	return nil
}

// StopService kills the service cgroup, joins the worker and removes its
// cgroup and private directory. Stopping a stopped service is a no-op.
func (s *RunSupervisor) StopService(ctx context.Context, req RunSupervisorRequest) error {
	if err := s.validateService(req); err != nil {
		return err
	}
	s.svcMu.Lock()
	defer s.svcMu.Unlock()
	return s.stopServiceLocked(ctx)
}

func (s *RunSupervisor) stopServiceLocked(ctx context.Context) error {
	svc := s.service
	if svc == nil {
		return nil
	}
	// Ask the browser to exit first so Chromium flushes its profile (cookies,
	// logins) to the overlay; cgroup.kill then removes whatever remains.
	gracefulServiceStop(ctx, svc, serviceGraceTimeout)
	if err := os.WriteFile(filepath.Join(svc.path, "cgroup.kill"), []byte("1"), 0600); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	select {
	case <-svc.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		b, err := os.ReadFile(filepath.Join(svc.path, "cgroup.events"))
		if err != nil || cgroupEmpty(b) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	svc.fd.Close()
	if err := os.Remove(svc.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(svc.grant); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.service = nil
	return nil
}

// ServiceStatus reports whether the session service worker is alive.
func (s *RunSupervisor) ServiceStatus(req RunSupervisorRequest) (SessionServiceState, error) {
	if err := s.validateService(req); err != nil {
		return "", err
	}
	s.svcMu.Lock()
	defer s.svcMu.Unlock()
	if serviceAlive(s.service) {
		return SessionServiceRunning, nil
	}
	return SessionServiceStopped, nil
}

// serviceLog keeps a capped log file and signals the readiness marker.
type serviceLog struct {
	mu      sync.Mutex
	file    *os.File
	written int
	recent  []byte
	ready   chan struct{}
	seen    bool
}

func newServiceLog(f *os.File) *serviceLog {
	return &serviceLog{file: f, ready: make(chan struct{})}
}

func (l *serviceLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil && l.written < serviceLogLimit {
		n := min(len(p), serviceLogLimit-l.written)
		_, _ = l.file.Write(p[:n])
		l.written += n
	}
	l.recent = append(l.recent, p...)
	if len(l.recent) > 8192 {
		l.recent = l.recent[len(l.recent)-8192:]
	}
	if !l.seen && bytes.Contains(l.recent, []byte(serviceReadyMarker)) {
		l.seen = true
		close(l.ready)
	}
	return len(p), nil
}

func (l *serviceLog) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
}

func (l *serviceLog) tail(n int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.recent
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return strings.TrimSpace(string(b))
}

func (l *serviceLog) waitReady(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-l.ready:
		return nil
	case <-done:
		select {
		case <-l.ready:
			return nil
		default:
		}
		return errors.New("service exited before ready")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// gracefulServiceStop asks Chromium to exit first, so it flushes its profile
// (cookies, logins) while its display is still up, then the rest of the
// service. The namespace worker is never signalled: its exit would SIGKILL
// the namespace. cgroup.kill afterwards removes anything left.
func gracefulServiceStop(ctx context.Context, svc *supervisorService, grace time.Duration) {
	// Browser.close over the browser's own loopback DevTools port is the
	// orderly shutdown that commits cookies and logins to the profile.
	closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	closeErr := cdpBrowserClose(closeCtx, serviceCDPPort)
	cancel()
	// Only the main browser process: SIGTERM there runs Chromium's orderly
	// shutdown (profile flush). Signalling its renderers/zygote first would
	// look like a crash and skip the flush.
	isBrowser := func(pid int) bool {
		b, err := os.ReadFile(filepath.Join("/proc", fmt.Sprint(pid), "cmdline"))
		if err != nil {
			return false
		}
		cmd := string(b)
		return strings.Contains(cmd, "--remote-debugging-port") && !strings.Contains(cmd, "--type=")
	}
	if closeErr == nil {
		// Let the orderly shutdown finish; signalling now would interrupt it.
		deadline := time.Now().Add(grace)
		for time.Now().Before(deadline) {
			alive := false
			for _, pid := range serviceCgroupPIDs(svc.path) {
				alive = alive || (pid != svc.pid1 && isBrowser(pid))
			}
			if !alive {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	for _, stage := range []func(int) bool{isBrowser, func(int) bool { return true }} {
		signalled := false
		deadline := time.Now().Add(grace)
		for time.Now().Before(deadline) {
			remaining := 0
			for _, pid := range serviceCgroupPIDs(svc.path) {
				if pid == svc.pid1 || !stage(pid) {
					continue
				}
				remaining++
				if !signalled {
					_ = unix.Kill(pid, unix.SIGTERM)
				}
			}
			signalled = true
			if remaining == 0 {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-svc.done:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
}

func serviceCgroupPIDs(path string) []int {
	b, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
	if err != nil {
		return nil
	}
	var pids []int
	for _, f := range strings.Fields(string(b)) {
		var pid int
		if _, err := fmt.Sscan(f, &pid); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids
}

// serviceCDPPort is the browser's internal (loopback) DevTools port.
const serviceCDPPort = 9223

// cdpBrowserClose asks Chromium to shut down cleanly through its loopback
// DevTools endpoint. The supervisor shares the workload's network namespace.
func cdpBrowserClose(ctx context.Context, port int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/json/version", port), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	var version struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&version)
	resp.Body.Close()
	if err != nil {
		return err
	}
	u, err := url.Parse(version.WebSocketDebuggerURL)
	if err != nil || u.Hostname() != "127.0.0.1" {
		return errors.New("sandbox: unexpected DevTools endpoint")
	}
	conn, _, err := (&websocket.Dialer{HandshakeTimeout: 2 * time.Second}).DialContext(ctx, u.String(), nil)
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
		_ = conn.SetWriteDeadline(deadline)
	}
	if err := conn.WriteJSON(map[string]any{"id": 1, "method": "Browser.close"}); err != nil {
		return err
	}
	_, _, _ = conn.ReadMessage()
	return nil
}

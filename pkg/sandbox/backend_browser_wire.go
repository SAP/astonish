package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/store"
)

const (
	backendBrowserCDPPort         = 9222
	backendBrowserInternalCDPPort = 9223
	backendBrowserDefaultVNCPort  = 6901
	backendBrowserKasmDisplay     = "0"
)

func backendKasmVNCConfigYAML(width, height int) string {
	if width <= 0 {
		width = 1920
	}
	if height <= 0 {
		height = 1080
	}
	return fmt.Sprintf(`network:
  protocol: http
  interface: 0.0.0.0
  use_ipv4: true
  use_ipv6: false
  ssl:
    require_ssl: false
    pem_certificate: /home/browser/.vnc/snakeoil.pem
    pem_key: /home/browser/.vnc/snakeoil.key
desktop:
  allow_resize: false
  resolution:
    width: %d
    height: %d
user_session:
  concurrent_connections_prompt: false
logging:
  log_writer_name: all
  log_dest: logfile
  level: 30
command_line:
  prompt: false
`, width, height)
}

// sessionRuntimeBound reports whether a session record identifies a live
// backend container. Kubernetes/OpenShell persist PodName; Docker persists
// ContainerName (and now also copies it to PodName). Either field is enough:
// CDP is tunneled via Backend.ExecStreaming(sessionID), not the name itself.
func sessionRuntimeBound(rec *store.SandboxSession) bool {
	if rec == nil {
		return false
	}
	return rec.PodName != "" || rec.ContainerName != ""
}

// WireBackendBrowserManager configures mgr so browser tools launch Chromium
// inside a backend-managed session. Used by K8s and Docker backends, where
// Browser Manager callbacks route through Backend.ExecStreaming.
func WireBackendBrowserManager(mgr *browser.Manager, backend Backend, sessReg *SessionRegistry, pool ToolNodePool, touchActivity func(sessionID string)) bool {
	if mgr == nil || backend == nil {
		return false
	}
	switch backend.Kind() {
	case BackendKindK8s, BackendKindDocker:
	default:
		return false
	}

	bcfg := mgr.Config()
	mgr.SandboxEnabled = true
	if pool != nil {
		mgr.ContainerEnsureReadyFunc = func(ctx context.Context, sessionID string) error {
			client := GetPoolClientFromContext(ctx, pool, sessionID)
			if client == nil {
				return fmt.Errorf("no sandbox client for session %q", sessionID)
			}
			return EnsureToolClientReady(ctx, client, sessionID)
		}
	}
	canonicalOwner := func(sessionID string) string {
		if pool != nil {
			return CanonicalSessionID(pool.GetOrCreate(sessionID), sessionID)
		}
		return sessionID
	}
	mgr.ContainerResolveFunc = func(sessionID string) (string, string, error) {
		sessionID = canonicalOwner(sessionID)
		if sessReg != nil {
			rec, err := sessReg.GetSession(sessionID)
			if err != nil || !sessionRuntimeBound(rec) {
				return "", "", fmt.Errorf("no running sandbox for session %q", sessionID)
			}
		}
		// Use the session ID as the tunnel handle. Backend.ExecStreaming needs
		// session IDs, not pod names; the returned IP is only used to build the
		// CDP URL and is tunneled via ContainerDialFunc below.
		return sessionID, "127.0.0.1", nil
	}
	mgr.ContainerStartBrowserFunc = func(sessionID string) (io.Closer, error) {
		return startBackendBrowser(context.Background(), backend, sessionID, bcfg)
	}
	mgr.ContainerDialFunc = func(sessionID string, port int) (net.Conn, error) {
		return dialBackendSessionPort(context.Background(), backend, sessionID, port)
	}
	mgr.ContainerStartRecordingFunc = func(containerName, display, outPath string) (func() error, int, int, error) {
		return startBackendRecording(context.Background(), backend, containerName, display, outPath)
	}
	if IsManagedComputePool(pool) {
		browserViewport := Viewport{W: bcfg.ViewportWidth, H: bcfg.ViewportHeight}
		if _, ok := backend.(SessionServiceBackend); ok {
			// API proxies dial through this backend: Docker managed runs are
			// keyed by backend instance, so a per-request backend cannot see them.
			SetSessionDialBackend(backend)
			mgr.BrowserUseFunc = func(sessionID string) {
				if sb := LookupSessionBrowser(backend, canonicalOwner(sessionID)); sb != nil {
					sb.Touch()
				}
			}
		}
		deny := func() error { return fmt.Errorf("browser requires an admitted Chat run context") }
		mgr.ContainerEnsureReadyFunc = func(ctx context.Context, id string) error { return deny() }
		mgr.ContainerStartBrowserFunc = func(string) (io.Closer, error) { return nil, deny() }
		mgr.ContainerDialFunc = func(string, int) (net.Conn, error) { return nil, deny() }
		mgr.ContainerStartRecordingFunc = func(string, string, string) (func() error, int, int, error) { return nil, 0, 0, deny() }
		mgr.ContainerBindRunFunc = func(ctx context.Context, id string) (func(context.Context) error, error) {
			if ctx == nil {
				return nil, deny()
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			run := newBackendBrowserRun(ctx, id)
			mgr.ContainerEnsureReadyFunc = func(_ context.Context, sessionID string) error {
				return run.check(canonicalOwner(sessionID))
			}
			mgr.ContainerStartBrowserFunc = func(sessionID string) (io.Closer, error) {
				if err := run.begin(sessionID); err != nil {
					return nil, err
				}
				defer run.end()
				// The browser belongs to the session: it is started (or reused)
				// in the supervisor's session service and survives this turn.
				if sb := GetSessionBrowser(backend, canonicalOwner(sessionID), browserViewport, bcfg.IdleTimeout); sb != nil {
					reused := sb.Status().State == SessionBrowserRunning
					restarted, err := sb.Ensure(run.ctx)
					if err == nil {
						if restarted {
							mgr.NoteBrowserRestarted()
						}
						if reused {
							// Keep the tabs a previous turn or the user left open.
							mgr.NoteBrowserReused()
						}
						return sessionBrowserHandle{}, nil
					}
					if !errors.Is(err, ErrComputeContainmentUnsupported) {
						return nil, err
					}
					// Unmanaged sessions (Code Cloud) have no session service:
					// launch Chromium in the overlay like unmanaged pools do.
					ResetSessionBrowser(backend, canonicalOwner(sessionID))
				}
				h, err := startBackendBrowser(run.ctx, backend, sessionID, bcfg)
				if err == nil {
					run.track(h.Close)
				}
				return h, err
			}
			mgr.ContainerDialFunc = func(sessionID string, port int) (net.Conn, error) {
				if err := run.begin(sessionID); err != nil {
					return nil, err
				}
				defer run.end()
				conn, err := dialBackendSessionPort(run.ctx, backend, sessionID, port)
				if err == nil {
					run.track(conn.Close)
				}
				return conn, err
			}
			mgr.ContainerStartRecordingFunc = func(sessionID, display, outPath string) (func() error, int, int, error) {
				if err := run.begin(sessionID); err != nil {
					return nil, 0, 0, err
				}
				defer run.end()
				stop, width, height, err := startBackendRunRecording(run.ctx, backend, sessionID, display, outPath)
				if err == nil {
					run.track(stop)
				}
				return stop, width, height, err
			}
			return run.close, nil
		}
	}
	if touchActivity != nil {
		mgr.ActivityTouchFunc = func(sessionID string) {
			touchActivity(canonicalOwner(sessionID))
		}
	}
	return true
}

type backendBrowserRun struct {
	ctx     context.Context
	cancel  context.CancelFunc
	id      string
	mu      sync.Mutex
	wg      sync.WaitGroup
	sealed  bool
	closers []func() error
	done    chan struct{}
	err     error
}

func newBackendBrowserRun(ctx context.Context, id string) *backendBrowserRun {
	ctx, cancel := context.WithCancel(ctx)
	return &backendBrowserRun{ctx: ctx, cancel: cancel, id: id}
}
func (r *backendBrowserRun) check(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id != r.id {
		return ErrComputeScopeToken
	}
	if r.sealed {
		return ErrComputeScopeSealed
	}
	return r.ctx.Err()
}
func (r *backendBrowserRun) begin(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id != r.id {
		return ErrComputeScopeToken
	}
	if r.sealed {
		return ErrComputeScopeSealed
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	r.wg.Add(1)
	return nil
}
func (r *backendBrowserRun) end() { r.wg.Done() }
func (r *backendBrowserRun) track(close func() error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closers = append(r.closers, close)
}
func (r *backendBrowserRun) close(ctx context.Context) error {
	r.mu.Lock()
	if r.done == nil {
		r.sealed = true
		r.cancel()
		r.done = make(chan struct{})
		go func() {
			r.wg.Wait()
			r.mu.Lock()
			closers := r.closers
			r.mu.Unlock()
			var err error
			for i := len(closers) - 1; i >= 0; i-- {
				err = errors.Join(err, closers[i]())
			}
			r.mu.Lock()
			r.err = err
			close(r.done)
			r.mu.Unlock()
		}()
	}
	done := r.done
	r.mu.Unlock()
	select {
	case <-done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.err
	case <-ctx.Done():
		return fmt.Errorf("browser shutdown not joined: %w", ctx.Err())
	}
}

// GetPoolClientFromContext resolves the sandbox template, layer chain, and
// image from the context (set by chat_handlers.InjectSandbox* methods) and
// calls the appropriate pool method. This mirrors NodeTool.getClientFromContext
// so browser tools (which bypass NodeTool) provision pods with the same overlay
// configuration as container-wrapped tools.
//
// It also mirrors NodeTool.getClientFromContext's SetSessionScope call: the
// org/team slugs from context are recorded on the pool so the container record
// is persisted into the correct tenant schema. This is necessary for
// browser-first turns where no prior NodeTool call has yet scoped the session.
func GetPoolClientFromContext(ctx context.Context, pool ToolNodePool, sessionID string) ToolNodeClient {
	// Record the caller's tenant before the pool creates a client, so the
	// container record lands in the correct org/team schema (same guard as
	// NodeTool.getClientFromContext, line 353).
	orgSlug := store.OrgSlugFromContext(ctx)
	teamSlug := store.TeamSlugFromContext(ctx)
	if orgSlug != "" || teamSlug != "" {
		pool.SetSessionScope(sessionID, orgSlug, teamSlug)
	}
	tpl := store.SandboxTemplateFromContext(ctx)
	chain := store.SandboxLayerChainFromContext(ctx)
	image := store.SandboxImageFromContext(ctx)
	if len(chain) > 0 || image != "" {
		return pool.GetOrCreateWithImage(sessionID, tpl, chain, image)
	}
	if tpl != "" {
		return pool.GetOrCreateWithTemplate(sessionID, tpl)
	}
	// No template override: use the pool's default template, which is set at
	// factory construction time and includes all browser infrastructure (Chromium,
	// KasmVNC, etc.). This ensures browser tools in run_drill get the correct overlay.
	return pool.GetOrCreate(sessionID)
}

func startBackendBrowser(ctx context.Context, backend Backend, sessionID string, cfg browser.BrowserConfig) (io.Closer, error) {
	ctx, cancel := context.WithCancel(ctx)
	launchTimer := time.AfterFunc(120*time.Second, cancel)
	defer launchTimer.Stop()

	width := cfg.ViewportWidth
	if width <= 0 {
		width = 1920
	}
	height := cfg.ViewportHeight
	if height <= 0 {
		height = 1080
	}

	script := buildBackendBrowserLaunchScript(cfg, width, height)
	encoded := base64.StdEncoding.EncodeToString([]byte(script))
	wrapper := fmt.Sprintf("eval \"$(echo %s | base64 -d)\"", encoded)

	var stderr bytes.Buffer
	stream, err := backend.ExecStreaming(ctx, sessionID, ExecStreamSpec{
		Command:        []string{"/usr/local/bin/astonish-shell", "sh", "-c", wrapper},
		SeparateStderr: &stderr,
	})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("backend browser: start in session %s: %w", shortSession(sessionID), err)
	}

	const doneSentinel = "DONE: browser ready"
	buf := make([]byte, 4096)
	var stdout strings.Builder
	for {
		n, readErr := stream.Read(buf)
		if n > 0 {
			_, _ = stdout.Write(buf[:n])
			if strings.Contains(stdout.String(), doneSentinel) {
				return &backendBrowserHandle{stream: stream, cancel: cancel}, nil
			}
		}
		if readErr == nil {
			continue
		}

		if ctx.Err() != nil {
			cancel()
			_ = (&backendBrowserHandle{stream: stream}).Close()
			return nil, fmt.Errorf("backend browser: launch timed out in session %s: %w\nStdout: %s\nStderr: %s", shortSession(sessionID), ctx.Err(), stdout.String(), stderr.String())
		}
		exitCode, waitErr := stream.Wait()
		cancel()
		_ = stream.Close()
		return nil, fmt.Errorf("backend browser: launch failed in session %s: %w (exit code %d, wait error: %v)\nStdout: %s\nStderr: %s", shortSession(sessionID), readErr, exitCode, waitErr, stdout.String(), stderr.String())
	}
}

type backendBrowserHandle struct {
	stream ExecStream
	cancel context.CancelFunc
	once   sync.Once
	err    error
}

func (h *backendBrowserHandle) Close() error {
	h.once.Do(func() {
		if h.cancel != nil {
			h.cancel()
		}
		if h.stream != nil {
			h.err = h.stream.Close()
			_, waitErr := h.stream.Wait()
			h.err = errors.Join(h.err, waitErr)
		}
	})
	return h.err
}

// BackendBrowserLaunchScript is the fixed headed browser launch script used by
// the supervisor session service. It takes only the viewport; no caller-supplied
// command, proxy or environment reaches it.
func BackendBrowserLaunchScript(width, height int) string {
	if width <= 0 {
		width = 1920
	}
	if height <= 0 {
		height = 1080
	}
	return buildBackendBrowserLaunchScript(browser.BrowserConfig{}, width, height)
}

func buildBackendBrowserLaunchScript(cfg browser.BrowserConfig, width, height int) string {
	kasmPort := cfg.KasmVNCPort
	if kasmPort <= 0 {
		kasmPort = backendBrowserDefaultVNCPort
	}

	proxyFlag := ""
	if cfg.Proxy != "" {
		proxyFlag = fmt.Sprintf(" --proxy-server=%s", cfg.Proxy)
	}

	return fmt.Sprintf(`#!/bin/sh
set -e
if ! command -v Xkasmvnc >/dev/null 2>&1; then
  echo "KasmVNC is required; rebuild the sandbox image with browser engine default" >&2
  exit 1
fi
if ! command -v chromium >/dev/null 2>&1; then
  echo "Chromium is not installed; rebuild the sandbox image with browser engine default" >&2
  exit 1
fi

# Apple Silicon Docker VMs advertise ARMv9 HWCAP bits that Chromium cannot execute (SIGILL). The template build installs a mask
# shim; apply it whenever it is present.
if [ -f /usr/lib/hwcap_mask.so ]; then
  export LD_PRELOAD=/usr/lib/hwcap_mask.so${LD_PRELOAD:+:$LD_PRELOAD}
fi

proc_running() {
  for p in /proc/[0-9]*/cmdline; do
    [ -f "$p" ] || continue
    # Only inspect service processes, not shells embedding this script.
    case "$(cat "${p%%/cmdline}/comm" 2>/dev/null)" in
      Xkasmvnc|chromium|chrome|socat) ;;
      *) continue ;;
    esac
    if tr '\0' ' ' < "$p" 2>/dev/null | grep -q "$1"; then
      return 0
    fi
  done
  return 1
}

port_hex() {
  printf '%%04X' "$1"
}

echo "STEP 1: Display" >&2
export XAUTHORITY=/tmp/.Xauthority
touch /tmp/.Xauthority
mkdir -p /tmp/.X11-unix
if ! proc_running 'Xkasmvnc.*:%s'; then
    # A display stopped by idle release or compute loss can leave its lock.
    rm -f /tmp/.X%s-lock /tmp/.X11-unix/X%s
    mkdir -p /tmp/astonish-kasmvnc/.vnc
    cat > /tmp/astonish-kasmvnc/.vnc/kasmvnc.yaml << 'KASMCFG'
%s
KASMCFG
    VNC_LOG=/tmp/kasmvnc_start.log
    HOME=/tmp/astonish-kasmvnc setsid Xkasmvnc :%s \
      -geometry %dx%d \
      -depth 24 \
      -rfbport 5900 \
      -websocketPort %d \
      -httpd /usr/share/kasmvnc/www \
      -nolisten local \
      -auth /tmp/.Xauthority \
      -AlwaysShared \
      -DisableBasicAuth \
      -AcceptSetDesktopSize 0 \
      -SecurityTypes None \
      -interface 0.0.0.0 \
      -publicIP 127.0.0.1 \
      -Log *:stderr:30 \
      >"$VNC_LOG" 2>&1 &
    sleep 1
    if ! proc_running 'Xkasmvnc.*:%s'; then
      echo "KasmVNC failed to start. Log:" >&2
      cat "$VNC_LOG" >&2 2>/dev/null || true
      exit 1
    fi
fi
export DISPLAY=:%s
if ! xdpyinfo -display "$DISPLAY" >/dev/null 2>&1; then
  echo "KasmVNC display is not ready" >&2
  exit 1
fi

echo "STEP 2: Resolve browser" >&2
BROWSER_BIN=$(command -v chromium)

echo "STEP 3: Launch browser (bin=$BROWSER_BIN)" >&2
if ! proc_running 'remote-debugging-port'; then
  # A browser stopped while running leaves profile singleton locks behind.
  rm -f /tmp/chromium/SingletonLock /tmp/chromium/SingletonSocket /tmp/chromium/SingletonCookie
  BROWSER_LOG=/tmp/astonish-browser.log
  setsid "$BROWSER_BIN" \
    --no-sandbox \
    --test-type \
    --disable-gpu \
    --disable-dev-shm-usage \
    --remote-debugging-port=%d \
    --window-size=%d,%d \
    --user-data-dir=/tmp/chromium \
    --disable-background-timer-throttling \
    --disable-backgrounding-occluded-windows \
    --disable-renderer-backgrounding \
    --disable-blink-features=AutomationControlled \
    --no-first-run \
    --no-default-browser-check \
    --noerrdialogs \
    --disable-features=TranslateUI%s \
    about:blank >"$BROWSER_LOG" 2>&1 &
  sleep 2
  if ! proc_running 'remote-debugging-port'; then
    echo "Browser died on startup. Log:" >&2
    cat "$BROWSER_LOG" >&2 2>/dev/null || true
    exit 1
  fi
fi

echo "STEP 4: socat CDP bridge" >&2
if ! proc_running 'socat.*TCP-LISTEN:%d'; then
  setsid socat TCP-LISTEN:%d,fork,bind=0.0.0.0,reuseaddr TCP:127.0.0.1:%d >/tmp/astonish-browser-socat.log 2>&1 &
fi

echo "STEP 5: Verify CDP port" >&2
CDP_HEX=$(port_hex %d)
CDP_READY=0
for i in 1 2 3 4 5 6 7 8 9 10; do
  if grep -qi ":$CDP_HEX " /proc/net/tcp 2>/dev/null || grep -qi ":$CDP_HEX " /proc/net/tcp6 2>/dev/null; then
    CDP_READY=1
    break
  fi
  sleep 0.5
done
if [ "$CDP_READY" = "0" ]; then
  echo "CDP port %d not listening after 5s" >&2
  cat /proc/net/tcp >&2 2>/dev/null || true
  exit 1
fi

echo "DONE: browser ready"
exec sleep infinity
`,
		backendBrowserKasmDisplay,
		backendBrowserKasmDisplay, backendBrowserKasmDisplay,
		backendKasmVNCConfigYAML(width, height),
		backendBrowserKasmDisplay, width, height, kasmPort,
		backendBrowserKasmDisplay, backendBrowserKasmDisplay,
		backendBrowserInternalCDPPort, width, height, proxyFlag,
		backendBrowserCDPPort, backendBrowserCDPPort, backendBrowserInternalCDPPort,
		backendBrowserCDPPort, backendBrowserCDPPort)
}

func dialBackendSessionPort(ctx context.Context, backend Backend, sessionID string, port int) (net.Conn, error) {
	// Managed sessions refuse the in-overlay shell wrapper. Reach their ports
	// through the trusted outer relay, which needs no run token.
	if trusted, ok := backend.(SessionPortDialer); ok {
		conn, err := trusted.DialSessionPortTrusted(ctx, sessionID, port)
		if err == nil {
			return conn, nil
		}
		if !errors.Is(err, ErrComputeContainmentUnsupported) {
			return nil, fmt.Errorf("backend browser: dial session %s:%d: %w", shortSession(sessionID), port, err)
		}
	}
	stream, err := backend.ExecStreaming(ctx, sessionID, ExecStreamSpec{
		Command: []string{"/usr/local/bin/astonish-shell", "sh", "-c", fmt.Sprintf("exec socat STDIO TCP:127.0.0.1:%d", port)},
	})
	if err != nil {
		return nil, fmt.Errorf("backend browser: dial session %s:%d: %w", shortSession(sessionID), port, err)
	}
	return NewExecStreamConn(stream, sessionID, port), nil
}

// NewExecStreamConn exposes a streaming exec relay as a net.Conn to the given
// session port. Close terminates the relay process and joins it.
func NewExecStreamConn(stream ExecStream, sessionID string, port int) net.Conn {
	return &backendExecConn{
		stream: stream,
		closer: &backendBrowserHandle{stream: stream},
		reader: bufio.NewReader(stream),
		local:  backendExecAddr{sessionID: sessionID, port: 0},
		remote: backendExecAddr{sessionID: sessionID, port: port},
	}
}

// backendShellCommand wraps a raw shell command for execution in backend containers.
// On Kubernetes backends (which chroot into /sandbox/rootfs), it wraps through
// /usr/local/bin/astonish-shell to ensure tools like xdpyinfo, ffmpeg, etc.
// are found inside the overlay. On Docker backends, the overlay IS the root
// filesystem, so we use plain sh -c.
// This mirrors the pattern established in backend_mcp_transport.go.
func backendShellCommand(backend Backend, script string) []string {
	if backend != nil && backend.Kind() == BackendKindK8s {
		return []string{"/usr/local/bin/astonish-shell", "sh", "-c", script}
	}
	return []string{"sh", "-c", script}
}

type backendExecConn struct {
	stream ExecStream
	closer *backendBrowserHandle
	reader *bufio.Reader
	local  backendExecAddr
	remote backendExecAddr
}

func (c *backendExecConn) Read(b []byte) (int, error)         { return c.reader.Read(b) }
func (c *backendExecConn) Write(b []byte) (int, error)        { return c.stream.Write(b) }
func (c *backendExecConn) Close() error                       { return c.closer.Close() }
func (c *backendExecConn) LocalAddr() net.Addr                { return c.local }
func (c *backendExecConn) RemoteAddr() net.Addr               { return c.remote }
func (c *backendExecConn) SetDeadline(_ time.Time) error      { return nil }
func (c *backendExecConn) SetReadDeadline(_ time.Time) error  { return nil }
func (c *backendExecConn) SetWriteDeadline(_ time.Time) error { return nil }

type backendExecAddr struct {
	sessionID string
	port      int
}

func (a backendExecAddr) Network() string { return "backend-exec" }
func (a backendExecAddr) String() string {
	return fmt.Sprintf("%s:%d", shortSession(a.sessionID), a.port)
}

const (
	backendRecordingPIDFile = "/tmp/astonish-recording.pid"
	backendRecordingLogFile = "/tmp/astonish-recording.log"
)

// startBackendRecording starts ffmpeg x11grab inside the session container
// using the backend-agnostic Exec interface. It probes the live X display
// size via xdpyinfo, launches ffmpeg in the background, and returns a stop
// function that sends SIGINT and waits for the MP4 to finalize.
//
// containerName in the backend path is actually the sessionID — see
// WireBackendBrowserManager's ContainerResolveFunc for context.
func startBackendRecording(ctx context.Context, backend Backend, sessionID, display, outPath string) (func() error, int, int, error) {
	if backend == nil {
		return nil, 0, 0, fmt.Errorf("backend is nil")
	}
	if sessionID == "" {
		return nil, 0, 0, fmt.Errorf("session ID is required")
	}
	if outPath == "" || !strings.HasPrefix(outPath, "/") {
		return nil, 0, 0, fmt.Errorf("recording outPath must be absolute, got %q", outPath)
	}

	// Probe display size.
	probeResult, err := backend.Exec(ctx, sessionID, ExecSpec{
		Command: backendShellCommand(backend, browser.DisplayProbeShellCommand(display)),
	})
	if err != nil {
		return nil, 0, 0, fmt.Errorf("probe display size: %w", err)
	}
	if probeResult.ExitCode != 0 {
		return nil, 0, 0, fmt.Errorf("probe display size: exit %d: %s", probeResult.ExitCode, strings.TrimSpace(string(probeResult.Stderr)))
	}
	width, height, err := browser.ParseXdpyinfoDimensions(string(probeResult.Stdout))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("probe display size: %w", err)
	}

	// Create output directory.
	dir := filepath.Dir(outPath)
	if _, err := backend.Exec(ctx, sessionID, ExecSpec{
		Command: backendShellCommand(backend, "mkdir -p "+shellQuoteBackend(dir)),
	}); err != nil {
		return nil, 0, 0, fmt.Errorf("mkdir recordings dir: %w", err)
	}

	// Build and launch ffmpeg in the background.
	args := browser.BuildFFmpegX11GrabArgs(display, width, height, outPath)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuoteBackend(a)
	}

	startScript := fmt.Sprintf(`set -e
rm -f %s
DISPLAY=%s %s >%s 2>&1 &
echo $! >%s
sleep 0.4
if ! kill -0 "$(cat %s)" 2>/dev/null; then
  echo "ffmpeg failed to start:" >&2
  cat %s >&2 || true
  exit 1
fi
`,
		shellQuoteBackend(backendRecordingPIDFile),
		shellQuoteBackend(display),
		strings.Join(quoted, " "),
		shellQuoteBackend(backendRecordingLogFile),
		shellQuoteBackend(backendRecordingPIDFile),
		shellQuoteBackend(backendRecordingPIDFile),
		shellQuoteBackend(backendRecordingLogFile),
	)

	startResult, err := backend.Exec(ctx, sessionID, ExecSpec{
		Command: backendShellCommand(backend, startScript),
	})
	if err != nil {
		return nil, 0, 0, fmt.Errorf("start ffmpeg: %w", err)
	}
	if startResult.ExitCode != 0 {
		out := strings.TrimSpace(string(startResult.Stdout) + string(startResult.Stderr))
		return nil, 0, 0, fmt.Errorf("start ffmpeg: exit %d: %s", startResult.ExitCode, out)
	}

	stopFn := func() error {
		stopScript := fmt.Sprintf(`set -e
PIDFILE=%s
OUT=%s
if [ ! -f "$PIDFILE" ]; then
  echo "recording pid file missing" >&2
  exit 1
fi
PID=$(cat "$PIDFILE")
kill -INT "$PID" 2>/dev/null || true
for i in $(seq 1 60); do
  if ! kill -0 "$PID" 2>/dev/null; then
    break
  fi
  sleep 0.5
done
kill -9 "$PID" 2>/dev/null || true
rm -f "$PIDFILE"
if [ ! -s "$OUT" ]; then
  echo "recording file missing or empty: $OUT" >&2
  cat %s >&2 || true
  exit 1
fi
`,
			shellQuoteBackend(backendRecordingPIDFile),
			shellQuoteBackend(outPath),
			shellQuoteBackend(backendRecordingLogFile),
		)

		stopResult, err := backend.Exec(context.Background(), sessionID, ExecSpec{
			Command: backendShellCommand(backend, stopScript),
		})
		if err != nil {
			return fmt.Errorf("stop ffmpeg: %w", err)
		}
		if stopResult.ExitCode != 0 {
			out := strings.TrimSpace(string(stopResult.Stdout) + string(stopResult.Stderr))
			return fmt.Errorf("stop ffmpeg: exit %d: %s", stopResult.ExitCode, out)
		}
		time.Sleep(100 * time.Millisecond)
		return nil
	}

	return stopFn, width, height, nil
}

// startBackendRunRecording owns ffmpeg as a foreground streamed child, rather
// than using the legacy shared PID file. Closing joins the exact capture stream.
func startBackendRunRecording(ctx context.Context, backend Backend, id, display, outPath string) (func() error, int, int, error) {
	if !strings.HasPrefix(outPath, "/") {
		return nil, 0, 0, fmt.Errorf("recording path must be absolute")
	}
	result, err := backend.Exec(ctx, id, ExecSpec{Command: backendShellCommand(backend, browser.DisplayProbeShellCommand(display))})
	if err != nil {
		return nil, 0, 0, err
	}
	if result.ExitCode != 0 {
		return nil, 0, 0, fmt.Errorf("probe display: exit %d", result.ExitCode)
	}
	width, height, err := browser.ParseXdpyinfoDimensions(string(result.Stdout))
	if err != nil {
		return nil, 0, 0, err
	}
	args := browser.BuildFFmpegX11GrabArgs(display, width, height, outPath)
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = shellQuoteBackend(arg)
	}
	script := "set -e; mkdir -p " + shellQuoteBackend(filepath.Dir(outPath)) + "; exec " + strings.Join(quoted, " ")
	stream, err := backend.ExecStreaming(ctx, id, ExecStreamSpec{Command: backendShellCommand(backend, script)})
	if err != nil {
		return nil, 0, 0, err
	}
	handle := &backendBrowserHandle{stream: stream}
	// Drain diagnostic output so capture cannot block on a full transport pipe.
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, stream); close(done) }()
	var once sync.Once
	var closeErr error
	stop := func() error { once.Do(func() { closeErr = handle.Close(); <-done }); return closeErr }
	return stop, width, height, nil
}

// shellQuoteBackend returns a single-quoted shell argument safe for use in
// backend exec scripts. Mirrors the openshell shellQuote helper.
func shellQuoteBackend(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sessionBrowserHandle is the per-turn handle for a session-owned browser.
// Closing it ends nothing: the browser outlives the turn and is released by
// the session browser controller (idle, compute loss or removal).
type sessionBrowserHandle struct{}

func (sessionBrowserHandle) Close() error { return nil }

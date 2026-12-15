package docker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/go-rod/rod/lib/proto"
	"github.com/google/uuid"
)

// liveManagedSession is a real Docker container running the managed run
// supervisor with an admitted run. It skips without Docker, the sandbox image
// or a local browser-capable layer (KasmVNC + Chromium).
type liveManagedSession struct {
	t     *testing.T
	db    *DockerBackend
	id    string
	token sandbox.ComputeRunToken
}

func dockerCLI(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func browserLayerChain(layers string) []string {
	if v := os.Getenv("ASTONISH_TEST_BROWSER_LAYER"); v != "" {
		return []string{sandbox.BaseTemplateID, v}
	}
	entries, _ := os.ReadDir(layers)
	for _, e := range entries {
		if e.Name() == sandbox.BaseTemplateID {
			continue
		}
		bin := filepath.Join(layers, e.Name(), "rootfs", "usr", "bin")
		if _, err := os.Stat(filepath.Join(bin, "Xkasmvnc")); err != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(bin, "chromium")); err != nil {
			continue
		}
		return []string{sandbox.BaseTemplateID, e.Name()}
	}
	return nil
}

func newLiveManagedSession(t *testing.T) *liveManagedSession {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("real Docker required")
	}
	if _, err := dockerCLI("version", "--format", "{{.Server.Version}}"); err != nil {
		t.Skip("Docker daemon unavailable")
	}
	image := os.Getenv("ASTONISH_SANDBOX_IMAGE")
	if image == "" {
		image = "ghcr.io/sap/astonish-sandbox-base:latest"
	}
	if _, err := dockerCLI("image", "inspect", "--format", "{{.Id}}", image); err != nil {
		t.Skipf("sandbox image %s not present locally", image)
	}
	layers := os.Getenv("ASTONISH_BOT_HOME_TEST_LAYERS")
	if layers == "" {
		home, _ := os.UserHomeDir()
		layers = filepath.Join(home, "Library", "Application Support", "astonish", "sandbox", "layers")
	}
	chain := browserLayerChain(layers)
	if chain == nil {
		t.Skipf("no browser-capable layer (Xkasmvnc + chromium) under %s", layers)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", wd) // Docker Desktop cannot bind macOS private temp dirs
	root := t.TempDir()
	st, err := sandbox.NewLocalSessionStore(filepath.Join(root, "registry"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := New(Config{SandboxImage: image, Sessions: sandbox.NewSessionRegistryFromStore(st), LayersDir: layers, UppersDir: filepath.Join(root, "uppers"), OverlayMode: OverlayModeFuse})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	token := dockerRunTokenFixture()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		_ = db.DestroyComputeRun(c, id, token)
		out, _ := dockerCLI("ps", "-aq", "--filter", "label=astonish.session_id="+id)
		for _, cid := range strings.Fields(out) {
			_, _ = dockerCLI("rm", "-fv", cid)
		}
		_, _ = dockerCLI("volume", "rm", "-f", "astonish-session-"+id[:20]+"-overlay")
		_ = db.DestroySession(c, id)
	})
	spec := sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, TemplateID: chain[len(chain)-1], LayerChain: chain}
	if err := db.AcquireComputeRun(ctx, id, spec, token, nil); err != nil {
		t.Fatalf("acquire managed compute: %v", err)
	}
	return &liveManagedSession{t: t, db: db, id: id, token: token}
}

func (s *liveManagedSession) physical() string {
	r := s.db.computeRun(s.id)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.physicalID
}

func (s *liveManagedSession) runExec(command string) {
	s.t.Helper()
	ctx, err := s.db.ComputeRunContext(context.Background(), s.id, s.token)
	if err != nil {
		s.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	res, err := s.db.Exec(ctx, s.id, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", command}})
	if err != nil || res.ExitCode != 0 {
		s.t.Fatalf("run exec %q: %+v %v", command, res, err)
	}
}

// releaseRun terminates the admitted run exactly as turn release does
// (cgroup.kill of the run cgroup), keeping the container.
func (s *liveManagedSession) releaseRun() {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := s.db.TerminateComputeRun(ctx, s.id, s.token); err != nil {
		s.t.Fatalf("terminate run: %v", err)
	}
}

func (s *liveManagedSession) processes() string {
	out, _ := dockerCLI("top", s.physical(), "-eo", "pid,args")
	return out
}

func httpGetVia(t *testing.T, db *DockerBackend, id string, port int) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := db.DialSessionPortTrusted(ctx, id, port)
	if err != nil {
		t.Fatalf("trusted dial %d: %v", port, err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET / HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read HTTP response through relay: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(body)
}

func TestDockerSessionPortRelayManaged(t *testing.T) {
	s := newLiveManagedSession(t)
	s.runExec("mkdir -p /tmp/www && echo relay-ok > /tmp/www/index.html && (setsid busybox httpd -p 127.0.0.1:7777 -h /tmp/www </dev/null >/dev/null 2>&1 &)")
	// The legacy shell wrapper refuses managed sessions; this is the bug.
	if out, _ := dockerCLI("exec", s.physical(), "/usr/local/bin/astonish-shell", "true"); !strings.Contains(out, "legacy wrapper disabled") {
		t.Logf("astonish-shell output: %q", out)
	}
	code, body := httpGetVia(t, s.db, s.id, 7777)
	if code != http.StatusOK || !strings.Contains(body, "relay-ok") {
		t.Fatalf("relay during run: %d %q", code, body)
	}
	if _, err := s.db.DialSessionPortTrusted(context.Background(), s.id, 0); err == nil {
		t.Fatal("port 0 accepted")
	}
	// A run's processes die with the run; the relay itself needs no run.
	s.runExec("true")
	s.releaseRun()
	conn, err := s.db.DialSessionPortTrusted(context.Background(), s.id, 7777)
	if err != nil {
		t.Fatalf("trusted dial after run release: %v", err)
	}
	_ = conn.Close()
	t.Log("port relay reached a loopback listener in the managed container without astonish-shell")
}

func TestDockerSessionServiceLifecycle(t *testing.T) {
	s := newLiveManagedSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := s.db.StartSessionService(ctx, s.id, sandbox.SessionServiceBrowser, sandbox.Viewport{W: 1280, H: 720}); err != nil {
		t.Fatalf("start session browser: %v", err)
	}
	state, err := s.db.SessionServiceStatus(ctx, s.id, sandbox.SessionServiceBrowser)
	if err != nil || state != sandbox.SessionServiceRunning {
		t.Fatalf("status after start: %s %v", state, err)
	}
	procs := s.processes()
	if !strings.Contains(procs, "Xkasmvnc") || !strings.Contains(procs, "chrom") {
		t.Fatalf("browser processes missing after start:\n%s", procs)
	}
	code, body := httpGetVia(t, s.db, s.id, 6901)
	if code != http.StatusOK || !(strings.Contains(body, "KasmVNC") || strings.Contains(strings.ToLower(body), "novnc")) {
		t.Fatalf("KasmVNC page through relay: %d %.200q", code, body)
	}
	s.releaseRun()
	if state, err := s.db.SessionServiceStatus(ctx, s.id, sandbox.SessionServiceBrowser); err != nil || state != sandbox.SessionServiceRunning {
		t.Fatalf("browser did not survive run release: %s %v", state, err)
	}
	if procs := s.processes(); !strings.Contains(procs, "Xkasmvnc") {
		t.Fatalf("run release killed the browser:\n%s", procs)
	}
	if code, _ := httpGetVia(t, s.db, s.id, 6901); code != http.StatusOK {
		t.Fatalf("KasmVNC after run release: %d", code)
	}
	if err := s.db.StopSessionService(ctx, s.id, sandbox.SessionServiceBrowser); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if state, err := s.db.SessionServiceStatus(ctx, s.id, sandbox.SessionServiceBrowser); err != nil || state != sandbox.SessionServiceStopped {
		t.Fatalf("status after stop: %s %v", state, err)
	}
	if procs := s.processes(); strings.Contains(procs, "Xkasmvnc") || strings.Contains(procs, "chromium") {
		t.Fatalf("browser processes remain after stop:\n%s", procs)
	}
}

// turnPool is the smallest managed pool view: the browser manager only needs
// to know dispatch is managed; runs are admitted directly on the backend.
type turnPool struct {
	sandbox.ToolNodePool
	sandbox.ComputeRunPool
}

func (turnPool) GetOrCreate(string) sandbox.ToolNodeClient { return nil }

// nextTurn releases the current run and admits the next epoch, as the Chat
// compute lifecycle does between turns (warm handoff on the same container).
func (s *liveManagedSession) nextTurn() {
	s.t.Helper()
	s.releaseRun()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := s.db.VerifyComputeRunRevoked(ctx, s.id, s.token); err != nil {
		s.t.Fatalf("verify revoked: %v", err)
	}
	prev := s.token
	next := prev
	next.Epoch++
	next.RunID = uuid.New()
	r := s.db.computeRun(s.id)
	r.mu.Lock()
	r.stopped = false
	r.mu.Unlock()
	spec := sandbox.SessionSpec{SessionID: s.id, Type: sandbox.SessionTypeChat}
	if err := s.db.AcquireComputeRun(ctx, s.id, spec, next, &prev); err != nil {
		s.t.Fatalf("admit next turn: %v", err)
	}
	s.token = next
}

// turnBrowser wires a fresh per-turn browser manager the way Chat does and
// binds it to the current run.
func (s *liveManagedSession) turnBrowser(idle time.Duration) (*browser.Manager, func()) {
	s.t.Helper()
	cfg := browser.DefaultConfig()
	cfg.ViewportWidth, cfg.ViewportHeight, cfg.IdleTimeout = 1280, 720, idle
	mgr := browser.NewManager(cfg)
	mgr.SetSessionID(s.id)
	if !sandbox.WireBackendBrowserManager(mgr, s.db, nil, turnPool{}, nil) {
		s.t.Fatal("browser not wired")
	}
	runCtx, err := s.db.ComputeRunContext(context.Background(), s.id, s.token)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := mgr.BindRun(runCtx, s.id); err != nil {
		s.t.Fatal(err)
	}
	return mgr, func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := mgr.CloseRun(ctx, s.id); err != nil {
			s.t.Errorf("close turn browser: %v", err)
		}
	}
}

func TestDockerSessionBrowserAcrossTurns(t *testing.T) {
	s := newLiveManagedSession(t)
	const idle = 15 * time.Second
	t.Cleanup(func() { sandbox.ResetSessionBrowser(s.db, s.id) })

	// Turn 1: a browser tool starts the session browser and sets a cookie.
	mgr, closeTurn := s.turnBrowser(idle)
	b, err := mgr.GetOrLaunch()
	if err != nil {
		t.Fatalf("turn 1 launch: %v", err)
	}
	expires := proto.TimeSinceEpoch(time.Now().Add(time.Hour).Unix())
	if err := b.SetCookies([]*proto.NetworkCookieParam{{Name: "astonish_session", Value: "kept", URL: "http://localhost/", Expires: expires}}); err != nil {
		t.Fatalf("set cookie: %v", err)
	}
	if _, err := b.Page(proto.TargetCreateTarget{URL: "data:text/html,<title>turn-one</title>"}); err != nil {
		t.Fatalf("open tab: %v", err)
	}
	closeTurn()

	// The turn released its run (cgroup.kill of the run): the browser stays.
	s.nextTurn()
	if procs := s.processes(); !strings.Contains(procs, "chrom") || !strings.Contains(procs, "Xkasmvnc") {
		t.Fatalf("turn release killed the session browser:\n%s", procs)
	}

	// Turn 2 reuses the same browser, including the tab turn 1 opened.
	mgr, closeTurn = s.turnBrowser(idle)
	b, err = mgr.GetOrLaunch()
	if err != nil {
		t.Fatalf("turn 2 attach: %v", err)
	}
	if _, err := b.Version(); err != nil {
		t.Fatalf("turn 2 CDP: %v", err)
	}
	pages, _ := b.Pages()
	found := false
	for _, p := range pages {
		if info, err := p.Info(); err == nil && info.Title == "turn-one" {
			found = true
		}
	}
	if !found {
		t.Fatal("turn 2 did not see the tab opened in turn 1")
	}
	if mgr.ConsumeRestartNotice() {
		t.Fatal("reused browser reported a restart")
	}

	closeTurn()
	s.nextTurn()

	// No tool use and no viewer: the browser is released after the idle window.
	sb := sandbox.LookupSessionBrowser(s.db, s.id)
	if sb == nil {
		t.Fatal("no session browser controller")
	}
	deadline := time.Now().Add(idle + 90*time.Second)
	for sb.Status().State != sandbox.SessionBrowserStopped && time.Now().Before(deadline) {
		time.Sleep(time.Second)
	}
	if st := sb.Status(); st.State != sandbox.SessionBrowserStopped {
		t.Fatalf("idle browser not released: %+v", st)
	}
	if procs := s.processes(); strings.Contains(procs, "chromium") || strings.Contains(procs, "Xkasmvnc") {
		t.Fatalf("browser processes remain after idle release:\n%s", procs)
	}

	// Turn 3: the next browser use brings it back with the same profile.
	mgr, closeTurn = s.turnBrowser(idle)
	defer closeTurn()
	b, err = mgr.GetOrLaunch()
	if err != nil {
		t.Fatalf("turn 3 relaunch: %v", err)
	}
	if !mgr.ConsumeRestartNotice() {
		t.Fatal("restart after idle release was not reported")
	}
	cookies, err := b.GetCookies()
	if err != nil {
		t.Fatal(err)
	}
	kept := false
	for _, c := range cookies {
		kept = kept || (c.Name == "astonish_session" && c.Value == "kept")
	}
	if !kept {
		t.Fatalf("cookie lost across idle restart: %+v", cookies)
	}
	t.Log("session browser survived turn release, idled out, and came back with its cookie")
}

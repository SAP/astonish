package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/docker"
	"github.com/SAP/astonish/pkg/store"
	"github.com/go-rod/rod/lib/proto"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// TestSessionBrowserDocker drives the production shared-browser handlers
// against a real managed Docker session: the VNC page loads after the turn
// that started the browser has released its run, an open viewer keeps the
// browser alive past the idle window, the status endpoint reports running
// then stopped, and the generic proxy refuses an unexposed port.
func TestSessionBrowserDocker(t *testing.T) {
	fx := newSessionBrowserDockerFixture(t)
	const idle = 15 * time.Second

	// Turn 1: a browser tool starts the session browser, then the turn ends.
	mgr, closeTurn := fx.turnBrowser(idle)
	b, err := mgr.GetOrLaunch()
	if err != nil {
		t.Fatalf("turn launch: %v", err)
	}
	if _, err := b.Page(proto.TargetCreateTarget{URL: "data:text/html,<title>shared</title>"}); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	closeTurn()
	fx.releaseRun()
	if procs := fx.processes(); !strings.Contains(procs, "Xkasmvnc") || !strings.Contains(procs, "chrom") {
		t.Fatalf("turn release killed the browser:\n%s", procs)
	}

	// The shared view loads through the daemon's VNC proxy handler.
	code, body := fx.get("/api/browser/vnc/" + fx.id + "/")
	if strings.Contains(body, "malformed") || code != http.StatusOK || !(strings.Contains(body, "KasmVNC") || strings.Contains(strings.ToLower(body), "novnc")) {
		t.Fatalf("shared view after turn = %d %.300q", code, body)
	}
	st := fx.status()
	if st.State != "running" || !st.ViewAvailable {
		t.Fatalf("status after turn = %+v, want running/view_available", st)
	}

	// An open viewer is never idled out.
	ws := fx.openViewer()
	time.Sleep(idle + 10*time.Second)
	if st := fx.status(); st.State != "running" {
		_ = ws.Close()
		t.Fatalf("watched browser was released: %+v", st)
	}
	_ = ws.Close()

	// Without a viewer or tool use the browser is released after the window.
	deadline := time.Now().Add(idle + 90*time.Second)
	for fx.status().State != "stopped" && time.Now().Before(deadline) {
		time.Sleep(time.Second)
	}
	if st := fx.status(); st.State != "stopped" || st.ViewAvailable {
		t.Fatalf("idle browser not released: %+v", st)
	}
	if procs := fx.processes(); strings.Contains(procs, "Xkasmvnc") || strings.Contains(procs, "chromium") {
		t.Fatalf("browser processes remain after idle release:\n%s", procs)
	}

	// The generic sandbox proxy reaches only exposed ports on a managed session.
	// A run's processes live as long as the run, so probe while it is admitted.
	fx.admitRun()
	fx.runExec("mkdir -p /tmp/www && echo proxy-ok > /tmp/www/index.html && (setsid busybox httpd -p 127.0.0.1:7777 -h /tmp/www </dev/null >/dev/null 2>&1 &)")
	if code, body := fx.proxy(7777); code != http.StatusForbidden {
		t.Fatalf("unexposed port = %d %q, want 403", code, body)
	}
	if _, err := fx.reg.ExposePort(fx.container, 7777); err != nil {
		t.Fatalf("expose: %v", err)
	}
	if code, body := fx.proxy(7777); code != http.StatusOK || !strings.Contains(body, "proxy-ok") {
		t.Fatalf("exposed port = %d %q, want 200 proxy-ok", code, body)
	}
	fx.releaseRun()
	// After release nothing listens; the proxy reports a gateway error, never
	// a relay diagnostic parsed as an HTTP response.
	if code, body := fx.proxy(7777); code != http.StatusBadGateway || strings.Contains(body, "malformed") {
		t.Fatalf("closed port after release = %d %q, want clean 502", code, body)
	}
}

type sessionBrowserDockerFixture struct {
	t         *testing.T
	db        *docker.DockerBackend
	reg       *sandbox.SessionRegistry
	id        string
	container string
	token     sandbox.ComputeRunToken
	router    *mux.Router
	server    *httptest.Server
}

// apiTurnPool is the smallest managed pool view the browser wiring needs.
type apiTurnPool struct {
	sandbox.ToolNodePool
	sandbox.ComputeRunPool
}

func (apiTurnPool) GetOrCreate(string) sandbox.ToolNodeClient { return nil }

func apiDockerCLI(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func apiBrowserLayerChain(layers string) []string {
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

func newSessionBrowserDockerFixture(t *testing.T) *sessionBrowserDockerFixture {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("real Docker required")
	}
	if _, err := apiDockerCLI("version", "--format", "{{.Server.Version}}"); err != nil {
		t.Skip("Docker daemon unavailable")
	}
	image := os.Getenv("ASTONISH_SANDBOX_IMAGE")
	if image == "" {
		image = "ghcr.io/sap/astonish-sandbox-base:latest"
	}
	if _, err := apiDockerCLI("image", "inspect", "--format", "{{.Id}}", image); err != nil {
		t.Skipf("sandbox image %s not present locally", image)
	}
	layers := os.Getenv("ASTONISH_BOT_HOME_TEST_LAYERS")
	if layers == "" {
		home, _ := os.UserHomeDir()
		layers = filepath.Join(home, "Library", "Application Support", "astonish", "sandbox", "layers")
	}
	chain := apiBrowserLayerChain(layers)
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
	reg := sandbox.NewSessionRegistryFromStore(st)
	db, err := docker.New(docker.Config{SandboxImage: image, Sessions: reg, LayersDir: layers, UppersDir: filepath.Join(root, "uppers"), OverlayMode: docker.OverlayModeFuse})
	if err != nil {
		t.Fatal(err)
	}
	fx := &sessionBrowserDockerFixture{t: t, db: db, reg: reg, id: uuid.NewString(), token: sessionBrowserRunToken()}
	t.Cleanup(func() {
		sandbox.ResetSessionBrowser(db, fx.id)
		sandbox.ClearSessionDialBackend(sandbox.BackendKindDocker)
		c, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		_ = db.DestroyComputeRun(c, fx.id, fx.token)
		out, _ := apiDockerCLI("ps", "-aq", "--filter", "label=astonish.session_id="+fx.id)
		for _, cid := range strings.Fields(out) {
			_, _ = apiDockerCLI("rm", "-fv", cid)
		}
		_, _ = apiDockerCLI("volume", "rm", "-f", "astonish-session-"+fx.id[:20]+"-overlay")
		_ = db.DestroySession(c, fx.id)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	spec := sandbox.SessionSpec{SessionID: fx.id, Type: sandbox.SessionTypeChat, TemplateID: chain[len(chain)-1], LayerChain: chain}
	if err := db.AcquireComputeRun(ctx, fx.id, spec, fx.token, nil); err != nil {
		t.Fatalf("acquire managed compute: %v", err)
	}
	rec, err := reg.GetSession(fx.id)
	if err != nil || rec == nil || rec.ContainerName == "" {
		t.Fatalf("managed session not registered: %+v %v", rec, err)
	}
	fx.container = rec.ContainerName

	fx.router = mux.NewRouter()
	fx.router.HandleFunc("/api/browser/vnc/{container}/{path:.*}", BrowserVNCProxyHandler)
	fx.router.HandleFunc("/api/sessions/{id}/browser", SessionBrowserStatusHandler).Methods("GET")
	fx.router.HandleFunc("/api/sandbox/proxy/{container}/{port}/{path:.*}", SandboxProxyHandler)
	fx.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fx.router.ServeHTTP(w, withSandboxRegistry(r, reg))
	}))
	t.Cleanup(fx.server.Close)
	return fx
}

func sessionBrowserRunToken() sandbox.ComputeRunToken {
	return sandbox.ComputeRunToken{Owner: sandbox.ComputeOwner{Kind: sandbox.ComputeOwnerChat, OrgID: "org-a", Scope: store.FileResourceUser, OwnerID: "user-a", ResourceID: uuid.NewString()}, Recipe: sandbox.RecipeDigest(strings.Repeat("a", 64)), Incarnation: sandbox.ComputeIncarnation(uuid.New()), Epoch: 1, RunID: uuid.New()}
}

func (fx *sessionBrowserDockerFixture) turnBrowser(idle time.Duration) (*browser.Manager, func()) {
	fx.t.Helper()
	cfg := browser.DefaultConfig()
	cfg.ViewportWidth, cfg.ViewportHeight, cfg.IdleTimeout = 1280, 720, idle
	mgr := browser.NewManager(cfg)
	mgr.SetSessionID(fx.id)
	if !sandbox.WireBackendBrowserManager(mgr, fx.db, nil, apiTurnPool{}, nil) {
		fx.t.Fatal("browser not wired")
	}
	runCtx, err := fx.db.ComputeRunContext(context.Background(), fx.id, fx.token)
	if err != nil {
		fx.t.Fatal(err)
	}
	if err := mgr.BindRun(runCtx, fx.id); err != nil {
		fx.t.Fatal(err)
	}
	return mgr, func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := mgr.CloseRun(ctx, fx.id); err != nil {
			fx.t.Errorf("close turn browser: %v", err)
		}
	}
}

// releaseRun ends the turn's run exactly as Chat release does.
func (fx *sessionBrowserDockerFixture) releaseRun() {
	fx.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := fx.db.TerminateComputeRun(ctx, fx.id, fx.token); err != nil {
		fx.t.Fatalf("terminate run: %v", err)
	}
	if err := fx.db.VerifyComputeRunRevoked(ctx, fx.id, fx.token); err != nil {
		fx.t.Fatalf("verify revoked: %v", err)
	}
}

// admitRun admits the next turn on the same container.
func (fx *sessionBrowserDockerFixture) admitRun() {
	fx.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	prev := fx.token
	next := prev
	next.Epoch++
	next.RunID = uuid.New()
	if err := fx.db.AcquireComputeRun(ctx, fx.id, sandbox.SessionSpec{SessionID: fx.id, Type: sandbox.SessionTypeChat}, next, &prev); err != nil {
		fx.t.Fatalf("admit next turn: %v", err)
	}
	fx.token = next
}

func (fx *sessionBrowserDockerFixture) runExec(command string) {
	fx.t.Helper()
	ctx, err := fx.db.ComputeRunContext(context.Background(), fx.id, fx.token)
	if err != nil {
		fx.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	res, err := fx.db.Exec(ctx, fx.id, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", command}})
	if err != nil || res.ExitCode != 0 {
		fx.t.Fatalf("run exec %q: %+v %v", command, res, err)
	}
}

func (fx *sessionBrowserDockerFixture) processes() string {
	ids, _ := apiDockerCLI("ps", "-q", "--filter", "label=astonish.session_id="+fx.id)
	var all []string
	for _, cid := range strings.Fields(ids) {
		out, _ := apiDockerCLI("top", cid, "-eo", "pid,args")
		all = append(all, out)
	}
	return strings.Join(all, "\n")
}

func (fx *sessionBrowserDockerFixture) get(path string) (int, string) {
	fx.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fx.server.URL+path, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fx.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(body)
}

func (fx *sessionBrowserDockerFixture) status() SessionBrowserStatusResponse {
	fx.t.Helper()
	code, body := fx.get("/api/sessions/" + fx.id + "/browser")
	if code != http.StatusOK {
		fx.t.Fatalf("status endpoint = %d %s", code, body)
	}
	var out SessionBrowserStatusResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		fx.t.Fatalf("status body %q: %v", body, err)
	}
	return out
}

func (fx *sessionBrowserDockerFixture) proxy(port int) (int, string) {
	return fx.get(fmt.Sprintf("/api/sandbox/proxy/%s/%d/", fx.container, port))
}

// openViewer holds a KasmVNC websocket open through the VNC proxy handler.
func (fx *sessionBrowserDockerFixture) openViewer() net.Conn {
	fx.t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(fx.server.URL, "http://"))
	if err != nil {
		fx.t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /api/browser/vnc/%s/websockify HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Protocol: binary\r\n\r\n", fx.id, strings.TrimPrefix(fx.server.URL, "http://"), fx.server.URL)
	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		fx.t.Fatalf("viewer websocket upgrade = %v %v", resp, err)
	}
	_ = conn.SetReadDeadline(time.Time{})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if sb := sandbox.LookupSessionBrowser(fx.db, fx.id); sb != nil && sb.Status().Viewers > 0 {
			return conn
		}
		time.Sleep(50 * time.Millisecond)
	}
	conn.Close()
	fx.t.Fatal("open viewer was not counted")
	return nil
}

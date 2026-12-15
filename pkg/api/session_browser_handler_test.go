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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/gorilla/mux"
)

// trustedDialBackend is a managed runtime backend whose only working paths
// are the trusted port relay and the session service. Any other Backend call
// (including the astonish-shell ExecStreaming fallback) panics through the
// nil embedded interface, so the tests prove those paths are never taken.
type trustedDialBackend struct {
	sandbox.Backend
	mu       sync.Mutex
	dials    []int
	serve    func(net.Conn)
	starts   atomic.Int32
	stops    atomic.Int32
	running  atomic.Bool
	streamed atomic.Int32
}

func (b *trustedDialBackend) Kind() sandbox.BackendKind { return sandbox.BackendKindDocker }

func (b *trustedDialBackend) ExecStreaming(context.Context, string, sandbox.ExecStreamSpec) (sandbox.ExecStream, error) {
	b.streamed.Add(1)
	return nil, fmt.Errorf("astonish-shell path must not be used")
}

func (b *trustedDialBackend) DialSessionPortTrusted(_ context.Context, _ string, port int) (net.Conn, error) {
	b.mu.Lock()
	b.dials = append(b.dials, port)
	b.mu.Unlock()
	client, server := net.Pipe()
	go b.serve(server)
	return client, nil
}

func (b *trustedDialBackend) StartSessionService(context.Context, string, sandbox.SessionServiceID, sandbox.Viewport) error {
	b.starts.Add(1)
	b.running.Store(true)
	return nil
}

func (b *trustedDialBackend) StopSessionService(context.Context, string, sandbox.SessionServiceID) error {
	b.stops.Add(1)
	b.running.Store(false)
	return nil
}

func (b *trustedDialBackend) SessionServiceStatus(context.Context, string, sandbox.SessionServiceID) (sandbox.SessionServiceState, error) {
	if b.running.Load() {
		return sandbox.SessionServiceRunning, nil
	}
	return sandbox.SessionServiceStopped, nil
}

// serveKasmPage answers one HTTP request with a KasmVNC-looking page.
func serveKasmPage(conn net.Conn) {
	defer conn.Close()
	req, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, req.Body)
	body := "<html><title>KasmVNC</title></html>"
	fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}

// serveWebSocketHold answers an upgrade with 101 and holds the stream until
// the client closes it.
func serveWebSocketHold(conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	if _, err := http.ReadRequest(br); err != nil {
		return
	}
	fmt.Fprint(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
	_, _ = io.Copy(io.Discard, br)
}

func registerTrustedBackend(t *testing.T, b sandbox.Backend) {
	t.Helper()
	prev := sandbox.SessionDialBackend(sandbox.BackendKindDocker)
	sandbox.SetSessionDialBackend(b)
	oldEnsure := ensureVNCSessionRunning
	ensureVNCSessionRunning = func(*http.Request, string) error { return nil }
	t.Cleanup(func() {
		ensureVNCSessionRunning = oldEnsure
		if prev != nil {
			sandbox.SetSessionDialBackend(prev)
		} else {
			sandbox.ClearSessionDialBackend(sandbox.BackendKindDocker)
		}
	})
}

func vncRequest(t *testing.T, base *http.Request, reg *sandbox.SessionRegistry, container, path string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/browser/vnc/"+container+"/"+path, nil).WithContext(base.Context())
	req = withSandboxRegistry(req, reg)
	return mux.SetURLVars(req, map[string]string{"container": container, "path": path})
}

func TestVNCProxyUsesTrustedDialerForManagedSession(t *testing.T) {
	fix := newOwnershipFixture(t)
	be := &trustedDialBackend{serve: serveKasmPage}
	registerTrustedBackend(t, be)

	rec := httptest.NewRecorder()
	BrowserVNCProxyHandler(rec, vncRequest(t, fix.ownerReq, fix.registry, "chat-owner", ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "KasmVNC") {
		t.Fatalf("VNC proxy = %d %q, want 200 with the KasmVNC page", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "malformed") {
		t.Fatalf("VNC proxy body reports a malformed stream: %q", rec.Body.String())
	}
	be.mu.Lock()
	dials := append([]int(nil), be.dials...)
	be.mu.Unlock()
	if len(dials) == 0 || dials[0] != vncDialerPort {
		t.Fatalf("trusted dials = %v, want port %d", dials, vncDialerPort)
	}
	if n := be.streamed.Load(); n != 0 {
		t.Fatalf("astonish-shell ExecStreaming used %d times", n)
	}

	// A teammate still cannot reach the owner's browser.
	rec = httptest.NewRecorder()
	BrowserVNCProxyHandler(rec, vncRequest(t, fix.mateReq, fix.registry, "chat-owner", ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign VNC status = %d, want 404", rec.Code)
	}
}

func TestVNCWebsocketCountsViewer(t *testing.T) {
	fix := newOwnershipFixture(t)
	be := &trustedDialBackend{serve: serveWebSocketHold}
	registerTrustedBackend(t, be)
	sb := sandbox.GetSessionBrowser(be, "chat-owner", sandbox.Viewport{W: 1280, H: 720}, time.Hour)
	if sb == nil {
		t.Fatal("no session browser for a session service backend")
	}
	t.Cleanup(sb.Reset)

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := withSandboxRegistry(r.WithContext(fix.ownerReq.Context()), fix.registry)
		BrowserVNCProxyHandler(w, mux.SetURLVars(req, map[string]string{"container": "chat-owner", "path": "websockify"}))
	})
	srv := httptest.NewServer(h)
	defer srv.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(conn, "GET /api/browser/vnc/chat-owner/websockify HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("websocket upgrade = %v %v", resp, err)
	}
	waitFor(t, func() bool { return sb.Status().Viewers == 1 }, "viewer counted")
	if st := sb.Status(); st.State != sandbox.SessionBrowserRunning || be.starts.Load() != 1 {
		t.Fatalf("opening the viewer did not start the browser: %+v starts=%d", st, be.starts.Load())
	}
	conn.Close()
	waitFor(t, func() bool { return sb.Status().Viewers == 0 }, "viewer released")
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func sessionBrowserStatusRequest(t *testing.T, base *http.Request, reg *sandbox.SessionRegistry, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"/browser", nil).WithContext(base.Context())
	req = mux.SetURLVars(withSandboxRegistry(req, reg), map[string]string{"id": id})
	rec := httptest.NewRecorder()
	SessionBrowserStatusHandler(rec, req)
	return rec
}

func TestSessionBrowserStatusStates(t *testing.T) {
	fix := newOwnershipFixture(t)
	be := &trustedDialBackend{serve: serveKasmPage}
	registerTrustedBackend(t, be)

	decode := func(rec *httptest.ResponseRecorder) SessionBrowserStatusResponse {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status endpoint = %d %s", rec.Code, rec.Body.String())
		}
		var out SessionBrowserStatusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if got := decode(sessionBrowserStatusRequest(t, fix.ownerReq, fix.registry, "chat-owner")); got.State != "unavailable" || got.ViewAvailable {
		t.Fatalf("before any use = %+v, want unavailable", got)
	}
	sb := sandbox.GetSessionBrowser(be, "chat-owner", sandbox.Viewport{W: 1280, H: 720}, time.Hour)
	t.Cleanup(sb.Reset)
	if got := decode(sessionBrowserStatusRequest(t, fix.ownerReq, fix.registry, "chat-owner")); got.State != "stopped" || got.ViewAvailable {
		t.Fatalf("created = %+v, want stopped", got)
	}
	if _, err := sb.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := decode(sessionBrowserStatusRequest(t, fix.ownerReq, fix.registry, "chat-owner"))
	if got.State != "running" || !got.ViewAvailable || got.LastUsedAt == nil || got.IdleTimeoutSeconds != 3600 || got.ProxyURL != "/api/browser/vnc/chat-owner/" {
		t.Fatalf("running = %+v", got)
	}
	sb.Reset()
	if got := decode(sessionBrowserStatusRequest(t, fix.ownerReq, fix.registry, "chat-owner")); got.State != "stopped" {
		t.Fatalf("after reset = %+v, want stopped", got)
	}
	if rec := sessionBrowserStatusRequest(t, fix.mateReq, fix.registry, "chat-owner"); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign status = %d, want 404", rec.Code)
	}
	if rec := sessionBrowserStatusRequest(t, fix.ownerReq, fix.registry, "missing"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing status = %d, want 404", rec.Code)
	}
	if be.starts.Load() != 1 {
		t.Fatalf("status reads started the browser: starts=%d", be.starts.Load())
	}
}

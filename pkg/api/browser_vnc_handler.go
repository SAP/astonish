package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/gorilla/mux"
)

// vncDialerPort is the KasmVNC websocket port inside the container.
const vncDialerPort = 6901

// registeredVNCDialFunc is a package-level dial function registered by the
// chat factory when it wires the browser Manager's ContainerDialFunc. This
// allows the VNC proxy handler to tunnel connections through the same exec
// tunnel (OpenShell gRPC or equivalent) that the browser tools use.
//
// Without this, the VNC proxy handler would only know about the global
// GetBrowserManager() singleton, which may not have ContainerDialFunc set
// (e.g., when wireSandboxBrowserCallbacks exits early because no local
// Chrome is detected on the worker pod).
var (
	registeredVNCDialFunc func(containerName string, port int) (net.Conn, error)
	registeredVNCDialMu   sync.RWMutex
)

// SetVNCContainerDialFunc registers a dial function for the VNC proxy handler
// to use when tunneling connections to KasmVNC inside a sandbox container.
// Called from the launcher's chat_factory after wiring ContainerDialFunc.
func SetVNCContainerDialFunc(fn func(containerName string, port int) (net.Conn, error)) {
	registeredVNCDialMu.Lock()
	registeredVNCDialFunc = fn
	registeredVNCDialMu.Unlock()
}

// getVNCDialFunc returns a dial function and HTTP transport for connecting to
// KasmVNC inside the named container. Priority order:
//  1. Registered VNC dial func (set by chat_factory for OpenShell/exec-tunnel)
//  2. Global browser Manager's ContainerDialFunc (legacy/Incus with tunnel)
//  3. Incus sandbox direct connection (fallback)
//
// Test seams for backend-selection coverage. Do not swap these concurrently.
var (
	ensureVNCSessionRunning = ensureProxySessionRunning
	dialVNCBackend          = studioBackendDial
	transportVNCBackend     = studioProxyTransport
)

func getVNCDialFunc(r *http.Request, sessionID string) (dialFn func() (net.Conn, error), httpTransport *http.Transport, err error) {
	if sessionID == "" {
		return nil, nil, fmt.Errorf("container not found")
	}

	return getVNCDialFuncForBackend(r, sessionID, effectiveVNCBackendKind(r))
}

func effectiveVNCBackendKind(r *http.Request) sandbox.BackendKind {
	// BackendKind intentionally defaults an empty sandbox backend to Docker.
	// Docker must use the request-scoped backend even when config is implicit.
	cfg := effectiveAppConfig(r)
	return sandbox.BackendKind(cfg.Sandbox.BackendKind())
}

func getVNCDialFuncForBackend(r *http.Request, sessionID string, kind sandbox.BackendKind) (dialFn func() (net.Conn, error), httpTransport *http.Transport, err error) {
	// Docker and Kubernetes backends must use the request-scoped backend here.
	// The process-global dial function captures the backend and registry created
	// by the chat factory. That registry can be an older in-memory view after a
	// session is lazily created or the daemon is restarted, even though the
	// request-scoped registry already authorizes the session. Using it produces
	// "session ... is not registered" after authorization has succeeded and can
	// also bypass tenant backend selection. The request-scoped path preserves
	// both the current registry and the caller's tenant scope.
	if kind == sandbox.BackendKindDocker || kind == sandbox.BackendKindK8s {
		if err := ensureVNCSessionRunning(r, sessionID); err != nil {
			return nil, nil, fmt.Errorf("failed to reach sandbox: %w", err)
		}
		port := vncDialerPort
		dialFn = func() (net.Conn, error) {
			return dialVNCBackend(r, sessionID, port)
		}
		httpTransport = transportVNCBackend(r, sessionID, port)
		return dialFn, httpTransport, nil
	}

	registeredVNCDialMu.RLock()
	dialFunc := registeredVNCDialFunc
	registeredVNCDialMu.RUnlock()

	if dialFunc != nil {
		dialFn = func() (net.Conn, error) {
			return dialFunc(sessionID, vncDialerPort)
		}
		httpTransport = &http.Transport{
			DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
				return dialFunc(sessionID, vncDialerPort)
			},
			MaxIdleConnsPerHost: 2,
		}
		return dialFn, httpTransport, nil
	}

	mgr := GetBrowserManager()
	if mgr != nil && mgr.ContainerDialFunc != nil {
		dialFn = func() (net.Conn, error) {
			return mgr.ContainerDialFunc(sessionID, vncDialerPort)
		}
		httpTransport = &http.Transport{
			DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
				return mgr.ContainerDialFunc(sessionID, vncDialerPort)
			},
			MaxIdleConnsPerHost: 2,
		}
		return dialFn, httpTransport, nil
	}

	port := 6901
	if err := ensureProxySessionRunning(r, sessionID); err != nil {
		return nil, nil, fmt.Errorf("failed to reach sandbox: %w", err)
	}
	dialFn = func() (net.Conn, error) {
		return studioBackendDial(r, sessionID, port)
	}
	httpTransport = studioProxyTransport(r, sessionID, port)
	return dialFn, httpTransport, nil
}

// vncProxyPrefix is the path prefix of the browser viewer proxy.
const vncProxyPrefix = "/api/browser/vnc/"

// vncTeamCookie carries the team a viewer was opened for to its own
// sub-resource and WebSocket requests (an iframe cannot add the team
// header, and relative requests drop the page's ?team query). It is set
// only after the request was authorized for that team and is scoped to the
// viewer's container path.
const vncTeamCookie = "astonish_vnc_team"

// setVNCTeamCookie remembers an explicit ?team for this viewer's path.
func setVNCTeamCookie(w http.ResponseWriter, r *http.Request, containerName string) {
	team := r.URL.Query().Get("team")
	if team == "" {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     vncTeamCookie,
		Value:    team,
		Path:     vncProxyPrefix + containerName + "/",
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
	})
}

func authorizeVNCContainer(w http.ResponseWriter, r *http.Request, containerName string) (string, bool) {
	reg, err := sandboxSessionRegistryForRequest(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "container not found")
		return "", false
	}
	sessionID := sessionIDForProxyContainer(r, containerName)
	if sessionID == "" || authorizeSandboxSession(w, r, reg, sessionID) == nil {
		if sessionID == "" {
			respondError(w, http.StatusNotFound, "container not found")
		}
		return "", false
	}
	return sessionID, true
}

// vncBotSession reports whether sessionID is the main session of a Bot the
// caller owns. It is a variable so tests can stub the Bot stores.
var vncBotSession = func(ctx context.Context, sessionID string) bool {
	return botTeamForSession(ctx, sessionID) != nil
}

// vncCodeSession reports whether sessionID is a Code Cloud session the
// caller owns. The lookup is owner-enforcing (resolveSessionStore), so
// another user's session reads as not found. It is a variable so tests can
// stub it.
var vncCodeSession = func(ctx context.Context, r *http.Request, sessionID string) (bool, error) {
	svc := store.FromRequest(r)
	if svc == nil {
		return false, fmt.Errorf("session storage unavailable")
	}
	ss := resolveSessionStore(svc, sessionID, r.WithContext(ctx))
	if ss == nil {
		return false, nil
	}
	meta, err := ss.GetSessionMeta(ctx, sessionID)
	if err != nil {
		return false, err
	}
	// No platform-admin bypass for OAuth principals: only the recorded owner.
	return meta != nil && IsCodeCloudApp(meta.AppName) && meta.UserID != "" && meta.UserID == effectiveUserID(r), nil
}

// vncOAuthSessionGate limits OAuth principals (the desktop app, the CLI) to
// the computers of their own Bots (with the bots scope) and their own Code
// Cloud sessions (with the code scope). Every other session is refused, and
// a failed lookup fails closed. Cookie sessions and legacy bearers carry no
// OAuth principal and are unchanged. It writes the answer and returns false
// when the request is refused.
func vncOAuthSessionGate(w http.ResponseWriter, r *http.Request, sessionID string) bool {
	principal, ok := execution.PrincipalFromContext(r.Context())
	if !ok || principal.Authentication != execution.AuthMethodOAuth {
		return true
	}
	if vncBotSession(r.Context(), sessionID) {
		if oauthLacksScope(r, execution.CapabilityBots) {
			respondScopeRequired(w, execution.CapabilityBots)
			return false
		}
		return true
	}
	if isCode, err := vncCodeSession(r.Context(), r, sessionID); err == nil && isCode {
		if oauthLacksScope(r, execution.CapabilityCode) {
			respondScopeRequired(w, execution.CapabilityCode)
			return false
		}
		return true
	}
	respondError(w, http.StatusForbidden, "this sign-in may open only its own Bot and Code Cloud computers")
	return false
}

// BrowserVNCProxyHandler proxies HTTP and WebSocket requests to the KasmVNC
// web client running inside a browser container. This provides visual access
// to the browser for human-in-the-loop tasks like CAPTCHA solving.
//
// Route: /api/browser/vnc/{container}/{path...}
//
// KasmVNC is launched with -DisableBasicAuth so no credentials are needed.
// The Studio reverse proxy is the only path into the container, providing
// its own access control layer.
//
// The KasmVNC web client serves static HTML/JS/CSS on HTTP and uses WebSocket
// for the VNC stream. This handler transparently proxies both.
//
// Supports two backends:
//   - OpenShell: tunnels via the Manager's ContainerDialFunc (gRPC exec tunnel)
//   - Incus: tunnels via the Incus exec API (socat STDIO)
func BrowserVNCProxyHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	containerName := vars["container"]
	proxyPath := "/" + vars["path"]

	if containerName == "" {
		respondError(w, http.StatusBadRequest, "container name is required")
		return
	}
	sessionID, ok := authorizeVNCContainer(w, r, containerName)
	if !ok {
		return
	}
	if !vncOAuthSessionGate(w, r, sessionID) {
		return
	}
	setVNCTeamCookie(w, r, containerName)

	// Opening the shared view brings an idle-released session browser back.
	sb := sessionBrowserForRequest(r, sessionID)
	if sb != nil {
		if _, err := sb.Ensure(r.Context()); err != nil {
			respondError(w, http.StatusBadGateway, "session browser unavailable: "+err.Error())
			return
		}
	}

	dialFn, httpTransport, err := getVNCDialFunc(r, sessionID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Strip headers that confuse KasmVNC's auth layer. KasmVNC inspects
	// several headers for authentication decisions (SSO/auth-proxy pattern)
	// and returns 401 even with -DisableBasicAuth when they contain
	// unexpected values:
	//
	// - X-Original-URL / X-Original-Method: injected by upstream reverse
	//   proxies (muxpie). KasmVNC checks X-Original-URL and rejects
	//   requests where the path doesn't match its expectations.
	//
	// - Referer: the browser sets Referer on sub-resource requests to the
	//   proxy URL (e.g. /api/browser/vnc/{container}/...). KasmVNC sees a
	//   Referer containing /api/ — which doesn't match its own root — and
	//   returns 401 on every JS, CSS, and image load.
	//
	// NOTE: Origin is intentionally NOT stripped. KasmVNC requires the
	// Origin header for WebSocket upgrade negotiation on /websockify.
	// Without it, the WebSocket path returns 404 and the VNC connection
	// fails entirely (UI.rfb never initializes → lastActiveAt TypeError).
	r.Header.Del("X-Original-URL")
	r.Header.Del("X-Original-Method")
	r.Header.Del("Referer")

	// WebSocket upgrade — use tunnel proxy for the VNC stream
	if isWebSocketUpgrade(r) {
		// An open viewer keeps the session browser alive: it is never
		// released while the user is watching.
		if sb != nil {
			sb.ViewerOpened()
			defer sb.ViewerClosed()
		}
		proxyWebSocket(w, r, dialFn, proxyPath)
		return
	}

	// Regular HTTP — reverse proxy to KasmVNC's web interface
	target := &url.URL{
		Scheme: "http",
		Host:   "127.0.0.1:" + strconv.Itoa(vncDialerPort),
	}

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.URL.Path = proxyPath
			req.URL.RawQuery = r.URL.RawQuery
			req.Host = target.Host
		},
		Transport: httpTransport,
		ModifyResponse: func(resp *http.Response) error {
			// Strip headers that block iframe embedding. KasmVNC sets
			// Cross-Origin-Embedder-Policy and Cross-Origin-Opener-Policy
			// which prevent the web client from loading inside the Studio
			// iframe. These are safe to remove because the proxy is
			// same-origin with the Studio UI.
			resp.Header.Del("Cross-Origin-Embedder-Policy")
			resp.Header.Del("Cross-Origin-Opener-Policy")
			resp.Header.Del("X-Frame-Options")
			resp.Header.Del("Content-Security-Policy")

			// Fix Content-Type for static assets. KasmVNC's built-in HTTP
			// server serves all files as text/plain (including JS, CSS,
			// and HTML). Browsers with X-Content-Type-Options: nosniff
			// refuse to execute scripts that don't have a JS MIME type.
			// For the root path ("/"), force text/html since KasmVNC
			// serves its web client HTML there.
			if ct := resp.Header.Get("Content-Type"); ct == "text/plain" {
				if proxyPath == "/" {
					resp.Header.Set("Content-Type", "text/html; charset=utf-8")
				} else if mimeType := mime.TypeByExtension(filepath.Ext(proxyPath)); mimeType != "" {
					resp.Header.Set("Content-Type", mimeType)
				}
			}

			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			slog.Error("browser VNC proxy error",
				"container", containerName,
				"error", err,
			)
			rw.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(rw, "Browser VNC proxy error: %s", err)
		},
	}

	proxy.ServeHTTP(w, r)
}

// BrowserVNCInfoHandler returns the KasmVNC connection details for a browser
// container. Used by the Studio UI to determine where to connect.
//
// Route: GET /api/browser/vnc-info/{container}
func BrowserVNCInfoHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	containerName := vars["container"]

	if containerName == "" {
		respondError(w, http.StatusBadRequest, "container name is required")
		return
	}
	sessionID, ok := authorizeVNCContainer(w, r, containerName)
	if !ok {
		return
	}

	if sb := sessionBrowserForRequest(r, sessionID); sb != nil {
		if _, err := sb.Ensure(r.Context()); err != nil {
			respondError(w, http.StatusBadGateway, "session browser unavailable: "+err.Error())
			return
		}
	}

	mgr := GetBrowserManager()
	if mgr != nil && mgr.ContainerDialFunc != nil && (mgr.ContainerName() == containerName || mgr.ContainerName() == sessionID) {
		respondJSON(w, http.StatusOK, map[string]any{
			"container": containerName,
			"ip":        "tunnel",
			"vnc_port":  vncDialerPort,
			"proxy_url": fmt.Sprintf("/api/browser/vnc/%s/", containerName),
		})
		return
	}

	if err := ensureProxySessionRunning(r, sessionID); err != nil {
		respondError(w, http.StatusBadGateway, "sandbox is not running: "+err.Error())
		return
	}

	respondJSON(w, http.StatusOK, map[string]any{
		"container": containerName,
		"ip":        "tunnel",
		"vnc_port":  vncDialerPort,
		"proxy_url": fmt.Sprintf("/api/browser/vnc/%s/", containerName),
	})
}

// BrowserHandoffDoneHandler is called when the user clicks "Done" in the
// browser panel. This revokes the VNC handoff token (blocking further proxy
// access) and stops any active CDP handoff server. The browser itself
// continues running — only the visual sharing session ends.
//
// Route: POST /api/browser/handoff-done
type scopedBrowserHandoff struct {
	// id identifies one registration: a new handoff in the same session
	// (a replacement) gets a new id, so a Done aimed at the old one cannot
	// finish it.
	id        string
	owner     execution.Principal
	sessionID string
	container string
	reason    string
	manager   *browser.Manager
	created   time.Time
	detached  bool
	dispose   func()
	expiry    *time.Timer
}

var scopedBrowserHandoffs = struct {
	sync.Mutex
	active map[*scopedBrowserHandoff]struct{}
}{active: make(map[*scopedBrowserHandoff]struct{})}

// BindScopedBrowserHandoff binds tools and the Done route to one attempt-owned
// manager. The returned release must run before that manager is disposed.
// Tokens retain their existing format, lifetime and middleware validation.
func BindScopedBrowserHandoff(ctx context.Context, sessionID string, mgr *browser.Manager) (func(string, string) (string, error), func(), error) {
	register, release, err := bindScopedBrowserHandoff(ctx, sessionID, mgr, nil)
	if err != nil {
		return nil, nil, err
	}
	return register, func() { release() }, nil
}

// BindPersistentScopedBrowserHandoff transfers active visual sharing to the
// owner-scoped registry on turn cleanup. Done/expiry disposes that detached
// manager; no tool invocation may outlive the original request authority.
func BindPersistentScopedBrowserHandoff(ctx context.Context, sessionID string, mgr *browser.Manager, dispose func()) (func(string, string) (string, error), func() bool, error) {
	register, release, err := bindScopedBrowserHandoff(ctx, sessionID, mgr, dispose)
	if err == nil {
		mgr.HandoffReasonFunc = func(reason string) { setScopedHandoffReason(sessionID, mgr, reason) }
	}
	return register, release, err
}

// setScopedHandoffReason records the reason on the active handoff of
// sessionID and mgr.
func setScopedHandoffReason(sessionID string, mgr *browser.Manager, reason string) {
	scopedBrowserHandoffs.Lock()
	defer scopedBrowserHandoffs.Unlock()
	for e := range scopedBrowserHandoffs.active {
		if e.sessionID == sessionID && e.manager == mgr {
			e.reason = strings.TrimSpace(reason)
		}
	}
}

// ScopedHandoffView is an active browser handoff as the UI shows it.
type ScopedHandoffView struct {
	ID        string    `json:"id"`
	SessionID string    `json:"sessionId"`
	Reason    string    `json:"reason"`
	Created   time.Time `json:"created"`
}

// activeScopedHandoffs lists the owner's live handoffs whose session is in
// sessions (newest first).
func activeScopedHandoffs(owner execution.Principal, sessions map[string]bool) []ScopedHandoffView {
	scopedBrowserHandoffs.Lock()
	defer scopedBrowserHandoffs.Unlock()
	var out []ScopedHandoffView
	for e := range scopedBrowserHandoffs.active {
		if e.owner.Subject != owner.Subject || e.owner.OrgSlug != owner.OrgSlug || e.owner.TeamSlug != owner.TeamSlug ||
			!sessions[e.sessionID] || time.Since(e.created) > 30*time.Minute {
			continue
		}
		out = append(out, ScopedHandoffView{ID: e.id, SessionID: e.sessionID, Reason: e.reason, Created: e.created})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out
}

func bindScopedBrowserHandoff(ctx context.Context, sessionID string, mgr *browser.Manager, dispose func()) (func(string, string) (string, error), func() bool, error) {
	owner, ok := execution.PrincipalFromContext(ctx)
	if !ok || owner.Validate() != nil || owner.Subject == "" || sessionID == "" || mgr == nil {
		return nil, nil, fmt.Errorf("authenticated browser session required")
	}
	entry := &scopedBrowserHandoff{owner: owner, sessionID: sessionID, manager: mgr}
	closed := false
	register := func(container, session string) (string, error) {
		scopedBrowserHandoffs.Lock()
		defer scopedBrowserHandoffs.Unlock()
		if closed || ctx.Err() != nil || session != sessionID || container == "" || mgr.SessionID() != sessionID || mgr.ContainerName() != container {
			return "", fmt.Errorf("browser handoff session unavailable")
		}
		for old := range scopedBrowserHandoffs.active {
			if time.Since(old.created) > 30*time.Minute {
				delete(scopedBrowserHandoffs.active, old)
				browser.GetHandoffTokenRegistry().Revoke(old.container)
				if old.expiry != nil {
					old.expiry.Stop()
				}
				if old.detached && old.dispose != nil {
					go old.dispose()
				}
				continue
			}
			if old != entry && old.container == container {
				return "", fmt.Errorf("browser handoff already active")
			}
		}
		id, err := newScopedHandoffID()
		if err != nil {
			return "", err
		}
		token, err := browser.GetHandoffTokenRegistry().Register(container)
		if err != nil {
			return "", err
		}
		entry.id, entry.reason = id, ""
		entry.container, entry.created = container, time.Now()
		scopedBrowserHandoffs.active[entry] = struct{}{}
		return token, nil
	}
	release := func() bool {
		scopedBrowserHandoffs.Lock()
		defer scopedBrowserHandoffs.Unlock()
		closed = true
		if _, active := scopedBrowserHandoffs.active[entry]; active {
			if dispose != nil {
				entry.detached, entry.dispose = true, dispose
				if entry.expiry == nil {
					entry.expiry = time.AfterFunc(time.Until(entry.created.Add(30*time.Minute)), func() {
						scopedBrowserHandoffs.Lock()
						_, active := scopedBrowserHandoffs.active[entry]
						delete(scopedBrowserHandoffs.active, entry)
						if active {
							browser.GetHandoffTokenRegistry().Revoke(entry.container)
						}
						scopedBrowserHandoffs.Unlock()
						if active {
							dispose()
						}
					})
				}
				return true
			}
			delete(scopedBrowserHandoffs.active, entry)
			browser.GetHandoffTokenRegistry().Revoke(entry.container)
		}
		return false
	}
	return register, release, nil
}

// newScopedHandoffID returns a random id for one handoff registration.
func newScopedHandoffID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("browser handoff id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// BrowserHandoffDoneHandler accepts optional session_id and handoff_id
// selectors. handoff_id must match the exact registration (a replaced
// handoff is not found); legacy callers without a selector may finish their
// sole active handoff, never an arbitrary global manager or another owner's
// session.
func BrowserHandoffDoneHandler(w http.ResponseWriter, r *http.Request) {
	owner, ok := execution.PrincipalFromContext(r.Context())
	if !ok || owner.Validate() != nil || owner.Subject == "" {
		respondError(w, http.StatusNotFound, "browser handoff not found")
		return
	}
	sessionID := r.URL.Query().Get("session_id")
	handoffID := r.URL.Query().Get("handoff_id")
	scopedBrowserHandoffs.Lock()
	var target *scopedBrowserHandoff
	for entry := range scopedBrowserHandoffs.active {
		if entry.owner.Subject != owner.Subject || entry.owner.OrgSlug != owner.OrgSlug || entry.owner.TeamSlug != owner.TeamSlug || (sessionID != "" && entry.sessionID != sessionID) || (handoffID != "" && entry.id != handoffID) || time.Since(entry.created) > 30*time.Minute {
			continue
		}
		if target != nil {
			scopedBrowserHandoffs.Unlock()
			respondError(w, http.StatusConflict, "browser session selector required")
			return
		}
		target = entry
	}
	if target == nil {
		scopedBrowserHandoffs.Unlock()
		respondError(w, http.StatusNotFound, "browser handoff not found")
		return
	}
	delete(scopedBrowserHandoffs.active, target)
	browser.GetHandoffTokenRegistry().Revoke(target.container)
	// Keep release from disposing the manager until StopHandoff completes.
	if target.expiry != nil {
		target.expiry.Stop()
	}
	target.manager.StopHandoff()
	if sb := sessionBrowserForRequest(r, target.sessionID); sb != nil {
		sb.Touch()
	}
	dispose := target.dispose
	detached := target.detached
	scopedBrowserHandoffs.Unlock()
	if detached && dispose != nil {
		dispose()
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "browser sharing session ended",
	})
}

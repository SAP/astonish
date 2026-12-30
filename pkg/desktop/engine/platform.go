package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/SAP/astonish/pkg/client"
	"github.com/SAP/astonish/pkg/config"
)

// Platform connection routes (Desktop P4a). The engine signs in to an
// Astonish platform through the system browser (OAuth Authorization Code +
// PKCE with a loopback redirect), keeps the tokens in PlatformSecrets and
// only ever reports display metadata to the webview: no response contains a
// token.
const (
	pathPlatform           = "/local/v1/platform"
	pathPlatformConnect    = pathPlatform + "/connect"
	pathPlatformDisconnect = pathPlatform + "/disconnect"
	pathPlatformCLILogin   = pathPlatform + "/cli-login"
)

// PlatformState is the engine's platform connection state.
type PlatformState string

const (
	PlatformDisconnected PlatformState = "disconnected"
	PlatformConnected    PlatformState = "connected"
	// PlatformExpired means the stored sign-in was rejected (refresh token
	// expired or revoked): the user must sign in again.
	PlatformExpired PlatformState = "expired"
)

// ConnectStatus is the state of a browser sign-in flow.
type ConnectStatus string

const (
	ConnectPending   ConnectStatus = "pending"
	ConnectDone      ConnectStatus = "done"
	ConnectFailed    ConnectStatus = "failed"
	ConnectCancelled ConnectStatus = "cancelled"
	ConnectExpired   ConnectStatus = "expired"
)

// ConnectError classifies why a connect attempt failed.
type ConnectError string

const (
	ConnectInvalidURL  ConnectError = "invalid_url"
	ConnectUnreachable ConnectError = "unreachable"
	ConnectNotAstonish ConnectError = "not_astonish"
	ConnectTooOld      ConnectError = "too_old"
	ConnectDenied      ConnectError = "denied"
	ConnectTimeout     ConnectError = "timeout"
	ConnectFailure     ConnectError = "failed"
)

const (
	// minDesktopAPI is the lowest /api/studio/whoami desktopApi level the
	// app supports.
	minDesktopAPI       = 1
	platformHTTPTimeout = 10 * time.Second
	platformRevokeLimit = 5 * time.Second
	platformLoginLimit  = 10 * time.Minute
	platformRefreshSkew = 60 * time.Second
	connectFlowKeep     = 15 * time.Minute
	maxPlatformBody     = 1 << 20
	platformSuccessHTML = "<html><body><p>Signed in to Astonish. You can close this tab and return to the app.</p></body></html>"
)

var (
	errPlatformExpired      = errors.New("the platform sign-in expired; sign in again")
	errPlatformNotConnected = errors.New("not connected to a platform")
)

// platformTokens is the secret value stored per platform URL.
type platformTokens struct {
	AccessToken      string    `json:"accessToken"`
	RefreshToken     string    `json:"refreshToken"`
	AccessExpiresAt  time.Time `json:"accessExpiresAt"`
	RefreshExpiresAt time.Time `json:"refreshExpiresAt"`
}

// platformMeta is the display metadata in <configDir>/desktop/platform.json.
// It never holds a token.
type platformMeta struct {
	URL           string    `json:"url"`
	Email         string    `json:"email"`
	DisplayName   string    `json:"displayName"`
	Org           string    `json:"org"`
	Team          string    `json:"team"`
	ServerVersion string    `json:"serverVersion"`
	DesktopAPI    int       `json:"desktopApi"`
	ConnectedAt   time.Time `json:"connectedAt"`
}

// PlatformInfo is the GET /local/v1/platform response.
type PlatformInfo struct {
	State         PlatformState `json:"state"`
	URL           string        `json:"url"`
	Email         string        `json:"email"`
	DisplayName   string        `json:"displayName"`
	Org           string        `json:"org"`
	Team          string        `json:"team"`
	ServerVersion string        `json:"serverVersion"`
}

type connectFlow struct {
	id       string
	url      string
	cancel   context.CancelFunc
	status   ConnectStatus
	code     ConnectError
	err      string
	platform *PlatformInfo
	finished time.Time
}

// connectFailure is a classified connect error.
type connectFailure struct {
	status ConnectStatus
	code   ConnectError
	msg    string
}

func (f *connectFailure) Error() string { return f.msg }

func failWith(code ConnectError, msg string) *connectFailure {
	return &connectFailure{status: ConnectFailed, code: code, msg: msg}
}

// platformManager owns the platform connection. mu serializes every change
// of the stored sign-in (connect, refresh, disconnect), so exactly one
// refresh of the rotating refresh token runs at a time.
type platformManager struct {
	mu         sync.Mutex
	secrets    PlatformSecrets
	metaPath   string
	remotePath string
	opener     opener
	httpClient *http.Client
	// expired is set when the platform rejected the stored refresh token.
	expired bool

	flowMu sync.Mutex
	flows  map[string]*connectFlow

	// loginTimeout bounds the browser sign-in (tests shorten it).
	loginTimeout time.Duration
}

func newPlatformManager(secrets PlatformSecrets, configDir string, op opener) *platformManager {
	return &platformManager{
		secrets:      secrets,
		metaPath:     filepath.Join(configDir, "desktop", "platform.json"),
		remotePath:   filepath.Join(configDir, "remote.yaml"),
		opener:       op,
		httpClient:   &http.Client{Timeout: platformHTTPTimeout},
		flows:        map[string]*connectFlow{},
		loginTimeout: platformLoginLimit,
	}
}

// normalizePlatformURL validates a platform URL: https (http only for a
// loopback host), no user info, query or fragment; the scheme and host are
// lowercased and a trailing slash is dropped.
func normalizePlatformURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return "", errors.New("enter the platform URL")
	}
	if strings.ContainsAny(s, "?#") {
		return "", errors.New("the URL must not contain a query or fragment")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.Opaque != "" {
		return "", errors.New("enter a URL like https://astonish.example.com")
	}
	if u.User != nil {
		return "", errors.New("the URL must not contain a user name or password")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	switch scheme {
	case "https":
	case "http":
		if !isLoopbackHost(host) {
			return "", errors.New("use https:// (http:// is allowed only for this computer)")
		}
	default:
		return "", errors.New("use an https:// URL")
	}
	u.Scheme, u.Host = scheme, host
	u.RawPath = ""
	return u.String(), nil
}

func hostOf(platformURL string) string {
	if u, err := url.Parse(platformURL); err == nil && u.Host != "" {
		return u.Host
	}
	return platformURL
}

func (m *platformManager) loadMeta() (*platformMeta, error) {
	data, err := os.ReadFile(m.metaPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var meta platformMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, fmt.Errorf("parse platform.json: %w", err)
	}
	if meta.URL == "" {
		return nil, nil
	}
	return &meta, nil
}

func (m *platformManager) saveMeta(meta *platformMeta) error {
	if err := os.MkdirAll(filepath.Dir(m.metaPath), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(m.metaPath, data, 0o600)
}

func (m *platformManager) removeMeta() error {
	if err := os.Remove(m.metaPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (m *platformManager) loadTokens(account string) (*platformTokens, error) {
	raw, err := m.secrets.Get(account)
	if err != nil {
		return nil, err
	}
	var t platformTokens
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return nil, errors.New("the stored sign-in is unreadable")
	}
	return &t, nil
}

func (m *platformManager) storeTokens(account string, t *platformTokens) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return m.secrets.Set(account, string(data))
}

// info reports the connection state without a network call. Callers hold mu.
func (m *platformManager) infoLocked() PlatformInfo {
	meta, err := m.loadMeta()
	if err != nil {
		log.Printf("desktop-engine: platform metadata: %v", err)
	}
	if meta == nil {
		return PlatformInfo{State: PlatformDisconnected}
	}
	st := PlatformConnected
	if m.expired {
		st = PlatformExpired
	}
	return infoFromMeta(meta, st)
}

func infoFromMeta(meta *platformMeta, st PlatformState) PlatformInfo {
	return PlatformInfo{
		State: st, URL: meta.URL, Email: meta.Email, DisplayName: meta.DisplayName,
		Org: meta.Org, Team: meta.Team, ServerVersion: meta.ServerVersion,
	}
}

func (m *platformManager) info() PlatformInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.infoLocked()
}

// revoke revokes refresh at platformURL, best effort.
func (m *platformManager) revoke(platformURL, refresh string) {
	if refresh == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), platformRevokeLimit)
	defer cancel()
	if err := client.RevokeOAuthToken(ctx, platformURL, refresh); err != nil {
		log.Printf("desktop-engine: revoke platform sign-in at %s: %v", hostOf(platformURL), err)
	}
}

// accessToken returns a valid access token for the connected platform,
// refreshing (and storing the rotated pair) when it is within
// platformRefreshSkew of expiry. A rejected refresh marks the connection
// expired.
func (m *platformManager) accessToken(ctx context.Context) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	meta, err := m.loadMeta()
	if err != nil {
		return "", "", err
	}
	if meta == nil {
		return "", "", errPlatformNotConnected
	}
	if m.expired {
		return "", "", errPlatformExpired
	}
	t, err := m.loadTokens(meta.URL)
	if errors.Is(err, ErrSecretNotFound) {
		m.expired = true
		return "", "", errPlatformExpired
	}
	if err != nil {
		return "", "", err
	}
	if t.AccessToken != "" && time.Until(t.AccessExpiresAt) > platformRefreshSkew {
		return meta.URL, t.AccessToken, nil
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	fresh, err := client.RefreshOAuthToken(meta.URL, t.RefreshToken)
	if err != nil {
		if client.IsOAuthInvalidGrant(err) {
			m.expired = true
			return "", "", errPlatformExpired
		}
		return "", "", fmt.Errorf("refresh the platform sign-in: %w", err)
	}
	next := &platformTokens{
		AccessToken: fresh.AccessToken, RefreshToken: fresh.RefreshToken,
		AccessExpiresAt: fresh.AccessExpiresAt, RefreshExpiresAt: fresh.RefreshExpiresAt,
	}
	if next.RefreshToken == "" {
		next.RefreshToken, next.RefreshExpiresAt = t.RefreshToken, t.RefreshExpiresAt
	}
	if err := m.storeTokens(meta.URL, next); err != nil {
		return "", "", fmt.Errorf("save the refreshed platform sign-in: %w", err)
	}
	return meta.URL, next.AccessToken, nil
}

// discover checks that platformURL serves OAuth authorization server metadata.
func (m *platformManager) discover(ctx context.Context, platformURL string) *connectFailure {
	ctx, cancel := context.WithTimeout(ctx, platformHTTPTimeout)
	defer cancel()
	host := hostOf(platformURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, platformURL+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return failWith(ConnectInvalidURL, err.Error())
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return failWith(ConnectUnreachable, "Could not reach "+host+".")
	}
	defer resp.Body.Close()
	notAstonish := failWith(ConnectNotAstonish, host+" is not an Astonish platform.")
	if resp.StatusCode != http.StatusOK {
		return notAstonish
	}
	var doc struct {
		AuthorizationEndpoint string `json:"authorization_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxPlatformBody)).Decode(&doc); err != nil || doc.AuthorizationEndpoint == "" {
		return notAstonish
	}
	return nil
}

type whoAmIResponse struct {
	User struct {
		ID          string `json:"id"`
		Email       string `json:"email"`
		DisplayName string `json:"displayName"`
	} `json:"user"`
	Org    string `json:"org"`
	Team   string `json:"team"`
	Server struct {
		Version    string `json:"version"`
		DesktopAPI int    `json:"desktopApi"`
	} `json:"server"`
}

func tooOld(host string) *connectFailure {
	return failWith(ConnectTooOld, host+" runs an older Astonish version that this app does not support. Ask your administrator to update it.")
}

// whoami asks the platform who the new sign-in is and checks compatibility.
func (m *platformManager) whoami(ctx context.Context, platformURL, access string) (*whoAmIResponse, *connectFailure) {
	ctx, cancel := context.WithTimeout(ctx, platformHTTPTimeout)
	defer cancel()
	host := hostOf(platformURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, platformURL+"/api/studio/whoami", nil)
	if err != nil {
		return nil, failWith(ConnectFailure, err.Error())
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Accept", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
			return nil, &connectFailure{status: ConnectCancelled}
		}
		return nil, failWith(ConnectUnreachable, "Could not reach "+host+".")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, tooOld(host)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, failWith(ConnectFailure, host+": the server rejected the new sign-in.")
	case resp.StatusCode != http.StatusOK:
		return nil, failWith(ConnectFailure, fmt.Sprintf("%s answered status %d.", host, resp.StatusCode))
	}
	var who whoAmIResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxPlatformBody)).Decode(&who); err != nil {
		return nil, failWith(ConnectFailure, host+" sent an invalid account description.")
	}
	if who.Server.DesktopAPI < minDesktopAPI {
		return nil, tooOld(host)
	}
	return &who, nil
}

// sweepFlows drops flows that ended long ago. Callers hold flowMu.
func (m *platformManager) sweepFlows(now time.Time) {
	for id, f := range m.flows {
		if f.status != ConnectPending && now.Sub(f.finished) > connectFlowKeep {
			delete(m.flows, id)
		}
	}
}

// finishFlow records f's final status once; done wins over a racing cancel
// (the sign-in was stored).
func (m *platformManager) finishFlow(f *connectFlow, st ConnectStatus, code ConnectError, msg string, info *PlatformInfo) {
	m.flowMu.Lock()
	defer m.flowMu.Unlock()
	if f.status != ConnectPending && (st != ConnectDone || f.status != ConnectCancelled) {
		return
	}
	f.status, f.code, f.err, f.platform, f.finished = st, code, msg, info, time.Now()
	if st == ConnectDone {
		f.code, f.err = "", ""
	}
}

// waitFailure classifies a PendingOAuthLogin.Wait error.
func waitFailure(ctx context.Context, err error) *connectFailure {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return &connectFailure{status: ConnectCancelled}
	case errors.Is(err, client.ErrOAuthDenied), errors.Is(err, client.ErrOAuthStateMismatch):
		return failWith(ConnectDenied, "Sign-in was cancelled or denied.")
	case errors.Is(err, client.ErrOAuthTimeout):
		return &connectFailure{status: ConnectExpired, code: ConnectTimeout, msg: "Sign-in took too long. Try again."}
	default:
		return failWith(ConnectFailure, tailString(err.Error(), maxAuthError))
	}
}

// complete runs a started sign-in to its end.
func (m *platformManager) complete(ctx context.Context, f *connectFlow, pending *client.PendingOAuthLogin) {
	tokens, err := pending.Wait(ctx)
	if err != nil {
		fail := waitFailure(ctx, err)
		m.finishFlow(f, fail.status, fail.code, fail.msg, nil)
		return
	}
	// From here on tokens exist: any failure revokes them.
	revokeNew := func() { m.revoke(f.url, tokens.RefreshToken) }
	if ctx.Err() != nil {
		revokeNew()
		m.finishFlow(f, ConnectCancelled, "", "", nil)
		return
	}
	who, fail := m.whoami(ctx, f.url, tokens.AccessToken)
	if fail != nil {
		revokeNew()
		m.finishFlow(f, fail.status, fail.code, fail.msg, nil)
		return
	}
	if ctx.Err() != nil {
		revokeNew()
		m.finishFlow(f, ConnectCancelled, "", "", nil)
		return
	}
	meta := &platformMeta{
		URL: f.url, Email: who.User.Email, DisplayName: who.User.DisplayName,
		Org: who.Org, Team: who.Team, ServerVersion: who.Server.Version,
		DesktopAPI: who.Server.DesktopAPI, ConnectedAt: time.Now().UTC(),
	}
	info, err := m.store(meta, &platformTokens{
		AccessToken: tokens.AccessToken, RefreshToken: tokens.RefreshToken,
		AccessExpiresAt: tokens.AccessExpiresAt, RefreshExpiresAt: tokens.RefreshExpiresAt,
	})
	if err != nil {
		log.Printf("desktop-engine: store platform sign-in: %v", err)
		revokeNew()
		m.finishFlow(f, ConnectFailed, ConnectFailure, err.Error(), nil)
		return
	}
	log.Printf("desktop-engine: connected to platform %s", hostOf(f.url))
	m.finishFlow(f, ConnectDone, "", "", &info)
}

// store saves a successful sign-in, replacing (and revoking) a sign-in to
// another platform.
func (m *platformManager) store(meta *platformMeta, t *platformTokens) (PlatformInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, _ := m.loadMeta(); old != nil && old.URL != meta.URL {
		if ot, err := m.loadTokens(old.URL); err == nil {
			m.revoke(old.URL, ot.RefreshToken)
		}
		if err := m.secrets.Delete(old.URL); err != nil {
			log.Printf("desktop-engine: delete previous platform sign-in: %v", err)
		}
	}
	if err := m.storeTokens(meta.URL, t); err != nil {
		log.Printf("desktop-engine: keychain: %v", err)
		return PlatformInfo{}, errors.New("could not save the sign-in to the Keychain")
	}
	if err := m.saveMeta(meta); err != nil {
		_ = m.secrets.Delete(meta.URL)
		return PlatformInfo{}, fmt.Errorf("could not save the platform settings: %w", err)
	}
	m.expired = false
	return infoFromMeta(meta, PlatformConnected), nil
}

// disconnect revokes and deletes the stored sign-in. It is idempotent.
func (m *platformManager) disconnect() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	meta, err := m.loadMeta()
	if err != nil {
		log.Printf("desktop-engine: platform metadata: %v", err)
	}
	if meta != nil {
		if t, err := m.loadTokens(meta.URL); err == nil {
			m.revoke(meta.URL, t.RefreshToken)
		}
		if err := m.secrets.Delete(meta.URL); err != nil {
			return fmt.Errorf("could not delete the sign-in from the Keychain: %w", err)
		}
		log.Printf("desktop-engine: disconnected from platform %s", hostOf(meta.URL))
	}
	m.expired = false
	return m.removeMeta()
}

// cliLogin reads the platform URL and email of the CLI's `astonish login`
// from remote.yaml. It never reads the CLI's tokens.
func (m *platformManager) cliLogin() (string, string) {
	data, err := os.ReadFile(m.remotePath)
	if err != nil {
		return "", ""
	}
	var cfg client.RemoteConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return "", ""
	}
	u, err := normalizePlatformURL(cfg.URL)
	if err != nil {
		return "", ""
	}
	return u, cfg.UserEmail
}

func (s *server) registerPlatformRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+pathPlatform, s.needPlatform(s.handlePlatform))
	mux.HandleFunc("GET "+pathPlatformCLILogin, s.needPlatform(s.handlePlatformCLILogin))
	mux.HandleFunc("POST "+pathPlatformConnect, s.needPlatform(s.handlePlatformConnect))
	mux.HandleFunc("GET "+pathPlatformConnect+"/{id}", s.needPlatform(s.handlePlatformConnectStatus))
	mux.HandleFunc("DELETE "+pathPlatformConnect+"/{id}", s.needPlatform(s.handlePlatformConnectCancel))
	mux.HandleFunc("POST "+pathPlatformDisconnect, s.needPlatform(s.handlePlatformDisconnect))
}

// needPlatform answers 501 when no platform secret store is configured.
func (s *server) needPlatform(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.platform == nil {
			writeError(w, http.StatusNotImplemented, "platform sign-in is not available")
			return
		}
		h(w, r)
	}
}

func writeConnectError(w http.ResponseWriter, status int, f *connectFailure) {
	writeJSON(w, status, map[string]string{"error": f.msg, "code": string(f.code)})
}

func (s *server) handlePlatform(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.platform.info())
}

func (s *server) handlePlatformCLILogin(w http.ResponseWriter, _ *http.Request) {
	u, email := s.platform.cliLogin()
	writeJSON(w, http.StatusOK, map[string]string{"url": u, "email": email})
}

func (s *server) handlePlatformConnect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL  string `json:"url"`
		Open *bool  `json:"open"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	m := s.platform
	platformURL, err := normalizePlatformURL(body.URL)
	if err != nil {
		writeConnectError(w, http.StatusBadRequest, failWith(ConnectInvalidURL, err.Error()))
		return
	}
	if fail := m.discover(r.Context(), platformURL); fail != nil {
		writeConnectError(w, http.StatusBadGateway, fail)
		return
	}
	pending, err := client.StartOAuthLogin(platformURL, client.OAuthLoginOptions{SuccessHTML: platformSuccessHTML, Timeout: m.loginTimeout})
	if err != nil {
		writeConnectError(w, http.StatusInternalServerError, failWith(ConnectFailure, err.Error()))
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := &connectFlow{id: newFlowID(), url: platformURL, cancel: cancel, status: ConnectPending}

	// A new connect replaces any pending one.
	m.flowMu.Lock()
	m.sweepFlows(time.Now())
	var stale []*connectFlow
	for _, other := range m.flows {
		if other.status == ConnectPending {
			stale = append(stale, other)
		}
	}
	m.flows[f.id] = f
	m.flowMu.Unlock()
	for _, other := range stale {
		m.finishFlow(other, ConnectCancelled, "", "", nil)
		other.cancel()
	}

	opened := false
	if body.Open == nil || *body.Open {
		open := m.opener
		if open == nil {
			open = startDetached
		}
		prog := "open"
		if runtime.GOOS != "darwin" {
			prog = "xdg-open"
		}
		opened = open(prog, []string{pending.AuthorizeURL}, LoginEnv(r.Context())) == nil
	}
	go func() {
		defer cancel()
		m.complete(ctx, f, pending)
	}()
	writeJSON(w, http.StatusCreated, map[string]any{"flowId": f.id, "authorizeUrl": pending.AuthorizeURL, "opened": opened})
}

func (s *server) handlePlatformConnectStatus(w http.ResponseWriter, r *http.Request) {
	m := s.platform
	m.flowMu.Lock()
	m.sweepFlows(time.Now())
	f := m.flows[r.PathValue("id")]
	var resp map[string]any
	if f != nil {
		resp = map[string]any{"status": f.status}
		if f.code != "" {
			resp["code"] = f.code
		}
		if f.err != "" {
			resp["error"] = f.err
		}
		if f.status == ConnectDone && f.platform != nil {
			resp["platform"] = *f.platform
		}
	}
	m.flowMu.Unlock()
	if f == nil {
		writeError(w, http.StatusNotFound, "sign-in not found")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) handlePlatformConnectCancel(w http.ResponseWriter, r *http.Request) {
	m := s.platform
	m.flowMu.Lock()
	f := m.flows[r.PathValue("id")]
	m.flowMu.Unlock()
	if f == nil {
		writeError(w, http.StatusNotFound, "sign-in not found")
		return
	}
	m.finishFlow(f, ConnectCancelled, "", "", nil)
	f.cancel()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handlePlatformDisconnect(w http.ResponseWriter, _ *http.Request) {
	if err := s.platform.disconnect(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.platform.info())
}

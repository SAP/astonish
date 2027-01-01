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
	"slices"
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
	// pathPlatformConnectOpen (POST, with the flow id) opens a pending
	// flow's authorize URL in the system browser again ("Open again"; the
	// webview cannot open windows itself).
	pathPlatformConnectOpen = "/open"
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
	// platformRefreshLimit bounds one refresh request, which runs detached
	// from the caller (see accessToken).
	platformRefreshLimit = 30 * time.Second
	connectFlowKeep      = 15 * time.Minute
	maxPlatformBody      = 1 << 20
	platformSuccessHTML  = "<html><body><p>Signed in to Astonish. You can close this tab and return to the app.</p></body></html>"
)

var (
	errPlatformExpired      = errors.New("the platform sign-in expired; sign in again")
	errPlatformNotConnected = errors.New("not connected to a platform")
	// errConnectCancelled is returned by store when the flow was cancelled
	// before the sign-in could be saved.
	errConnectCancelled = errors.New("the sign-in was cancelled")
)

// platformTokens is the secret value stored per platform URL. Only the
// refresh token is kept (Keychain items stay small); the access token lives
// in memory only, so the first accessToken after an engine restart refreshes.
// Unknown fields (the older format also stored the access token) are ignored.
type platformTokens struct {
	RefreshToken     string    `json:"refreshToken"`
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
	// Expired is set when the platform rejected the stored refresh token;
	// it survives an engine restart and is cleared by a new sign-in or a
	// disconnect.
	Expired bool `json:"expired,omitempty"`
	// Scopes are the scopes the platform granted (token response "scope").
	// Empty means unknown: a sign-in saved before the engine recorded them
	// learns its scopes at the next token refresh.
	Scopes []string `json:"scopes,omitempty"`
	// OfferedScopes are the scopes the platform offers the desktop client
	// (astonish_cli_scopes in its OAuth metadata), read at sign-in and
	// re-read at most every offerRecheck while connected (refreshOffer), so
	// a platform upgraded after the sign-in is seen. Empty means unknown or
	// an older platform.
	OfferedScopes []string `json:"offeredScopes,omitempty"`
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
	// Scopes the platform granted to this sign-in; omitted when unknown.
	// Without "chat:tools" (or "tool:execute") the platform's agent refuses
	// every tool call in the app's chats.
	Scopes []string `json:"scopes,omitempty"`
	// OfferedScopes the platform offered the desktop client at sign-in, so
	// the UI can tell "sign in again" from "this platform does not offer
	// it" when Scopes lack a scope (for example "apps").
	OfferedScopes []string `json:"offeredScopes,omitempty"`
}

type connectFlow struct {
	id           string
	url          string
	authorizeURL string
	// offered are the scopes the platform offered at discovery, and
	// offeredAt is when that discovery read them.
	offered   []string
	offeredAt time.Time
	cancel    context.CancelFunc
	// stored is set (under platformManager.mu) once the sign-in is saved;
	// from then on the flow can no longer be cancelled.
	stored bool

	// Guarded by platformManager.flowMu.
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

// platformManager owns the platform connection.
//
// mu guards only local state: platform.json, the secret store, the
// in-memory access token and gen. No network call runs while mu is held, so
// info() never waits on the platform. refreshSem serializes refreshes of the
// rotating refresh token (exactly one in flight); gen is bumped by every
// store and disconnect so a refresh that raced one of them is discarded.
// Lock order: mu before flowMu.
type platformManager struct {
	mu         sync.Mutex
	secrets    PlatformSecrets
	metaPath   string
	remotePath string
	opener     opener
	httpClient *http.Client
	// gatewayClient forwards /local/v1/remote requests: no total timeout
	// (streams), bounded wait for response headers, redirects not followed.
	gatewayClient *http.Client

	gen       uint64
	access    string
	accessURL string
	accessExp time.Time

	refreshSem chan struct{}

	flowMu sync.Mutex
	flows  map[string]*connectFlow

	// loginTimeout bounds the browser sign-in (tests shorten it).
	loginTimeout time.Duration

	// offerMu guards offerChecked, the last time refreshOffer read the
	// platform's offered scopes.
	offerMu      sync.Mutex
	offerChecked time.Time
	// offerRunning is set while a background refreshOffer runs.
	offerRunning bool

	// Test hooks run by complete right before / after store.
	beforeStore func()
	afterStore  func()

	// onSignInChange, when set, runs after every new sign-in (store) and
	// every disconnect: the server drops its viewer and terminal tickets
	// there and runs its other sign-in cleanups (server.signInChanged).
	onSignInChange func()
}

func newPlatformManager(secrets PlatformSecrets, configDir string, op opener) *platformManager {
	return &platformManager{
		secrets:       secrets,
		metaPath:      filepath.Join(configDir, "desktop", "platform.json"),
		remotePath:    filepath.Join(configDir, "remote.yaml"),
		opener:        op,
		httpClient:    &http.Client{Timeout: platformHTTPTimeout},
		gatewayClient: newGatewayClient(),
		flows:         map[string]*connectFlow{},
		refreshSem:    make(chan struct{}, 1),
		loginTimeout:  platformLoginLimit,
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
	if meta.Expired {
		st = PlatformExpired
	}
	return infoFromMeta(meta, st)
}

func infoFromMeta(meta *platformMeta, st PlatformState) PlatformInfo {
	return PlatformInfo{
		State: st, URL: meta.URL, Email: meta.Email, DisplayName: meta.DisplayName,
		Org: meta.Org, Team: meta.Team, ServerVersion: meta.ServerVersion,
		Scopes: meta.Scopes, OfferedScopes: meta.OfferedScopes,
	}
}

// scopeKnownMissing reports whether the stored sign-in's scopes are known
// and lack scope. Unknown scopes (an older sign-in that has not refreshed
// yet) are not "missing": the platform decides.
func (m *platformManager) scopeKnownMissing(scope string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	meta, err := m.loadMeta()
	if err != nil {
		return false
	}
	return meta != nil && len(meta.Scopes) > 0 && !slices.Contains(meta.Scopes, scope)
}

// offerRecheck is how often refreshOffer re-reads the scopes the platform
// offers (tests set it to 0); offerTimeout bounds that read.
var (
	offerRecheck = time.Minute
	offerTimeout = 3 * time.Second
)

// startOfferRefresh re-reads the offer in the background (refreshOffer)
// when it is due and no read is running, and returns at once: GET
// /local/v1/platform never waits on the network. The due check runs on the
// caller's goroutine, so only one read is in flight at a time.
func (m *platformManager) startOfferRefresh(ctx context.Context) {
	m.offerMu.Lock()
	if m.offerRunning || time.Since(m.offerChecked) < offerRecheck {
		m.offerMu.Unlock()
		return
	}
	m.offerChecked = time.Now()
	m.offerRunning = true
	m.offerMu.Unlock()
	go func() {
		defer func() {
			m.offerMu.Lock()
			m.offerRunning = false
			m.offerMu.Unlock()
		}()
		m.refreshOffer(context.WithoutCancel(ctx))
	}()
}

// refreshOffer re-reads the scopes the connected platform offers and saves
// them when they changed (startOfferRefresh throttles it to every
// offerRecheck). The offer can change after the sign-in (the platform was
// upgraded, or the sign-in reached an older replica during a rollout), and
// the UI tells "sign in again" from "not offered" by it. A failed read keeps
// the stored offer. No network call runs under mu.
func (m *platformManager) refreshOffer(ctx context.Context) {
	m.mu.Lock()
	meta, err := m.loadMeta()
	gen := m.gen
	m.mu.Unlock()
	if err != nil || meta == nil || meta.Expired {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, offerTimeout)
	defer cancel()
	offered, fail := m.discover(ctx, meta.URL)
	if fail != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, err := m.loadMeta()
	if err != nil || cur == nil || cur.URL != meta.URL || m.gen != gen || slices.Equal(cur.OfferedScopes, offered) {
		return
	}
	cur.OfferedScopes = offered
	if err := m.saveMeta(cur); err != nil {
		log.Printf("desktop-engine: save platform offer: %v", err)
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

// setExpiredLocked marks the stored sign-in rejected and persists it.
// Callers hold mu.
func (m *platformManager) setExpiredLocked(meta *platformMeta) {
	m.access, m.accessURL, m.accessExp = "", "", time.Time{}
	if meta.Expired {
		return
	}
	meta.Expired = true
	if err := m.saveMeta(meta); err != nil {
		log.Printf("desktop-engine: save platform metadata: %v", err)
	}
}

// accessToken returns a valid access token for the connected platform,
// refreshing (and storing the rotated refresh token) when the cached one is
// missing or within platformRefreshSkew of expiry. Refreshes are serialized
// by refreshSem; callers that waited get the refreshed cached token. A
// rejected refresh marks the connection expired. The refresh itself runs
// without mu.
//
// ctx only bounds how long this caller waits. Once a refresh is sent it runs
// to completion on a detached context (bounded by platformRefreshLimit) and
// its result is stored even if the caller has gone: the server consumes the
// old refresh token as soon as it accepts the request, so abandoning the
// response would lose the rotated token and sign the user out.
func (m *platformManager) accessToken(ctx context.Context) (string, string, error) {
	return m.refreshDetached(ctx, false, "")
}

// refreshAfterReject is called when the platform rejected the access token
// rejected (401 with error="invalid_token"). Under the refresh semaphore it refreshes only if the
// cached token is still the rejected one; otherwise another caller already
// refreshed and the newer cached token is returned. So concurrent 401s cause
// one refresh. A rejected refresh marks the connection expired.
func (m *platformManager) refreshAfterReject(ctx context.Context, rejected string) (string, string, error) {
	return m.refreshDetached(ctx, true, rejected)
}

// markExpired marks the sign-in to platformURL rejected after the platform
// refused rejected, a freshly refreshed access token. It does nothing when
// that sign-in is no longer the current one: a disconnect, a sign-in to
// another platform, or a newer access token (a new sign-in or another
// refresh) while the request was in flight.
func (m *platformManager) markExpired(platformURL, rejected string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	meta, err := m.loadMeta()
	if err != nil || meta == nil || meta.URL != platformURL {
		return
	}
	if m.access != "" && m.access != rejected {
		return
	}
	m.setExpiredLocked(meta)
}

// refreshDetached runs accessTokenHeld under refreshSem on a detached
// context (see accessToken); ctx bounds only this caller's wait.
func (m *platformManager) refreshDetached(ctx context.Context, force bool, rejected string) (string, string, error) {
	select {
	case m.refreshSem <- struct{}{}:
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-m.refreshSem
		return "", "", err
	}
	type result struct {
		url, token string
		err        error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-m.refreshSem }()
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), platformRefreshLimit)
		defer cancel()
		u, tok, err := m.accessTokenHeld(rctx, force, rejected)
		done <- result{u, tok, err}
	}()
	select {
	case r := <-done:
		return r.url, r.token, r.err
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
}

// accessTokenHeld is accessToken's body; the caller holds refreshSem. With
// force, a cached access token equal to rejected is dropped first, so it is
// refreshed even though it has not expired yet.
func (m *platformManager) accessTokenHeld(ctx context.Context, force bool, rejected string) (string, string, error) {
	m.mu.Lock()
	meta, err := m.loadMeta()
	if err != nil {
		m.mu.Unlock()
		return "", "", err
	}
	if meta == nil {
		m.mu.Unlock()
		return "", "", errPlatformNotConnected
	}
	if meta.Expired {
		m.mu.Unlock()
		return "", "", errPlatformExpired
	}
	if force && m.access == rejected {
		m.access, m.accessURL, m.accessExp = "", "", time.Time{}
	}
	if m.access != "" && m.accessURL == meta.URL && time.Until(m.accessExp) > platformRefreshSkew {
		tok := m.access
		m.mu.Unlock()
		return meta.URL, tok, nil
	}
	t, err := m.loadTokens(meta.URL)
	if errors.Is(err, ErrSecretNotFound) {
		m.setExpiredLocked(meta)
		m.mu.Unlock()
		return "", "", errPlatformExpired
	}
	if err != nil {
		m.mu.Unlock()
		return "", "", err
	}
	gen, platformURL := m.gen, meta.URL
	m.mu.Unlock()

	fresh, rerr := client.RefreshOAuthTokenContext(ctx, platformURL, t.RefreshToken)

	m.mu.Lock()
	cur, _ := m.loadMeta()
	if m.gen != gen || cur == nil || cur.URL != platformURL {
		// A disconnect or a new sign-in happened meanwhile: drop the result.
		m.mu.Unlock()
		if rerr == nil {
			m.revoke(platformURL, fresh.RefreshToken)
		}
		return "", "", errPlatformNotConnected
	}
	if rerr != nil {
		if client.IsOAuthInvalidGrant(rerr) {
			m.setExpiredLocked(cur)
			m.mu.Unlock()
			return "", "", errPlatformExpired
		}
		m.mu.Unlock()
		return "", "", fmt.Errorf("refresh the platform sign-in: %w", rerr)
	}
	next := &platformTokens{RefreshToken: fresh.RefreshToken, RefreshExpiresAt: fresh.RefreshExpiresAt}
	if next.RefreshToken == "" {
		next.RefreshToken, next.RefreshExpiresAt = t.RefreshToken, t.RefreshExpiresAt
	}
	if err := m.storeTokens(platformURL, next); err != nil {
		m.mu.Unlock()
		return "", "", fmt.Errorf("save the refreshed platform sign-in: %w", err)
	}
	m.access, m.accessURL, m.accessExp = fresh.AccessToken, platformURL, fresh.AccessExpiresAt
	// A refresh reports the scopes the sign-in holds; record them so a
	// sign-in saved before scopes were tracked learns them.
	if len(fresh.Scopes) > 0 && !slices.Equal(cur.Scopes, fresh.Scopes) {
		cur.Scopes = fresh.Scopes
		if err := m.saveMeta(cur); err != nil {
			log.Printf("desktop-engine: save platform scopes: %v", err)
		}
	}
	m.mu.Unlock()
	return platformURL, fresh.AccessToken, nil
}

// discover checks that platformURL serves OAuth authorization server
// metadata, and returns the scopes it offers the desktop client
// (astonish_cli_scopes; nil on an older platform).
func (m *platformManager) discover(ctx context.Context, platformURL string) ([]string, *connectFailure) {
	ctx, cancel := context.WithTimeout(ctx, platformHTTPTimeout)
	defer cancel()
	host := hostOf(platformURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, platformURL+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return nil, failWith(ConnectInvalidURL, err.Error())
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, failWith(ConnectUnreachable, "Could not reach "+host+".")
	}
	defer resp.Body.Close()
	notAstonish := failWith(ConnectNotAstonish, host+" is not an Astonish platform.")
	if resp.StatusCode != http.StatusOK {
		return nil, notAstonish
	}
	var doc struct {
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		CLIScopes             []string `json:"astonish_cli_scopes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxPlatformBody)).Decode(&doc); err != nil || doc.AuthorizationEndpoint == "" {
		return nil, notAstonish
	}
	return doc.CLIScopes, nil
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
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		return nil, tooOld(host)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, failWith(ConnectFailure, host+": the server rejected the new sign-in.")
	case resp.StatusCode != http.StatusOK:
		return nil, failWith(ConnectFailure, fmt.Sprintf("%s answered status %d.", host, resp.StatusCode))
	}
	var who whoAmIResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxPlatformBody)).Decode(&who); err != nil {
		return nil, failWith(ConnectNotAstonish, host+" is not an Astonish platform.")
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

// finishFlow records f's final status; the first final status wins.
// cancelFlow never cancels a stored sign-in, so a flow is never reported
// cancelled while its sign-in was kept.
func (m *platformManager) finishFlow(f *connectFlow, st ConnectStatus, code ConnectError, msg string, info *PlatformInfo) {
	m.flowMu.Lock()
	defer m.flowMu.Unlock()
	if f.status != ConnectPending {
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

// cancelFlow cancels f unless its sign-in is already stored (then the flow
// reports done). It holds mu, which store also holds while it checks the
// flow's context, so a sign-in is either stored or cancelled, never both.
func (m *platformManager) cancelFlow(f *connectFlow) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f.stored {
		return
	}
	f.cancel()
	m.finishFlow(f, ConnectCancelled, "", "", nil)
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
		Scopes: tokens.Scopes, OfferedScopes: f.offered,
	}
	if m.beforeStore != nil {
		m.beforeStore()
	}
	info, err := m.store(ctx, f, meta, tokens)
	if errors.Is(err, errConnectCancelled) {
		revokeNew()
		m.finishFlow(f, ConnectCancelled, "", "", nil)
		return
	}
	if err != nil {
		log.Printf("desktop-engine: store platform sign-in: %v", err)
		revokeNew()
		m.finishFlow(f, ConnectFailed, ConnectFailure, err.Error(), nil)
		return
	}
	if m.afterStore != nil {
		m.afterStore()
	}
	log.Printf("desktop-engine: connected to platform %s", hostOf(f.url))
	m.finishFlow(f, ConnectDone, "", "", &info)
}

// store saves a successful sign-in (refresh token to the secret store,
// access token in memory), replacing any previous sign-in, to this or
// another platform; the previous refresh token is revoked afterwards. f
// (nil in tests) is marked stored. When ctx is already cancelled nothing is
// stored and errConnectCancelled is returned.
func (m *platformManager) store(ctx context.Context, f *connectFlow, meta *platformMeta, t *client.Tokens) (PlatformInfo, error) {
	m.mu.Lock()
	if ctx != nil && ctx.Err() != nil {
		m.mu.Unlock()
		return PlatformInfo{}, errConnectCancelled
	}
	var prevURL, prevRefresh string
	if old, _ := m.loadMeta(); old != nil {
		prevURL = old.URL
		if ot, err := m.loadTokens(old.URL); err == nil {
			prevRefresh = ot.RefreshToken
		}
		if old.URL != meta.URL {
			if err := m.secrets.Delete(old.URL); err != nil {
				log.Printf("desktop-engine: delete previous platform sign-in: %v", err)
			}
		}
	}
	if err := m.storeTokens(meta.URL, &platformTokens{RefreshToken: t.RefreshToken, RefreshExpiresAt: t.RefreshExpiresAt}); err != nil {
		m.mu.Unlock()
		log.Printf("desktop-engine: keychain: %v", err)
		return PlatformInfo{}, errors.New("could not save the sign-in to the Keychain")
	}
	meta.Expired = false
	if err := m.saveMeta(meta); err != nil {
		_ = m.secrets.Delete(meta.URL)
		m.mu.Unlock()
		return PlatformInfo{}, fmt.Errorf("could not save the platform settings: %w", err)
	}
	m.gen++
	m.access, m.accessURL, m.accessExp = t.AccessToken, meta.URL, t.AccessExpiresAt
	if f != nil {
		f.stored = true
	}
	m.mu.Unlock()
	// The sign-in read the platform's offer (f.offered) at f.offeredAt: the
	// next background re-read is due offerRecheck from that read, not at
	// once, and not offerRecheck from the end of a slow sign-in either.
	checked := time.Now()
	if f != nil && !f.offeredAt.IsZero() {
		checked = f.offeredAt
	}
	m.offerMu.Lock()
	m.offerChecked = checked
	m.offerMu.Unlock()
	if m.onSignInChange != nil {
		m.onSignInChange()
	}
	if prevRefresh != "" && prevRefresh != t.RefreshToken {
		m.revoke(prevURL, prevRefresh)
	}
	return infoFromMeta(meta, PlatformConnected), nil
}

// disconnect deletes the stored sign-in and then revokes it (best effort).
// It is idempotent.
func (m *platformManager) disconnect() error {
	m.mu.Lock()
	meta, err := m.loadMeta()
	if err != nil {
		log.Printf("desktop-engine: platform metadata: %v", err)
	}
	var refresh string
	if meta != nil {
		if t, err := m.loadTokens(meta.URL); err == nil {
			refresh = t.RefreshToken
		}
		if err := m.secrets.Delete(meta.URL); err != nil {
			m.mu.Unlock()
			return fmt.Errorf("could not delete the sign-in from the Keychain: %w", err)
		}
	}
	m.gen++
	m.access, m.accessURL, m.accessExp = "", "", time.Time{}
	err = m.removeMeta()
	m.mu.Unlock()
	if m.onSignInChange != nil {
		m.onSignInChange()
	}
	if err != nil {
		return err
	}
	if meta != nil {
		m.revoke(meta.URL, refresh)
		log.Printf("desktop-engine: disconnected from platform %s", hostOf(meta.URL))
	}
	return nil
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
	mux.HandleFunc("POST "+pathPlatformConnect+"/{id}"+pathPlatformConnectOpen, s.needPlatform(s.handlePlatformConnectOpen))
	mux.HandleFunc("POST "+pathPlatformDisconnect, s.needPlatform(s.handlePlatformDisconnect))
	// The gateway (gateway.go). withRemote (server routes) sends every
	// /local/v1/remote/, /local/v1/remote-apps/, /local/v1/remote-bots/ and
	// /local/v1/remote-code/ request to handleRemote
	// before the mux sees it; these registrations are only a fallback for
	// muxes built without withRemote (tests serving registerPlatformRoutes
	// directly).
	mux.HandleFunc(pathRemote, s.needPlatform(s.handleRemote))
	mux.HandleFunc(pathRemoteApps, s.needPlatform(s.handleRemote))
	mux.HandleFunc(pathRemoteBots, s.needPlatform(s.handleRemote))
	mux.HandleFunc(pathRemoteCode, s.needPlatform(s.handleRemote))
	// The Bot computer view (vnc.go): tickets need the engine token; the
	// ticketed /local/v1/vnc/ route is served by withVNC before the mux.
	mux.HandleFunc("POST "+pathVNCTickets, s.needPlatform(s.handleVNCTicket))
	// The Code Cloud terminal (code_terminal.go): the same, with the
	// ticketed /local/v1/code-terminal/ route served by withCodeTerminal.
	mux.HandleFunc("POST "+pathCodeTerminalTickets, s.needPlatform(s.handleCodeTerminalTicket))
	// Code Cloud previews (code_preview.go): the engine token opens a
	// loopback preview listener; the listener itself is a separate server.
	mux.HandleFunc("POST "+pathCodePreviews, s.needPlatform(s.handleCodePreview))
}

// withRemote sends every gateway (/local/v1/remote/, /local/v1/remote-apps/,
// /local/v1/remote-bots/, /local/v1/remote-code/) request to the gateway before
// the mux sees it: the mux would answer a path with ".." or "//" with a
// redirect to the cleaned path (possibly another engine route) instead of
// refusing it.
func (s *server) withRemote(next http.Handler) http.Handler {
	remote := s.needPlatform(s.handleRemote)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isRemotePath(r) {
			remote(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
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

func (s *server) handlePlatform(w http.ResponseWriter, r *http.Request) {
	s.platform.startOfferRefresh(r.Context())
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
	offered, fail := m.discover(r.Context(), platformURL)
	offeredAt := time.Now()
	if fail != nil {
		writeConnectError(w, http.StatusBadGateway, fail)
		return
	}
	pending, err := client.StartOAuthLogin(platformURL, client.OAuthLoginOptions{SuccessHTML: platformSuccessHTML, Timeout: m.loginTimeout, OptionalScopes: client.DesktopOptionalScopes})
	if err != nil {
		writeConnectError(w, http.StatusInternalServerError, failWith(ConnectFailure, err.Error()))
		return
	}
	if pending.ScopeWarning != nil {
		// The sign-in asks for chat only; the app's "Tools are turned off"
		// notice (scopes without chat:tools) tells the user to sign in again.
		log.Printf("desktop-engine: %v; signing in to %s for chat only", pending.ScopeWarning, hostOf(platformURL))
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := &connectFlow{id: newFlowID(), url: platformURL, authorizeURL: pending.AuthorizeURL, offered: offered, offeredAt: offeredAt, cancel: cancel, status: ConnectPending}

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
		m.cancelFlow(other)
	}

	opened := false
	if body.Open == nil || *body.Open {
		opened = m.openBrowser(r.Context(), pending.AuthorizeURL)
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
	m.cancelFlow(f)
	w.WriteHeader(http.StatusNoContent)
}

// openBrowser opens u in the system browser and reports whether the launch
// succeeded.
func (m *platformManager) openBrowser(ctx context.Context, u string) bool {
	open := m.opener
	if open == nil {
		open = startDetached
	}
	prog := "open"
	if runtime.GOOS != "darwin" {
		prog = "xdg-open"
	}
	return open(prog, []string{u}, LoginEnv(ctx)) == nil
}

// handlePlatformConnectOpen opens a pending flow's authorize URL again.
func (s *server) handlePlatformConnectOpen(w http.ResponseWriter, r *http.Request) {
	m := s.platform
	m.flowMu.Lock()
	f := m.flows[r.PathValue("id")]
	var pending bool
	var u string
	if f != nil {
		pending, u = f.status == ConnectPending, f.authorizeURL
	}
	m.flowMu.Unlock()
	if f == nil {
		writeError(w, http.StatusNotFound, "sign-in not found")
		return
	}
	if !pending || u == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "this sign-in is no longer waiting for the browser", "code": "not_pending"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"opened": m.openBrowser(r.Context(), u)})
}

func (s *server) handlePlatformDisconnect(w http.ResponseWriter, _ *http.Request) {
	if err := s.platform.disconnect(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.platform.info())
}

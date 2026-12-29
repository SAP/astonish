package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/store"
)

// GitHub hosts. Code Cloud talks to the server's default GitHub host (from
// ASTONISH_GITHUB_*, github.com unless overridden; the only host offering
// sign-in through the GitHub plugin) and to any other GitHub server a user connects with
// a personal access token. A host is identified by its normalized web URL
// ("https://github.example.com"); one connection per host and user.
//
// Each connection is one internal (daemon-only) personal credential:
//   - the default host keeps codeGitHubCredential (existing sign-ins remain
//     valid);
//   - other hosts use codeGitHubCredential + "@" + <web URL>.
//
// Credential fields: Token = the token, AuthURL = web URL, TokenURL = API
// URL, Username = GitHub login, Scope = how it was made ("oauth" | "pat").

const (
	codeGitHubKindOAuth = "oauth"
	codeGitHubKindPAT   = "pat"
)

// codeGitHubHostCredPrefix prefixes the credential name of a non-default
// host connection.
const codeGitHubHostCredPrefix = codeGitHubCredential + "@"

// CodeGitHubConnection is one stored GitHub connection (never the token).
type CodeGitHubConnection struct {
	Host      string `json:"host"`
	Label     string `json:"label"`
	APIURL    string `json:"apiUrl"`
	Kind      string `json:"kind"`
	Login     string `json:"login,omitempty"`
	AvatarURL string `json:"avatarUrl,omitempty"`
	Default   bool   `json:"default"`
}

// codeGitAllowHTTP lets GitHub hosts, clone URLs and host-side git use plain
// http. Test setups only (ASTONISH_CODE_GITHUB_ALLOW_HTTP): a token sent over
// http is readable by anyone on the path.
var codeGitAllowHTTP = codeEnvBool("ASTONISH_CODE_GITHUB_ALLOW_HTTP")

// codeGitAllowFile lets clone URLs and host-side git use file:// remotes.
// Test setups only (ASTONISH_CODE_GIT_ALLOW_FILE; the smoke harness's fake
// GitHub serves local bare repositories): a file:// clone URL from a hostile
// host would make the daemon read or write its own disk.
var codeGitAllowFile = codeEnvBool("ASTONISH_CODE_GIT_ALLOW_FILE")

// CodeCloudInsecureTestFlags lists the test-only environment variables that
// are set (the daemon warns about them at startup).
func CodeCloudInsecureTestFlags() []string {
	var out []string
	if codeGitAllowHTTP {
		out = append(out, "ASTONISH_CODE_GITHUB_ALLOW_HTTP")
	}
	if codeGitAllowFile {
		out = append(out, "ASTONISH_CODE_GIT_ALLOW_FILE")
	}
	return out
}

func codeEnvBool(name string) bool {
	v, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(name)))
	return err == nil && v
}

// errCodeUnexpectedRepoURL is returned when GitHub reports a clone URL that
// is not on the connection's host.
var errCodeUnexpectedRepoURL = errors.New("GitHub returned an unexpected repository URL")

// codeHostPort is u's lowercase host with the scheme's default port stripped.
func codeHostPort(scheme string, u *url.URL) string {
	host := strings.ToLower(u.Host)
	switch scheme {
	case "https":
		host = strings.TrimSuffix(host, ":443")
	case "http":
		host = strings.TrimSuffix(host, ":80")
	}
	return host
}

// codeValidCloneURL checks that a clone URL reported by GitHub points at the
// connection's host (https, or http when codeGitAllowHTTP) and carries no
// credentials. file:// is accepted only when codeGitAllowFile (tests).
func codeValidCloneURL(host, cloneURL string) error {
	cloneURL = strings.TrimSpace(cloneURL)
	u, err := url.Parse(cloneURL)
	if err != nil || cloneURL == "" || u.User != nil {
		return errCodeUnexpectedRepoURL
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme == "file":
		if codeGitAllowFile {
			return nil
		}
		return errCodeUnexpectedRepoURL
	case scheme == "https", scheme == "http" && codeGitAllowHTTP:
	default:
		return errCodeUnexpectedRepoURL
	}
	h, err := url.Parse(host)
	if err != nil || h.Host == "" || u.Host == "" {
		return errCodeUnexpectedRepoURL
	}
	if codeHostPort(scheme, u) != codeHostPort(strings.ToLower(h.Scheme), h) {
		return errCodeUnexpectedRepoURL
	}
	return nil
}

// codeDefaultGitHost is the normalized web URL of the server's default host.
// An operator-configured default that does not normalize (e.g. plain http
// without ASTONISH_CODE_GITHUB_ALLOW_HTTP) is trusted as is.
func codeDefaultGitHost() string {
	h, err := codeNormalizeGitHost(codeGitHubConfig().WebURL)
	if err != nil {
		return strings.TrimRight(codeGitHubConfig().WebURL, "/")
	}
	return h
}

// codeNormalizeGitHost validates a GitHub web URL and returns scheme://host
// (lowercase, no path). Only https URLs (http too when the test-only
// codeGitAllowHTTP is set) without credentials, path, query or fragment are
// accepted.
func codeNormalizeGitHost(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("Enter the GitHub server URL")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("Enter a valid GitHub server URL, e.g. https://github.example.com")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && (scheme != "http" || !codeGitAllowHTTP) {
		return "", errors.New("The GitHub server URL must start with https://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return "", errors.New("Enter only the GitHub server address, e.g. https://github.example.com")
	}
	host := codeHostPort(scheme, u)
	// The REST API host of github.com is not a web host.
	if host == "api.github.com" {
		host = "github.com"
	}
	return scheme + "://" + host, nil
}

// codeGitHostLabel is the host name shown to users.
func codeGitHostLabel(host string) string {
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		return u.Host
	}
	return host
}

// codeIsDefaultGitHost reports whether host is the server's default host
// (empty means default).
func codeIsDefaultGitHost(host string) bool {
	return host == "" || host == codeDefaultGitHost()
}

// codeGitHostConfig returns the GitHub endpoints of host. The default host
// uses the server configuration; any other host is GitHub Enterprise Server
// style: REST API at <web URL>/api/v3, personal access tokens only.
func codeGitHostConfig(host string) githubclient.Config {
	cfg := codeGitHubConfig()
	if codeIsDefaultGitHost(host) {
		return cfg
	}
	return githubclient.Config{WebURL: host, APIURL: host + "/api/v3", HTTP: cfg.HTTP}
}

// codeGitHubCredName is the credential holding the connection for host.
func codeGitHubCredName(host string) string {
	if codeIsDefaultGitHost(host) {
		return codeGitHubCredential
	}
	return codeGitHubHostCredPrefix + host
}

// codeProjectGitHost is the GitHub host of p: the host stored when it was
// imported or published, else (projects from before multi-host support) the
// server's default host — the only host those could use.
func codeProjectGitHost(p *store.CodeProject) string {
	if p != nil && p.Setup.GitHost != "" {
		if h, err := codeNormalizeGitHost(p.Setup.GitHost); err == nil {
			return h
		}
	}
	return codeDefaultGitHost()
}

// errCodeGitHubHostNotConnected is the not-connected error for host. The
// message always contains "Connect GitHub" (clients key on it).
func errCodeGitHubHostNotConnected(host string) error {
	if codeIsDefaultGitHost(host) {
		return errCodeGitHubNotConnected
	}
	return fmt.Errorf("Connect GitHub (%s) first", codeGitHostLabel(host))
}

// codeGitHubTokenForHost returns the caller's token for host.
func codeGitHubTokenForHost(r *http.Request, host string) (string, error) {
	if codeIsDefaultGitHost(host) {
		return codeGitHubToken(r)
	}
	tok, err := CodeGitHubTokenFromHost(r.Context(), codeGitHubCredStore(r), host)
	if err != nil {
		return "", errCodeGitHubHostNotConnected(host)
	}
	return tok, nil
}

// CodeGitHubTokenFromHost reads a user's token for host from their personal
// credential store (background jobs such as the refresh loop). An empty
// host means the default host.
func CodeGitHubTokenFromHost(ctx context.Context, cs store.CredentialStore, host string) (string, error) {
	if cs == nil {
		return "", errCodeGitHubNotConnected
	}
	if h, err := codeNormalizeGitHost(host); err == nil {
		host = h
	}
	cred := cs.Get(ctx, codeGitHubCredName(host))
	if cred == nil || cred.Token == "" {
		return "", errCodeGitHubHostNotConnected(host)
	}
	return cred.Token, nil
}

// codeProjectToken is the caller's token for p's GitHub host.
func codeProjectToken(r *http.Request, p *store.CodeProject) (string, error) {
	return codeGitHubTokenFn(r, codeProjectGitHost(p))
}

// codeSessionToken is the caller's token for the host of the project a
// session is bound to (the default host for standalone sessions).
func codeSessionToken(r *http.Request, sessionID string) string {
	var p *store.CodeProject
	if ps := codeProjectStore(r); ps != nil && sessionID != "" {
		p = codeBoundProject(r, sessionID)
	}
	tok, _ := codeProjectToken(r, p)
	return tok
}

// codeRequestGitHost resolves the ?host= (or body) host of a request: empty
// means the default host.
func codeRequestGitHost(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return codeDefaultGitHost(), nil
	}
	h, err := codeNormalizeGitHost(raw)
	if err != nil && strings.TrimRight(strings.TrimSpace(raw), "/") == codeDefaultGitHost() {
		// The operator-configured default host is trusted as is.
		return codeDefaultGitHost(), nil
	}
	return h, err
}

// codeGitHubConnections lists the caller's stored connections, the default
// host first.
func codeGitHubConnections(ctx context.Context, cs store.CredentialStore) []CodeGitHubConnection {
	out := []CodeGitHubConnection{}
	if cs == nil {
		return out
	}
	def := codeDefaultGitHost()
	conn := func(host string, cred *store.Credential) CodeGitHubConnection {
		kind := cred.Scope
		if kind != codeGitHubKindPAT {
			kind = codeGitHubKindOAuth
		}
		c := CodeGitHubConnection{Host: host, Label: codeGitHostLabel(host), APIURL: codeGitHostConfig(host).APIURL, Kind: kind, Login: cred.Username, Default: host == def}
		return c
	}
	if cred := cs.Get(ctx, codeGitHubCredential); cred != nil && cred.Token != "" {
		out = append(out, conn(def, cred))
	}
	var others []CodeGitHubConnection
	for name := range cs.List(ctx) {
		host, ok := strings.CutPrefix(name, codeGitHubHostCredPrefix)
		if !ok || host == def {
			continue
		}
		if cred := cs.Get(ctx, name); cred != nil && cred.Token != "" {
			others = append(others, conn(host, cred))
		}
	}
	sort.Slice(others, func(i, j int) bool { return others[i].Host < others[j].Host })
	return append(out, others...)
}

// CodeGitHubConnectionsHandler handles GET /api/code/github/connections:
// the caller's GitHub connections (never tokens) plus the default host and
// whether it offers sign-in through the GitHub plugin.
func CodeGitHubConnectionsHandler(w http.ResponseWriter, r *http.Request) {
	def := codeDefaultGitHost()
	out := map[string]any{
		"defaultHost":  def,
		"defaultLabel": codeGitHostLabel(def),
		"oauth":        false,
		"connections":  codeGitHubConnections(r.Context(), codeGitHubCredStore(r)),
	}
	if si := codeGitHubSignInCachedClient(r); si != nil {
		out["oauth"], out["signInPlugin"] = true, si.PluginName
	}
	respondJSON(w, http.StatusOK, out)
}

// CodeGitHubTokenConnectHandler handles POST /api/code/github/connections
// {url?, token}: connects a GitHub host with a personal access token. The
// token is checked against the host's GET /user before it is stored, and
// replaces any existing connection for that host. Connecting a host other
// than the default one is reserved for team/org admins (personal mode: the
// owner): the daemon will call that server and run git against it.
func CodeGitHubTokenConnectHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	host, err := codeRequestGitHost(req.URL)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !codeIsDefaultGitHost(host) && !RequireTeamAdmin(w, r) {
		return
	}
	tok := strings.TrimSpace(req.Token)
	if tok == "" || len(tok) > 1024 || strings.ContainsAny(tok, " \t\r\n") {
		respondError(w, http.StatusBadRequest, "Paste a personal access token")
		return
	}
	cs := codeGitHubCredStore(r)
	if cs == nil {
		respondError(w, http.StatusServiceUnavailable, "credential store unavailable")
		return
	}
	cfg := codeGitHostConfig(host)
	ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
	defer cancel()
	u, err := cfg.WithToken(tok).User(ctx)
	if err != nil {
		var apiErr *githubclient.APIError
		switch {
		case errors.Is(err, githubclient.ErrUnauthorized):
			respondError(w, http.StatusBadRequest, codeGitHostLabel(host)+" rejected the token — check that it is valid and not expired")
		case errors.As(err, &apiErr):
			respondError(w, http.StatusBadRequest, codeGitHostLabel(host)+" refused the token: "+codeScrub(apiErr.Message, tok))
		default:
			slog.Warn("code github: token check", "host", host, "error", codeScrub(err.Error(), tok))
			respondError(w, http.StatusBadGateway, "Could not reach "+codeGitHostLabel(host)+" — check the URL")
		}
		return
	}
	cred := &store.Credential{Type: store.CredBearer, Token: tok, AuthURL: host, TokenURL: cfg.APIURL, Username: u.Login, Scope: codeGitHubKindPAT}
	if err := cs.Set(r.Context(), codeGitHubCredName(host), cred); err != nil {
		slog.Warn("code github: save credential", "error", err)
		respondError(w, http.StatusInternalServerError, "could not save GitHub connection")
		return
	}
	respondJSON(w, http.StatusOK, CodeGitHubConnection{
		Host: host, Label: codeGitHostLabel(host), APIURL: cfg.APIURL, Kind: codeGitHubKindPAT,
		Login: u.Login, AvatarURL: u.AvatarURL, Default: codeIsDefaultGitHost(host),
	})
}

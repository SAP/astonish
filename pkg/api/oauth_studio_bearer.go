package api

import (
	"context"
	"net/http"
	"path"
	"strings"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

// OAuthTeamAccess reports whether userID is a member of teamSlug in orgSlug.
type OAuthTeamAccess func(ctx context.Context, orgSlug, userID, teamSlug string) (bool, error)

// teamHeader selects the team of one request (like the Studio web client).
const teamHeader = "X-Astonish-Team"

// oauthTokenRecognizer is optionally implemented by a BearerPrincipalValidator
// (the Astonish OAuth server does). It tells an Astonish-issued OAuth access
// token that failed validation (for example an expired one) apart from a
// legacy platform JWT, without validating it.
type oauthTokenRecognizer interface {
	IsOAuthAccessToken(string) bool
}

// oauthRoute is one entry of the OAuth bearer route table.
type oauthRoute struct {
	// prefix matches every path that starts with it.
	prefix string
	// exact, when set, also matches that path exactly.
	exact string
	// capability is the OAuth scope / capability the route requires.
	capability execution.Capability
	// anyCapability, when set, replaces capability: the principal must hold
	// at least one of the listed scopes.
	anyCapability []execution.Capability
	// sessionOnly paths are refused to OAuth bearers even with the scope:
	// an entry matches the path exactly, or as a prefix when it ends in "/".
	sessionOnly []string
	// legacyFallthrough passes a bearer that is not an Astonish OAuth token
	// (a legacy platform JWT) on to the next handler unchanged. Without it
	// such a bearer gets 401 invalid_token, as on /api/studio.
	legacyFallthrough bool
	// userOnly refuses service (client_credentials) principals.
	userOnly bool
	// sessionOnlyMethods are method-specific session-only routes: refused
	// to OAuth bearers even with the scope, like sessionOnly.
	sessionOnlyMethods []routeMethod
}

// routeMethod is one method-specific session-only route. segs are the path
// segments after the leading "/"; "*" matches any one segment. With prefix,
// longer paths match too.
type routeMethod struct {
	method string
	segs   []string
	prefix bool
}

// matches reports whether method and the cleaned path segments segs match.
func (m routeMethod) matches(method string, segs []string) bool {
	if method != m.method || len(segs) < len(m.segs) || (!m.prefix && len(segs) != len(m.segs)) {
		return false
	}
	for i, want := range m.segs {
		if want != "*" && segs[i] != want {
			return false
		}
	}
	return true
}

// codeBrowserOnly are the Code Cloud credential routes: GitHub sign-in,
// token connect and disconnect, secret requirement declarations and secret
// value writes. A token held by a desktop or CLI client must not grant
// itself repository credentials, write secret values, or declare which
// stored credentials a project's containers receive (a declaration can name
// any credential the user already stored), so they need a Studio session.
// Reading secret statuses (GET, no values) stays allowed.
var codeBrowserOnly = []routeMethod{
	{method: http.MethodPost, segs: []string{"api", "code", "github", "oauth"}, prefix: true},
	{method: http.MethodPost, segs: []string{"api", "code", "github", "connections"}},
	{method: http.MethodDelete, segs: []string{"api", "code", "github"}},
	{method: http.MethodPut, segs: []string{"api", "code", "projects", "*", "secrets"}},
	{method: http.MethodPut, segs: []string{"api", "code", "projects", "*", "secrets", "*", "value"}},
}

// oauthBearerRoutes is the table of routes that accept Astonish OAuth bearers.
// Entries are matched in order: the Bots family must precede the generic
// /api/studio/ entry.
var oauthBearerRoutes = []oauthRoute{
	{exact: "/api/studio/bots", prefix: "/api/studio/bots/", capability: execution.CapabilityBots, userOnly: true},
	{prefix: "/api/browser/vnc/", capability: execution.CapabilityBots, anyCapability: []execution.Capability{execution.CapabilityBots, execution.CapabilityCode}, userOnly: true, legacyFallthrough: true},
	{prefix: "/api/studio/", capability: execution.CapabilityChat},
	{exact: "/api/apps", prefix: "/api/apps/", capability: execution.CapabilityApps, sessionOnly: []string{"/api/apps/org", "/api/apps/org/", "/api/apps/promote"}, userOnly: true, legacyFallthrough: true},
	{exact: "/api/code", prefix: "/api/code/", capability: execution.CapabilityCode, userOnly: true, legacyFallthrough: true, sessionOnlyMethods: codeBrowserOnly},
}

// userSignInMessage is the 403 text for a non-user principal on a userOnly
// route, for example "Apps needs a user sign-in". A route open to any of
// several scopes (anyCapability: the computer viewer, used by Bots and Code
// Cloud) gets a neutral text that names no product.
func userSignInMessage(route oauthRoute) string {
	if len(route.anyCapability) > 0 {
		return "The Computer view needs a user sign-in"
	}
	name := string(route.capability)
	if name == "" {
		return "this route needs a user sign-in"
	}
	return strings.ToUpper(name[:1]) + name[1:] + " needs a user sign-in"
}

// capabilities returns the scopes of which the route requires at least one:
// anyCapability, or capability when that list is empty.
func (route oauthRoute) capabilities() []execution.Capability {
	if len(route.anyCapability) > 0 {
		return route.anyCapability
	}
	return []execution.Capability{route.capability}
}

// heldCapability returns the first of the route's scopes the principal
// holds, and false when it holds none of them.
func (route oauthRoute) heldCapability(principal execution.Principal) (execution.Capability, bool) {
	for _, c := range route.capabilities() {
		if principal.HasScope(string(c)) {
			return c, true
		}
	}
	return "", false
}

// oauthRouteFor returns the table entry for path.
func oauthRouteFor(path string) (oauthRoute, bool) {
	for _, route := range oauthBearerRoutes {
		if (route.exact != "" && path == route.exact) || (route.prefix != "" && strings.HasPrefix(path, route.prefix)) {
			return route, true
		}
	}
	return oauthRoute{}, false
}

// isSessionOnly reports whether p is one of route's session-only paths. p is
// cleaned first, so "/api/apps//org", "/api/apps/./org" and "/api/apps/org/"
// match the "/api/apps/org" entry too.
func (route oauthRoute) isSessionOnly(p string) bool {
	cleaned := path.Clean(p)
	for _, entry := range route.sessionOnly {
		if cleaned == entry || (strings.HasSuffix(entry, "/") && strings.HasPrefix(cleaned, entry)) {
			return true
		}
	}
	return false
}

// isSessionOnlyMethod reports whether method and p match one of route's
// method-specific session-only routes. p is cleaned first.
func (route oauthRoute) isSessionOnlyMethod(method, p string) bool {
	if len(route.sessionOnlyMethods) == 0 {
		return false
	}
	segs := strings.Split(strings.TrimPrefix(path.Clean(p), "/"), "/")
	for _, m := range route.sessionOnlyMethods {
		if m.matches(method, segs) {
			return true
		}
	}
	return false
}

// OAuthStudioBearerMiddleware accepts Astonish-issued OAuth access tokens on
// the routes of oauthBearerRoutes. Cookie/platform-session traffic, and every
// other route, remains on PlatformAuthMiddleware's existing path.
//
//   - /api/studio/bots and /api/studio/bots/ require the bots scope and a
//     user principal. A bearer that is not a valid Astonish OAuth token gets
//     401 invalid_token, like the rest of /api/studio.
//   - /api/browser/vnc/ (the Bot and Code Cloud computers) requires the bots
//     or the code scope and a user principal; the handler's session gate
//     checks which one the session needs. A legacy platform JWT is passed on unchanged.
//   - /api/studio/ requires the chat scope. Any bearer there must be a valid
//     Astonish OAuth token holding chat, or it gets 401 invalid_token.
//   - /api/apps and /api/apps/ require the apps scope. A valid OAuth token
//     without it gets 403 insufficient_scope. A bearer that is not an
//     Astonish OAuth token (a legacy platform JWT) is passed on unchanged.
//     The org administration routes (/api/apps/org, /api/apps/org/...,
//     /api/apps/promote) are refused to OAuth tokens: they need a Studio
//     session.
//   - /api/code and /api/code/ (Code Cloud) require the code scope and a
//     user principal. A legacy platform JWT is passed on unchanged. The
//     credential routes (GitHub sign-in, token connect and disconnect,
//     secret value writes) are refused to OAuth tokens: they need a Studio
//     session.
//
// A user principal may pick another team for one request with the
// X-Astonish-Team header (the desktop app's team switcher). The header is
// honoured only after teamAccess confirms the user is a member of that team:
// a non-member gets 403 "user is not a member of this team". There is
// deliberately no owner/admin bypass for OAuth tokens on any route. With a
// nil teamAccess the header is ignored and the token's team is used.
func OAuthStudioBearerMiddleware(validator BearerPrincipalValidator, resolveTenant MCPTenantResolver, teamAccess OAuthTeamAccess, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		route, ok := oauthRouteFor(r.URL.Path)
		if validator == nil || !ok || !strings.HasPrefix(auth, "Bearer ") {
			next.ServeHTTP(w, r)
			return
		}
		if route.capability == execution.CapabilityChat {
			principal, err := validator.ValidateBearer(r.Context(), auth, "", []string{string(execution.CapabilityChat)}, execution.SurfaceStudio)
			if err != nil {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				http.Error(w, "Studio OAuth authentication required", http.StatusUnauthorized)
				return
			}
			if err := (execution.CapabilityAuthorizer{}).Authorize(principal, execution.CapabilityChat); err != nil {
				http.Error(w, "Studio OAuth principal is not authorized", http.StatusForbidden)
				return
			}
			installOAuthPrincipal(w, r, principal, resolveTenant, teamAccess, next)
			return
		}

		// No required scopes: a token that does not validate is not (or no
		// longer) a usable Astonish OAuth token.
		principal, err := validator.ValidateBearer(r.Context(), auth, "", nil, execution.SurfaceStudio)
		recognized := false
		if recognizer, ok := validator.(oauthTokenRecognizer); ok {
			recognized = recognizer.IsOAuthAccessToken(auth)
		}
		if (route.isSessionOnly(r.URL.Path) || route.isSessionOnlyMethod(r.Method, r.URL.Path)) && (err == nil || recognized) {
			respondError(w, http.StatusForbidden, "this route needs a Studio session")
			return
		}
		if err != nil {
			if recognized || !route.legacyFallthrough {
				// An Astonish OAuth token that is invalid (expired): answer
				// like /api/studio so clients refresh on invalid_token.
				// PlatformAuthMiddleware's 401 would lack that error code.
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				http.Error(w, "Studio OAuth authentication required", http.StatusUnauthorized)
				return
			}
			// Not an Astonish OAuth token on a legacyFallthrough route: a
			// legacy platform JWT keeps working, and PlatformAuthMiddleware
			// still rejects invalid ones.
			next.ServeHTTP(w, r)
			return
		}
		held, ok := route.heldCapability(principal)
		if !ok {
			caps := route.capabilities()
			names := make([]string, len(caps))
			for i, c := range caps {
				names[i] = string(c)
			}
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+strings.Join(names, " ")+`"`)
			respondJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "scope": names[0]})
			return
		}
		if err := (execution.CapabilityAuthorizer{}).Authorize(principal, held); err != nil {
			http.Error(w, "Studio OAuth principal is not authorized", http.StatusForbidden)
			return
		}
		// Apps and Bots need a user principal: a service (client_credentials)
		// principal would otherwise act on team apps, team app-state SQL or
		// Bots with no personal store or owner.
		if route.userOnly && (principal.Kind != execution.PrincipalKindUser || principal.Subject == "") {
			respondError(w, http.StatusForbidden, userSignInMessage(route))
			return
		}
		installOAuthPrincipal(w, r, principal, resolveTenant, teamAccess, next)
	})
}

// installOAuthPrincipal resolves the principal's tenant, applies the checked
// X-Astonish-Team override and serves next with the principal, the tenant
// context and the PlatformUser installed.
func installOAuthPrincipal(w http.ResponseWriter, r *http.Request, principal execution.Principal, resolveTenant MCPTenantResolver, teamAccess OAuthTeamAccess, next http.Handler) {
	var err error
	if resolveTenant != nil {
		principal.OrgSlug, principal.TeamSlug, err = resolveTenant(r.Context(), principal.OrgSlug, principal.TeamSlug)
		if err != nil {
			http.Error(w, "Studio OAuth tenant is unavailable", http.StatusForbidden)
			return
		}
	}
	if team := strings.TrimSpace(r.Header.Get(teamHeader)); team != "" && team != principal.TeamSlug &&
		teamAccess != nil && principal.Kind == execution.PrincipalKindUser && principal.Subject != "" {
		ok, err := teamAccess(r.Context(), principal.OrgSlug, principal.Subject, team)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "could not check team membership")
			return
		}
		if !ok {
			respondError(w, http.StatusForbidden, "user is not a member of this team")
			return
		}
		principal.TeamSlug = team
	}
	// Handlers that read X-Astonish-Team directly must see only the
	// checked team: an ignored or padded header is replaced by it.
	if _, present := r.Header[http.CanonicalHeaderKey(teamHeader)]; present {
		r = r.Clone(r.Context())
		r.Header.Set(teamHeader, principal.TeamSlug)
	}
	ctx, err := execution.WithPrincipal(r.Context(), principal)
	if err != nil {
		http.Error(w, "Studio OAuth principal is not authorized", http.StatusForbidden)
		return
	}
	ctx = store.WithTenantContext(ctx, &store.TenantContext{OrgSlug: principal.OrgSlug, TeamSlug: principal.TeamSlug, UserID: principal.Subject})
	if principal.Kind == execution.PrincipalKindUser && principal.Subject != "" {
		ctx = WithPlatformUser(ctx, &PlatformUser{
			ID:       principal.Subject,
			OrgSlug:  principal.OrgSlug,
			TeamSlug: principal.TeamSlug,
		})
	}
	next.ServeHTTP(w, r.WithContext(ctx))
}

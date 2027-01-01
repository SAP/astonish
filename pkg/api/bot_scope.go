package api

import (
	"net/http"

	"github.com/SAP/astonish/pkg/execution"
)

// Bot and Code Cloud sessions behind the generic session routes.
//
// /api/studio/sessions/... and the other generic Studio session routes take
// the chat scope (oauthBearerRoutes). A Bot's sessions (app BotAppName) are
// reachable there by id too, so every such route also requires the bots
// scope for an OAuth principal once it knows the session is a Bot's.
// Cookie sessions and legacy bearers carry no OAuth principal and are not
// affected.

// The same holds for Code Cloud sessions (app CodeCloudAppName), which need
// the code scope. appScope is the table of apps whose sessions need a scope
// beyond chat.

// scopedApps is the one table of apps whose sessions need a scope beyond
// chat: each entry names the app test and the capability it needs. appScope
// and scopedAppScopes (the fail-closed set) both derive from it, so a new
// scoped app is added in one place.
var scopedApps = []struct {
	is    func(app string) bool
	scope execution.Capability
}{
	{IsBotApp, execution.CapabilityBots},
	{IsCodeCloudApp, execution.CapabilityCode},
}

// appScope returns the scope an OAuth principal needs, beyond chat, to reach
// a session of app, or "" when chat is enough.
func appScope(app string) execution.Capability {
	for _, entry := range scopedApps {
		if entry.is(app) {
			return entry.scope
		}
	}
	return ""
}

// scopedAppScopes are the scopes of scopedApps, in table order, for checks
// that fail closed when the session's app is unknown.
var scopedAppScopes = func() []execution.Capability {
	scopes := make([]execution.Capability, 0, len(scopedApps))
	for _, entry := range scopedApps {
		scopes = append(scopes, entry.scope)
	}
	return scopes
}()

// scopeRequiredError is returned by lookups that found a session whose app
// needs Scope for an OAuth principal without it. Check it with errors.As.
type scopeRequiredError struct {
	Scope execution.Capability
}

func (e *scopeRequiredError) Error() string { return "insufficient_scope: " + string(e.Scope) }

// oauthLacksScope reports whether r is from an OAuth principal without scope.
func oauthLacksScope(r *http.Request, scope execution.Capability) bool {
	p, ok := execution.PrincipalFromContext(r.Context())
	return ok && p.Authentication == execution.AuthMethodOAuth && !p.HasScope(string(scope))
}

// oauthLacksBots reports whether r is from an OAuth principal without the
// bots scope.
func oauthLacksBots(r *http.Request) bool {
	return oauthLacksScope(r, execution.CapabilityBots)
}

// appAllowed reports whether r may reach a session of app: Bot sessions need
// the bots scope and Code Cloud sessions the code scope from OAuth
// principals.
func appAllowed(r *http.Request, app string) bool {
	scope := appScope(app)
	return scope == "" || !oauthLacksScope(r, scope)
}

// requireAppAllowed answers 403 insufficient_scope (with the app's scope)
// and returns false when r may not reach a session of app.
func requireAppAllowed(w http.ResponseWriter, r *http.Request, app string) bool {
	if appAllowed(r, app) {
		return true
	}
	respondScopeRequired(w, appScope(app))
	return false
}

// appScopeError is appAllowed as an error: a *scopeRequiredError when r may
// not reach a session of app, else nil.
func appScopeError(r *http.Request, app string) error {
	if appAllowed(r, app) {
		return nil
	}
	return &scopeRequiredError{Scope: appScope(app)}
}

// respondScopeRequired answers an OAuth request that lacks scope.
func respondScopeRequired(w http.ResponseWriter, scope execution.Capability) {
	w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+string(scope)+`"`)
	respondJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "scope": string(scope)})
}

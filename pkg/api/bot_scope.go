package api

import (
	"errors"
	"net/http"

	"github.com/SAP/astonish/pkg/execution"
)

// Bot sessions behind the generic session routes.
//
// /api/studio/sessions/... and the other generic Studio session routes take
// the chat scope (oauthBearerRoutes). A Bot's sessions (app BotAppName) are
// reachable there by id too, so every such route also requires the bots
// scope for an OAuth principal once it knows the session is a Bot's.
// Cookie sessions and legacy bearers carry no OAuth principal and are not
// affected.

// errBotsScopeRequired is returned by lookups that found a Bot session for an
// OAuth principal without the bots scope.
var errBotsScopeRequired = errors.New("insufficient_scope: bots")

// oauthLacksBots reports whether r is from an OAuth principal without the
// bots scope.
func oauthLacksBots(r *http.Request) bool {
	p, ok := execution.PrincipalFromContext(r.Context())
	return ok && p.Authentication == execution.AuthMethodOAuth && !p.HasScope(string(execution.CapabilityBots))
}

// botAppAllowed reports whether r may reach a session of app: Bot sessions
// need the bots scope from OAuth principals.
func botAppAllowed(r *http.Request, app string) bool {
	return !IsBotApp(app) || !oauthLacksBots(r)
}

// requireBotAppAllowed answers 403 insufficient_scope (scope bots) and
// returns false when r may not reach a session of app.
func requireBotAppAllowed(w http.ResponseWriter, r *http.Request, app string) bool {
	if botAppAllowed(r, app) {
		return true
	}
	respondBotsScopeRequired(w)
	return false
}

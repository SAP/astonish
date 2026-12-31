package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

// OAuthTeamAccess reports whether userID is a member of teamSlug in orgSlug.
type OAuthTeamAccess func(ctx context.Context, orgSlug, userID, teamSlug string) (bool, error)

// teamHeader selects the team of one request (like the Studio web client).
const teamHeader = "X-Astonish-Team"

// OAuthStudioBearerMiddleware accepts only Astonish-issued OAuth access tokens
// for the extension-facing Studio chat endpoints. Cookie/platform-session traffic
// remains on PlatformAuthMiddleware's existing path.
//
// A user principal may pick another team for one request with the
// X-Astonish-Team header (the desktop app's team switcher). The header is
// honoured only after teamAccess confirms the user is a member of that team:
// a non-member gets 403 "user is not a member of this team". There is
// deliberately no owner/admin bypass for OAuth tokens. With a nil teamAccess
// the header is ignored and the token's team is used.
func OAuthStudioBearerMiddleware(validator BearerPrincipalValidator, resolveTenant MCPTenantResolver, teamAccess OAuthTeamAccess, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if validator == nil || !strings.HasPrefix(r.URL.Path, "/api/studio/") || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			next.ServeHTTP(w, r)
			return
		}
		principal, err := validator.ValidateBearer(r.Context(), r.Header.Get("Authorization"), "", []string{string(execution.CapabilityChat)}, execution.SurfaceStudio)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			http.Error(w, "Studio OAuth authentication required", http.StatusUnauthorized)
			return
		}
		if err := (execution.CapabilityAuthorizer{}).Authorize(principal, execution.CapabilityChat); err != nil {
			http.Error(w, "Studio OAuth principal is not authorized", http.StatusForbidden)
			return
		}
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
	})
}

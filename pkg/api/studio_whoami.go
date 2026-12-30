package api

import (
	"net/http"

	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/version"
	"github.com/gorilla/mux"
)

// DesktopAPILevel is the desktop compatibility level of /api/studio/*.
// Bump it only for a breaking /api/studio/* change the desktop app relies on;
// the desktop app refuses servers that report a lower level (or no whoami).
const DesktopAPILevel = 1

// StudioWhoAmI is the response of GET /api/studio/whoami.
type StudioWhoAmI struct {
	User   StudioWhoAmIUser   `json:"user"`
	Org    string             `json:"org"`
	Team   string             `json:"team"`
	Server StudioWhoAmIServer `json:"server"`
}

// StudioWhoAmIUser identifies the signed-in user.
type StudioWhoAmIUser struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
}

// StudioWhoAmIServer describes the server's version and desktop compatibility.
type StudioWhoAmIServer struct {
	Version    string `json:"version"`
	DesktopAPI int    `json:"desktopApi"`
}

// StudioWhoAmIHandler handles GET /api/studio/whoami. It reports the
// authenticated platform user (set by OAuthStudioBearerMiddleware or
// PlatformAuthMiddleware), the server version and DesktopAPILevel.
func StudioWhoAmIHandler(backend store.PlatformBackend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pu := GetPlatformUser(r)
		if pu == nil {
			respondError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		resp := StudioWhoAmI{
			User: StudioWhoAmIUser{ID: pu.ID},
			Org:  pu.OrgSlug,
			Team: pu.TeamSlug,
			Server: StudioWhoAmIServer{
				Version:    version.GetVersion(),
				DesktopAPI: DesktopAPILevel,
			},
		}
		if backend != nil && pu.ID != "" {
			if users := backend.Users(); users != nil {
				if u, err := users.GetByID(r.Context(), pu.ID); err == nil && u != nil {
					resp.User.Email = u.Email
					resp.User.DisplayName = u.DisplayName
				}
			}
		}
		respondJSON(w, http.StatusOK, resp)
	}
}

// registerStudioWhoAmIRoute registers GET /api/studio/whoami.
//
// The route deliberately sits under /api/studio/, so an OAuth bearer reaches
// it only through OAuthStudioBearerMiddleware, which requires the `chat`
// scope. The desktop app's sign-in therefore needs `chat` just to identify
// the user; the scope decisions of Desktop P4b/P4c depend on this (moving
// whoami elsewhere or narrowing the scope changes what the app can request).
func registerStudioWhoAmIRoute(router *mux.Router, backend store.PlatformBackend) {
	router.HandleFunc("/api/studio/whoami", StudioWhoAmIHandler(backend)).Methods("GET")
}

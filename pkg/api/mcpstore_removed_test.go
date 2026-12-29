package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
)

// TestMCPStoreRemoved verifies the MCP Store API is gone from the real route
// table while neighbouring surfaces (taps for flows, Agent Plugins) remain.
func TestMCPStoreRemoved(t *testing.T) {
	router := mux.NewRouter()
	RegisterRoutes(router, nil, nil, nil)

	removed := []struct{ method, path string }{
		{http.MethodGet, "/api/mcp-store"},
		{http.MethodGet, "/api/mcp-store/tags"},
		{http.MethodGet, "/api/mcp-store/x"},
		{http.MethodPost, "/api/mcp-store/x/install"},
	}
	for _, tc := range removed {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		var match mux.RouteMatch
		if router.Match(req, &match) && match.MatchErr == nil {
			tpl := ""
			if match.Route != nil {
				tpl, _ = match.Route.GetPathTemplate()
			}
			t.Errorf("%s %s still matches route %q; MCP Store must be removed", tc.method, tc.path, tpl)
		}
	}

	kept := []struct{ method, path string }{
		{http.MethodGet, "/api/taps"},
		{http.MethodGet, "/api/plugins"},
	}
	for _, tc := range kept {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		var match mux.RouteMatch
		if !router.Match(req, &match) || match.MatchErr != nil {
			t.Errorf("%s %s no longer matches a route (err=%v)", tc.method, tc.path, match.MatchErr)
		}
	}
}

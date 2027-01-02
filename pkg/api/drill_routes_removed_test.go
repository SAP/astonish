package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
)

// TestDrillRoutesRemoved verifies the Drill and Drill Report APIs are gone
// from the real route table and answer 404, while taps remain routed.
func TestDrillRoutesRemoved(t *testing.T) {
	router := mux.NewRouter()
	RegisterRoutes(router, nil, nil, nil)

	removed := []struct{ method, path string }{
		{http.MethodGet, "/api/drills"},
		{http.MethodGet, "/api/drills/suite"},
		{http.MethodGet, "/api/drills/suite/yaml"},
		{http.MethodGet, "/api/drills/suite/drills/name"},
		{http.MethodGet, "/api/drill-reports"},
		{http.MethodGet, "/api/drill-reports/suite"},
	}
	for _, tc := range removed {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		var match mux.RouteMatch
		if router.Match(req, &match) && match.MatchErr == nil {
			tpl := ""
			if match.Route != nil {
				tpl, _ = match.Route.GetPathTemplate()
			}
			t.Errorf("%s %s still matches route %q; drill routes must be removed", tc.method, tc.path, tpl)
			continue
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", tc.method, tc.path, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/taps", nil)
	var match mux.RouteMatch
	if !router.Match(req, &match) || match.MatchErr != nil {
		t.Errorf("GET /api/taps no longer matches a route (err=%v)", match.MatchErr)
	}
}

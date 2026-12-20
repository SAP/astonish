package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
)

func TestCodeCloudRoutesFollowFeatureFlag(t *testing.T) {
	orig := codeCloudEnabledFn
	t.Cleanup(func() { codeCloudEnabledFn = orig })
	for _, tc := range []struct {
		enabled bool
		want404 bool
	}{{false, true}, {true, false}} {
		codeCloudEnabledFn = func() bool { return tc.enabled }
		r := mux.NewRouter()
		RegisterRoutes(r, nil, nil, nil)
		for _, path := range []string{"/api/code/sessions", "/api/code/projects", "/api/code/github/status"} {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if got404 := rec.Code == http.StatusNotFound; got404 != tc.want404 {
				t.Fatalf("enabled=%v %s: HTTP %d", tc.enabled, path, rec.Code)
			}
		}
	}
}

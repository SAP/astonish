package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/version"
	"github.com/gorilla/mux"
)

type whoamiBackend struct {
	store.PlatformBackend
	user     *store.User
	err      error
	nilUsers bool
	gotID    string
}

type whoamiUsers struct {
	store.UserStore
	b *whoamiBackend
}

func (b *whoamiBackend) Users() store.UserStore {
	if b.nilUsers {
		return nil
	}
	return whoamiUsers{b: b}
}

func (u whoamiUsers) GetByID(_ context.Context, id string) (*store.User, error) {
	u.b.gotID = id
	return u.b.user, u.b.err
}

func whoamiRequest(t *testing.T, h http.Handler, pu *PlatformUser) (*httptest.ResponseRecorder, StudioWhoAmI) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/studio/whoami", nil)
	if pu != nil {
		req = req.WithContext(WithPlatformUser(req.Context(), pu))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body StudioWhoAmI
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode body %q: %v", rec.Body.String(), err)
		}
	}
	return rec, body
}

func TestStudioWhoAmIWithPlatformUser(t *testing.T) {
	b := &whoamiBackend{user: &store.User{ID: "u1", Email: "dev@astonish.local", DisplayName: "Dev Admin"}}
	rec, body := whoamiRequest(t, StudioWhoAmIHandler(b), &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "core"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type = %q", ct)
	}
	want := StudioWhoAmI{
		User:   StudioWhoAmIUser{ID: "u1", Email: "dev@astonish.local", DisplayName: "Dev Admin"},
		Org:    "acme",
		Team:   "core",
		Server: StudioWhoAmIServer{Version: version.GetVersion(), DesktopAPI: 1},
	}
	if body != want {
		t.Fatalf("body = %+v, want %+v", body, want)
	}
	if b.gotID != "u1" {
		t.Fatalf("looked up %q, want u1", b.gotID)
	}
	// Wire format uses the documented JSON keys.
	var raw map[string]map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	if raw["server"]["desktopApi"] != float64(1) || raw["user"]["displayName"] != "Dev Admin" {
		t.Fatalf("unexpected wire format: %s", rec.Body.String())
	}
}

func TestStudioWhoAmIUnauthenticated(t *testing.T) {
	rec, _ := whoamiRequest(t, StudioWhoAmIHandler(&whoamiBackend{}), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "unauthorized" {
		t.Fatalf("body = %q (%v)", rec.Body.String(), err)
	}
}

func TestStudioWhoAmIUserLookupFails(t *testing.T) {
	pu := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "core"}
	cases := map[string]store.PlatformBackend{
		"error":     &whoamiBackend{err: errors.New("db down")},
		"nil-user":  &whoamiBackend{},
		"nil-users": &whoamiBackend{nilUsers: true},
		"nil":       nil,
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			rec, body := whoamiRequest(t, StudioWhoAmIHandler(b), pu)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			if body.User.ID != "u1" || body.User.Email != "" || body.User.DisplayName != "" ||
				body.Org != "acme" || body.Team != "core" || body.Server.DesktopAPI != DesktopAPILevel {
				t.Fatalf("body = %+v", body)
			}
		})
	}
}

func TestStudioWhoAmIRegistered(t *testing.T) {
	router := mux.NewRouter()
	registerStudioWhoAmIRoute(router, &whoamiBackend{user: &store.User{ID: "u1", Email: "e@x"}})

	rec, body := whoamiRequest(t, router, &PlatformUser{ID: "u1"})
	if rec.Code != http.StatusOK || body.User.Email != "e@x" {
		t.Fatalf("GET status = %d body %s", rec.Code, rec.Body.String())
	}

	var match mux.RouteMatch
	post := httptest.NewRequest(http.MethodPost, "/api/studio/whoami", nil)
	if router.Match(post, &match) && match.MatchErr == nil {
		t.Fatalf("POST /api/studio/whoami must not match")
	}
	prec := httptest.NewRecorder()
	router.ServeHTTP(prec, post)
	if prec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", prec.Code)
	}
}

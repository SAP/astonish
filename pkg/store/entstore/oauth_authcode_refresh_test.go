package entstore

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
)

// authCodeRefreshServer is a fake token endpoint for the refresh_token grant
// that rotates the refresh token on every call.
type authCodeRefreshServer struct {
	srv   *httptest.Server
	calls atomic.Int32
}

func newAuthCodeRefreshServer(t *testing.T) *authCodeRefreshServer {
	t.Helper()
	s := &authCodeRefreshServer{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		n := s.calls.Add(1)
		if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("client_id") != "public-client" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_request"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fresh-at-" + r.PostForm.Get("refresh_token"),
			"refresh_token": "rotated-rt-" + string(rune('0'+n)),
			"expires_in":    3600,
			"token_type":    "bearer",
		})
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func TestPersonalAuthCodeExpiredRefreshesAndPersists(t *testing.T) {
	resetOAuthCache(t)
	srv := newAuthCodeRefreshServer(t)
	ctx := context.Background()
	cs, _ := setupPersonalStore(t)
	cs.cacheScope = personalCredentialScope("org-a", "user-u")

	if err := cs.Set(ctx, "plugin-x", &store.Credential{
		Type:         store.CredOAuthAuthCode,
		TokenURL:     srv.srv.URL,
		ClientID:     "public-client",
		AccessToken:  "stale-at",
		RefreshToken: "rt-1",
		TokenExpiry:  time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	key, value, err := cs.Resolve(ctx, "plugin-x")
	if err != nil {
		t.Fatal(err)
	}
	if key != "Authorization" || value != "Bearer fresh-at-rt-1" {
		t.Fatalf("header = %q: %q", key, value)
	}
	if srv.calls.Load() != 1 {
		t.Fatalf("token endpoint calls = %d", srv.calls.Load())
	}

	stored := cs.Get(ctx, "plugin-x")
	if stored == nil {
		t.Fatal("credential missing after refresh")
	}
	if stored.AccessToken != "fresh-at-rt-1" || stored.RefreshToken != "rotated-rt-1" {
		t.Errorf("stored tokens not persisted: at=%q rt=%q", stored.AccessToken, stored.RefreshToken)
	}
	exp, err := time.Parse(time.RFC3339, stored.TokenExpiry)
	if err != nil || !exp.After(time.Now().Add(30*time.Minute)) {
		t.Errorf("stored expiry = %q (%v)", stored.TokenExpiry, err)
	}
	if stored.Type != store.CredOAuthAuthCode || stored.ClientID != "public-client" || stored.TokenURL != srv.srv.URL {
		t.Errorf("credential definition changed: %+v", stored.Type)
	}

	// The persisted token is now fresh: a second resolve does not refresh.
	if _, v, err := cs.Resolve(ctx, "plugin-x"); err != nil || v != "Bearer fresh-at-rt-1" {
		t.Fatalf("second resolve = %q, %v", v, err)
	}
	if srv.calls.Load() != 1 {
		t.Errorf("unexpected refresh: calls = %d", srv.calls.Load())
	}
}

func TestPersonalAuthCodeValidTokenNoRefresh(t *testing.T) {
	resetOAuthCache(t)
	srv := newAuthCodeRefreshServer(t)
	ctx := context.Background()
	cs, _ := setupPersonalStore(t)
	cs.cacheScope = personalCredentialScope("org-a", "user-u")

	for name, expiry := range map[string]string{
		"future":    time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"no-expiry": "",
	} {
		if err := cs.Set(ctx, name, &store.Credential{
			Type:         store.CredOAuthAuthCode,
			TokenURL:     srv.srv.URL,
			ClientID:     "public-client",
			AccessToken:  "valid-at",
			RefreshToken: "rt",
			TokenExpiry:  expiry,
		}); err != nil {
			t.Fatal(err)
		}
		if _, v, err := cs.Resolve(ctx, name); err != nil || v != "Bearer valid-at" {
			t.Errorf("%s: resolve = %q, %v", name, v, err)
		}
	}
	if srv.calls.Load() != 0 {
		t.Errorf("valid tokens refreshed: calls = %d", srv.calls.Load())
	}
	if got := cs.Get(ctx, "future"); got == nil || got.RefreshToken != "rt" {
		t.Errorf("credential mutated: %+v", got)
	}
}

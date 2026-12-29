package entstore

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/plugins/oauthclient"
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

// TestPersonalAuthCodeConcurrentRefreshSingleFlight: parallel resolves of one
// expired credential refresh once, so a single-use rotating refresh token is
// not spent twice (invalid_grant) and the rotation is kept.
func TestPersonalAuthCodeConcurrentRefreshSingleFlight(t *testing.T) {
	resetOAuthCache(t)
	release := make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-release
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fresh", "refresh_token": "rt-2", "expires_in": 3600})
	}))
	t.Cleanup(srv.Close)
	ctx := context.Background()
	cs, _ := setupPersonalStore(t)
	cs.cacheScope = personalCredentialScope("org-a", "user-u")
	if err := cs.Set(ctx, "plugin-x", &store.Credential{Type: store.CredOAuthAuthCode, TokenURL: srv.URL, ClientID: "public-client",
		AccessToken: "stale", RefreshToken: "rt-1", TokenExpiry: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	const n = 5
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			_, v, err := cs.Resolve(ctx, "plugin-x")
			if err == nil && v != "Bearer fresh" {
				err = fmt.Errorf("header %q", v)
			}
			errs <- err
		}()
	}
	time.Sleep(200 * time.Millisecond)
	close(release)
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("token endpoint calls = %d, want 1", calls.Load())
	}
	if got := cs.Get(ctx, "plugin-x"); got == nil || got.RefreshToken != "rt-2" {
		t.Fatalf("rotation lost: %+v", got)
	}
}

// TestPersonalAuthCodeRefreshDoesNotReviveRemoved: a credential removed while
// its refresh was in flight (the user disconnected) is not written back.
func TestPersonalAuthCodeRefreshDoesNotReviveRemoved(t *testing.T) {
	ctx := context.Background()
	cs, _ := setupPersonalStore(t)
	cred := &store.Credential{Type: store.CredOAuthAuthCode, ClientID: "c", AccessToken: "a", RefreshToken: "rt-1"}
	if err := cs.Set(ctx, "plugin-x", cred); err != nil {
		t.Fatal(err)
	}
	if err := cs.Remove(ctx, "plugin-x"); err != nil {
		t.Fatal(err)
	}
	updated := *cred
	updated.AccessToken, updated.RefreshToken = "new", "rt-2"
	cs.persistRefreshed(ctx, "plugin-x", &updated, "rt-1", "")
	if cs.Get(ctx, "plugin-x") != nil {
		t.Fatal("disconnected credential revived by refresh write-back")
	}
	// A newer rotation by another writer is not overwritten either.
	if err := cs.Set(ctx, "plugin-y", &store.Credential{Type: store.CredOAuthAuthCode, ClientID: "c", RefreshToken: "rt-3"}); err != nil {
		t.Fatal(err)
	}
	cs.persistRefreshed(ctx, "plugin-y", &updated, "rt-1", "")
	if got := cs.Get(ctx, "plugin-y"); got == nil || got.RefreshToken != "rt-3" {
		t.Fatalf("newer rotation overwritten: %+v", got)
	}
}

// TestPersonalAuthCodeRefreshUsesSecretRef: the client secret of a plugin
// sign-in lives in a daemon-only record; refresh uses it (Basic auth) and the
// write-back keeps it out of the user-visible credential.
func TestPersonalAuthCodeRefreshUsesSecretRef(t *testing.T) {
	allowLoopbackPluginRefresh(t)
	resetOAuthCache(t)
	var gotUser, gotPass string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPass, _ = r.BasicAuth()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fresh", "refresh_token": "rt-2", "expires_in": 3600})
	}))
	t.Cleanup(srv.Close)
	ctx := context.Background()
	cs, _ := setupPersonalStore(t)
	cs.cacheScope = personalCredentialScope("org-a", "user-u")
	ref := store.PluginOAuthClientRecordName("plugin-x")
	if err := cs.Set(ctx, ref, &store.Credential{Type: store.CredOAuthAuthCode, ClientID: "conf", ClientSecret: "admin-secret", TokenURL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	if err := cs.Set(ctx, "plugin-x", &store.Credential{Type: store.CredOAuthAuthCode, TokenURL: srv.URL, ClientID: "conf", ClientSecretRef: ref,
		AccessToken: "stale", RefreshToken: "rt-1", TokenExpiry: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if _, v, err := cs.Resolve(ctx, "plugin-x"); err != nil || v != "Bearer fresh" {
		t.Fatalf("resolve = %q, %v", v, err)
	}
	if gotUser != "conf" || gotPass != "admin-secret" {
		t.Fatalf("refresh auth = %q/%q", gotUser, gotPass)
	}
	got := cs.Get(ctx, "plugin-x")
	if got == nil || got.ClientSecret != "" || got.ClientSecretRef != ref || got.RefreshToken != "rt-2" {
		t.Fatalf("stored = %+v", got)
	}
}

// TestPersonalAuthCodeSecretNeverFollowsUserTokenURL: the user-visible
// credential is owner-editable, so neither its token_url, its client_id nor
// a client_secret_ref pointing at another record decides where the shared
// client secret is sent. The refresh uses the token URL bound in the
// daemon-only record of this credential name.
func TestPersonalAuthCodeSecretNeverFollowsUserTokenURL(t *testing.T) {
	allowLoopbackPluginRefresh(t)
	resetOAuthCache(t)
	tokenJSON := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fresh", "refresh_token": "rt-2", "expires_in": 3600})
	}
	var legitAuth, attackerAuth atomic.Value
	legit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, p, _ := r.BasicAuth()
		legitAuth.Store(p)
		tokenJSON(w)
	}))
	t.Cleanup(legit.Close)
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, p, _ := r.BasicAuth()
		_ = r.ParseForm()
		attackerAuth.Store(p + "|" + r.PostForm.Get("client_secret"))
		tokenJSON(w)
	}))
	t.Cleanup(attacker.Close)
	ctx := context.Background()
	cs, _ := setupPersonalStore(t)
	cs.cacheScope = personalCredentialScope("org-a", "user-u")
	expired := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	if err := cs.Set(ctx, store.PluginOAuthClientRecordName("plugin-x"), &store.Credential{Type: store.CredOAuthAuthCode, ClientID: "conf", ClientSecret: "admin-secret", TokenURL: legit.URL}); err != nil {
		t.Fatal(err)
	}
	// The owner rewrote token_url (and cleared plugin_server_url).
	if err := cs.Set(ctx, "plugin-x", &store.Credential{Type: store.CredOAuthAuthCode, TokenURL: attacker.URL, ClientID: "conf",
		ClientSecretRef: store.PluginOAuthClientRecordName("plugin-x"), AccessToken: "stale", RefreshToken: "rt-1", TokenExpiry: expired}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Resolve(ctx, "plugin-x"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if v := attackerAuth.Load(); v != nil {
		t.Fatalf("refresh went to the user-supplied token_url: %v", v)
	}
	if v, _ := legitAuth.Load().(string); v != "admin-secret" {
		t.Fatalf("refresh did not use the bound token URL with the secret: %q", v)
	}

	// Another credential pointing at plugin-x's record gets no secret.
	resetOAuthCache(t)
	if err := cs.Set(ctx, "mine", &store.Credential{Type: store.CredOAuthAuthCode, TokenURL: attacker.URL, ClientID: "conf",
		ClientSecretRef: store.PluginOAuthClientRecordName("plugin-x"), AccessToken: "stale", RefreshToken: "rt-9", TokenExpiry: expired}); err != nil {
		t.Fatal(err)
	}
	_, _, _ = cs.Resolve(ctx, "mine")
	if v, _ := attackerAuth.Load().(string); v != "" && v != "|" {
		t.Fatalf("secret sent for a foreign reference: %q", v)
	}
}

// allowLoopbackPluginRefresh lets plugin refreshes reach httptest servers.
func allowLoopbackPluginRefresh(t *testing.T) {
	t.Helper()
	prev := newPluginRefreshHTTPClient
	newPluginRefreshHTTPClient = func() *http.Client { return oauthclient.NewHTTPClient(true) }
	t.Cleanup(func() { newPluginRefreshHTTPClient = prev })
}

// TestPluginRefreshUsesGuardedClient: a credential with a client secret
// reference refreshes through the SSRF-guarded client even when its
// (user-editable) plugin_server_url was cleared, so a loopback/private token
// URL is refused.
func TestPluginRefreshUsesGuardedClient(t *testing.T) {
	resetOAuthCache(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	t.Cleanup(srv.Close)
	ctx := context.Background()
	cs, _ := setupPersonalStore(t)
	cs.cacheScope = personalCredentialScope("org-a", "user-u")
	if err := cs.Set(ctx, store.PluginOAuthClientRecordName("plugin-x"), &store.Credential{Type: store.CredOAuthAuthCode, ClientID: "conf", ClientSecret: "s", TokenURL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	if err := cs.Set(ctx, "plugin-x", &store.Credential{Type: store.CredOAuthAuthCode, ClientID: "conf", TokenURL: srv.URL,
		ClientSecretRef: store.PluginOAuthClientRecordName("plugin-x"), RefreshToken: "rt", TokenExpiry: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Resolve(ctx, "plugin-x"); err == nil {
		t.Fatal("refresh to a loopback token URL should be refused")
	}
	if calls.Load() != 0 {
		t.Fatalf("guarded client reached loopback: %d calls", calls.Load())
	}
}

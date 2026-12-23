package entstore

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

// oauthRecorder is a fake OAuth2 token endpoint that mints a token naming the
// client it was issued to, and counts token requests per client.
type oauthRecorder struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls map[string]int
}

func newOAuthRecorder(t *testing.T) *oauthRecorder {
	t.Helper()
	rec := &oauthRecorder{calls: map[string]int{}}
	rec.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, secret, ok := r.BasicAuth()
		if !ok {
			_ = r.ParseForm()
			id, secret = r.FormValue("client_id"), r.FormValue("client_secret")
		}
		rec.mu.Lock()
		rec.calls[id]++
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "TOKEN-ISSUED-TO-" + id + "/" + secret,
			"expires_in":   3600,
			"token_type":   "bearer",
		})
	}))
	t.Cleanup(rec.srv.Close)
	return rec
}

func (r *oauthRecorder) count(client string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[client]
}

func (r *oauthRecorder) cred(client, secret string) *store.Credential {
	return &store.Credential{Type: store.CredOAuthClientCreds, AuthURL: r.srv.URL, ClientID: client, ClientSecret: secret}
}

// resetOAuthCache isolates each test from tokens cached by others.
func resetOAuthCache(t *testing.T) {
	t.Helper()
	prev := globalOAuthCache
	globalOAuthCache = newOAuthTokenCache()
	t.Cleanup(func() { globalOAuthCache = prev })
}

func resolveHeader(t *testing.T, cs store.CredentialStore, name string) string {
	t.Helper()
	_, v, err := cs.Resolve(context.Background(), name)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", name, err)
	}
	return v
}

// Regression: two tenants saving a credential with the same name must never
// receive each other's access token (cross-team / cross-org token leak).
func TestOAuthCache_SameNameDifferentTeamsAreIsolated(t *testing.T) {
	resetOAuthCache(t)
	rec := newOAuthRecorder(t)
	ctx := context.Background()

	alpha, _ := setupTeamStore(t)
	alpha.cacheScope = teamCredentialScope("org-a", "alpha")
	beta, _ := setupTeamStore(t)
	beta.cacheScope = teamCredentialScope("org-a", "beta")
	orgB, _ := setupTeamStore(t)
	orgB.cacheScope = teamCredentialScope("org-b", "alpha") // same team slug, other org

	for cs, c := range map[*teamCredentialStore]*store.Credential{
		alpha: rec.cred("alpha-client", "s1"),
		beta:  rec.cred("beta-client", "s2"),
		orgB:  rec.cred("orgb-client", "s3"),
	} {
		if err := cs.Set(ctx, "crm-oauth", c); err != nil {
			t.Fatal(err)
		}
	}

	if got := resolveHeader(t, alpha, "crm-oauth"); got != "Bearer TOKEN-ISSUED-TO-alpha-client/s1" {
		t.Fatalf("alpha got %q", got)
	}
	if got := resolveHeader(t, beta, "crm-oauth"); got != "Bearer TOKEN-ISSUED-TO-beta-client/s2" {
		t.Fatalf("beta received another tenant's token: %q", got)
	}
	if got := resolveHeader(t, orgB, "crm-oauth"); got != "Bearer TOKEN-ISSUED-TO-orgb-client/s3" {
		t.Fatalf("org B received another org's token: %q", got)
	}
	// Reverse order on a warm cache: alpha must still get its own token.
	if got := resolveHeader(t, alpha, "crm-oauth"); got != "Bearer TOKEN-ISSUED-TO-alpha-client/s1" {
		t.Fatalf("alpha got %q after other tenants resolved", got)
	}
	// Caching still works per tenant.
	if n := rec.count("alpha-client"); n != 1 {
		t.Fatalf("alpha token endpoint calls = %d, want 1 (cache hit)", n)
	}
}

// Even if two stores were (mis)configured with the same scope, a token is
// only reused for an identical credential definition.
func TestOAuthCache_FingerprintPreventsReuseAcrossDefinitions(t *testing.T) {
	resetOAuthCache(t)
	rec := newOAuthRecorder(t)
	f := oauthFetcher("same-scope", "crm-oauth")

	_, a, err := store.ResolveCredentialHeader("crm-oauth", rec.cred("alpha-client", "s1"), f)
	if err != nil {
		t.Fatal(err)
	}
	_, b, err := store.ResolveCredentialHeader("crm-oauth", rec.cred("beta-client", "s2"), f)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("different credential definitions shared token %q", a)
	}
}

// InvalidateToken (used by the 401 retry path) must only evict the caller's
// own entry, never another tenant's.
func TestOAuthCache_InvalidateIsScoped(t *testing.T) {
	resetOAuthCache(t)
	rec := newOAuthRecorder(t)
	ctx := context.Background()

	alpha, _ := setupTeamStore(t)
	alpha.cacheScope = teamCredentialScope("org-a", "alpha")
	beta, _ := setupTeamStore(t)
	beta.cacheScope = teamCredentialScope("org-a", "beta")
	_ = alpha.Set(ctx, "crm-oauth", rec.cred("alpha-client", "s1"))
	_ = beta.Set(ctx, "crm-oauth", rec.cred("beta-client", "s2"))
	resolveHeader(t, alpha, "crm-oauth")
	resolveHeader(t, beta, "crm-oauth")

	beta.InvalidateToken(ctx, "crm-oauth")
	resolveHeader(t, alpha, "crm-oauth")
	resolveHeader(t, beta, "crm-oauth")

	if n := rec.count("alpha-client"); n != 1 {
		t.Fatalf("beta's invalidation evicted alpha's token (alpha fetches = %d)", n)
	}
	if n := rec.count("beta-client"); n != 2 {
		t.Fatalf("beta fetches = %d, want 2 after invalidation", n)
	}
}

// Updating or deleting a credential must stop the old token from being used.
func TestOAuthCache_UpdateAndRemoveDropToken(t *testing.T) {
	resetOAuthCache(t)
	rec := newOAuthRecorder(t)
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		cs   store.CredentialStore
	}{
		{"team", func() store.CredentialStore {
			s, _ := setupTeamStore(t)
			s.cacheScope = teamCredentialScope("org-a", "alpha")
			return s
		}()},
		{"personal", func() store.CredentialStore {
			s, _ := setupPersonalStore(t)
			s.cacheScope = personalCredentialScope("org-a", "user-1")
			return s
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cs.Set(ctx, "crm-oauth", rec.cred("c-"+tc.name, "old")); err != nil {
				t.Fatal(err)
			}
			if got := resolveHeader(t, tc.cs, "crm-oauth"); got != "Bearer TOKEN-ISSUED-TO-c-"+tc.name+"/old" {
				t.Fatalf("got %q", got)
			}
			// Rotate the secret: next resolve must use the new secret.
			if err := tc.cs.Set(ctx, "crm-oauth", rec.cred("c-"+tc.name, "new")); err != nil {
				t.Fatal(err)
			}
			if got := resolveHeader(t, tc.cs, "crm-oauth"); got != "Bearer TOKEN-ISSUED-TO-c-"+tc.name+"/new" {
				t.Fatalf("rotated credential still returned old token: %q", got)
			}
			// Delete: no cached entry may remain for this scope/name.
			if err := tc.cs.Remove(ctx, "crm-oauth"); err != nil {
				t.Fatal(err)
			}
			globalOAuthCache.mu.RLock()
			defer globalOAuthCache.mu.RUnlock()
			for k := range globalOAuthCache.tokens {
				if k.name == "crm-oauth" && (k.scope == teamCredentialScope("org-a", "alpha") && tc.name == "team" ||
					k.scope == personalCredentialScope("org-a", "user-1") && tc.name == "personal") {
					t.Fatalf("token for deleted credential still cached")
				}
			}
		})
	}
}

// Router-built stores must carry distinct tenant scopes.
func TestOAuthCache_RouterStoresHaveTenantScopes(t *testing.T) {
	org := &orgDataStore{orgSlug: "org-a"}
	org.credKeyOnce.Do(func() {}) // skip DEK loading; only scopes are under test
	a := (&teamDataStore{orgSlug: "org-a", teamSlug: "alpha", parentOrg: org}).Credentials().(*teamCredentialStore)
	b := (&teamDataStore{orgSlug: "org-a", teamSlug: "beta", parentOrg: org}).Credentials().(*teamCredentialStore)
	p := (&personalDataStore{userID: "u1", parentOrg: org}).Credentials().(*personalCredentialStore)
	if a.cacheScope == "" || a.cacheScope == b.cacheScope || p.cacheScope == a.cacheScope {
		t.Fatalf("scopes not distinct: %q %q %q", a.cacheScope, b.cacheScope, p.cacheScope)
	}
}

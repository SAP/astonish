package entstore

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/plugins/oauthclient"
	"github.com/SAP/astonish/pkg/store"
)

const (
	// oauthExpiryBuffer is subtracted from the token's actual expiry time
	// to ensure we refresh before it becomes invalid.
	oauthExpiryBuffer = 30 * time.Second
)

// oauthCachedToken holds an in-memory OAuth/Keystone access token with its expiry time.
type oauthCachedToken struct {
	accessToken string
	expiresAt   time.Time
}

// oauthCacheKey identifies one cached access token.
//
// Security invariant: a cached token may only be returned to the exact
// credential that produced it. Credential names are chosen by tenants and are
// NOT unique across teams, users, or organizations, so the name alone must
// never be used as the key. The key therefore binds:
//
//   - scope: the owning tenant (org + team, or org + user) of the credential
//     store, so two tenants that save the same name never share an entry;
//   - name: the credential name inside that scope;
//   - fingerprint: a keyed hash of every input that influences the token
//     request (type, token URL, client ID/secret, scope, Keystone fields).
//     Editing a credential therefore never reuses a token minted for the old
//     definition, even if a cache invalidation were missed.
type oauthCacheKey struct {
	scope       string
	name        string
	fingerprint [sha256.Size]byte
}

// oauthTokenCache manages cached OAuth/Keystone access tokens for DB-backed
// credential stores. It is process-wide, so every entry is tenant-scoped (see
// oauthCacheKey).
// newPluginRefreshHTTPClient builds the SSRF-guarded client used to refresh
// plugin sign-in tokens (a test seam: tests allow loopback).
var newPluginRefreshHTTPClient = func() *http.Client { return oauthclient.NewHTTPClient(false) }

type oauthTokenCache struct {
	mu     sync.RWMutex
	tokens map[oauthCacheKey]*oauthCachedToken
	// refreshes de-duplicates concurrent authorization-code refreshes of the
	// same credential: rotating refresh tokens are single-use, so a second
	// parallel refresh would fail with invalid_grant or lose the rotation.
	refreshes singleflight.Group
	// fpKey is a per-process random HMAC key for credential fingerprints, so
	// secret material is never stored as an unkeyed (brute-forceable) hash.
	fpKey []byte
}

func newOAuthTokenCache() *oauthTokenCache {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		// crypto/rand failing is unrecoverable for security-sensitive state.
		panic("entstore: oauth cache: crypto/rand: " + err.Error())
	}
	return &oauthTokenCache{
		tokens: make(map[oauthCacheKey]*oauthCachedToken),
		fpKey:  key,
	}
}

// globalOAuthCache is a process-level cache shared by all entstore credential
// stores. Entries are isolated per tenant scope and credential fingerprint.
var globalOAuthCache = newOAuthTokenCache()

// teamCredentialScope returns the cache scope for a team credential store.
func teamCredentialScope(orgSlug, teamSlug string) string {
	return "team\x00" + orgSlug + "\x00" + teamSlug
}

// personalCredentialScope returns the cache scope for a personal credential store.
func personalCredentialScope(orgSlug, userID string) string {
	return "personal\x00" + orgSlug + "\x00" + userID
}

// fingerprint returns a keyed hash over every credential field that affects
// the token request. Fields are length-prefixed to make the encoding
// unambiguous.
func (tc *oauthTokenCache) fingerprint(cred *store.Credential) [sha256.Size]byte {
	mac := hmac.New(sha256.New, tc.fpKey)
	var lenBuf [8]byte
	for _, field := range []string{
		string(cred.Type),
		cred.AuthURL,
		cred.TokenURL,
		cred.ClientID,
		cred.ClientSecret,
		cred.Scope,
		cred.Username,
		cred.Password,
		cred.UserDomain,
		cred.ProjectID,
		cred.ProjectName,
		cred.ProjectDomain,
		cred.ApplicationCredentialID,
		cred.ApplicationCredentialSecret,
	} {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(field)))
		mac.Write(lenBuf[:])
		mac.Write([]byte(field))
	}
	var out [sha256.Size]byte
	copy(out[:], mac.Sum(nil))
	return out
}

// invalidate removes every cached token for the named credential in the given
// scope, forcing the next getOrFetch call to acquire a fresh token. Entries of
// other scopes (other teams, users, or organizations) are never touched.
func (tc *oauthTokenCache) invalidate(scope, name string) {
	tc.mu.Lock()
	for k := range tc.tokens {
		if k.scope == scope && k.name == name {
			delete(tc.tokens, k)
		}
	}
	tc.mu.Unlock()
}

// authCodeRefreshHook is notified after an oauth_authorization_code
// credential was refreshed, with a copy of the credential carrying the new
// access token, expiry and (possibly rotated) refresh token. Implementations
// persist it; they must never log token values.
type authCodeRefreshHook func(updated *store.Credential)

// getOrFetch returns a cached token if still valid for exactly this scope,
// name, and credential definition; otherwise it fetches a new one via OAuth2
// client_credentials, the refresh_token grant (authorization-code
// credentials) or Keystone v3 depending on credential type.
func (tc *oauthTokenCache) getOrFetch(scope, name string, cred *store.Credential) (string, error) {
	return tc.getOrFetchWithHook(scope, name, cred, nil)
}

// getOrFetchWithHook is getOrFetch with an optional hook invoked after a
// successful authorization-code refresh.
func (tc *oauthTokenCache) getOrFetchWithHook(scope, name string, cred *store.Credential, onAuthCodeRefresh authCodeRefreshHook) (string, error) {
	key := oauthCacheKey{scope: scope, name: name, fingerprint: tc.fingerprint(cred)}

	tc.mu.RLock()
	if cached, ok := tc.tokens[key]; ok {
		if time.Now().Before(cached.expiresAt) {
			tc.mu.RUnlock()
			return cached.accessToken, nil
		}
	}
	tc.mu.RUnlock()

	internalCred := &credentials.Credential{
		Type:                        credentials.CredentialType(cred.Type),
		AuthURL:                     cred.AuthURL,
		ClientID:                    cred.ClientID,
		ClientSecret:                cred.ClientSecret,
		Scope:                       cred.Scope,
		Username:                    cred.Username,
		Password:                    cred.Password,
		UserDomain:                  cred.UserDomain,
		ProjectID:                   cred.ProjectID,
		ProjectName:                 cred.ProjectName,
		ProjectDomain:               cred.ProjectDomain,
		ApplicationCredentialID:     cred.ApplicationCredentialID,
		ApplicationCredentialSecret: cred.ApplicationCredentialSecret,
		TokenURL:                    cred.TokenURL,
		RefreshToken:                cred.RefreshToken,
	}

	var token string
	var expiresAt time.Time

	switch cred.Type {
	case store.CredOAuthAuthCode:
		if cred.RefreshToken == "" {
			return "", fmt.Errorf("access token expired and no refresh_token available — the user needs to re-authorize")
		}
		type refreshed struct {
			token, refresh string
			expiresIn      int
		}
		v, err, _ := tc.refreshes.Do(scope+"\x00"+name+"\x00"+cred.RefreshToken, func() (any, error) {
			var hc *http.Client
			if cred.PluginServerURL != "" || cred.ClientSecretRef != "" {
				// Plugin sign-ins: token endpoints come from discovery, so
				// refresh through the SSRF-guarded client. A credential using
				// a daemon-only client secret always does, whatever its
				// user-editable fields say.
				hc = newPluginRefreshHTTPClient()
			}
			t, r, e, err := credentials.RefreshAuthCodeTokenWithClient(internalCred, hc)
			if err != nil {
				return nil, err
			}
			return refreshed{t, r, e}, nil
		})
		if err != nil {
			return "", err
		}
		rv := v.(refreshed)
		fetched, newRefresh, expiresIn := rv.token, rv.refresh, rv.expiresIn
		token = fetched
		realExpiry := time.Now().Add(time.Duration(expiresIn) * time.Second)
		expiresAt = realExpiry.Add(-oauthExpiryBuffer)
		if onAuthCodeRefresh != nil {
			updated := *cred
			updated.AccessToken = fetched
			updated.TokenExpiry = realExpiry.UTC().Format(time.RFC3339)
			if newRefresh != "" {
				updated.RefreshToken = newRefresh
			}
			onAuthCodeRefresh(&updated)
		}
	case store.CredOpenStackKeystone:
		var err error
		token, expiresAt, err = credentials.FetchKeystoneToken(internalCred)
		if err != nil {
			return "", err
		}
		expiresAt = expiresAt.Add(-oauthExpiryBuffer)
	default:
		fetched, expiresIn, err := credentials.FetchOAuthToken(internalCred)
		if err != nil {
			return "", err
		}
		token = fetched
		expiresAt = time.Now().Add(time.Duration(expiresIn)*time.Second - oauthExpiryBuffer)
	}

	now := time.Now()
	if expiresAt.Before(now) {
		// Token has a very short lifetime, cache for at least 10 seconds.
		expiresAt = now.Add(10 * time.Second)
	}

	tc.mu.Lock()
	// Drop expired entries and superseded definitions of this credential so
	// stale tokens (e.g. from a rotated secret) do not linger in memory.
	for k, v := range tc.tokens {
		if !now.Before(v.expiresAt) || (k.scope == scope && k.name == name && k.fingerprint != key.fingerprint) {
			delete(tc.tokens, k)
		}
	}
	tc.tokens[key] = &oauthCachedToken{
		accessToken: token,
		expiresAt:   expiresAt,
	}
	tc.mu.Unlock()

	return token, nil
}

// oauthFetcher returns an OAuthTokenFetcher bound to the given tenant scope
// and credential name.
func oauthFetcher(scope, name string) store.OAuthTokenFetcher {
	return func(cred *store.Credential) (string, error) {
		return globalOAuthCache.getOrFetch(scope, name, cred)
	}
}

// oauthFetcherWithRefreshHook is oauthFetcher plus a hook that persists
// refreshed authorization-code credentials.
func oauthFetcherWithRefreshHook(scope, name string, hook authCodeRefreshHook) store.OAuthTokenFetcher {
	return func(cred *store.Credential) (string, error) {
		return globalOAuthCache.getOrFetchWithHook(scope, name, cred, hook)
	}
}

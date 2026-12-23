package entstore

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/credentials"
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
type oauthTokenCache struct {
	mu     sync.RWMutex
	tokens map[oauthCacheKey]*oauthCachedToken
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

// getOrFetch returns a cached token if still valid for exactly this scope,
// name, and credential definition; otherwise it fetches a new one via OAuth2
// client_credentials or Keystone v3 depending on credential type.
func (tc *oauthTokenCache) getOrFetch(scope, name string, cred *store.Credential) (string, error) {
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
	}

	var token string
	var expiresAt time.Time

	if cred.Type == store.CredOpenStackKeystone {
		var err error
		token, expiresAt, err = credentials.FetchKeystoneToken(internalCred)
		if err != nil {
			return "", err
		}
		expiresAt = expiresAt.Add(-oauthExpiryBuffer)
	} else {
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

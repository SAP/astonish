package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Agent Plugins persistence types and interfaces.
//
// Plugin catalogs exist at two curation scopes: platform (managed by
// superadmins, offered to every org) and org (managed by org admins, visible
// only inside that org). Enablement is per user and lives in the personal
// scope. These stores are exposed through the optional provider interfaces
// below so the existing OrgDataStore / PersonalDataStore / PlatformBackend
// interfaces (and their many mocks) stay unchanged.

// PluginAvailability is the admin policy for a catalog entry.
type PluginAvailability string

const (
	// PluginAvailabilityBlocked hides the plugin from users (the default).
	PluginAvailabilityBlocked PluginAvailability = "blocked"
	// PluginAvailabilityAvailable lets users enable the plugin.
	PluginAvailabilityAvailable PluginAvailability = "available"
)

// PluginStatus is the sync health of a catalog entry.
type PluginStatus string

const (
	PluginStatusOK              PluginStatus = "ok"
	PluginStatusInvalid         PluginStatus = "invalid"
	PluginStatusRemovedUpstream PluginStatus = "removed_upstream"
)

// PluginScope identifies which catalog a plugin comes from.
type PluginScope string

const (
	PluginScopePlatform PluginScope = "platform"
	PluginScopeOrg      PluginScope = "org"
)

// ErrPluginPackageNotFound is returned by PluginCatalogStore.GetPackage when
// no package with the requested digest is stored.
var ErrPluginPackageNotFound = errors.New("plugin package not found")

// ErrPluginNotFound is returned by catalog mutations that target a plugin key
// that does not exist.
var ErrPluginNotFound = errors.New("plugin not found")

// ErrPluginMarketplaceExists is returned by SaveMarketplace when a concurrent
// writer created a marketplace with the same name.
var ErrPluginMarketplaceExists = errors.New("plugin marketplace already exists")

// PluginMarketplace is a git-hosted Agent Plugins marketplace source.
type PluginMarketplace struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Repo        string `json:"repo"`
	Ref         string `json:"ref,omitempty"`
	ContentRef  string `json:"content_ref,omitempty"`
	Path        string `json:"path,omitempty"`
	Builtin     bool   `json:"builtin"`
	Enabled     bool   `json:"enabled"`
	// TokenSecret names a platform secret with a GitHub token. Platform scope
	// only; ignored (always empty) for org marketplaces.
	TokenSecret string     `json:"token_secret,omitempty"`
	Format      string     `json:"format,omitempty"`
	ResolvedSHA string     `json:"resolved_sha,omitempty"`
	LastSyncAt  *time.Time `json:"last_sync_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	PluginCount int        `json:"plugin_count"`
	CreatedBy   string     `json:"created_by,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// PluginRecord is a catalog entry for one plugin of a marketplace.
type PluginRecord struct {
	// Key is "name@marketplace".
	Key                    string             `json:"key"`
	Marketplace            string             `json:"marketplace"`
	Name                   string             `json:"name"`
	Version                string             `json:"version,omitempty"`
	Digest                 string             `json:"digest,omitempty"`
	PendingDigest          string             `json:"pending_digest,omitempty"`
	PendingReason          string             `json:"pending_reason,omitempty"`
	ExecFingerprint        string             `json:"exec_fingerprint,omitempty"`
	PendingExecFingerprint string             `json:"pending_exec_fingerprint,omitempty"`
	Status                 PluginStatus       `json:"status"`
	StatusError            string             `json:"status_error,omitempty"`
	Availability           PluginAvailability `json:"availability"`
	// Metadata is the normalised plugin model (a JSON object).
	Metadata json.RawMessage `json:"metadata,omitempty"`
	// CachedTools maps an MCP server name to its discovered tool schemas.
	CachedTools map[string]json.RawMessage `json:"cached_tools,omitempty"`
	UpdatedBy   string                     `json:"updated_by,omitempty"`
	UpdatedAt   time.Time                  `json:"updated_at"`
}

// PluginEnablement is one user's opt-in to a plugin.
type PluginEnablement struct {
	PluginKey string            `json:"plugin_key"`
	Scope     PluginScope       `json:"scope"`
	Enabled   bool              `json:"enabled"`
	Variables map[string]string `json:"variables,omitempty"`
	// CachedTools holds the tool lists of this user's signed-in (OAuth) MCP
	// servers, keyed by the server name the plugin declares. They are
	// discovered with the user's own token, so they may be personalised and
	// are never stored on the shared catalog record.
	CachedTools map[string]json.RawMessage `json:"cached_tools,omitempty"`
	UpdatedAt   time.Time                  `json:"updated_at"`
}

// PluginOverride is an org admin's override of a platform plugin in an org.
type PluginOverride struct {
	PluginKey string    `json:"plugin_key"`
	Hidden    bool      `json:"hidden"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PluginCatalogStore persists marketplaces, plugin catalog entries and
// content-addressed packages for one curation scope (platform or org).
type PluginCatalogStore interface {
	ListMarketplaces(ctx context.Context) ([]PluginMarketplace, error)
	// GetMarketplace returns (nil, nil) when the marketplace does not exist.
	GetMarketplace(ctx context.Context, name string) (*PluginMarketplace, error)
	// SaveMarketplace upserts by name.
	SaveMarketplace(ctx context.Context, m *PluginMarketplace) error
	// DeleteMarketplace removes the marketplace and all of its plugins.
	DeleteMarketplace(ctx context.Context, name string) error

	// ListPlugins lists plugins of one marketplace; "" lists all.
	ListPlugins(ctx context.Context, marketplace string) ([]PluginRecord, error)
	// GetPlugin returns (nil, nil) when the plugin does not exist.
	GetPlugin(ctx context.Context, key string) (*PluginRecord, error)
	// SavePlugin upserts by key.
	SavePlugin(ctx context.Context, p *PluginRecord) error
	// SetAvailability updates the admin policy; ErrPluginNotFound if missing.
	SetAvailability(ctx context.Context, key string, availability PluginAvailability, by string) error
	// SetCachedTools stores discovered tools for one server of the plugin;
	// ErrPluginNotFound if missing.
	SetCachedTools(ctx context.Context, key, server string, tools json.RawMessage) error

	// PutPackage stores a package; a no-op when the digest already exists.
	PutPackage(ctx context.Context, digest string, data []byte) error
	// GetPackage returns ErrPluginPackageNotFound when missing.
	GetPackage(ctx context.Context, digest string) ([]byte, error)
}

// PluginOverrideStore persists org-level overrides of platform plugins.
type PluginOverrideStore interface {
	List(ctx context.Context) ([]PluginOverride, error)
	SetHidden(ctx context.Context, key string, hidden bool, by string) error
}

// PluginEnablementStore persists one user's plugin enablements. Every
// implementation is bound to a single user.
type PluginEnablementStore interface {
	List(ctx context.Context) ([]PluginEnablement, error)
	// Get returns (nil, nil) when the user has no row for the plugin.
	Get(ctx context.Context, key string) (*PluginEnablement, error)
	// Save upserts by plugin key.
	Save(ctx context.Context, e *PluginEnablement) error
	Delete(ctx context.Context, key string) error
}

// PlatformPluginProvider is implemented by platform backends that store the
// platform plugin catalog.
type PlatformPluginProvider interface {
	PlatformPlugins() PluginCatalogStore
}

// OrgPluginProvider is implemented by org data stores that store the org
// plugin catalog and org overrides of platform plugins.
type OrgPluginProvider interface {
	OrgPlugins() PluginCatalogStore
	OrgPluginOverrides() PluginOverrideStore
}

// PersonalPluginProvider is implemented by personal data stores that store the
// user's plugin enablements.
type PersonalPluginProvider interface {
	PluginEnablements() PluginEnablementStore
}

// PlatformPluginsFrom returns the platform plugin catalog of v, or nil.
func PlatformPluginsFrom(v any) PluginCatalogStore {
	if p, ok := v.(PlatformPluginProvider); ok {
		return p.PlatformPlugins()
	}
	return nil
}

// OrgPluginStoresFrom returns the org plugin catalog and override stores of
// v, or nils.
func OrgPluginStoresFrom(v any) (PluginCatalogStore, PluginOverrideStore) {
	if p, ok := v.(OrgPluginProvider); ok {
		return p.OrgPlugins(), p.OrgPluginOverrides()
	}
	return nil, nil
}

// PluginEnablementsFrom returns the plugin enablement store of v, or nil.
func PluginEnablementsFrom(v any) PluginEnablementStore {
	if p, ok := v.(PersonalPluginProvider); ok {
		return p.PluginEnablements()
	}
	return nil
}

// PluginOAuthMode selects how a plugin MCP server's OAuth client is obtained.
type PluginOAuthMode string

const (
	// PluginOAuthDynamic uses RFC 7591 dynamic client registration (default).
	PluginOAuthDynamic PluginOAuthMode = "dynamic"
	// PluginOAuthStatic uses the admin-configured client.
	PluginOAuthStatic PluginOAuthMode = "static"
)

// PluginOAuthClient is the admin sign-in client configuration for one remote
// MCP server of a plugin. ClientSecret is plaintext only in memory; stores
// encrypt it at rest and APIs never return it.
type PluginOAuthClient struct {
	PluginKey    string          `json:"plugin_key"`
	ServerName   string          `json:"server_name"`
	Mode         PluginOAuthMode `json:"mode"`
	ClientID     string          `json:"client_id,omitempty"`
	ClientSecret string          `json:"-"`
	AuthorizeURL string          `json:"authorize_url,omitempty"`
	TokenURL     string          `json:"token_url,omitempty"`
	// RegisteredRedirectURI is the redirect URI a cached dynamic
	// registration was made for.
	RegisteredRedirectURI string    `json:"registered_redirect_uri,omitempty"`
	Scopes                []string  `json:"scopes,omitempty"`
	UpdatedBy             string    `json:"updated_by,omitempty"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// PluginOAuthClientStore persists plugin OAuth client configs for one
// curation scope (platform or org).
type PluginOAuthClientStore interface {
	// List returns every config of one plugin.
	List(ctx context.Context, pluginKey string) ([]PluginOAuthClient, error)
	// Get returns (nil, nil) when no config exists.
	Get(ctx context.Context, pluginKey, server string) (*PluginOAuthClient, error)
	// Save upserts by (plugin key, server name).
	Save(ctx context.Context, c *PluginOAuthClient) error
	Delete(ctx context.Context, pluginKey, server string) error
}

// PlatformPluginOAuthProvider is implemented by platform backends that store
// platform plugin OAuth client configs.
type PlatformPluginOAuthProvider interface {
	PlatformPluginOAuthClients() PluginOAuthClientStore
}

// OrgPluginOAuthProvider is implemented by org data stores that store org
// plugin OAuth client configs.
type OrgPluginOAuthProvider interface {
	OrgPluginOAuthClients() PluginOAuthClientStore
}

// PlatformPluginOAuthClientsFrom returns the platform plugin OAuth client
// store of v, or nil.
func PlatformPluginOAuthClientsFrom(v any) PluginOAuthClientStore {
	if p, ok := v.(PlatformPluginOAuthProvider); ok {
		return p.PlatformPluginOAuthClients()
	}
	return nil
}

// OrgPluginOAuthClientsFrom returns the org plugin OAuth client store of v,
// or nil.
func OrgPluginOAuthClientsFrom(v any) PluginOAuthClientStore {
	if p, ok := v.(OrgPluginOAuthProvider); ok {
		return p.OrgPluginOAuthClients()
	}
	return nil
}

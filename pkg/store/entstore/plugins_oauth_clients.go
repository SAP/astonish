// Package entstore — admin OAuth sign-in client configs of plugin MCP servers.
package entstore

import (
	"context"
	"fmt"
	"time"

	orgent "github.com/SAP/astonish/ent/org"
	"github.com/SAP/astonish/ent/org/orgpluginoauthclient"
	platforment "github.com/SAP/astonish/ent/platform"
	"github.com/SAP/astonish/ent/platform/platformpluginoauthclient"
	"github.com/SAP/astonish/pkg/store"
)

var (
	_ store.PlatformPluginOAuthProvider = (*Store)(nil)
	_ store.OrgPluginOAuthProvider      = (*orgDataStore)(nil)
	_ store.PluginOAuthClientStore      = (*platformPluginOAuthClients)(nil)
	_ store.PluginOAuthClientStore      = (*orgPluginOAuthClients)(nil)
)

// PlatformPluginOAuthClients returns the platform plugin OAuth client store.
// Client secrets are encrypted with the platform master key.
func (s *Store) PlatformPluginOAuthClients() store.PluginOAuthClientStore {
	return &platformPluginOAuthClients{client: s.platformClient}
}

// OrgPluginOAuthClients returns this org's plugin OAuth client store. Client
// secrets are encrypted with the org data encryption key.
func (o *orgDataStore) OrgPluginOAuthClients() store.PluginOAuthClientStore {
	return &orgPluginOAuthClients{client: o.client, key: o.getOrCreateCredentialKey}
}

// pluginOAuthModeOrDefault normalises an empty mode to dynamic.
func pluginOAuthModeOrDefault(m store.PluginOAuthMode) store.PluginOAuthMode {
	if m == "" {
		return store.PluginOAuthDynamic
	}
	return m
}

// ---------------------------------------------------------------------------
// Platform
// ---------------------------------------------------------------------------

type platformPluginOAuthClients struct {
	client *platforment.Client
}

func (c *platformPluginOAuthClients) encrypt(secret string) ([]byte, error) {
	if secret == "" {
		return nil, nil
	}
	return encryptSecret([]byte(secret), loadMasterKey())
}

func (c *platformPluginOAuthClients) toStore(r *platforment.PlatformPluginOAuthClient) (store.PluginOAuthClient, error) {
	out := store.PluginOAuthClient{
		PluginKey:             r.PluginKey,
		ServerName:            r.ServerName,
		Mode:                  pluginOAuthModeOrDefault(store.PluginOAuthMode(r.Mode)),
		ClientID:              r.ClientID,
		AuthorizeURL:          r.AuthorizeURL,
		TokenURL:              r.TokenURL,
		RegisteredRedirectURI: r.RegisteredRedirectURI,
		Scopes:                append([]string(nil), r.Scopes...),
		UpdatedBy:             r.UpdatedBy,
		UpdatedAt:             r.UpdatedAt,
	}
	if len(r.ClientSecret) > 0 {
		plain, err := decryptSecret(r.ClientSecret, loadMasterKey())
		if err != nil {
			return out, fmt.Errorf("decrypt platform plugin oauth client secret %s/%s: %w", r.PluginKey, r.ServerName, err)
		}
		out.ClientSecret = string(plain)
	}
	return out, nil
}

func (c *platformPluginOAuthClients) List(ctx context.Context, pluginKey string) ([]store.PluginOAuthClient, error) {
	rows, err := c.client.PlatformPluginOAuthClient.Query().
		Where(platformpluginoauthclient.PluginKeyEQ(pluginKey)).
		Order(platformpluginoauthclient.ByServerName()).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform plugin oauth clients: %w", err)
	}
	out := make([]store.PluginOAuthClient, 0, len(rows))
	for _, r := range rows {
		v, err := c.toStore(r)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (c *platformPluginOAuthClients) get(ctx context.Context, pluginKey, server string) (*platforment.PlatformPluginOAuthClient, error) {
	r, err := c.client.PlatformPluginOAuthClient.Query().
		Where(platformpluginoauthclient.PluginKeyEQ(pluginKey), platformpluginoauthclient.ServerNameEQ(server)).
		Only(ctx)
	if err != nil {
		if platforment.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get platform plugin oauth client %s/%s: %w", pluginKey, server, err)
	}
	return r, nil
}

func (c *platformPluginOAuthClients) Get(ctx context.Context, pluginKey, server string) (*store.PluginOAuthClient, error) {
	r, err := c.get(ctx, pluginKey, server)
	if err != nil || r == nil {
		return nil, err
	}
	v, err := c.toStore(r)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func (c *platformPluginOAuthClients) Save(ctx context.Context, v *store.PluginOAuthClient) error {
	if v == nil || v.PluginKey == "" || v.ServerName == "" {
		return fmt.Errorf("save platform plugin oauth client: plugin key and server name are required")
	}
	secret, err := c.encrypt(v.ClientSecret)
	if err != nil {
		return fmt.Errorf("encrypt platform plugin oauth client secret: %w", err)
	}
	mode := string(pluginOAuthModeOrDefault(v.Mode))
	scopes := append([]string{}, v.Scopes...)
	existing, err := c.get(ctx, v.PluginKey, v.ServerName)
	if err != nil {
		return err
	}
	if existing != nil {
		upd := existing.Update().
			SetMode(mode).
			SetClientID(v.ClientID).
			SetAuthorizeURL(v.AuthorizeURL).
			SetTokenURL(v.TokenURL).
			SetRegisteredRedirectURI(v.RegisteredRedirectURI).
			SetScopes(scopes).
			SetUpdatedBy(v.UpdatedBy).
			SetUpdatedAt(time.Now())
		if len(secret) > 0 {
			upd.SetClientSecret(secret)
		} else {
			upd.ClearClientSecret()
		}
		if err := upd.Exec(ctx); err != nil {
			return fmt.Errorf("update platform plugin oauth client %s/%s: %w", v.PluginKey, v.ServerName, err)
		}
		return nil
	}
	cr := c.client.PlatformPluginOAuthClient.Create().
		SetPluginKey(v.PluginKey).
		SetServerName(v.ServerName).
		SetMode(mode).
		SetClientID(v.ClientID).
		SetAuthorizeURL(v.AuthorizeURL).
		SetTokenURL(v.TokenURL).
		SetRegisteredRedirectURI(v.RegisteredRedirectURI).
		SetScopes(scopes).
		SetUpdatedBy(v.UpdatedBy)
	if len(secret) > 0 {
		cr.SetClientSecret(secret)
	}
	if _, err := cr.Save(ctx); err != nil {
		return fmt.Errorf("create platform plugin oauth client %s/%s: %w", v.PluginKey, v.ServerName, err)
	}
	return nil
}

func (c *platformPluginOAuthClients) Delete(ctx context.Context, pluginKey, server string) error {
	if _, err := c.client.PlatformPluginOAuthClient.Delete().
		Where(platformpluginoauthclient.PluginKeyEQ(pluginKey), platformpluginoauthclient.ServerNameEQ(server)).
		Exec(ctx); err != nil {
		return fmt.Errorf("delete platform plugin oauth client %s/%s: %w", pluginKey, server, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Org
// ---------------------------------------------------------------------------

type orgPluginOAuthClients struct {
	client *orgent.Client
	key    func() []byte
}

func (c *orgPluginOAuthClients) toStore(r *orgent.OrgPluginOAuthClient) (store.PluginOAuthClient, error) {
	out := store.PluginOAuthClient{
		PluginKey:             r.PluginKey,
		ServerName:            r.ServerName,
		Mode:                  pluginOAuthModeOrDefault(store.PluginOAuthMode(r.Mode)),
		ClientID:              r.ClientID,
		AuthorizeURL:          r.AuthorizeURL,
		TokenURL:              r.TokenURL,
		RegisteredRedirectURI: r.RegisteredRedirectURI,
		Scopes:                append([]string(nil), r.Scopes...),
		UpdatedBy:             r.UpdatedBy,
		UpdatedAt:             r.UpdatedAt,
	}
	if len(r.ClientSecret) > 0 {
		plain, err := decryptCredentialData(r.ClientSecret, c.key())
		if err != nil {
			return out, fmt.Errorf("decrypt org plugin oauth client secret %s/%s: %w", r.PluginKey, r.ServerName, err)
		}
		out.ClientSecret = string(plain)
	}
	return out, nil
}

func (c *orgPluginOAuthClients) List(ctx context.Context, pluginKey string) ([]store.PluginOAuthClient, error) {
	rows, err := c.client.OrgPluginOAuthClient.Query().
		Where(orgpluginoauthclient.PluginKeyEQ(pluginKey)).
		Order(orgpluginoauthclient.ByServerName()).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list org plugin oauth clients: %w", err)
	}
	out := make([]store.PluginOAuthClient, 0, len(rows))
	for _, r := range rows {
		v, err := c.toStore(r)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (c *orgPluginOAuthClients) get(ctx context.Context, pluginKey, server string) (*orgent.OrgPluginOAuthClient, error) {
	r, err := c.client.OrgPluginOAuthClient.Query().
		Where(orgpluginoauthclient.PluginKeyEQ(pluginKey), orgpluginoauthclient.ServerNameEQ(server)).
		Only(ctx)
	if err != nil {
		if orgent.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get org plugin oauth client %s/%s: %w", pluginKey, server, err)
	}
	return r, nil
}

func (c *orgPluginOAuthClients) Get(ctx context.Context, pluginKey, server string) (*store.PluginOAuthClient, error) {
	r, err := c.get(ctx, pluginKey, server)
	if err != nil || r == nil {
		return nil, err
	}
	v, err := c.toStore(r)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func (c *orgPluginOAuthClients) Save(ctx context.Context, v *store.PluginOAuthClient) error {
	if v == nil || v.PluginKey == "" || v.ServerName == "" {
		return fmt.Errorf("save org plugin oauth client: plugin key and server name are required")
	}
	var secret []byte
	if v.ClientSecret != "" {
		enc, err := encryptCredentialData([]byte(v.ClientSecret), c.key())
		if err != nil {
			return fmt.Errorf("encrypt org plugin oauth client secret: %w", err)
		}
		secret = enc
	}
	mode := string(pluginOAuthModeOrDefault(v.Mode))
	scopes := append([]string{}, v.Scopes...)
	existing, err := c.get(ctx, v.PluginKey, v.ServerName)
	if err != nil {
		return err
	}
	if existing != nil {
		upd := existing.Update().
			SetMode(mode).
			SetClientID(v.ClientID).
			SetAuthorizeURL(v.AuthorizeURL).
			SetTokenURL(v.TokenURL).
			SetRegisteredRedirectURI(v.RegisteredRedirectURI).
			SetScopes(scopes).
			SetUpdatedBy(v.UpdatedBy).
			SetUpdatedAt(time.Now())
		if len(secret) > 0 {
			upd.SetClientSecret(secret)
		} else {
			upd.ClearClientSecret()
		}
		if err := upd.Exec(ctx); err != nil {
			return fmt.Errorf("update org plugin oauth client %s/%s: %w", v.PluginKey, v.ServerName, err)
		}
		return nil
	}
	cr := c.client.OrgPluginOAuthClient.Create().
		SetPluginKey(v.PluginKey).
		SetServerName(v.ServerName).
		SetMode(mode).
		SetClientID(v.ClientID).
		SetAuthorizeURL(v.AuthorizeURL).
		SetTokenURL(v.TokenURL).
		SetRegisteredRedirectURI(v.RegisteredRedirectURI).
		SetScopes(scopes).
		SetUpdatedBy(v.UpdatedBy)
	if len(secret) > 0 {
		cr.SetClientSecret(secret)
	}
	if _, err := cr.Save(ctx); err != nil {
		return fmt.Errorf("create org plugin oauth client %s/%s: %w", v.PluginKey, v.ServerName, err)
	}
	return nil
}

func (c *orgPluginOAuthClients) Delete(ctx context.Context, pluginKey, server string) error {
	if _, err := c.client.OrgPluginOAuthClient.Delete().
		Where(orgpluginoauthclient.PluginKeyEQ(pluginKey), orgpluginoauthclient.ServerNameEQ(server)).
		Exec(ctx); err != nil {
		return fmt.Errorf("delete org plugin oauth client %s/%s: %w", pluginKey, server, err)
	}
	return nil
}

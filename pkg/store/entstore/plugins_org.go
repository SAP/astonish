// Package entstore — org-scope Agent Plugins catalog and overrides.
package entstore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	orgent "github.com/SAP/astonish/ent/org"
	"github.com/SAP/astonish/ent/org/orgplugin"
	"github.com/SAP/astonish/ent/org/orgpluginmarketplace"
	"github.com/SAP/astonish/ent/org/orgpluginoverride"
	"github.com/SAP/astonish/ent/org/orgpluginpackage"
	"github.com/SAP/astonish/pkg/store"
)

var _ store.OrgPluginProvider = (*orgDataStore)(nil)

// OrgPlugins returns this org's own plugin catalog store. The tables live in
// the org database, so catalogs are isolated per org structurally.
func (o *orgDataStore) OrgPlugins() store.PluginCatalogStore {
	return &orgPluginCatalog{client: o.client}
}

// OrgPluginOverrides returns this org's overrides of platform plugins.
func (o *orgDataStore) OrgPluginOverrides() store.PluginOverrideStore {
	return &orgPluginOverrideStore{client: o.client}
}

type orgPluginCatalog struct {
	client *orgent.Client
}

var _ store.PluginCatalogStore = (*orgPluginCatalog)(nil)

func (c *orgPluginCatalog) ListMarketplaces(ctx context.Context) ([]store.PluginMarketplace, error) {
	rows, err := c.client.OrgPluginMarketplace.Query().
		Order(orgpluginmarketplace.ByName()).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list org plugin marketplaces: %w", err)
	}
	out := make([]store.PluginMarketplace, 0, len(rows))
	for _, r := range rows {
		out = append(out, orgMarketplaceToStore(r))
	}
	return out, nil
}

func (c *orgPluginCatalog) GetMarketplace(ctx context.Context, name string) (*store.PluginMarketplace, error) {
	r, err := c.client.OrgPluginMarketplace.Query().
		Where(orgpluginmarketplace.NameEQ(name)).
		Only(ctx)
	if err != nil {
		if orgent.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get org plugin marketplace %q: %w", name, err)
	}
	m := orgMarketplaceToStore(r)
	return &m, nil
}

func (c *orgPluginCatalog) SaveMarketplace(ctx context.Context, m *store.PluginMarketplace) error {
	if m == nil {
		return fmt.Errorf("save org plugin marketplace: nil marketplace")
	}
	existing, err := c.client.OrgPluginMarketplace.Query().
		Where(orgpluginmarketplace.NameEQ(m.Name)).
		Only(ctx)
	if err != nil && !orgent.IsNotFound(err) {
		return fmt.Errorf("save org plugin marketplace %q: %w", m.Name, err)
	}
	if existing != nil {
		upd := existing.Update().
			SetDisplayName(m.DisplayName).
			SetRepo(m.Repo).
			SetRef(m.Ref).
			SetContentRef(m.ContentRef).
			SetPath(m.Path).
			SetBuiltin(m.Builtin).
			SetEnabled(m.Enabled).
			SetFormat(m.Format).
			SetResolvedSha(m.ResolvedSHA).
			SetNillableLastSyncAt(m.LastSyncAt).
			SetLastError(m.LastError).
			SetPluginCount(m.PluginCount).
			SetCreatedBy(m.CreatedBy).
			SetUpdatedAt(time.Now())
		if m.LastSyncAt == nil {
			upd.ClearLastSyncAt()
		}
		if err := upd.Exec(ctx); err != nil {
			return fmt.Errorf("update org plugin marketplace %q: %w", m.Name, err)
		}
		return nil
	}
	_, err = c.client.OrgPluginMarketplace.Create().
		SetName(m.Name).
		SetDisplayName(m.DisplayName).
		SetRepo(m.Repo).
		SetRef(m.Ref).
		SetContentRef(m.ContentRef).
		SetPath(m.Path).
		SetBuiltin(m.Builtin).
		SetEnabled(m.Enabled).
		SetFormat(m.Format).
		SetResolvedSha(m.ResolvedSHA).
		SetNillableLastSyncAt(m.LastSyncAt).
		SetLastError(m.LastError).
		SetPluginCount(m.PluginCount).
		SetCreatedBy(m.CreatedBy).
		Save(ctx)
	if err != nil {
		if orgent.IsConstraintError(err) {
			return fmt.Errorf("create org plugin marketplace %q: %w", m.Name, store.ErrPluginMarketplaceExists)
		}
		return fmt.Errorf("create org plugin marketplace %q: %w", m.Name, err)
	}
	return nil
}

func (c *orgPluginCatalog) DeleteMarketplace(ctx context.Context, name string) error {
	tx, err := c.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("delete org plugin marketplace %q: %w", name, err)
	}
	if _, err := tx.OrgPlugin.Delete().
		Where(orgplugin.MarketplaceEQ(name)).
		Exec(ctx); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete plugins of org marketplace %q: %w", name, err)
	}
	if _, err := tx.OrgPluginMarketplace.Delete().
		Where(orgpluginmarketplace.NameEQ(name)).
		Exec(ctx); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete org plugin marketplace %q: %w", name, err)
	}
	return tx.Commit()
}

func (c *orgPluginCatalog) ListPlugins(ctx context.Context, marketplace string) ([]store.PluginRecord, error) {
	q := c.client.OrgPlugin.Query()
	if marketplace != "" {
		q = q.Where(orgplugin.MarketplaceEQ(marketplace))
	}
	rows, err := q.Order(orgplugin.ByPluginKey()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list org plugins: %w", err)
	}
	out := make([]store.PluginRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, orgPluginToStore(r))
	}
	return out, nil
}

func (c *orgPluginCatalog) GetPlugin(ctx context.Context, key string) (*store.PluginRecord, error) {
	r, err := c.client.OrgPlugin.Query().
		Where(orgplugin.PluginKeyEQ(key)).
		Only(ctx)
	if err != nil {
		if orgent.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get org plugin %q: %w", key, err)
	}
	p := orgPluginToStore(r)
	return &p, nil
}

func (c *orgPluginCatalog) SavePlugin(ctx context.Context, p *store.PluginRecord) error {
	if p == nil {
		return fmt.Errorf("save org plugin: nil plugin")
	}
	meta, err := pluginMetadataToMap(p.Metadata)
	if err != nil {
		return fmt.Errorf("save org plugin %q: %w", p.Key, err)
	}
	tools, err := pluginToolsToMap(p.CachedTools)
	if err != nil {
		return fmt.Errorf("save org plugin %q: %w", p.Key, err)
	}
	status := p.Status
	if status == "" {
		status = store.PluginStatusOK
	}
	avail := p.Availability
	if avail == "" {
		avail = store.PluginAvailabilityBlocked
	}
	existing, err := c.client.OrgPlugin.Query().
		Where(orgplugin.PluginKeyEQ(p.Key)).
		Only(ctx)
	if err != nil && !orgent.IsNotFound(err) {
		return fmt.Errorf("save org plugin %q: %w", p.Key, err)
	}
	if existing != nil {
		upd := existing.Update().
			SetMarketplace(p.Marketplace).
			SetName(p.Name).
			SetVersion(p.Version).
			SetDigest(p.Digest).
			SetPendingDigest(p.PendingDigest).
			SetPendingReason(p.PendingReason).
			SetExecFingerprint(p.ExecFingerprint).
			SetPendingExecFingerprint(p.PendingExecFingerprint).
			SetStatus(string(status)).
			SetStatusError(p.StatusError).
			SetAvailability(string(avail)).
			SetUpdatedBy(p.UpdatedBy).
			SetUpdatedAt(time.Now())
		if meta != nil {
			upd.SetMetadata(meta)
		} else {
			upd.ClearMetadata()
		}
		if tools != nil {
			upd.SetCachedTools(tools)
		} else {
			upd.ClearCachedTools()
		}
		if err := upd.Exec(ctx); err != nil {
			return fmt.Errorf("update org plugin %q: %w", p.Key, err)
		}
		return nil
	}
	create := c.client.OrgPlugin.Create().
		SetPluginKey(p.Key).
		SetMarketplace(p.Marketplace).
		SetName(p.Name).
		SetVersion(p.Version).
		SetDigest(p.Digest).
		SetPendingDigest(p.PendingDigest).
		SetPendingReason(p.PendingReason).
		SetExecFingerprint(p.ExecFingerprint).
		SetPendingExecFingerprint(p.PendingExecFingerprint).
		SetStatus(string(status)).
		SetStatusError(p.StatusError).
		SetAvailability(string(avail)).
		SetUpdatedBy(p.UpdatedBy)
	if meta != nil {
		create.SetMetadata(meta)
	}
	if tools != nil {
		create.SetCachedTools(tools)
	}
	if _, err := create.Save(ctx); err != nil {
		return fmt.Errorf("create org plugin %q: %w", p.Key, err)
	}
	return nil
}

func (c *orgPluginCatalog) SetAvailability(ctx context.Context, key string, availability store.PluginAvailability, by string) error {
	n, err := c.client.OrgPlugin.Update().
		Where(orgplugin.PluginKeyEQ(key)).
		SetAvailability(string(availability)).
		SetUpdatedBy(by).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("set availability of org plugin %q: %w", key, err)
	}
	if n == 0 {
		return fmt.Errorf("set availability of org plugin %q: %w", key, store.ErrPluginNotFound)
	}
	return nil
}

func (c *orgPluginCatalog) SetCachedTools(ctx context.Context, key, server string, tools json.RawMessage) error {
	r, err := c.client.OrgPlugin.Query().
		Where(orgplugin.PluginKeyEQ(key)).
		Only(ctx)
	if err != nil {
		if orgent.IsNotFound(err) {
			return fmt.Errorf("set cached tools of org plugin %q: %w", key, store.ErrPluginNotFound)
		}
		return fmt.Errorf("set cached tools of org plugin %q: %w", key, err)
	}
	merged, err := mergePluginCachedTools(r.CachedTools, server, tools)
	if err != nil {
		return fmt.Errorf("set cached tools of org plugin %q: %w", key, err)
	}
	if err := r.Update().SetCachedTools(merged).Exec(ctx); err != nil {
		return fmt.Errorf("set cached tools of org plugin %q: %w", key, err)
	}
	return nil
}

func (c *orgPluginCatalog) PutPackage(ctx context.Context, digest string, data []byte) error {
	exists, err := c.client.OrgPluginPackage.Query().
		Where(orgpluginpackage.DigestEQ(digest)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("put org plugin package %q: %w", digest, err)
	}
	if exists {
		return nil
	}
	_, err = c.client.OrgPluginPackage.Create().
		SetDigest(digest).
		SetSize(len(data)).
		SetData(data).
		Save(ctx)
	if err != nil {
		if orgent.IsConstraintError(err) {
			return nil // a concurrent writer stored the same digest
		}
		return fmt.Errorf("put org plugin package %q: %w", digest, err)
	}
	return nil
}

func (c *orgPluginCatalog) GetPackage(ctx context.Context, digest string) ([]byte, error) {
	r, err := c.client.OrgPluginPackage.Query().
		Where(orgpluginpackage.DigestEQ(digest)).
		Only(ctx)
	if err != nil {
		if orgent.IsNotFound(err) {
			return nil, fmt.Errorf("org plugin package %q: %w", digest, store.ErrPluginPackageNotFound)
		}
		return nil, fmt.Errorf("get org plugin package %q: %w", digest, err)
	}
	return r.Data, nil
}

func orgMarketplaceToStore(r *orgent.OrgPluginMarketplace) store.PluginMarketplace {
	return store.PluginMarketplace{
		Name:        r.Name,
		DisplayName: r.DisplayName,
		Repo:        r.Repo,
		Ref:         r.Ref,
		ContentRef:  r.ContentRef,
		Path:        r.Path,
		Builtin:     r.Builtin,
		Enabled:     r.Enabled,
		Format:      r.Format,
		ResolvedSHA: r.ResolvedSha,
		LastSyncAt:  r.LastSyncAt,
		LastError:   r.LastError,
		PluginCount: r.PluginCount,
		CreatedBy:   r.CreatedBy,
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}

func orgPluginToStore(r *orgent.OrgPlugin) store.PluginRecord {
	return store.PluginRecord{
		Key:                    r.PluginKey,
		Marketplace:            r.Marketplace,
		Name:                   r.Name,
		Version:                r.Version,
		Digest:                 r.Digest,
		PendingDigest:          r.PendingDigest,
		PendingReason:          r.PendingReason,
		ExecFingerprint:        r.ExecFingerprint,
		PendingExecFingerprint: r.PendingExecFingerprint,
		Status:                 store.PluginStatus(r.Status),
		StatusError:            r.StatusError,
		Availability:           store.PluginAvailability(r.Availability),
		Metadata:               pluginMapToMetadata(r.Metadata),
		CachedTools:            pluginMapToTools(r.CachedTools),
		UpdatedBy:              r.UpdatedBy,
		UpdatedAt:              r.UpdatedAt,
	}
}

// --- overrides ---

type orgPluginOverrideStore struct {
	client *orgent.Client
}

var _ store.PluginOverrideStore = (*orgPluginOverrideStore)(nil)

func (s *orgPluginOverrideStore) List(ctx context.Context) ([]store.PluginOverride, error) {
	rows, err := s.client.OrgPluginOverride.Query().
		Order(orgpluginoverride.ByPluginKey()).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list org plugin overrides: %w", err)
	}
	out := make([]store.PluginOverride, 0, len(rows))
	for _, r := range rows {
		out = append(out, store.PluginOverride{
			PluginKey: r.PluginKey,
			Hidden:    r.Hidden,
			UpdatedBy: r.UpdatedBy,
			UpdatedAt: r.UpdatedAt,
		})
	}
	return out, nil
}

func (s *orgPluginOverrideStore) SetHidden(ctx context.Context, key string, hidden bool, by string) error {
	existing, err := s.client.OrgPluginOverride.Query().
		Where(orgpluginoverride.PluginKeyEQ(key)).
		Only(ctx)
	if err != nil && !orgent.IsNotFound(err) {
		return fmt.Errorf("set org plugin override %q: %w", key, err)
	}
	if existing != nil {
		if err := existing.Update().
			SetHidden(hidden).
			SetUpdatedBy(by).
			SetUpdatedAt(time.Now()).
			Exec(ctx); err != nil {
			return fmt.Errorf("update org plugin override %q: %w", key, err)
		}
		return nil
	}
	if _, err := s.client.OrgPluginOverride.Create().
		SetPluginKey(key).
		SetHidden(hidden).
		SetUpdatedBy(by).
		Save(ctx); err != nil {
		return fmt.Errorf("create org plugin override %q: %w", key, err)
	}
	return nil
}

// Package entstore — platform-scope Agent Plugins catalog.
package entstore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	platforment "github.com/SAP/astonish/ent/platform"
	"github.com/SAP/astonish/ent/platform/platformplugin"
	"github.com/SAP/astonish/ent/platform/platformpluginmarketplace"
	"github.com/SAP/astonish/ent/platform/platformpluginpackage"
	"github.com/SAP/astonish/pkg/store"
)

var _ store.PlatformPluginProvider = (*Store)(nil)

// PlatformPlugins returns the platform plugin catalog store.
func (s *Store) PlatformPlugins() store.PluginCatalogStore {
	return &platformPluginCatalog{client: s.platformClient}
}

type platformPluginCatalog struct {
	client *platforment.Client
}

var _ store.PluginCatalogStore = (*platformPluginCatalog)(nil)

func (c *platformPluginCatalog) ListMarketplaces(ctx context.Context) ([]store.PluginMarketplace, error) {
	rows, err := c.client.PlatformPluginMarketplace.Query().
		Order(platformpluginmarketplace.ByName()).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform plugin marketplaces: %w", err)
	}
	out := make([]store.PluginMarketplace, 0, len(rows))
	for _, r := range rows {
		out = append(out, platformMarketplaceToStore(r))
	}
	return out, nil
}

func (c *platformPluginCatalog) GetMarketplace(ctx context.Context, name string) (*store.PluginMarketplace, error) {
	r, err := c.client.PlatformPluginMarketplace.Query().
		Where(platformpluginmarketplace.NameEQ(name)).
		Only(ctx)
	if err != nil {
		if platforment.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get platform plugin marketplace %q: %w", name, err)
	}
	m := platformMarketplaceToStore(r)
	return &m, nil
}

func (c *platformPluginCatalog) SaveMarketplace(ctx context.Context, m *store.PluginMarketplace) error {
	if m == nil {
		return fmt.Errorf("save platform plugin marketplace: nil marketplace")
	}
	existing, err := c.client.PlatformPluginMarketplace.Query().
		Where(platformpluginmarketplace.NameEQ(m.Name)).
		Only(ctx)
	if err != nil && !platforment.IsNotFound(err) {
		return fmt.Errorf("save platform plugin marketplace %q: %w", m.Name, err)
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
			SetTokenSecret(m.TokenSecret).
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
			return fmt.Errorf("update platform plugin marketplace %q: %w", m.Name, err)
		}
		return nil
	}
	_, err = c.client.PlatformPluginMarketplace.Create().
		SetName(m.Name).
		SetDisplayName(m.DisplayName).
		SetRepo(m.Repo).
		SetRef(m.Ref).
		SetContentRef(m.ContentRef).
		SetPath(m.Path).
		SetBuiltin(m.Builtin).
		SetEnabled(m.Enabled).
		SetTokenSecret(m.TokenSecret).
		SetFormat(m.Format).
		SetResolvedSha(m.ResolvedSHA).
		SetNillableLastSyncAt(m.LastSyncAt).
		SetLastError(m.LastError).
		SetPluginCount(m.PluginCount).
		SetCreatedBy(m.CreatedBy).
		Save(ctx)
	if err != nil {
		if platforment.IsConstraintError(err) {
			return fmt.Errorf("create platform plugin marketplace %q: %w", m.Name, store.ErrPluginMarketplaceExists)
		}
		return fmt.Errorf("create platform plugin marketplace %q: %w", m.Name, err)
	}
	return nil
}

func (c *platformPluginCatalog) DeleteMarketplace(ctx context.Context, name string) error {
	tx, err := c.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("delete platform plugin marketplace %q: %w", name, err)
	}
	if _, err := tx.PlatformPlugin.Delete().
		Where(platformplugin.MarketplaceEQ(name)).
		Exec(ctx); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete plugins of platform marketplace %q: %w", name, err)
	}
	if _, err := tx.PlatformPluginMarketplace.Delete().
		Where(platformpluginmarketplace.NameEQ(name)).
		Exec(ctx); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete platform plugin marketplace %q: %w", name, err)
	}
	return tx.Commit()
}

func (c *platformPluginCatalog) ListPlugins(ctx context.Context, marketplace string) ([]store.PluginRecord, error) {
	q := c.client.PlatformPlugin.Query()
	if marketplace != "" {
		q = q.Where(platformplugin.MarketplaceEQ(marketplace))
	}
	rows, err := q.Order(platformplugin.ByPluginKey()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform plugins: %w", err)
	}
	out := make([]store.PluginRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, platformPluginToStore(r))
	}
	return out, nil
}

func (c *platformPluginCatalog) GetPlugin(ctx context.Context, key string) (*store.PluginRecord, error) {
	r, err := c.client.PlatformPlugin.Query().
		Where(platformplugin.PluginKeyEQ(key)).
		Only(ctx)
	if err != nil {
		if platforment.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get platform plugin %q: %w", key, err)
	}
	p := platformPluginToStore(r)
	return &p, nil
}

func (c *platformPluginCatalog) SavePlugin(ctx context.Context, p *store.PluginRecord) error {
	if p == nil {
		return fmt.Errorf("save platform plugin: nil plugin")
	}
	meta, err := pluginMetadataToMap(p.Metadata)
	if err != nil {
		return fmt.Errorf("save platform plugin %q: %w", p.Key, err)
	}
	tools, err := pluginToolsToMap(p.CachedTools)
	if err != nil {
		return fmt.Errorf("save platform plugin %q: %w", p.Key, err)
	}
	status := p.Status
	if status == "" {
		status = store.PluginStatusOK
	}
	avail := p.Availability
	if avail == "" {
		avail = store.PluginAvailabilityBlocked
	}
	existing, err := c.client.PlatformPlugin.Query().
		Where(platformplugin.PluginKeyEQ(p.Key)).
		Only(ctx)
	if err != nil && !platforment.IsNotFound(err) {
		return fmt.Errorf("save platform plugin %q: %w", p.Key, err)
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
			return fmt.Errorf("update platform plugin %q: %w", p.Key, err)
		}
		return nil
	}
	create := c.client.PlatformPlugin.Create().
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
		return fmt.Errorf("create platform plugin %q: %w", p.Key, err)
	}
	return nil
}

func (c *platformPluginCatalog) SetAvailability(ctx context.Context, key string, availability store.PluginAvailability, by string) error {
	n, err := c.client.PlatformPlugin.Update().
		Where(platformplugin.PluginKeyEQ(key)).
		SetAvailability(string(availability)).
		SetUpdatedBy(by).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("set availability of platform plugin %q: %w", key, err)
	}
	if n == 0 {
		return fmt.Errorf("set availability of platform plugin %q: %w", key, store.ErrPluginNotFound)
	}
	return nil
}

func (c *platformPluginCatalog) SetCachedTools(ctx context.Context, key, server string, tools json.RawMessage) error {
	r, err := c.client.PlatformPlugin.Query().
		Where(platformplugin.PluginKeyEQ(key)).
		Only(ctx)
	if err != nil {
		if platforment.IsNotFound(err) {
			return fmt.Errorf("set cached tools of platform plugin %q: %w", key, store.ErrPluginNotFound)
		}
		return fmt.Errorf("set cached tools of platform plugin %q: %w", key, err)
	}
	merged, err := mergePluginCachedTools(r.CachedTools, server, tools)
	if err != nil {
		return fmt.Errorf("set cached tools of platform plugin %q: %w", key, err)
	}
	if err := r.Update().SetCachedTools(merged).Exec(ctx); err != nil {
		return fmt.Errorf("set cached tools of platform plugin %q: %w", key, err)
	}
	return nil
}

func (c *platformPluginCatalog) PutPackage(ctx context.Context, digest string, data []byte) error {
	exists, err := c.client.PlatformPluginPackage.Query().
		Where(platformpluginpackage.DigestEQ(digest)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("put platform plugin package %q: %w", digest, err)
	}
	if exists {
		return nil
	}
	_, err = c.client.PlatformPluginPackage.Create().
		SetDigest(digest).
		SetSize(len(data)).
		SetData(data).
		Save(ctx)
	if err != nil {
		if platforment.IsConstraintError(err) {
			return nil // a concurrent writer stored the same digest
		}
		return fmt.Errorf("put platform plugin package %q: %w", digest, err)
	}
	return nil
}

func (c *platformPluginCatalog) GetPackage(ctx context.Context, digest string) ([]byte, error) {
	r, err := c.client.PlatformPluginPackage.Query().
		Where(platformpluginpackage.DigestEQ(digest)).
		Only(ctx)
	if err != nil {
		if platforment.IsNotFound(err) {
			return nil, fmt.Errorf("platform plugin package %q: %w", digest, store.ErrPluginPackageNotFound)
		}
		return nil, fmt.Errorf("get platform plugin package %q: %w", digest, err)
	}
	return r.Data, nil
}

func platformMarketplaceToStore(r *platforment.PlatformPluginMarketplace) store.PluginMarketplace {
	return store.PluginMarketplace{
		Name:        r.Name,
		DisplayName: r.DisplayName,
		Repo:        r.Repo,
		Ref:         r.Ref,
		ContentRef:  r.ContentRef,
		Path:        r.Path,
		Builtin:     r.Builtin,
		Enabled:     r.Enabled,
		TokenSecret: r.TokenSecret,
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

func platformPluginToStore(r *platforment.PlatformPlugin) store.PluginRecord {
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

// --- JSON helpers shared by the platform and org catalogs ---

// pluginMetadataToMap converts the metadata JSON object to the Ent field
// representation. Empty input yields nil.
func pluginMetadataToMap(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("metadata must be a JSON object: %w", err)
	}
	return m, nil
}

func pluginMapToMetadata(m map[string]any) json.RawMessage {
	if m == nil {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

func pluginToolsToMap(tools map[string]json.RawMessage) (map[string]any, error) {
	if tools == nil {
		return nil, nil
	}
	out := make(map[string]any, len(tools))
	for server, raw := range tools {
		var v any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &v); err != nil {
				return nil, fmt.Errorf("cached tools for %q: %w", server, err)
			}
		}
		out[server] = v
	}
	return out, nil
}

func pluginMapToTools(m map[string]any) map[string]json.RawMessage {
	if m == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(m))
	for server, v := range m {
		b, err := json.Marshal(v)
		if err != nil {
			continue
		}
		out[server] = b
	}
	return out
}

func mergePluginCachedTools(current map[string]any, server string, tools json.RawMessage) (map[string]any, error) {
	merged := make(map[string]any, len(current)+1)
	for k, v := range current {
		merged[k] = v
	}
	var v any
	if len(tools) > 0 {
		if err := json.Unmarshal(tools, &v); err != nil {
			return nil, fmt.Errorf("cached tools for %q: %w", server, err)
		}
	}
	merged[server] = v
	return merged, nil
}

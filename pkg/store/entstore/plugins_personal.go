// Package entstore — personal-scope Agent Plugins enablements.
package entstore

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	personalent "github.com/SAP/astonish/ent/personal"
	"github.com/SAP/astonish/ent/personal/pluginenablement"
	"github.com/SAP/astonish/pkg/store"
)

var _ store.PersonalPluginProvider = (*personalDataStore)(nil)

// PluginEnablements returns the plugin enablement store bound to this user.
func (p *personalDataStore) PluginEnablements() store.PluginEnablementStore {
	return &pluginEnablementStore{client: p.client, userID: p.userID}
}

// pluginEnablementStore implements store.PluginEnablementStore for one user.
// Every query filters by user_id; uuid.Nil is the single local user sentinel
// (same convention as personalSettingsStore).
type pluginEnablementStore struct {
	client *personalent.Client
	userID string
}

var _ store.PluginEnablementStore = (*pluginEnablementStore)(nil)

func (s *pluginEnablementStore) userUUID() uuid.UUID {
	if s.userID == "" {
		return uuid.Nil
	}
	uid, err := uuid.Parse(s.userID)
	if err != nil {
		return uuid.Nil
	}
	return uid
}

func (s *pluginEnablementStore) List(ctx context.Context) ([]store.PluginEnablement, error) {
	rows, err := s.client.PluginEnablement.Query().
		Where(pluginenablement.UserIDEQ(s.userUUID())).
		Order(pluginenablement.ByPluginKey()).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list plugin enablements: %w", err)
	}
	out := make([]store.PluginEnablement, 0, len(rows))
	for _, r := range rows {
		out = append(out, pluginEnablementToStore(r))
	}
	return out, nil
}

func (s *pluginEnablementStore) Get(ctx context.Context, key string) (*store.PluginEnablement, error) {
	r, err := s.client.PluginEnablement.Query().
		Where(pluginenablement.UserIDEQ(s.userUUID()), pluginenablement.PluginKeyEQ(key)).
		Only(ctx)
	if err != nil {
		if personalent.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get plugin enablement %q: %w", key, err)
	}
	e := pluginEnablementToStore(r)
	return &e, nil
}

func (s *pluginEnablementStore) Save(ctx context.Context, e *store.PluginEnablement) error {
	if e == nil {
		return fmt.Errorf("save plugin enablement: nil enablement")
	}
	if e.PluginKey == "" {
		return fmt.Errorf("save plugin enablement: empty plugin key")
	}
	if e.Scope != store.PluginScopePlatform && e.Scope != store.PluginScopeOrg {
		return fmt.Errorf("save plugin enablement %q: invalid scope %q", e.PluginKey, e.Scope)
	}
	uid := s.userUUID()
	existing, err := s.client.PluginEnablement.Query().
		Where(pluginenablement.UserIDEQ(uid), pluginenablement.PluginKeyEQ(e.PluginKey)).
		Only(ctx)
	if err != nil && !personalent.IsNotFound(err) {
		return fmt.Errorf("save plugin enablement %q: %w", e.PluginKey, err)
	}
	if existing != nil {
		upd := existing.Update().
			SetScope(string(e.Scope)).
			SetEnabled(e.Enabled).
			SetUpdatedAt(time.Now())
		if e.Variables != nil {
			upd.SetVariables(e.Variables)
		} else {
			upd.ClearVariables()
		}
		if len(e.CachedTools) > 0 {
			upd.SetCachedTools(e.CachedTools)
		} else {
			upd.ClearCachedTools()
		}
		if err := upd.Exec(ctx); err != nil {
			return fmt.Errorf("update plugin enablement %q: %w", e.PluginKey, err)
		}
		return nil
	}
	create := s.client.PluginEnablement.Create().
		SetUserID(uid).
		SetPluginKey(e.PluginKey).
		SetScope(string(e.Scope)).
		SetEnabled(e.Enabled)
	if e.Variables != nil {
		create.SetVariables(e.Variables)
	}
	if len(e.CachedTools) > 0 {
		create.SetCachedTools(e.CachedTools)
	}
	if _, err := create.Save(ctx); err != nil {
		return fmt.Errorf("create plugin enablement %q: %w", e.PluginKey, err)
	}
	return nil
}

func (s *pluginEnablementStore) Delete(ctx context.Context, key string) error {
	if _, err := s.client.PluginEnablement.Delete().
		Where(pluginenablement.UserIDEQ(s.userUUID()), pluginenablement.PluginKeyEQ(key)).
		Exec(ctx); err != nil {
		return fmt.Errorf("delete plugin enablement %q: %w", key, err)
	}
	return nil
}

func pluginEnablementToStore(r *personalent.PluginEnablement) store.PluginEnablement {
	return store.PluginEnablement{
		PluginKey:   r.PluginKey,
		Scope:       store.PluginScope(r.Scope),
		Enabled:     r.Enabled,
		Variables:   r.Variables,
		CachedTools: r.CachedTools,
		UpdatedAt:   r.UpdatedAt,
	}
}

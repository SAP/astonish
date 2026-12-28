package service

import (
	"context"
	"encoding/json"
	"sort"
	"sync"

	"github.com/SAP/astonish/pkg/store"
)

// ---------------------------------------------------------------------------
// In-memory catalog / override / enablement stores, for tests and
// single-process tooling. They are safe for concurrent use only where noted.
// ---------------------------------------------------------------------------

// MemCatalog is an in-memory store.PluginCatalogStore (concurrency safe).
type MemCatalog struct {
	mu       sync.Mutex
	mps      map[string]store.PluginMarketplace
	plugins  map[string]store.PluginRecord
	Packages map[string][]byte
}

// NewMemCatalog returns an empty in-memory PluginCatalogStore.
func NewMemCatalog() *MemCatalog {
	return &MemCatalog{mps: map[string]store.PluginMarketplace{}, plugins: map[string]store.PluginRecord{}, Packages: map[string][]byte{}}
}

func (c *MemCatalog) ListMarketplaces(context.Context) ([]store.PluginMarketplace, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []store.PluginMarketplace
	for _, m := range c.mps {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (c *MemCatalog) GetMarketplace(_ context.Context, name string) (*store.PluginMarketplace, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.mps[name]
	if !ok {
		return nil, nil
	}
	return &m, nil
}

func (c *MemCatalog) SaveMarketplace(_ context.Context, m *store.PluginMarketplace) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mps[m.Name] = *m
	return nil
}

func (c *MemCatalog) DeleteMarketplace(_ context.Context, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.mps, name)
	for k, p := range c.plugins {
		if p.Marketplace == name {
			delete(c.plugins, k)
		}
	}
	return nil
}

func (c *MemCatalog) ListPlugins(_ context.Context, marketplace string) ([]store.PluginRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []store.PluginRecord
	for _, p := range c.plugins {
		if marketplace == "" || p.Marketplace == marketplace {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (c *MemCatalog) GetPlugin(_ context.Context, key string) (*store.PluginRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.plugins[key]
	if !ok {
		return nil, nil
	}
	return &p, nil
}

func (c *MemCatalog) SavePlugin(_ context.Context, p *store.PluginRecord) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.plugins[p.Key] = *p
	return nil
}

func (c *MemCatalog) SetAvailability(_ context.Context, key string, a store.PluginAvailability, by string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.plugins[key]
	if !ok {
		return store.ErrPluginNotFound
	}
	p.Availability, p.UpdatedBy = a, by
	c.plugins[key] = p
	return nil
}

func (c *MemCatalog) SetCachedTools(_ context.Context, key, server string, tools json.RawMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.plugins[key]
	if !ok {
		return store.ErrPluginNotFound
	}
	if p.CachedTools == nil {
		p.CachedTools = map[string]json.RawMessage{}
	}
	p.CachedTools[server] = tools
	c.plugins[key] = p
	return nil
}

func (c *MemCatalog) PutPackage(_ context.Context, digest string, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.Packages[digest]; !ok {
		c.Packages[digest] = append([]byte(nil), data...)
	}
	return nil
}

func (c *MemCatalog) GetPackage(_ context.Context, digest string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.Packages[digest]
	if !ok {
		return nil, store.ErrPluginPackageNotFound
	}
	return d, nil
}

// MemOverrides is an in-memory store.PluginOverrideStore.
type MemOverrides struct{ M map[string]bool }

func (o *MemOverrides) List(context.Context) ([]store.PluginOverride, error) {
	var out []store.PluginOverride
	for k, h := range o.M {
		out = append(out, store.PluginOverride{PluginKey: k, Hidden: h})
	}
	return out, nil
}

func (o *MemOverrides) SetHidden(_ context.Context, key string, hidden bool, _ string) error {
	o.M[key] = hidden
	return nil
}

// MemEnablements is an in-memory store.PluginEnablementStore.
type MemEnablements struct {
	M map[string]store.PluginEnablement
}

func (e *MemEnablements) List(context.Context) ([]store.PluginEnablement, error) {
	var out []store.PluginEnablement
	for _, v := range e.M {
		out = append(out, v)
	}
	return out, nil
}

func (e *MemEnablements) Get(_ context.Context, key string) (*store.PluginEnablement, error) {
	v, ok := e.M[key]
	if !ok {
		return nil, nil
	}
	return &v, nil
}

func (e *MemEnablements) Save(_ context.Context, en *store.PluginEnablement) error {
	e.M[en.PluginKey] = *en
	return nil
}

func (e *MemEnablements) Delete(_ context.Context, key string) error {
	delete(e.M, key)
	return nil
}

// MemOAuthClients is an in-memory store.PluginOAuthClientStore (concurrency
// safe). The zero value is ready to use.
type MemOAuthClients struct {
	mu sync.Mutex
	M  map[string]store.PluginOAuthClient
}

// NewMemOAuthClients returns an empty in-memory PluginOAuthClientStore.
func NewMemOAuthClients() *MemOAuthClients {
	return &MemOAuthClients{M: map[string]store.PluginOAuthClient{}}
}

func memOAuthKey(pluginKey, server string) string { return pluginKey + "\x00" + server }

func (m *MemOAuthClients) List(_ context.Context, pluginKey string) ([]store.PluginOAuthClient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.PluginOAuthClient
	for _, v := range m.M {
		if v.PluginKey == pluginKey {
			v.Scopes = append([]string(nil), v.Scopes...)
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ServerName < out[j].ServerName })
	return out, nil
}

func (m *MemOAuthClients) Get(_ context.Context, pluginKey, server string) (*store.PluginOAuthClient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.M[memOAuthKey(pluginKey, server)]
	if !ok {
		return nil, nil
	}
	v.Scopes = append([]string(nil), v.Scopes...)
	return &v, nil
}

func (m *MemOAuthClients) Save(_ context.Context, c *store.PluginOAuthClient) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.M == nil {
		m.M = map[string]store.PluginOAuthClient{}
	}
	v := *c
	if v.Mode == "" {
		v.Mode = store.PluginOAuthDynamic
	}
	v.Scopes = append([]string(nil), c.Scopes...)
	m.M[memOAuthKey(c.PluginKey, c.ServerName)] = v
	return nil
}

func (m *MemOAuthClients) Delete(_ context.Context, pluginKey, server string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.M, memOAuthKey(pluginKey, server))
	return nil
}

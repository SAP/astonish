// Package service implements the Agent Plugins service layer: marketplace
// sync, built-in marketplace seeding, availability/enablement resolution, the
// local package cache and the daily background sync. It lives in a subpackage
// (not pkg/plugins itself) because the library subpackages import the root
// plugins package for shared types.
package service

import (
	"context"
	"fmt"
	"time"

	"github.com/SAP/astonish/pkg/store"
)

// BuiltinMarketplaces returns the marketplaces seeded (disabled) at startup.
func BuiltinMarketplaces() []store.PluginMarketplace {
	return []store.PluginMarketplace{
		{Name: "openai-curated", DisplayName: "OpenAI Plugins", Repo: "openai/plugins", Ref: "main"},
		{Name: "openai-community", DisplayName: "OpenAI Community Plugins", Repo: "openai/community-plugins", Ref: "main"},
		{Name: "awesome-copilot", DisplayName: "Awesome Copilot", Repo: "github/awesome-copilot", Ref: "main", ContentRef: "marketplace"},
	}
}

// IsBuiltinName reports whether name is one of the built-in marketplaces.
func IsBuiltinName(name string) bool {
	for _, b := range BuiltinMarketplaces() {
		if b.Name == name {
			return true
		}
	}
	return false
}

// SeedBuiltins inserts any missing built-in marketplace with builtin=true and
// enabled=false. Existing rows are never modified.
func SeedBuiltins(ctx context.Context, catalog store.PluginCatalogStore) error {
	if catalog == nil {
		return nil
	}
	for _, b := range BuiltinMarketplaces() {
		existing, err := catalog.GetMarketplace(ctx, b.Name)
		if err != nil {
			return fmt.Errorf("seed %s: %w", b.Name, err)
		}
		if existing != nil {
			continue
		}
		m := b
		m.Builtin = true
		m.Enabled = false
		now := time.Now().UTC()
		m.CreatedAt, m.UpdatedAt = now, now
		if err := catalog.SaveMarketplace(ctx, &m); err != nil {
			return fmt.Errorf("seed %s: %w", b.Name, err)
		}
	}
	return nil
}

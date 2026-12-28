package service

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/store"
)

// PluginState is a plugin's state for the requesting user.
type PluginState string

const (
	StateAvailable       PluginState = "available"
	StateEnabled         PluginState = "enabled"
	StateNeedsSetup      PluginState = "needs_setup"
	StateDisabledByAdmin PluginState = "disabled_by_admin"
	// StateUnsupported marks a plugin Astonish cannot run: it has no skills
	// and no MCP server, only components such as a hosted ChatGPT app.
	StateUnsupported PluginState = "unsupported"
)

// Usable reports whether the plugin contributes anything Astonish can run
// (at least one skill or MCP server).
func Usable(p plugins.Plugin) bool {
	return len(p.Skills) > 0 || len(p.MCPServers) > 0
}

// UnsupportedReason explains why an unusable plugin cannot be enabled.
func UnsupportedReason(p plugins.Plugin) string {
	if len(p.Unsupported) > 0 {
		return "Not available in Astonish: only provides " + strings.Join(p.Unsupported, ", ")
	}
	return "Not available in Astonish: the plugin has no skills or MCP servers"
}

// EffectivePlugin is one plugin as seen by the requesting user.
type EffectivePlugin struct {
	Key         string
	Scope       store.PluginScope
	Marketplace *store.PluginMarketplace
	Record      store.PluginRecord
	Plugin      PluginMeta
	State       PluginState
	Reason      string
	// Enablement is the user's enablement row, if any.
	Enablement *store.PluginEnablement
}

// Offered reports whether the plugin is currently offered to the user.
func (e EffectivePlugin) Offered() bool { return e.State != StateDisabledByAdmin }

// CatalogFor returns the catalog store of a scope (nil when unavailable).
func CatalogFor(svc *store.Services, scope store.PluginScope) store.PluginCatalogStore {
	if svc == nil {
		return nil
	}
	switch scope {
	case store.PluginScopePlatform:
		return svc.PlatformPlugins
	case store.PluginScopeOrg:
		return svc.OrgPlugins
	}
	return nil
}

// Variables returns the sorted, de-duplicated variables declared by p's MCP
// servers.
func Variables(p plugins.Plugin) []string {
	set := map[string]bool{}
	for _, s := range p.MCPServers {
		for _, v := range s.Variables {
			if v != "" {
				set[v] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// MissingVariables lists declared variables without a stored value.
func MissingVariables(ctx context.Context, svc *store.Services, p plugins.Plugin, en *store.PluginEnablement) []string {
	var missing []string
	for _, v := range Variables(p) {
		name := ""
		if en != nil {
			name = en.Variables[v]
		}
		if name == "" {
			missing = append(missing, v)
			continue
		}
		if svc != nil && svc.PersonalCredentials != nil {
			if c := svc.PersonalCredentials.Get(ctx, name); c == nil || c.Value == "" {
				missing = append(missing, v)
			}
		}
	}
	return missing
}

// ReasonSignInRequired is the needs_setup reason of an enabled plugin whose
// OAuth MCP servers are not all connected.
const ReasonSignInRequired = "sign_in_required"

// MissingSignIns lists p's OAuth MCP servers (declaration order) that the
// enablement has not connected (no OAuthVariable(server) credential name).
func MissingSignIns(p plugins.Plugin, en *store.PluginEnablement) []string {
	var missing []string
	for _, s := range OAuthServers(p) {
		if en == nil || en.Variables[OAuthVariable(s.Name)] == "" {
			missing = append(missing, s.Name)
		}
	}
	return missing
}

func offeredRecord(r store.PluginRecord) bool {
	return r.Availability == store.PluginAvailabilityAvailable &&
		r.Status != store.PluginStatusInvalid && r.Digest != ""
}

// collect lists every offered plugin of one scope.
func collect(ctx context.Context, cat store.PluginCatalogStore, scope store.PluginScope, hidden map[string]bool) ([]EffectivePlugin, error) {
	if cat == nil {
		return nil, nil
	}
	mps, err := cat.ListMarketplaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list %s marketplaces: %w", scope, err)
	}
	var out []EffectivePlugin
	for i := range mps {
		mp := mps[i]
		if !mp.Enabled {
			continue
		}
		recs, err := cat.ListPlugins(ctx, mp.Name)
		if err != nil {
			return nil, fmt.Errorf("list %s plugins: %w", scope, err)
		}
		for _, r := range recs {
			if !offeredRecord(r) || hidden[r.Key] {
				continue
			}
			mpc := mp
			out = append(out, EffectivePlugin{Key: r.Key, Scope: scope, Marketplace: &mpc, Record: r, Plugin: DecodeMeta(&r)})
		}
	}
	return out, nil
}

// HiddenPlatformKeys returns the platform plugin keys hidden in the org.
func HiddenPlatformKeys(ctx context.Context, svc *store.Services) (map[string]bool, error) {
	hidden := map[string]bool{}
	if svc == nil || svc.OrgPluginOverrides == nil {
		return hidden, nil
	}
	ovs, err := svc.OrgPluginOverrides.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list overrides: %w", err)
	}
	for _, o := range ovs {
		if o.Hidden {
			hidden[o.PluginKey] = true
		}
	}
	return hidden, nil
}

// Offered lists every plugin offered to the user, without enablement state.
func Offered(ctx context.Context, svc *store.Services) ([]EffectivePlugin, error) {
	hidden, err := HiddenPlatformKeys(ctx, svc)
	if err != nil {
		return nil, err
	}
	plat, err := collect(ctx, CatalogFor(svc, store.PluginScopePlatform), store.PluginScopePlatform, hidden)
	if err != nil {
		return nil, err
	}
	org, err := collect(ctx, CatalogFor(svc, store.PluginScopeOrg), store.PluginScopeOrg, nil)
	if err != nil {
		return nil, err
	}
	return append(plat, org...), nil
}

// Resolve builds the plugin list for the requesting user. Offered plugins get
// available/enabled/needs_setup; plugins the user enabled that are no longer
// offered get disabled_by_admin. Sorted by category, then display name.
func Resolve(ctx context.Context, svc *store.Services) ([]EffectivePlugin, error) {
	offered, err := Offered(ctx, svc)
	if err != nil {
		return nil, err
	}
	ens := map[string]*store.PluginEnablement{}
	if svc != nil && svc.PluginEnablements != nil {
		list, err := svc.PluginEnablements.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("list enablements: %w", err)
		}
		for i := range list {
			if list[i].Enabled {
				ens[list[i].PluginKey] = &list[i]
			}
		}
	}
	seen := map[string]bool{}
	out := make([]EffectivePlugin, 0, len(offered))
	for _, ep := range offered {
		// Platform and org keys could collide only if marketplace names
		// collide, which the API prevents; first (platform) wins.
		if seen[ep.Key] {
			continue
		}
		seen[ep.Key] = true
		ep.State = StateAvailable
		en, hasEn := ens[ep.Key]
		if hasEn && en.Scope != ep.Scope {
			hasEn = false
		}
		if !Usable(ep.Plugin.Plugin) {
			ep.State, ep.Reason = StateUnsupported, UnsupportedReason(ep.Plugin.Plugin)
			if hasEn {
				ep.Enablement = en
			}
			out = append(out, ep)
			continue
		}
		if hasEn {
			ep.Enablement = en
			if missing := MissingVariables(ctx, svc, ep.Plugin.Plugin, en); len(missing) > 0 {
				ep.State = StateNeedsSetup
				ep.Reason = "missing variables: " + strings.Join(missing, ", ")
			} else if len(MissingSignIns(ep.Plugin.Plugin, en)) > 0 {
				ep.State = StateNeedsSetup
				ep.Reason = ReasonSignInRequired
			} else {
				ep.State = StateEnabled
			}
		}
		out = append(out, ep)
	}
	for _, key := range sortedEnablementKeys(ens) {
		if seen[key] {
			continue
		}
		en := ens[key]
		ep := EffectivePlugin{Key: key, Scope: en.Scope, State: StateDisabledByAdmin, Reason: "Disabled by admin", Enablement: en}
		if cat := CatalogFor(svc, en.Scope); cat != nil {
			if rec, err := cat.GetPlugin(ctx, key); err == nil && rec != nil {
				ep.Record = *rec
				ep.Plugin = DecodeMeta(rec)
				if mp, err := cat.GetMarketplace(ctx, rec.Marketplace); err == nil {
					ep.Marketplace = mp
				}
			}
		}
		if ep.Plugin.Name == "" {
			name, mpName, _ := plugins.ParsePluginKey(key)
			ep.Plugin.Name = name
			ep.Record.Name, ep.Record.Marketplace, ep.Record.Key = name, mpName, key
		}
		out = append(out, ep)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ci, cj := strings.ToLower(out[i].Plugin.Interface.Category), strings.ToLower(out[j].Plugin.Interface.Category)
		if ci != cj {
			return ci < cj
		}
		di, dj := strings.ToLower(DisplayName(out[i].Plugin)), strings.ToLower(DisplayName(out[j].Plugin))
		if di != dj {
			return di < dj
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

func sortedEnablementKeys(m map[string]*store.PluginEnablement) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// DisplayName returns the plugin display name, falling back to its name.
func DisplayName(m PluginMeta) string {
	if m.Interface.DisplayName != "" {
		return m.Interface.DisplayName
	}
	return m.Name
}

// EnabledForRuntime returns the plugins whose state is enabled, plus enabled
// plugins that only wait for OAuth sign-ins (needs_setup/sign_in_required):
// their skills and non-OAuth servers work, and the runtime mounts only the
// OAuth servers the user has connected.
func EnabledForRuntime(list []EffectivePlugin) []EffectivePlugin {
	var out []EffectivePlugin
	for _, ep := range list {
		if ep.State == StateEnabled || (ep.State == StateNeedsSetup && ep.Reason == ReasonSignInRequired) {
			out = append(out, ep)
		}
	}
	return out
}

// Find returns the effective plugin with key, or nil.
func Find(list []EffectivePlugin, key string) *EffectivePlugin {
	for i := range list {
		if list[i].Key == key {
			return &list[i]
		}
	}
	return nil
}

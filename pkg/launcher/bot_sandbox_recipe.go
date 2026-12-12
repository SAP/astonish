package launcher

import (
	"context"
	"fmt"
	"strings"

	"github.com/SAP/astonish/pkg/chatruntime"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

type botRecipeSettings struct {
	store.SettingsStore
	template string
}

func (s botRecipeSettings) Get(ctx context.Context) (*store.TeamSettings, error) {
	if s.SettingsStore == nil {
		return nil, store.ErrBotUnsupported
	}
	settings, err := s.SettingsStore.Get(ctx)
	if err != nil {
		return nil, err
	}
	out := store.TeamSettings{}
	if settings != nil {
		out = *settings
	}
	out.TemplateName = s.template
	return &out, nil
}

// BotSandboxRecipe is a trusted snapshot of the immutable Bot version's template
// and its platform DAG. Resolving it does not acquire a client or start compute.
type BotSandboxRecipe struct {
	Template   string
	LayerChain []string
	Image      string
}

func (r BotSandboxRecipe) Bind(ctx context.Context) context.Context {
	ctx = store.WithSandboxTemplate(ctx, r.Template)
	ctx = store.WithSandboxLayerChain(ctx, append([]string(nil), r.LayerChain...))
	return store.WithSandboxImage(ctx, r.Image)
}
func (r BotSandboxRecipe) Selectors() chatruntime.SandboxSelectors {
	return chatruntime.SandboxSelectors{
		BaseLayerChain:     func(context.Context) []string { return append([]string(nil), r.LayerChain...) },
		TemplateLayerChain: func(context.Context, string) []string { return append([]string(nil), r.LayerChain...) },
		BaseImage:          func(context.Context) string { return r.Image },
		TemplateImage:      func(context.Context, string) string { return r.Image },
	}
}

// ResolveBotSandboxRecipe uses only the explicitly injected platform store and
// authenticated owner scope. Store errors are not an empty/default recipe.
func ResolveBotSandboxRecipe(ctx context.Context, templates store.SandboxTemplateStore, template string) (BotSandboxRecipe, error) {
	r := BotSandboxRecipe{Template: strings.TrimSpace(template), LayerChain: []string{sandbox.BaseTemplateID}}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Validate() != nil {
		return r, store.ErrBotForbidden
	}
	if templates == nil {
		return r, store.ErrBotUnsupported
	}
	if r.Template == "" || r.Template == "base" || r.Template == sandbox.BaseTemplateID {
		r.Template = sandbox.BaseTemplateID
		top, err := templates.GetBaseTopLayerID(ctx)
		if err != nil {
			return r, fmt.Errorf("resolve Bot base layer: %w", err)
		}
		if top != "" && top != sandbox.BaseTemplateID {
			r.LayerChain = append(r.LayerChain, top)
		}
		base, err := templates.GetBySlug(ctx, store.SandboxTemplateScopeGlobal, "", "base")
		if err != nil {
			return r, fmt.Errorf("resolve Bot base image: %w", err)
		}
		if base != nil && base.SandboxImage != nil {
			r.Image = *base.SandboxImage
		}
		return r, nil
	}
	// Resolve slugs only in authorized scopes, never an unscoped List/GetByID.
	for _, scope := range []struct {
		kind  store.SandboxTemplateScope
		owner string
	}{{store.SandboxTemplateScopePersonal, p.Subject}, {store.SandboxTemplateScopeTeam, p.TeamSlug}, {store.SandboxTemplateScopeOrg, p.OrgSlug}, {store.SandboxTemplateScopeGlobal, ""}} {
		if scope.owner == "" && scope.kind != store.SandboxTemplateScopeGlobal {
			continue
		}
		tpl, err := templates.GetBySlug(ctx, scope.kind, scope.owner, r.Template)
		if err != nil {
			return r, fmt.Errorf("resolve Bot template %q: %w", r.Template, err)
		}
		if tpl == nil {
			continue
		}
		chain, err := templates.Resolve(ctx, tpl.ID)
		if err != nil {
			return r, fmt.Errorf("resolve Bot template DAG %q: %w", r.Template, err)
		}
		if chain == nil {
			return r, fmt.Errorf("%w: Bot template DAG missing", store.ErrBotNotFound)
		}
		for _, id := range chain.LayerIDs {
			if id != sandbox.BaseTemplateID {
				r.LayerChain = append(r.LayerChain, id)
			}
		}
		if tpl.SandboxImage != nil {
			r.Image = *tpl.SandboxImage
		}
		if r.Image == "" {
			base, err := templates.GetBySlug(ctx, store.SandboxTemplateScopeGlobal, "", "base")
			if err != nil {
				return r, fmt.Errorf("resolve Bot base image: %w", err)
			}
			if base != nil && base.SandboxImage != nil {
				r.Image = *base.SandboxImage
			}
		}
		return r, nil
	}
	return r, fmt.Errorf("%w: Bot sandbox template %q", store.ErrBotNotFound, r.Template)
}

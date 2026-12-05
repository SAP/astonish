package daemon

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"reflect"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

func TestBotProductionSandboxRecipeOrderedDAG(t *testing.T) {
	db, owner := setupChannelResolverFixture(t, "bot-recipe", "team", "telegram", "bot-recipe")
	ctx, _ := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: "bot-recipe", TeamSlug: "team", Authenticated: true})
	templates := db.SandboxTemplates()
	for _, id := range []string{"platform", "team", "parent", "child"} {
		parent := sandbox.BaseTemplateID
		if err := db.SandboxLayers().PutLayer(ctx, &store.SandboxLayer{LayerID: id, ParentLayer: &parent, CephFSPath: "/fixture/" + id, RefCount: 1}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, template string
		layers         []string
	}{
		{"fresh", "", []string{"@base"}},
		{"configured-base", "@base", []string{"@base", "platform"}},
		{"team", "team-team", []string{"@base", "platform", "team"}},
		{"multiple-ancestors", "team-child", []string{"@base", "platform", "parent", "child"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.layers) > 1 {
				if err := templates.SetBaseConfig(ctx, "platform", nil, ""); err != nil {
					t.Fatal(err)
				}
			}
			base, err := templates.GetBySlug(ctx, store.SandboxTemplateScopeGlobal, "", "base")
			if err != nil || base == nil {
				t.Fatalf("base missing: %v", err)
			}
			parent := base.ID
			deltas := []string{}
			if len(tc.layers) > 2 {
				deltas = tc.layers[2:]
			}
			for i, layer := range deltas {
				slug := "team-team"
				if tc.name == "multiple-ancestors" {
					slug = "team-parent"
					if i == 1 {
						slug = "team-child"
					}
				}
				id := uuid.NewString()
				if err := templates.Create(ctx, &store.SandboxTemplate{ID: id, Slug: slug, Scope: store.SandboxTemplateScopeTeam, OwnerID: "team", Name: slug, ParentTemplateID: &parent, TopLayerID: &layer}); err != nil {
					t.Fatal(err)
				}
				parent = id
			}
			recipe, err := launcher.ResolveBotSandboxRecipe(ctx, templates, tc.template)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(recipe.LayerChain, tc.layers) {
				t.Fatalf("recipe %v want %v", recipe.LayerChain, tc.layers)
			}
			bound := recipe.Bind(ctx)
			if !reflect.DeepEqual(store.SandboxLayerChainFromContext(bound), tc.layers) {
				t.Fatal("bound chain changed")
			}
			if got := recipe.Selectors().BaseLayerChain(ctx); !reflect.DeepEqual(got, tc.layers) {
				t.Fatal("shared runtime selectors changed chain")
			}
		})
	}
	if _, err := launcher.ResolveBotSandboxRecipe(ctx, templates, "team-other-tenant"); !errors.Is(err, store.ErrBotNotFound) {
		t.Fatalf("missing explicit template silently defaulted: %v", err)
	}
	// Exercise the actual store after closure: an outage must never become @base.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := launcher.ResolveBotSandboxRecipe(ctx, templates, sandbox.BaseTemplateID); err == nil {
		t.Fatal("closed SQL store returned seed-only recipe")
	}
}

type botRecipeFailingTemplates struct {
	store.SandboxTemplateStore
	err error
}

func (s botRecipeFailingTemplates) GetBaseTopLayerID(context.Context) (string, error) {
	return "", s.err
}
func TestBotProductionSandboxRecipeStrictError(t *testing.T) {
	_, owner := setupChannelResolverFixture(t, "bot-recipe-error", "team", "telegram", "bot-recipe-error")
	ctx, _ := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: "bot-recipe-error", TeamSlug: "team", Authenticated: true})
	failure := errors.New("template store unavailable")
	if _, err := launcher.ResolveBotSandboxRecipe(ctx, botRecipeFailingTemplates{err: failure}, ""); !errors.Is(err, failure) {
		t.Fatalf("lost strict error: %v", err)
	}
}

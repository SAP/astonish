package daemon

import (
	"slices"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
)

func TestProductionBotMandateSingleMetadataDiscovery(t *testing.T) {
	platform, owner := setupChannelResolverFixture(t, "single-discovery", "team", "telegram", "submission")
	db := platform.(*entstore.Store)
	orgs, err := db.Organizations().List(t.Context())
	if err != nil || len(orgs) != 1 {
		t.Fatalf("orgs: %v %v", orgs, err)
	}
	org := orgs[0].Slug
	ctx, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org, TeamSlug: "team", Authenticated: true, Scopes: []string{"chat", "tool:execute"}})
	if err != nil {
		t.Fatal(err)
	}
	seedSubmissionCatalogSize(t, ctx, db, org, 1)
	reads := &submissionMetadataReads{}
	resolve := newProductionBotMandatePolicy(&submissionBackend{db, reads}, &config.AppConfig{})
	ref := store.BotMandateRef{ID: uuid.New(), BotID: uuid.New(), Revision: 1, OwnerID: owner, OrgSlug: org, TeamSlug: "team"}
	teamOrg, err := db.ForOrg(org)
	if err != nil {
		t.Fatal(err)
	}
	settingsStore := teamOrg.ForTeam("team").Settings()
	if err := settingsStore.Save(ctx, &store.TeamSettings{DisabledTools: []string{"core/read_file"}}); err != nil {
		t.Fatal(err)
	}
	for invocation := int64(1); invocation <= 2; invocation++ {
		policy, err := resolve(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		denied, admitted := "read_file", "write_file"
		if invocation == 2 {
			denied, admitted = admitted, denied
		}
		for _, constraint := range policy.Constraints {
			if constraint.Action != execution.CapabilityToolExecute {
				continue
			}
			if slices.Contains(constraint.Resources, denied) {
				t.Errorf("invocation %d re-added disabled baseline %s", invocation, denied)
			}
			if !slices.Contains(constraint.Resources, admitted) {
				t.Errorf("invocation %d missing enabled baseline %s", invocation, admitted)
			}
		}
		if invocation == 1 {
			// Grow declarations 160-fold without growing per-policy metadata reads.
			seedSubmissionCatalogSize(t, ctx, db, org, 160)
			if err := settingsStore.Save(ctx, &store.TeamSettings{DisabledTools: []string{"core/write_file"}}); err != nil {
				t.Fatal(err)
			}
		}
		if got := reads.mcpGet.Load(); got != invocation {
			t.Errorf("invocation %d cached MCP gets=%d want %d", invocation, got, invocation)
		}
		// One metadata discovery lists each of the org/team MCP and A2A stores
		// once. Settings additionally serve scoped configuration and search routing.
		if got := reads.mcpList.Load(); got != 2*invocation {
			t.Errorf("invocation %d MCP lists=%d want %d", invocation, got, 2*invocation)
		}
		if got := reads.a2aList.Load(); got != 2*invocation {
			t.Errorf("invocation %d A2A lists=%d want %d", invocation, got, 2*invocation)
		}
		if got := reads.settings.Load(); got != 3*invocation {
			t.Errorf("invocation %d settings reads=%d want %d", invocation, got, 3*invocation)
		}
	}
	reads.assertNoDeclarationAmplification(t)
}

package daemon

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
)

// Regression: a title-started Bot asked for a screenshot was refused
// browser_navigate/browser_resize with "not in allowed_tools" and then asked the
// owner for a configuration change. Its durable task mandate is the only tool
// ceiling for that run, so the production resolver must grant the same scoped
// Chat tools (including browser) the owner's Chat already has by default.
func TestProductionMandatePolicyIncludesDefaultChatBrowserTools(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	_, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	org := &store.Organization{ID: uuid.NewString(), Slug: "mandate-chat", Name: "Mandate", Status: "active"}
	if err := db.Organizations().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := db.ProvisionOrg(ctx, org.ID, org.Slug); err != nil {
		t.Fatal(err)
	}
	ods, err := db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Slug: "team", Name: "Team", SchemaName: "team_team"}
	if err := ods.Teams().CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	owner := uuid.NewString()
	if err := db.Users().Create(ctx, &store.User{ID: owner, Email: owner + "@test.invalid", DisplayName: "Owner", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Organizations().AddMember(ctx, owner, org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: owner, TeamID: team.ID, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	resolve := newProductionBotMandatePolicy(db, &config.AppConfig{})
	policy, err := resolve(ctx, store.BotMandateRef{ID: uuid.New(), BotID: uuid.New(), OwnerID: owner, OrgSlug: org.Slug, TeamSlug: team.Slug, Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	var tools []string
	for _, c := range policy.Constraints {
		if c.Action == execution.CapabilityToolExecute {
			tools = append(tools, c.Resources...)
		}
	}
	for _, want := range []string{"browser_navigate", "browser_resize", "browser_take_screenshot", "write_file", "read_file"} {
		if !slices.Contains(tools, want) {
			t.Errorf("default task mandate omits Chat tool %q; granted=%v", want, tools)
		}
	}
}

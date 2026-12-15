package daemon

import (
	"context"
	"database/sql"
	"github.com/SAP/astonish/internal/testutil/botfiles"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	personalMigration "github.com/SAP/astonish/ent/personal/migrate"
	teamMigration "github.com/SAP/astonish/ent/team/migrate"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
)

// configuredAdmissionBacking owns the reusable database schemas and optional
// independent process helper binaries. Serial rows own fresh PTYs, workers,
// transports, model, Home and authority; PTYs are reaped between process rows.
// Do not use this helper to change setupChannelResolverFixture's isolation.
type configuredAdmissionBacking struct {
	backend            store.PlatformBackend
	owner, orgID       string
	teamDB, personalDB *sql.DB
	processNode        func(foreign bool) *configuredProcessNode
}

// The production store installs a Home capability exactly once. This test-only
// forwarding capability keeps that contract while binding a fresh row-owned Home
// after the preceding worker has stopped; no Home files are shared between rows.
type configuredAdmissionBackend struct {
	*entstore.Store
	configuredAdmissionHome
}
type configuredAdmissionHome struct{ sandbox.BotHomeFilesBackend }

func (b *configuredAdmissionBackend) InstallBotContentHomeBackend(home sandbox.BotHomeFilesBackend) error {
	b.configuredAdmissionHome.BotHomeFilesBackend = home
	return nil
}

func newConfiguredAdmissionBacking(t *testing.T) *configuredAdmissionBacking {
	t.Helper()
	root := t.TempDir()
	_, backend, err := entstore.NewPlatformServices(context.Background(), entstore.Config{DSN: "file:" + filepath.Join(root, "platform.db"), DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	botfiles.InstallForTest(t, backend)
	t.Cleanup(func() {
		if err := backend.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	owner, orgID, teamID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if err := backend.Users().Create(ctx, &store.User{ID: owner, Email: "test@example.com", DisplayName: "Test User", Status: "active", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := backend.Organizations().Create(ctx, &store.Organization{ID: orgID, Name: "Test Org", Slug: "admission", Status: "active", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := backend.Organizations().AddMember(ctx, owner, orgID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := backend.ProvisionOrg(ctx, orgID, "admission"); err != nil {
		t.Fatal(err)
	}
	org, err := backend.ForOrg("admission")
	if err != nil {
		t.Fatal(err)
	}
	if err := org.Teams().CreateTeam(ctx, &store.Team{ID: teamID, Name: "Test Team", Slug: "team", SchemaName: "team_team", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := org.Teams().AddMember(ctx, &store.TeamMembership{UserID: owner, TeamID: teamID, Role: "member", JoinedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := backend.UserChannels().Link(ctx, &store.UserChannel{ID: uuid.NewString(), UserID: owner, ChannelType: "telegram", ExternalID: "linked", DisplayName: "@testuser", Enabled: true, Verified: true, VerifiedAt: &now, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	// Force both tenant schemas to be provisioned once, before any row starts.
	org.ForTeam("team").Bots()
	org.ForUser(owner).Bots()
	open := func(path string) *sql.DB {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
			t.Fatal(err)
		}
		return db
	}
	wired := &configuredAdmissionBackend{Store: backend}
	if err := backend.InstallBotContentHomeBackend(&wired.configuredAdmissionHome); err != nil {
		t.Fatal(err)
	}
	return &configuredAdmissionBacking{backend: wired, owner: owner, orgID: orgID,
		teamDB:     open(filepath.Join(root, "orgs", "admission", "teams", "team.db")),
		personalDB: open(filepath.Join(root, "orgs", "admission", "personal", owner+".db"))}
}

// row must be called before constructing row-owned resources. Its cleanup runs
// after the runner's deferred Stop and all subsequently registered child cleanup.
// Restoring membership also protects later rows if an assertion exits early.
func (b *configuredAdmissionBacking) row(t *testing.T) (store.PlatformBackend, string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background() // t.Context is canceled before Cleanup.
		members, err := b.backend.Organizations().ListMembers(ctx, b.orgID)
		if err != nil {
			t.Error(err)
		}
		present := false
		for _, member := range members {
			if member.ID == b.owner {
				present = true
			}
		}
		if !present {
			if err := b.backend.Organizations().AddMember(ctx, b.owner, b.orgID, "member"); err != nil {
				t.Error(err)
			}
		}
		// Scoped MCP updates are guarded runtime mutations. Remove only the
		// matrix's own configuration so the next row creates fresh endpoints.
		for _, server := range config.GetStandardServers() {
			if server.Kind != "model" {
				if err := b.backend.PlatformMCPServers().Delete(ctx, server.ID); err != nil {
					t.Error(err)
				}
			}
		}
		org, err := b.backend.ForOrg("admission")
		if err != nil {
			t.Error(err)
		} else if err := org.ForTeam("team").MCPServers().Delete(ctx, "configured-fixture"); err != nil {
			t.Error(err)
		}
		for _, scoped := range []struct {
			db     *sql.DB
			tables []string
		}{
			{b.teamDB, configuredAdmissionBotTables(true)},
			{b.personalDB, configuredAdmissionBotTables(false)},
		} {
			tx, err := scoped.db.BeginTx(ctx, nil)
			if err != nil {
				t.Error(err)
				continue
			}
			// Keep FK checking enabled; defer it until all Bot child/parent rows
			// have been removed in this transaction, independent of table order.
			if _, err = tx.ExecContext(ctx, "PRAGMA defer_foreign_keys=ON"); err == nil {
				for _, table := range scoped.tables {
					query, args := entsql.Dialect(dialect.SQLite).Delete(table).Query()
					if _, err = tx.ExecContext(ctx, query, args...); err != nil {
						break
					}
				}
			}
			if err != nil {
				_ = tx.Rollback()
				t.Errorf("reset admission Bot rows: %v", err)
				continue
			}
			if err := tx.Commit(); err != nil {
				t.Errorf("commit admission Bot reset: %v", err)
			}
		}
	})
	return b.backend, b.owner
}

func configuredAdmissionBotTables(team bool) []string {
	tables := personalMigration.Tables
	if team {
		tables = teamMigration.Tables
	}
	var names []string
	for _, table := range tables {
		if table.Name == "bots" || strings.HasPrefix(table.Name, "bot_") {
			names = append(names, table.Name)
		}
	}
	return names
}

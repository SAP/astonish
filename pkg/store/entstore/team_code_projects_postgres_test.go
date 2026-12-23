package entstore

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/pgutil"
	"github.com/google/uuid"
)

// The recovery sweep's JSON-path filter (process.run.status) on PostgreSQL:
// finished runs never fill the batch, whatever their number. Like the other
// live-PostgreSQL tests it needs two opt-ins, so a DSN in the environment
// alone never creates or drops databases:
// ASTONISH_TEST_POSTGRES_CODE_RECOVERY=1 and a disposable ASTONISH_TEST_DSN.
func TestPostgresListRecoverableProcessesIgnoresFinishedRuns(t *testing.T) {
	base := os.Getenv("ASTONISH_TEST_DSN")
	if os.Getenv("ASTONISH_TEST_POSTGRES_CODE_RECOVERY") != "1" || base == "" {
		t.Skip("live PostgreSQL unverified: requires ASTONISH_TEST_POSTGRES_CODE_RECOVERY=1 and a safe ASTONISH_TEST_DSN")
	}
	ctx := context.Background()
	suffix := "code_recover_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	platformName := "astonish_" + suffix + "_platform"
	dsn, err := pgutil.ReplaceDSNDatabase(base, platformName)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{DSN: dsn, InstanceSuffix: suffix, DataDir: t.TempDir()}
	if err := BootstrapPlatform(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	_, s, err := NewPlatformServices(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		names := []string{platformName, s.orgDBName("code")}
		s.orgClients.Range(func(key, value any) bool {
			_ = value.(*orgDataStore).Close()
			s.orgClients.Delete(key)
			return true
		})
		_ = s.Close()
		admin, err := sql.Open("pgx", base)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = admin.Close() }()
		for _, n := range names {
			if _, err := admin.Exec(`DROP DATABASE IF EXISTS "` + n + `" WITH (FORCE)`); err != nil {
				t.Error(err)
			}
		}
	})
	orgID := uuid.NewString()
	if err := s.Organizations().Create(ctx, &store.Organization{ID: orgID, Name: "Code", Slug: "code", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ProvisionOrg(ctx, orgID, "code"); err != nil {
		t.Fatal(err)
	}
	org, err := s.ForOrg("code")
	if err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Name: "Ops", Slug: "ops", SchemaName: teamSchemaName("ops")}
	if err := org.Teams().CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	if err := org.ProvisionTeam(ctx, "ops"); err != nil {
		t.Fatal(err)
	}
	cp := org.ForTeam("ops").CodeProjects()
	if cp == nil {
		t.Fatal("CodeProjects() returned nil store")
	}
	assertRecoverableIgnoresFinished(t, ctx, cp)
}

package entstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	adksession "google.golang.org/adk/session"
)

func TestTenantRouterConcurrentColdOpen(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		for _, personal := range []bool{false, true} {
			name := "team"
			if personal {
				name = "personal"
			}
			if reopen {
				name += "-reopen"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				dir := t.TempDir()
				_, backend, err := NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { backend.Close() }()
				if err := backend.ProvisionOrg(ctx, uuid.NewString(), "concurrent"); err != nil {
					t.Fatal(err)
				}
				org, err := backend.ForOrg("concurrent")
				if err != nil {
					t.Fatal(err)
				}
				id := uuid.NewString()
				if reopen {
					if org.ForTeam("general") == nil || org.ForUser(id) == nil {
						t.Fatal("initial open failed")
					}
					if err := backend.Close(); err != nil {
						t.Fatal(err)
					}
					_, backend, err = NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
					if err != nil {
						t.Fatal(err)
					}
					org, err = backend.ForOrg("concurrent")
					if err != nil {
						t.Fatal(err)
					}
				}
				const n = 24
				start := make(chan struct{})
				results := make(chan any, n)
				var wg sync.WaitGroup
				for i := 0; i < n; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						if personal {
							p := org.ForUser(id)
							if p == nil {
								results <- nil
							} else {
								results <- p
							}
						} else {
							s := org.ForTeam("general")
							if s == nil {
								results <- nil
							} else {
								results <- s
							}
						}
					}()
				}
				close(start)
				wg.Wait()
				close(results)
				var first any
				for got := range results {
					if got == nil {
						t.Error("concurrent cold open returned unavailable store")
						continue
					}
					if first == nil {
						first = got
					}
					if got != first {
						t.Error("callers did not share cached store")
					}
				}
				// A separate scope must still resolve to a distinct database handle.
				if !personal {
					if other := org.ForTeam("other"); other == nil || other == first.(store.TeamDataStore) {
						t.Fatal("team isolation lost")
					}
				}
				if personal {
					if other := org.ForUser(uuid.NewString()); other == nil || other == first.(store.PersonalDataStore) {
						t.Fatal("personal isolation lost")
					}
				}
			})
		}
	}
}

func TestSandboxSessionsForTeamSQLiteTenantIsolation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, backend, err := NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backend.Close() }()

	if err := backend.ProvisionOrg(ctx, uuid.NewString(), "acme"); err != nil {
		t.Fatal(err)
	}
	org, err := backend.ForOrg("acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := org.ProvisionTeam(ctx, "general"); err != nil {
		t.Fatal(err)
	}
	if err := org.ProvisionTeam(ctx, "delivery"); err != nil {
		t.Fatal(err)
	}

	generalStore := backend.SandboxSessionsForTeam(ctx, "acme", "general")
	deliveryStore := backend.SandboxSessionsForTeam(ctx, "acme", "delivery")
	if generalStore == nil || deliveryStore == nil {
		t.Fatalf("expected non-nil team sandbox session stores on SQLite, got general=%v delivery=%v", generalStore, deliveryStore)
	}

	if err := generalStore.Put(ctx, &store.SandboxSession{
		SessionID:     "sess-general",
		ChatSessionID: "sess-general",
		Backend:       "docker",
		ContainerName: "astonish-session-general",
		State:         store.SandboxSessionStateRunning,
		ExposedPorts:  []int{3000},
	}); err != nil {
		t.Fatalf("Put general session: %v", err)
	}

	// Delivery team must not see general team's sandbox session.
	if got, err := deliveryStore.Get(ctx, "sess-general"); err != nil || got != nil {
		t.Fatalf("delivery team saw general session: got=%+v err=%v", got, err)
	}
	if got, err := deliveryStore.GetByContainerName(ctx, "astonish-session-general"); err != nil || got != nil {
		t.Fatalf("delivery team saw general container: got=%+v err=%v", got, err)
	}
	if list, err := deliveryStore.List(ctx, store.SandboxSessionFilter{}); err != nil || len(list) != 0 {
		t.Fatalf("delivery team list = %+v, err=%v; want empty", list, err)
	}

	// Clearing ports via Put (upsert) must persist empty ExposedPorts.
	if err := generalStore.Put(ctx, &store.SandboxSession{
		SessionID:     "sess-general",
		ChatSessionID: "sess-general",
		Backend:       "docker",
		ContainerName: "astonish-session-general",
		State:         store.SandboxSessionStateRunning,
		ExposedPorts:  nil,
	}); err != nil {
		t.Fatalf("Put general session empty ports: %v", err)
	}
	got, err := generalStore.Get(ctx, "sess-general")
	if err != nil || got == nil {
		t.Fatalf("Get general session: got=%+v err=%v", got, err)
	}
	if len(got.ExposedPorts) != 0 {
		t.Fatalf("ExposedPorts = %v, want empty after Put with nil ports", got.ExposedPorts)
	}
}

func TestReconcileLegacySQLiteSandboxSessionsCutover(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dir)

	_, backend, err := NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backend.Close() }()

	orgID := uuid.NewString()
	if err := backend.Organizations().Create(ctx, &store.Organization{
		ID: orgID, Name: "Acme", Slug: "acme", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := backend.ProvisionOrg(ctx, orgID, "acme"); err != nil {
		t.Fatal(err)
	}
	org, err := backend.ForOrg("acme")
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"general", "delivery"} {
		if err := org.ProvisionTeam(ctx, slug); err != nil {
			t.Fatal(err)
		}
		if err := org.Teams().CreateTeam(ctx, &store.Team{
			ID: uuid.NewString(), Name: slug, Slug: slug, SchemaName: "team_" + slug,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Create a chat session in team "general" owned by userOwner.
	userOwner := uuid.NewString()
	generalTeamStore := org.ForTeam("general")
	if _, err := generalTeamStore.Sessions().Create(ctx, &adksession.CreateRequest{
		AppName:   "astonish",
		UserID:    userOwner,
		SessionID: "chat-general-1",
	}); err != nil {
		t.Fatal(err)
	}

	// Write a legacy sandbox_sessions.json with:
	// 1. "chat-general-1" (exposed port 3000, pinned=true) -> belongs to acme/general
	// 2. "team-template-delivery" -> belongs to acme/delivery
	// 3. "ambiguous-orphan" -> no matching chat session anywhere -> must be quarantined
	legacyRows := []*store.SandboxSession{
		{
			SessionID:     "chat-general-1",
			ChatSessionID: "chat-general-1",
			Backend:       "docker",
			ContainerName: "astonish-session-general-1",
			State:         store.SandboxSessionStateRunning,
			ExposedPorts:  []int{3000},
			Pinned:        true,
			CreatedBy:     userOwner,
		},
		{
			SessionID:     "team-template-delivery",
			ChatSessionID: "team-template-delivery",
			Backend:       "docker",
			ContainerName: "astonish-session-template-delivery",
			State:         store.SandboxSessionStateRunning,
			ExposedPorts:  []int{8080},
		},
		{
			SessionID:     "ambiguous-orphan",
			ChatSessionID: "ambiguous-orphan",
			Backend:       "docker",
			ContainerName: "astonish-session-ambiguous",
			State:         store.SandboxSessionStateRunning,
		},
	}
	legacyBytes, err := json.MarshalIndent(legacyRows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	jsonPath := filepath.Join(dir, "sandbox_sessions.json")
	if err := os.WriteFile(jsonPath, legacyBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Trigger cutover via SandboxSessionsForTeam (and repeat to verify idempotency).
	generalSB := backend.SandboxSessionsForTeam(ctx, "acme", "general")
	deliverySB := backend.SandboxSessionsForTeam(ctx, "acme", "delivery")
	if generalSB == nil || deliverySB == nil {
		t.Fatal("expected non-nil team sandbox stores")
	}
	if err := backend.ReconcileLegacySQLiteSandboxSessions(ctx); err != nil {
		t.Fatalf("second ReconcileLegacySQLiteSandboxSessions: %v", err)
	}

	// Verify general team received only chat-general-1 with ports and pinned intact.
	gotGen, err := generalSB.Get(ctx, "chat-general-1")
	if err != nil || gotGen == nil {
		t.Fatalf("general store missing migrated chat-general-1: %+v err=%v", gotGen, err)
	}
	if !gotGen.Pinned || len(gotGen.ExposedPorts) != 1 || gotGen.ExposedPorts[0] != 3000 {
		t.Fatalf("migrated chat-general-1 lost metadata: %+v", gotGen)
	}
	if other, _ := generalSB.Get(ctx, "team-template-delivery"); other != nil {
		t.Fatal("general store received delivery team's template session")
	}
	if amb, _ := generalSB.Get(ctx, "ambiguous-orphan"); amb != nil {
		t.Fatal("general store received ambiguous orphan")
	}

	// Verify delivery team received only team-template-delivery.
	gotDel, err := deliverySB.Get(ctx, "team-template-delivery")
	if err != nil || gotDel == nil || len(gotDel.ExposedPorts) != 1 || gotDel.ExposedPorts[0] != 8080 {
		t.Fatalf("delivery store missing migrated team-template-delivery: %+v err=%v", gotDel, err)
	}
	if other, _ := deliverySB.Get(ctx, "chat-general-1"); other != nil {
		t.Fatal("delivery store received general team's session")
	}
	if amb, _ := deliverySB.Get(ctx, "ambiguous-orphan"); amb != nil {
		t.Fatal("delivery store received ambiguous orphan")
	}

	// Verify active sandbox_sessions.json was removed and ambiguous-orphan was quarantined.
	if _, err := os.Stat(jsonPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed after cutover, stat err=%v", jsonPath, err)
	}
	qBytes, err := os.ReadFile(filepath.Join(dir, "sandbox_sessions.quarantine.json"))
	if err != nil {
		t.Fatalf("expected quarantine file to exist: %v", err)
	}
	var qRows []*store.SandboxSession
	if err := json.Unmarshal(qBytes, &qRows); err != nil || len(qRows) != 1 || qRows[0].SessionID != "ambiguous-orphan" {
		t.Fatalf("unexpected quarantine contents: %+v err=%v", qRows, err)
	}
}

func TestReconcileLegacySQLiteSandboxSessionsQuarantineAndAmbiguityFailures(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dir)

	_, backend, err := NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backend.Close() }()

	// Provision two orgs that BOTH have a "general" team.
	for _, orgSlug := range []string{"org-a", "org-b"} {
		orgID := uuid.NewString()
		if err := backend.Organizations().Create(ctx, &store.Organization{
			ID: orgID, Name: orgSlug, Slug: orgSlug, DBName: orgSlug, Status: "active",
		}); err != nil {
			t.Fatal(err)
		}
		if err := backend.ProvisionOrg(ctx, orgID, orgSlug); err != nil {
			t.Fatal(err)
		}
		oStore, err := backend.ForOrg(orgSlug)
		if err != nil {
			t.Fatal(err)
		}
		if err := oStore.ProvisionTeam(ctx, "general"); err != nil {
			t.Fatal(err)
		}
		if err := oStore.Teams().CreateTeam(ctx, &store.Team{
			ID: uuid.NewString(), Name: "General", Slug: "general", SchemaName: "team_general",
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Genuinely competing tenant match ("team-template-general" exists in both org-a and org-b).
	// Plus a personal chat session ("personal-chat-1"): must NOT be guessed into a team store.
	user1 := uuid.NewString()
	orgA, _ := backend.ForOrg("org-a")
	if _, err := orgA.ForUser(user1).Sessions().Create(ctx, &adksession.CreateRequest{
		AppName:   "astonish",
		UserID:    user1,
		SessionID: "personal-chat-1",
	}); err != nil {
		t.Fatal(err)
	}

	jsonPath := filepath.Join(dir, "sandbox_sessions.json")
	qPath := filepath.Join(dir, "sandbox_sessions.quarantine.json")

	competingRows := []*store.SandboxSession{
		{
			SessionID:     "team-template-general",
			ChatSessionID: "team-template-general",
			Backend:       "docker",
			ContainerName: "astonish-session-template-general",
			State:         store.SandboxSessionStateRunning,
		},
		{
			SessionID:     "personal-chat-1",
			ChatSessionID: "personal-chat-1",
			Backend:       "docker",
			ContainerName: "astonish-session-personal-1",
			State:         store.SandboxSessionStateRunning,
			CreatedBy:     user1,
		},
	}
	raw, _ := json.MarshalIndent(competingRows, "", "  ")
	if err := os.WriteFile(jsonPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Make the quarantine path a directory so quarantine persistence fails:
	// ReconcileLegacySQLiteSandboxSessions MUST fail and MUST NOT delete sandbox_sessions.json.
	if err := os.MkdirAll(qPath, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := backend.ReconcileLegacySQLiteSandboxSessions(ctx); err == nil {
		t.Fatal("expected error when quarantine path is a directory")
	}
	if _, err := os.Stat(jsonPath); err != nil {
		t.Fatalf("source sandbox_sessions.json was deleted despite quarantine failure: %v", err)
	}

	// 3. Replace quarantine directory with a corrupt JSON file:
	// ReconcileLegacySQLiteSandboxSessions MUST fail and preserve both files.
	if err := os.RemoveAll(qPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(qPath, []byte("{corrupt-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := backend.ReconcileLegacySQLiteSandboxSessions(ctx); err == nil {
		t.Fatal("expected error when existing quarantine file is corrupt")
	}
	if _, err := os.Stat(jsonPath); err != nil {
		t.Fatalf("source sandbox_sessions.json was deleted despite corrupt quarantine file: %v", err)
	}

	// 4. Remove corrupt quarantine file and rerun: both competing "team-template-general"
	// and "personal-chat-1" must be quarantined (neither imported into org-a or org-b).
	if err := os.Remove(qPath); err != nil {
		t.Fatal(err)
	}
	if err := backend.ReconcileLegacySQLiteSandboxSessions(ctx); err != nil {
		t.Fatalf("ReconcileLegacySQLiteSandboxSessions after fixing quarantine path: %v", err)
	}
	for _, orgSlug := range []string{"org-a", "org-b"} {
		sb := backend.SandboxSessionsForTeam(ctx, orgSlug, "general")
		if got, _ := sb.Get(ctx, "team-template-general"); got != nil {
			t.Fatalf("competing team-template-general was assigned to %s/general", orgSlug)
		}
		if got, _ := sb.Get(ctx, "personal-chat-1"); got != nil {
			t.Fatalf("personal-chat-1 was guessed into %s/general", orgSlug)
		}
	}
	qBytes, err := os.ReadFile(qPath)
	if err != nil {
		t.Fatalf("read quarantine file: %v", err)
	}
	var qRows []*store.SandboxSession
	if err := json.Unmarshal(qBytes, &qRows); err != nil || len(qRows) != 2 {
		t.Fatalf("expected 2 quarantined rows, got %+v err=%v", qRows, err)
	}

	// 5. Partial-success pending-source rewrite and cancelled attribution scan:
	// Seed a new sandbox_sessions.json and run with a cancelled context -> must return an error
	// and preserve sandbox_sessions.json without quarantining.
	if _, err := orgA.ForTeam("general").Sessions().Create(ctx, &adksession.CreateRequest{
		AppName:   "astonish",
		UserID:    user1,
		SessionID: "chat-orga-retry",
	}); err != nil {
		t.Fatal(err)
	}
	retryRows := []*store.SandboxSession{
		{
			SessionID:     "chat-orga-retry",
			ChatSessionID: "chat-orga-retry",
			Backend:       "docker",
			ContainerName: "astonish-session-retry",
			State:         store.SandboxSessionStateRunning,
			CreatedBy:     user1,
		},
	}
	retryBytes, _ := json.MarshalIndent(retryRows, "", "  ")
	if err := os.WriteFile(jsonPath, retryBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := backend.ReconcileLegacySQLiteSandboxSessions(cancelledCtx); err == nil {
		t.Fatal("expected error when context is cancelled during cutover")
	}
	if _, err := os.Stat(jsonPath); err != nil {
		t.Fatalf("expected %s to remain after cancelled cutover: %v", jsonPath, err)
	}
	// Retry with active context -> now migrates cleanly into org-a/general.
	if err := backend.ReconcileLegacySQLiteSandboxSessions(ctx); err != nil {
		t.Fatalf("retry ReconcileLegacySQLiteSandboxSessions: %v", err)
	}
	if got, _ := backend.SandboxSessionsForTeam(ctx, "org-a", "general").Get(ctx, "chat-orga-retry"); got == nil {
		t.Fatal("expected chat-orga-retry to be imported into org-a/general after retry")
	}

	// 6. Postgres ListTeamSchemas / AllSandboxSessions all-or-error when an org DB is unreachable:
	// Simulate a Postgres dialect view on a separate Store with an invalid org DSN so that
	// ListTeamSchemas / AllSandboxSessions / AllSandboxSessionIDs fail closed instead of returning
	// an empty/partial map.
	pgSim := &Store{
		dialect:        DialectPostgres,
		platformClient: backend.platformClient,
		platformDB:     backend.platformDB,
		platformDSN:    "://invalid-url-for-derive-dsn",
	}
	if _, err := pgSim.ListTeamSchemas(ctx); err == nil {
		t.Fatal("expected ListTeamSchemas to fail closed when deriveDSN fails for an active org")
	}
	if _, err := pgSim.AllSandboxSessionIDs(ctx); err == nil {
		t.Fatal("expected AllSandboxSessionIDs to fail closed when org schema enumeration fails")
	}
}

func TestPostgresTeamSandboxStoresStrictSecondStageAndAbsentTable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, backend, err := NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backend.Close() }()

	if err := backend.ProvisionOrg(ctx, uuid.NewString(), "acme"); err != nil {
		t.Fatal(err)
	}
	org, err := backend.ForOrg("acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := org.ProvisionTeam(ctx, "general"); err != nil {
		t.Fatal(err)
	}
	teamAStore := backend.SandboxSessionsForTeam(ctx, "acme", "general")
	if teamAStore == nil {
		t.Fatal("expected teamAStore")
	}
	if err := teamAStore.Put(ctx, &store.SandboxSession{
		SessionID:     "live-pg-sess",
		ChatSessionID: "live-pg-sess",
		Backend:       "k8s",
		ContainerName: "astn-sess-live-pg",
		State:         store.SandboxSessionStateRunning,
		Pinned:        true,
	}); err != nil {
		t.Fatal(err)
	}

	schemas := []teamSchemaRef{
		{orgSlug: "acme", teamSlug: "general", orgDBName: "astonish_acme", schemaName: "team_general"},
		{orgSlug: "acme", teamSlug: "delivery", orgDBName: "astonish_acme", schemaName: "team_delivery"},
	}

	// 1. Second-stage store-open operational error on team_delivery after successful schema enumeration:
	// collectPostgresTeamSandboxStores (and therefore ListTeamSandboxStores / AllSandboxSessionIDs)
	// MUST return an error rather than returning a partial inventory containing only team_general.
	pgSim := &Store{dialect: DialectPostgres}
	targets, err := pgSim.collectPostgresTeamSandboxStores(schemas, func(orgDBName, schemaName string) (store.SandboxSessionStore, error) {
		if schemaName == "team_general" {
			return teamAStore, nil
		}
		return nil, fmt.Errorf("simulated transient connection error opening %s.%s", orgDBName, schemaName)
	})
	if err == nil {
		t.Fatalf("expected second-stage store-open error to fail closed, got targets=%+v", targets)
	}

	// 2. Genuinely unmigrated schema returning errSandboxSessionsTableAbsent:
	// skipped cleanly while preserving team_general's live/pinned session in the inventory.
	targets, err = pgSim.collectPostgresTeamSandboxStores(schemas, func(orgDBName, schemaName string) (store.SandboxSessionStore, error) {
		if schemaName == "team_general" {
			return teamAStore, nil
		}
		return nil, errSandboxSessionsTableAbsent
	})
	if err != nil {
		t.Fatalf("expected errSandboxSessionsTableAbsent to be skipped cleanly, got err=%v", err)
	}
	if len(targets) != 1 || targets[0].OrgSlug != "acme" || targets[0].TeamSlug != "general" {
		t.Fatalf("unexpected targets after skipping absent table: %+v", targets)
	}

	// 3. Also verify end-to-end through ListTeamSandboxStores / AllSandboxSessionIDs when
	// schema enumeration succeeds (via test hook or empty-org Postgres store) and second-stage open fails
	// on an unreachable Postgres port.
	pgUnreachable := &Store{
		dialect:        DialectPostgres,
		platformClient: backend.platformClient,
		platformDB:     backend.platformDB,
		platformDSN:    "postgres://postgres:postgres@127.0.0.1:1/astonish?sslmode=disable&connect_timeout=1",
	}
	if _, openErr := pgUnreachable.sandboxSessionsForSchemaStrict("astonish_acme", "team_general"); openErr == nil || errors.Is(openErr, errSandboxSessionsTableAbsent) {
		t.Fatalf("expected operational connection error from sandboxSessionsForSchemaStrict, got %v", openErr)
	}
	if _, collectErr := pgUnreachable.collectPostgresTeamSandboxStores(schemas, pgUnreachable.sandboxSessionsForSchemaStrict); collectErr == nil {
		t.Fatal("expected collectPostgresTeamSandboxStores with sandboxSessionsForSchemaStrict to fail closed on unreachable DB")
	}
}

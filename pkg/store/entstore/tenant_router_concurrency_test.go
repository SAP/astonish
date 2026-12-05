package entstore

import (
	"context"
	"encoding/json"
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

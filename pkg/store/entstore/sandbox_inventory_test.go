package entstore

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

type inventoryFixtureStore struct{ store.SandboxSessionStore }

func (inventoryFixtureStore) List(context.Context, store.SandboxSessionFilter) ([]*store.SandboxSession, error) {
	return []*store.SandboxSession{{SessionID: "healthy-live", Pinned: true}}, nil
}

// Exercise the public callers, not only the collector: schema enumeration
// succeeds, then the second team's cold store open fails. No usable partial
// inventory may reach the GC authority.
func TestPublicSandboxInventorySecondStageFailure(t *testing.T) {
	outage := errors.New("second team table query failed")
	for _, fault := range []string{"operational", "absent", "nil-without-error"} {
		t.Run(fault, func(t *testing.T) {
			schemasCalls, openCalls := 0, 0
			s := &Store{dialect: DialectPostgres}
			s.sandboxInventorySchemas = func(context.Context) ([]teamSchemaRef, error) {
				schemasCalls++
				return []teamSchemaRef{
					{orgSlug: "org-a", teamSlug: "general", orgDBName: "db_a", schemaName: "team_general"},
					{orgSlug: "org-b", teamSlug: "general", orgDBName: "db_b", schemaName: "team_general"},
				}, nil
			}
			s.sandboxInventoryOpen = func(db, schema string) (store.SandboxSessionStore, error) {
				openCalls++
				if schema != "team_general" {
					t.Fatalf("unexpected schema %q", schema)
				}
				if db == "db_a" {
					return inventoryFixtureStore{}, nil
				}
				switch fault {
				case "operational":
					return nil, outage
				case "absent":
					return nil, fmt.Errorf("unmigrated: %w", errSandboxSessionsTableAbsent)
				default:
					return nil, nil
				}
			}
			targets, err := s.ListTeamSandboxStores(t.Context())
			if fault == "absent" {
				if err != nil || len(targets) != 1 || targets[0].OrgSlug != "org-a" {
					t.Fatalf("absent-table policy: targets=%v err=%v", targets, err)
				}
			} else if err == nil || targets != nil {
				t.Fatalf("public team inventory returned usable partial result: %v err=%v", targets, err)
			}
			rows, err := s.AllSandboxSessions(t.Context())
			if fault == "absent" {
				if err != nil || len(rows) != 1 {
					t.Fatalf("absent-table rows=%v err=%v", rows, err)
				}
			} else if err == nil || rows != nil {
				t.Fatalf("public session inventory returned partial rows: %v err=%v", rows, err)
			}
			ids, err := s.AllSandboxSessionIDs(t.Context())
			if fault == "absent" {
				if err != nil || !ids["healthy-live"] || len(ids) != 1 {
					t.Fatalf("absent-table ids=%v err=%v", ids, err)
				}
			} else {
				if err == nil || ids != nil {
					t.Fatalf("GC received usable partial IDs: %v err=%v", ids, err)
				}
				if fault == "operational" && !errors.Is(err, outage) {
					t.Fatalf("operational cause lost: %v", err)
				}
			}
			if schemasCalls != 3 || openCalls != 6 {
				t.Fatalf("public chain not exercised: schema calls=%d open calls=%d", schemasCalls, openCalls)
			}
		})
	}
}
